package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallabot/internal/commands"
	"github.com/PlatanosVerdes/wallabot/internal/config"
	"github.com/PlatanosVerdes/wallabot/internal/telegram"
	"github.com/PlatanosVerdes/wallabot/internal/users"
	"github.com/PlatanosVerdes/wallabot/internal/wallapop"
	"github.com/PlatanosVerdes/wallabot/internal/watch"
)

// Telegram caps callback data at 64 bytes: a one-letter verb, then a search or chat id.
const (
	buttonToggle    = "t:"
	buttonMute      = "m:"
	buttonAskDelete = "d:"
	buttonRename    = "e:"
	buttonCheck     = "n:"
	buttonDelete    = "D:"
	buttonKeep      = "k:"
	buttonLeave     = "B:"
	buttonStay      = "x:"
	buttonSent      = "h:"
	// Listing buttons carry Wallapop ids: twelve characters for a listing or a seller.
	buttonAlbum = "f:"
	// buttonPhoto is the arrow of listings sent before the album; it sends the album too.
	buttonPhoto         = "p:"
	buttonAskSeller     = "s:"
	buttonMuteSeller    = "S:"
	buttonKeepSeller    = "c:"
	buttonUnmuteSellers = "u:"
	buttonMenu          = "M:"
	buttonUnmuteSeller  = "U:"
	// buttonRemuteSeller carries the end the silence had, in Unix seconds; 0 is for good.
	buttonRemuteSeller = "R:"
	buttonSendHeld     = "q:"
	buttonDropHeld     = "Q:"
)

// sharePrefix starts a /start payload that copies a search; Telegram allows letters, digits, _ and -.
const sharePrefix = "s_"

// sentShown keeps the list of a search's listings well under Telegram's 4096 characters.
const sentShown = 15

type silence struct {
	code  string
	label string
	lasts time.Duration
}

// A zero duration is for good.
var silences = []silence{
	{"d", "1 día", 24 * time.Hour},
	{"w", "1 semana", 7 * 24 * time.Hour},
	{"m", "1 mes", 30 * 24 * time.Hour},
	{"f", "siempre", 0},
}

// botState shows each chat its own searches only: nothing of other chats or the owner's account.
type botState struct {
	cfg    config.Config
	people *users.Store
	log    *slog.Logger
	bot    *telegram.Bot

	// In memory on purpose: a question lost to a restart is asked again with the pencil.
	mu       sync.Mutex
	renaming map[string]renaming
}

type renaming struct {
	search string
	asked  time.Time
}

const renameWindow = 5 * time.Minute

// nameLimit fits a name on a button next to two others.
const nameLimit = 40

// pendingRename forgets the question either way.
func (b *botState) pendingRename(chat string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.renaming[chat]
	delete(b.renaming, chat)
	return r.search, ok && time.Since(r.asked) < renameWindow
}

func (b *botState) commands(listener *commands.Listener) []commands.Command {
	return []commands.Command{
		{
			Name: "menu",
			Help: "Menú",
			Run: func(_ context.Context, req commands.Request) (commands.Reply, error) {
				return b.menu(req.ChatID()), nil
			},
		},
		{
			Name: "start",
			Help: "Empezar",
			Open: true,
			Run:  b.start,
		},
		{
			Name: "nueva",
			Help: "Guardar una búsqueda",
			Run: func(ctx context.Context, req commands.Request) (commands.Reply, error) {
				if strings.TrimSpace(req.Args) == "" {
					return commands.Say("🔎 ¿Qué busco?\n\n<i>Por ejemplo: bici 100-300 en Sant Cugat</i>"), nil
				}
				return b.onText(ctx, req)
			},
		},
		{
			Name: "busquedas",
			Help: "Ver y editar tus búsquedas",
			Run: func(_ context.Context, req commands.Request) (commands.Reply, error) {
				user, _ := b.people.Get(req.ChatID())
				return commands.Reply{Text: searchesText(user, b.lastRound(), time.Now()), Keys: searchKeys(user, b.cfg.BotName)}, nil
			},
		},
		{
			Name: "ahora",
			Help: "Buscar ahora",
			Run: func(ctx context.Context, req commands.Request) (commands.Reply, error) {
				user, _ := b.people.Get(req.ChatID())
				switch len(user.Searches) {
				case 0:
					return commands.Say("🔎 <b>Aún no tienes búsquedas</b>\n\n" + howToAdd), nil
				case 1:
					text, err := b.check(ctx, req.ChatID(), user.Searches[0].ID)
					return commands.Say(text), err
				}
				return commands.Reply{Text: "🔎 ¿Qué busco?", Keys: checkKeys(user)}, nil
			},
		},
		{
			Name: "vendedores",
			Help: "Vendedores silenciados",
			Run: func(_ context.Context, req commands.Request) (commands.Reply, error) {
				return b.sellers(req.ChatID(), time.Now()), nil
			},
		},
		{
			Name: "baja",
			Help: "Darte de baja",
			Run: func(context.Context, commands.Request) (commands.Reply, error) {
				return commands.Reply{
					Text: "¿Te doy de baja? Se borrarán tus búsquedas.",
					Keys: &telegram.Keyboard{Rows: [][]telegram.Button{{
						{Text: "Sí, darme de baja", Data: buttonLeave, Style: "danger"},
						{Text: "No", Data: buttonStay},
					}}},
				}, nil
			},
		},
		{
			Name: "ayuda",
			Help: "Cómo funciona",
			Run: func(context.Context, commands.Request) (commands.Reply, error) {
				return commands.Say(intro + "\n\n" + howToAdd + "\n\n" + commands.Help(listener.Commands) +
					"\n\n" + signature(buildVersion)), nil
			},
		},
	}
}

const (
	intro    = "Te aviso cuando sale algo nuevo en tus búsquedas de Wallapop."
	howToAdd = "<i>Escríbeme lo que buscas: <b>bici 100-300</b>, <b>kallax hasta 40</b>, " +
		"<b>sofá en Sant Cugat a 10 km</b>. O mándame una ubicación 📎 para mover ahí la última.\n\n" +
		"¿Has visto un anuncio en la app? Compártemelo y vigilo cosas como esa.\n\n" +
		"Para más filtros, haz la búsqueda en es.wallapop.com desde el navegador y pégame el enlace; " +
		"lo que escribas delante será su nombre.</i>"
)

const (
	author = "PlatanosVerdes"
	repo   = "https://github.com/" + author + "/wallabot"
)

func signature(version string) string {
	return `<a href="https://t.me/WuallaBot">wallabot</a> <a href="` + repo + `">` + telegram.Escape(version) +
		`</a> · hecho por <a href="https://github.com/` + author + `">@` + author + "</a>"
}

const defaultRadiusKm = 30

// start is the only command open to strangers.
func (b *botState) start(ctx context.Context, req commands.Request) (commands.Reply, error) {
	chat, name := req.ChatID(), req.Chat.Name()
	if _, ok := b.people.Get(chat); ok {
		if err := b.people.Rename(chat, name); err != nil {
			return commands.Reply{}, err
		}
		if shared, ok := strings.CutPrefix(req.Args, sharePrefix); ok {
			return b.addShared(chat, shared)
		}
		return b.menu(chat), nil
	}

	if len(b.people.All()) >= b.cfg.MaxUsers {
		b.log.Warn("somebody could not join, the bot is full", "chat", chat, "name", name)
		return commands.Say("El bot está lleno, lo siento."), nil
	}
	if _, err := b.people.Request(chat, name, true, time.Now()); err != nil {
		return commands.Reply{}, err
	}
	b.log.Info("a chat joined", "chat", chat, "name", name)
	if shared, ok := strings.CutPrefix(req.Args, sharePrefix); ok {
		reply, err := b.addShared(chat, shared)
		if err == nil && b.bot != nil {
			_ = b.bot.To(chat).Text(ctx, "👋 ¡Hola! "+intro, nil)
		}
		return reply, err
	}
	return commands.Reply{
		Text: "👋 ¡Hola! " + intro + "\n\n" + howToAdd + "\n\n" + signature(buildVersion),
		Keys: menuKeys(),
	}, nil
}

// menuItems are the commands the menu offers, in its order.
var menuItems = []struct{ label, command string }{
	{"➕ Nueva búsqueda", "nueva"},
	{"📋 Mis búsquedas", "busquedas"},
	{"🔄 Buscar ahora", "ahora"},
	{"🤫 Vendedores", "vendedores"},
	{"❓ Ayuda", "ayuda"},
}

func menuKeys() *telegram.Keyboard {
	keys := &telegram.Keyboard{}
	for i, item := range menuItems {
		button := telegram.Button{Text: item.label, Data: buttonMenu + item.command}
		if i%2 == 0 {
			keys.Rows = append(keys.Rows, []telegram.Button{button})
		} else {
			keys.Rows[len(keys.Rows)-1] = append(keys.Rows[len(keys.Rows)-1], button)
		}
	}
	return keys
}

// addShared copies a search somebody shared; only its query travels, never whose it was.
func (b *botState) addShared(chat, id string) (commands.Reply, error) {
	search, ok := b.people.FindSearch(id)
	if !ok {
		return commands.Say("Esa búsqueda ya no existe: quien te la pasó la ha borrado.\n\n" + howToAdd), nil
	}
	added, err := b.people.Add(chat, search.Name, search.Place, search.Values(), b.cfg.MaxSearches, time.Now())
	if err != nil {
		return commands.Reply{}, err
	}
	b.log.Info("a shared search was added", "chat", chat, "search", added.Name)
	return saved("✅ Te han compartido una búsqueda", added), nil
}

// shareURL opens Telegram's share sheet with a link that adds the search to whoever opens it.
func shareURL(bot string, search users.Search) string {
	link := "https://t.me/" + bot + "?start=" + sharePrefix + search.ID
	text := "Te comparto mi búsqueda de Wallapop «" + search.Name + "». " +
		"Abre el enlace, pulsa Iniciar y wallabot te avisará de cada anuncio nuevo."
	// Telegram shows a "+" as a plus, so spaces go as %20.
	return "https://t.me/share/url?url=" + url.QueryEscape(link) + "&text=" + strings.ReplaceAll(url.QueryEscape(text), "+", "%20")
}

func (b *botState) menu(chat string) commands.Reply {
	user, _ := b.people.Get(chat)
	active, silenced := 0, 0
	for _, search := range user.Searches {
		if search.Muted {
			silenced++
		} else {
			active++
		}
	}
	var t strings.Builder
	t.WriteString("🔎 <b>wallabot</b>")
	switch {
	case len(user.Searches) == 0:
		t.WriteString("\nAún no tienes búsquedas")
	case active == 1:
		t.WriteString("\n1 búsqueda activa")
	default:
		fmt.Fprintf(&t, "\n%d búsquedas activas", active)
	}
	if silenced > 0 {
		fmt.Fprintf(&t, "\n🔕 %d %s", silenced, plural(silenced, "silenciada", "silenciadas"))
	}
	if muted := user.MutedSellerCount(time.Now()); muted > 0 {
		fmt.Fprintf(&t, "\n🤫 %s %s", sellers(muted), plural(muted, "silenciado", "silenciados"))
	}
	return commands.Reply{Text: t.String(), Keys: menuKeys()}
}

// runCommand answers a menu button as if its command had been written.
func (b *botState) runCommand(ctx context.Context, chat, name string) (commands.Reply, error) {
	id, err := strconv.ParseInt(chat, 10, 64)
	if err != nil {
		return commands.Reply{}, err
	}
	listener := &commands.Listener{}
	listener.Commands = b.commands(listener)
	for _, cmd := range listener.Commands {
		if cmd.Name == name {
			return cmd.Run(ctx, commands.Request{Chat: telegram.Chat{ID: id}})
		}
	}
	return commands.Reply{}, nil
}

// sellers lists the silenced sellers by the last listing seen from each, since their ids say nothing.
func (b *botState) sellers(chat string, now time.Time) commands.Reply {
	user, _ := b.people.Get(chat)
	var ids []string
	for seller := range user.MutedSellers {
		if user.SellerMuted(seller, now) {
			ids = append(ids, seller)
		}
	}
	if len(ids) == 0 {
		return commands.Say("🤫 <b>No tienes vendedores silenciados</b>\n\n<i>Pulsa 🤫 Vendedor en un anuncio para dejar de ver lo suyo.</i>")
	}
	sort.Strings(ids)
	titles := map[string]string{}
	if seen, err := watch.LoadSeen(userDir(b.cfg, chat)); err == nil {
		titles = seen.LastTitles()
	}
	keys := &telegram.Keyboard{}
	for _, seller := range ids {
		keys.Rows = append(keys.Rows, []telegram.Button{sellerToggle(seller, titles[seller], user.MutedSellers[seller], true, now)})
	}
	if len(ids) > 1 {
		keys.Rows = append(keys.Rows, []telegram.Button{{Text: "🔔 Quitar todos", Data: buttonUnmuteSellers, Style: "primary"}})
	}
	return commands.Reply{
		Text: fmt.Sprintf("🤫 <b>%s %s</b>\n<i>Pulsa uno para activarlo o silenciarlo</i>",
			capitalize(sellers(len(ids))), plural(len(ids), "silenciado", "silenciados")),
		Keys: keys,
	}
}

// sellerToggle is one switch of /vendedores: pressed, it turns into the other state, so a slip is undone in place.
func sellerToggle(seller, title string, until time.Time, muted bool, now time.Time) telegram.Button {
	if title == "" {
		title = "Vendedor " + seller
	}
	if runes := []rune(title); len(runes) > 32 {
		title = string(runes[:31]) + "…"
	}
	if muted {
		return telegram.Button{
			Text:  "🤫 " + left(until, now) + ": " + title,
			Data:  buttonUnmuteSeller + seller,
			Style: "danger",
		}
	}
	end := int64(0)
	if !until.IsZero() {
		end = until.Unix()
	}
	return telegram.Button{
		Text:  "🔔 Avisando: " + title,
		Data:  fmt.Sprintf("%s%s:%d", buttonRemuteSeller, seller, end),
		Style: "success",
	}
}

// withToggle redraws the pressed message with one seller's switch changed.
func withToggle(press commands.Press, seller string, button telegram.Button) *telegram.Keyboard {
	keys := &telegram.Keyboard{}
	if press.Message == nil || press.Message.ReplyMarkup == nil {
		return &telegram.Keyboard{Rows: [][]telegram.Button{{button}}}
	}
	for _, row := range press.Message.ReplyMarkup.Rows {
		if len(row) == 1 && toggleSeller(row[0].Data) == seller {
			row = []telegram.Button{button}
		}
		keys.Rows = append(keys.Rows, row)
	}
	return keys
}

func toggleSeller(data string) string {
	switch {
	case strings.HasPrefix(data, buttonUnmuteSeller):
		return data[len(buttonUnmuteSeller):]
	case strings.HasPrefix(data, buttonRemuteSeller):
		seller, _, _ := strings.Cut(data[len(buttonRemuteSeller):], ":")
		return seller
	}
	return ""
}

func (b *botState) sellerTitle(chat, seller string) string {
	seen, err := watch.LoadSeen(userDir(b.cfg, chat))
	if err != nil {
		return ""
	}
	return seen.LastTitles()[seller]
}

// allAvisando turns every silenced switch of the pressed list to 🔔, keeping each one's silence to put back.
func (b *botState) allAvisando(press commands.Press, before users.User) *telegram.Keyboard {
	now := time.Now()
	titles := map[string]string{}
	if seen, err := watch.LoadSeen(userDir(b.cfg, press.Chat)); err == nil {
		titles = seen.LastTitles()
	}
	keys := &telegram.Keyboard{}
	for _, row := range press.Message.ReplyMarkup.Rows {
		if len(row) != 1 {
			continue
		}
		seller := toggleSeller(row[0].Data)
		switch {
		case seller == "":
			continue
		case strings.HasPrefix(row[0].Data, buttonUnmuteSeller):
			until, ok := before.MutedSellers[seller]
			if !ok {
				until = now.Add(24 * time.Hour)
			}
			row = []telegram.Button{sellerToggle(seller, titles[seller], until, false, now)}
		}
		keys.Rows = append(keys.Rows, row)
	}
	return keys
}

func untilText(until, now time.Time) string {
	if until.IsZero() {
		return "para siempre"
	}
	until, now = until.Local(), now.Local()
	y1, m1, d1 := now.Date()
	y2, m2, d2 := until.Date()
	today := time.Date(y1, m1, d1, 0, 0, 0, 0, time.Local)
	day := time.Date(y2, m2, d2, 0, 0, 0, 0, time.Local)
	switch day.Sub(today).Round(time.Hour) / (24 * time.Hour) {
	case 0:
		return "hasta las " + until.Format("15:04")
	case 1:
		return "hasta mañana a las " + until.Format("15:04")
	}
	return "hasta el " + until.Format("02/01 a las 15:04")
}

func left(until, now time.Time) string {
	d := until.Sub(now)
	switch {
	case until.IsZero():
		return "siempre"
	case d < time.Hour:
		return "menos de 1 h"
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d días", int(d.Hours()/24))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func capitalize(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return strings.ToUpper(string(r[0])) + string(r[1:])
}

func (b *botState) onText(ctx context.Context, req commands.Request) (commands.Reply, error) {
	chat := req.ChatID()
	if req.Location != nil {
		return b.near(chat, *req.Location)
	}
	id, renamingOne := b.pendingRename(chat)
	for _, word := range strings.Fields(req.Args) {
		if !strings.Contains(word, "wallapop.com") {
			continue
		}
		name := strings.Join(strings.Fields(strings.Replace(req.Args, word, "", 1)), " ")
		return b.add(ctx, chat, word, name)
	}
	switch {
	case renamingOne:
		return b.rename(chat, id, req.Args)
	case strings.TrimSpace(req.Args) == "":
		return commands.Say(howToAdd), nil
	case smallTalk(req.Args):
		return commands.Say(joke()), nil
	}
	return b.add(ctx, chat, req.Args, "")
}

func (b *botState) near(chat string, at telegram.Location) (commands.Reply, error) {
	user, _ := b.people.Get(chat)
	if len(user.Searches) == 0 {
		return commands.Say("Primero dime qué busco, y luego mándame la ubicación."), nil
	}
	latest := user.Searches[len(user.Searches)-1]
	query := wallapop.Near(latest.Values(), at.Latitude, at.Longitude, defaultRadiusKm)
	search, err := b.people.SetQuery(chat, latest.ID, "", query)
	if err != nil {
		return commands.Reply{}, err
	}
	return saved("📍 Ahora cerca de ti", search), nil
}

func (b *botState) rename(chat, id, name string) (commands.Reply, error) {
	name = strings.Join(strings.Fields(name), " ")
	if runes := []rune(name); len(runes) > nameLimit {
		name = string(runes[:nameLimit])
	}
	if name == "" {
		return commands.Say("Necesito un nombre. Pulsa ✏️ otra vez en /busquedas."), nil
	}
	search, err := b.people.RenameSearch(chat, id, name)
	if err != nil {
		return commands.Reply{}, err
	}
	return commands.Say("✏️ Ahora se llama <b>" + telegram.Escape(search.Name) + "</b>"), nil
}

func (b *botState) add(ctx context.Context, chat, address, name string) (commands.Reply, error) {
	search, err := addSearch(ctx, b.cfg, b.people, chat, address, name)
	if err != nil {
		return commands.Reply{}, err
	}
	return saved("✅ Guardada", search), nil
}

func saved(title string, search users.Search) commands.Reply {
	query := search.Values()
	var t strings.Builder
	fmt.Fprintf(&t, "%s <b>%s</b>\n", title, telegram.Escape(search.Name))
	describe(&t, search.Place, query)
	t.WriteString("\n<i>Te aviso de lo nuevo a partir de ahora</i>")
	if wallapop.RadiusKm(query) == "" {
		t.WriteString("\n<i>¿Solo cerca de ti? Mándame tu ubicación 📎</i>")
	}
	return commands.Reply{Text: t.String(), Keys: &telegram.Keyboard{Rows: [][]telegram.Button{{
		{Text: "🔗 Ver en Wallapop", URL: wallapop.WebURL(query)},
	}}}}
}

func describe(t *strings.Builder, place string, query url.Values) {
	km := wallapop.RadiusKm(query)
	switch {
	case km != "" && place != "":
		fmt.Fprintf(t, "📍 %s, hasta %s km\n", telegram.Escape(place), telegram.Escape(km))
	case km != "":
		fmt.Fprintf(t, "📍 hasta %s km\n", telegram.Escape(km))
	default:
		t.WriteString("📍 toda España\n")
	}
	if price := priceRange(query.Get("min_sale_price"), query.Get("max_sale_price")); price != "" {
		fmt.Fprintf(t, "💶 %s\n", telegram.Escape(price))
	}
}

func priceRange(min, max string) string {
	switch {
	case min != "" && max != "":
		return fmt.Sprintf("de %s a %s €", min, max)
	case max != "":
		return fmt.Sprintf("hasta %s €", max)
	case min != "":
		return fmt.Sprintf("desde %s €", min)
	}
	return ""
}

func (b *botState) onButton(ctx context.Context, chat, data string) (string, *telegram.Keyboard, error) {
	return b.onPress(ctx, commands.Press{Chat: chat, Data: data})
}

// Searches are looked up inside the pressing chat, so no button reaches another chat's search.
func (b *botState) onPress(ctx context.Context, press commands.Press) (string, *telegram.Keyboard, error) {
	chat, data := press.Chat, press.Data
	verb, arg := data, ""
	if len(data) >= 2 {
		verb, arg = data[:2], data[2:]
	}

	switch verb {
	case buttonAlbum, buttonPhoto:
		id, _, _ := strings.Cut(arg, ":")
		return b.album(press, id)

	case buttonAskSeller:
		return "¿Cuánto tiempo?", withSeller(press, silenceRows(arg)), nil

	case buttonMuteSeller:
		if len(arg) < 2 {
			return "", nil, nil
		}
		code, seller := arg[:1], arg[1:]
		for _, s := range silences {
			if s.code != code {
				continue
			}
			until := time.Time{}
			if s.lasts > 0 {
				until = time.Now().Add(s.lasts)
			}
			if err := b.people.MuteSeller(chat, seller, until, time.Now()); err != nil {
				return "", nil, err
			}
			b.log.Info("seller muted", "chat", chat, "seller", seller, "for", s.label)
			done := [][]telegram.Button{{telegram.Off("🤫 Silenciado " + s.label)}}
			return "No te mando nada más de este vendedor " + forHowLong(s), withSeller(press, done), nil
		}
		return "", nil, nil

	case buttonKeepSeller:
		return "", withSeller(press, [][]telegram.Button{{askSeller(arg)}}), nil

	case buttonUnmuteSellers:
		user, _ := b.people.Get(chat)
		if err := b.people.UnmuteSellers(chat); err != nil {
			return "", nil, err
		}
		// Pressed in /vendedores every switch turns to 🔔; in /busquedas the searches stay.
		if press.Message != nil && press.Message.ReplyMarkup != nil && rowHasAny(press.Message.ReplyMarkup, buttonUnmuteSeller) {
			return "🔔 Vuelvo a avisarte de todos los vendedores", b.allAvisando(press, user), nil
		}
		return "Vuelvo a avisarte de todos los vendedores", b.keysOf(chat), nil

	case buttonSent:
		return b.sent(ctx, chat, arg)

	case buttonMenu:
		reply, err := b.runCommand(ctx, chat, arg)
		if err != nil {
			return err.Error(), nil, nil
		}
		if reply.Text != "" && b.bot != nil {
			if err := b.bot.To(chat).Text(ctx, reply.Text, reply.Keys); err != nil {
				return "", nil, err
			}
		}
		return "", nil, nil

	case buttonUnmuteSeller:
		now := time.Now()
		user, _ := b.people.Get(chat)
		until, muted := user.MutedSellers[arg]
		if !muted || !user.SellerMuted(arg, now) {
			until = now.Add(24 * time.Hour)
		}
		if err := b.people.UnmuteSeller(chat, arg); err != nil {
			return "", nil, err
		}
		b.log.Info("seller unmuted", "chat", chat, "seller", arg)
		return "🔔 Vuelvo a avisarte de este vendedor", withToggle(press, arg, sellerToggle(arg, b.sellerTitle(chat, arg), until, false, now)), nil

	case buttonRemuteSeller:
		seller, at, _ := strings.Cut(arg, ":")
		end, err := strconv.ParseInt(at, 10, 64)
		if seller == "" || err != nil {
			return "", nil, nil
		}
		now := time.Now()
		until := time.Time{}
		if end > 0 {
			until = time.Unix(end, 0)
			// A silence that ran out meanwhile comes back for a day, the shortest choice.
			if !until.After(now) {
				until = now.Add(24 * time.Hour)
			}
		}
		if err := b.people.MuteSeller(chat, seller, until, now); err != nil {
			return "", nil, err
		}
		b.log.Info("seller muted", "chat", chat, "seller", seller, "until", until)
		return "🤫 Silenciado " + untilText(until, now), withToggle(press, seller, sellerToggle(seller, b.sellerTitle(chat, seller), until, true, now)), nil

	case buttonSendHeld:
		return b.sendHeld(ctx, chat)

	case buttonDropHeld:
		return b.dropHeld(chat)

	case buttonToggle:
		search, err := b.people.Search(chat, arg)
		if err != nil {
			return err.Error(), nil, nil
		}
		search, err = b.people.SetMuted(chat, arg, !search.Muted)
		if err != nil {
			return "", nil, err
		}
		notice := "Vuelvo a avisarte de " + search.Name
		if search.Muted {
			notice = "Silenciada " + search.Name
		}
		return notice, b.keysOf(chat), nil

	case buttonMute:
		search, err := b.people.SetMuted(chat, arg, true)
		if err != nil {
			return err.Error(), nil, nil
		}
		done := &telegram.Keyboard{Rows: [][]telegram.Button{{telegram.Off("🔕 " + search.Name + " silenciada")}}}
		return "Silenciada. Se reactiva en /busquedas", done, nil

	case buttonRename:
		search, err := b.people.Search(chat, arg)
		if err != nil {
			return err.Error(), nil, nil
		}
		b.mu.Lock()
		if b.renaming == nil {
			b.renaming = map[string]renaming{}
		}
		b.renaming[chat] = renaming{search: search.ID, asked: time.Now()}
		b.mu.Unlock()
		ask := "✏️ ¿Qué nombre le pongo a <b>" + telegram.Escape(search.Name) + "</b>?"
		if b.bot != nil {
			if err := b.bot.To(chat).Text(ctx, ask, nil); err != nil {
				return "", nil, err
			}
		}
		return "Escríbeme el nombre", nil, nil

	case buttonCheck:
		text, err := b.check(ctx, chat, arg)
		if err != nil {
			return err.Error(), nil, nil
		}
		return "", &telegram.Keyboard{Rows: [][]telegram.Button{{telegram.Off(text)}}}, nil

	case buttonAskDelete:
		search, err := b.people.Search(chat, arg)
		if err != nil {
			return err.Error(), nil, nil
		}
		return "¿Eliminar " + search.Name + "?", &telegram.Keyboard{Rows: [][]telegram.Button{{
			{Text: "🗑 Eliminar " + search.Name, Data: buttonDelete + search.ID, Style: "danger"},
			{Text: "No", Data: buttonKeep},
		}}}, nil

	case buttonDelete:
		search, err := b.people.Delete(chat, arg)
		if err != nil {
			return err.Error(), b.keysOf(chat), nil
		}
		b.log.Info("search deleted", "chat", chat, "search", search.Name)
		return "Eliminada " + search.Name, b.keysOf(chat), nil

	case buttonKeep:
		return "", b.keysOf(chat), nil

	case buttonLeave:
		// A round in progress would write this chat's folder back after it is removed.
		if !watching.TryLock() {
			return commands.ErrBusy.Error(), nil, nil
		}
		defer watching.Unlock()
		if err := b.people.Remove(chat); err != nil {
			return "", nil, err
		}
		if err := os.RemoveAll(userDir(b.cfg, chat)); err != nil {
			b.log.Error("could not remove what was seen for a chat that left", "chat", chat, "err", err)
		}
		b.log.Info("a chat left", "chat", chat)
		return "Hecho", &telegram.Keyboard{Rows: [][]telegram.Button{{telegram.Off("👋 Hecho, hasta pronto")}}}, nil

	case buttonStay:
		return "", &telegram.Keyboard{Rows: [][]telegram.Button{{telegram.Off("Sigues dentro")}}}, nil
	}
	return "", nil, nil
}

func (b *botState) keysOf(chat string) *telegram.Keyboard {
	user, _ := b.people.Get(chat)
	if keys := searchKeys(user, b.cfg.BotName); keys != nil {
		return keys
	}
	return &telegram.Keyboard{}
}

// check runs one search, or all when id is empty. New listings are sent by the round itself.
func (b *botState) check(ctx context.Context, chat, id string) (string, error) {
	name := "Todas"
	if id != "" {
		search, err := b.people.Search(chat, id)
		if err != nil {
			return "", err
		}
		name = search.Name
	}
	// Better to say busy than queue behind a round doing the same thing.
	if !watching.TryLock() {
		return "", commands.ErrBusy
	}
	defer watching.Unlock()
	res := runWatch(ctx, b.cfg, b.people, b.log, round{Chat: chat, Search: id})
	if res.Error != "" {
		return "", fmt.Errorf("no he podido buscar: %s", res.Error)
	}
	text := fmt.Sprintf("🔎 %s: %d mirados - %d nuevos", name, res.Scanned, len(res.New))
	if len(res.Cheaper) > 0 {
		text += fmt.Sprintf(" - %d más baratos", len(res.Cheaper))
	}
	if len(res.Failures) > 0 {
		text += " - ⚠️ " + res.Failures[0].Error
	}
	return text, nil
}

func checkKeys(user users.User) *telegram.Keyboard {
	keys := &telegram.Keyboard{}
	for _, search := range user.Searches {
		text := "🔎 " + search.Name
		if search.Muted {
			text = "🔕 " + search.Name
		}
		keys.Rows = append(keys.Rows, []telegram.Button{{Text: text, Data: buttonCheck + search.ID}})
	}
	keys.Rows = append(keys.Rows, []telegram.Button{{Text: "Todas", Data: buttonCheck, Style: "primary"}})
	return keys
}

func listingKeys(search watch.Search, item wallapop.SearchItem) *telegram.Keyboard {
	keys := &telegram.Keyboard{Rows: [][]telegram.Button{{
		{Text: "🔗 Ver anuncio", URL: item.URL(), Style: "primary"},
		{Text: "🔕 Silenciar búsqueda", Data: buttonMute + search.ID, Style: "danger"},
	}}}
	var more []telegram.Button
	if photos := len(item.Photos()); photos > 1 {
		more = append(more, telegram.Button{Text: fmt.Sprintf("📷 %d fotos", photos), Data: buttonAlbum + item.ID})
	}
	if item.UserID != "" {
		more = append(more, askSeller(item.UserID))
	}
	if len(more) > 0 {
		keys.Rows = append(keys.Rows, more)
	}
	return keys
}

func askSeller(seller string) telegram.Button {
	return telegram.Button{Text: "🤫 Vendedor", Data: buttonAskSeller + seller}
}

func silenceRows(seller string) [][]telegram.Button {
	var choices []telegram.Button
	for _, s := range silences {
		choices = append(choices, telegram.Button{Text: s.label, Data: buttonMuteSeller + s.code + seller, Style: "danger"})
	}
	return [][]telegram.Button{choices, {{Text: "Cancelar", Data: buttonKeepSeller + seller}}}
}

func forHowLong(s silence) string {
	if s.lasts == 0 {
		return "para siempre"
	}
	return "durante " + s.label
}

// sellerButton also matches the label an earlier silence left, which has no data.
func sellerButton(button telegram.Button) bool {
	// 🙅 is the label of listings sent before 🤫.
	if button.Disabled != nil && (strings.HasPrefix(button.Text, "🤫") || strings.HasPrefix(button.Text, "🙅")) {
		return true
	}
	for _, verb := range []string{buttonAskSeller, buttonMuteSeller, buttonKeepSeller} {
		if strings.HasPrefix(button.Data, verb) {
			return true
		}
	}
	return false
}

func rowHasAny(keys *telegram.Keyboard, verb string) bool {
	for _, row := range keys.Rows {
		if rowHas(row, verb) {
			return true
		}
	}
	return false
}

func rowHas(row []telegram.Button, verbs ...string) bool {
	for _, button := range row {
		for _, verb := range verbs {
			if strings.HasPrefix(button.Data, verb) {
				return true
			}
		}
	}
	return false
}

// withSeller swaps the seller's buttons for the given rows; the buttons sharing their row move to the last one.
func withSeller(press commands.Press, rows [][]telegram.Button) *telegram.Keyboard {
	var old [][]telegram.Button
	if press.Message != nil && press.Message.ReplyMarkup != nil {
		old = press.Message.ReplyMarkup.Rows
	}
	keys := &telegram.Keyboard{}
	var neighbours []telegram.Button
	at := -1
	for _, row := range old {
		var others []telegram.Button
		matched := false
		for _, button := range row {
			if sellerButton(button) {
				matched = true
			} else {
				others = append(others, button)
			}
		}
		if !matched {
			keys.Rows = append(keys.Rows, row)
			continue
		}
		neighbours = append(neighbours, others...)
		if at < 0 {
			at = len(keys.Rows)
		}
	}
	if at < 0 {
		at = len(keys.Rows)
	}
	rows = append([][]telegram.Button(nil), rows...)
	last := len(rows) - 1
	rows[last] = append(append([]telegram.Button(nil), neighbours...), rows[last]...)
	keys.Rows = append(keys.Rows[:at], append(rows, keys.Rows[at:]...)...)
	return keys
}

// album answers at once and sends the photos after: Telegram fetches each one from Wallapop first.
func (b *botState) album(press commands.Press, id string) (string, *telegram.Keyboard, error) {
	seen, err := watch.LoadSeen(userDir(b.cfg, press.Chat))
	if err != nil {
		return "", nil, err
	}
	rec, found := seen.Find(id)
	if !found || len(rec.Photos) == 0 {
		return "Ya no tengo las fotos de este anuncio", nil, nil
	}
	if b.bot == nil {
		return "", nil, nil
	}
	var replyTo int64
	if press.Message != nil {
		replyTo = press.Message.MessageID
	}
	bot := b.bot.To(press.Chat)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := bot.Album(ctx, rec.Photos, replyTo); err != nil {
			b.log.Error("could not send the photos", "listing", id, "err", err)
		}
	}()
	return fmt.Sprintf("Te mando las %d fotos", len(rec.Photos)), nil, nil
}

func heldText(count int) string {
	if count == 1 {
		return "… y 1 anuncio más. ¿Quieres verlo?"
	}
	return fmt.Sprintf("… y %d anuncios más. ¿Quieres verlos?", count)
}

func heldKeys() *telegram.Keyboard {
	return &telegram.Keyboard{Rows: [][]telegram.Button{{
		{Text: "Sí", Data: buttonSendHeld, Style: "success"},
		{Text: "No", Data: buttonDropHeld},
	}}}
}

// sendHeld sends up to a round's worth; the rest is asked about again.
func (b *botState) sendHeld(ctx context.Context, chat string) (string, *telegram.Keyboard, error) {
	if !watching.TryLock() {
		return commands.ErrBusy.Error(), nil, nil
	}
	defer watching.Unlock()
	user, ok := b.people.Get(chat)
	if !ok {
		return "", nil, users.ErrUnknown
	}
	seen, err := watch.LoadSeen(userDir(b.cfg, chat))
	if err != nil {
		return "", nil, err
	}
	searches, _ := watched(user, "")
	var notify watch.Notifier
	if b.bot != nil {
		notify = &messenger{bot: b.bot.To(chat)}
	}
	opt := watch.Options{MaxAlerts: b.cfg.WatchMaxAlerts, MutedSeller: mutedSeller(b.people, chat)}
	catalogue := watch.NewCatalogue(newClient(b.cfg), b.cfg.WatchMinPause, b.cfg.WatchMaxPause)
	res := watch.SendQueue(ctx, catalogue, seen, searches, notify, opt, b.log)
	if len(res.Failures) > 0 {
		return "", nil, fmt.Errorf("%s", res.Failures[0].Error)
	}
	if len(res.New) == 0 {
		return "Ya no queda ninguno", &telegram.Keyboard{Rows: [][]telegram.Button{{telegram.Off("Ya no queda ninguno")}}}, nil
	}
	done := fmt.Sprintf("✅ %d enviados", len(res.New))
	if len(res.New) == 1 {
		done = "✅ 1 enviado"
	}
	return "", &telegram.Keyboard{Rows: [][]telegram.Button{{telegram.Off(done)}}}, nil
}

func (b *botState) dropHeld(chat string) (string, *telegram.Keyboard, error) {
	user, ok := b.people.Get(chat)
	if !ok {
		return "", nil, users.ErrUnknown
	}
	if !watching.TryLock() {
		return commands.ErrBusy.Error(), nil, nil
	}
	defer watching.Unlock()
	seen, err := watch.LoadSeen(userDir(b.cfg, chat))
	if err != nil {
		return "", nil, err
	}
	var searches []watch.Search
	for _, search := range user.Searches {
		searches = append(searches, watch.Search{ID: search.ID})
	}
	if _, err := watch.DropQueue(seen, searches); err != nil {
		return "", nil, err
	}
	return "", &telegram.Keyboard{Rows: [][]telegram.Button{{telegram.Off("Vale, no te los mando")}}}, nil
}

func (b *botState) sent(ctx context.Context, chat, id string) (string, *telegram.Keyboard, error) {
	search, err := b.people.Search(chat, id)
	if err != nil {
		return err.Error(), nil, nil
	}
	seen, err := watch.LoadSeen(userDir(b.cfg, chat))
	if err != nil {
		return "", nil, err
	}
	text, any := sentText(search, seen.SentBy(id), time.Now())
	if !any {
		return "Aún no te he mandado nada de " + search.Name, nil, nil
	}
	if b.bot != nil {
		if err := b.bot.To(chat).Text(ctx, text, nil); err != nil {
			return "", nil, err
		}
	}
	return "", nil, nil
}

func sentText(search users.Search, sent []watch.Record, now time.Time) (string, bool) {
	if len(sent) == 0 {
		return "", false
	}
	var t strings.Builder
	fmt.Fprintf(&t, "📋 <b>%s</b>", telegram.Escape(search.Name))
	if len(sent) > sentShown {
		fmt.Fprintf(&t, "\n<i>Los últimos %d de %d</i>", sentShown, len(sent))
		sent = sent[:sentShown]
	}
	for _, rec := range sent {
		title := rec.Title
		if runes := []rune(title); len(runes) > 70 {
			title = string(runes[:69]) + "…"
		}
		fmt.Fprintf(&t, "\n\n<a href=\"%s\">%s</a>\n%s", telegram.Escape(rec.URL), telegram.Escape(title),
			watch.Money(rec.Price, "EUR"))
		if rec.City != "" {
			t.WriteString(" - " + telegram.Escape(rec.City))
		}
		t.WriteString(" - " + ago(rec.Sent, now))
	}
	return t.String(), true
}

// actionRow is icons only: five words do not fit a phone's width.
func actionRow(search users.Search, bell, style, bot string) []telegram.Button {
	row := []telegram.Button{
		{Text: bell, Data: buttonToggle + search.ID, Style: style},
		{Text: "📋", Data: buttonSent + search.ID},
	}
	if bot != "" {
		row = append(row, telegram.Button{Text: "📤", URL: shareURL(bot, search)})
	}
	return append(row,
		telegram.Button{Text: "✏️", Data: buttonRename + search.ID},
		telegram.Button{Text: "🗑", Data: buttonAskDelete + search.ID})
}

func searchKeys(user users.User, bot string) *telegram.Keyboard {
	keys := &telegram.Keyboard{}
	for _, search := range user.Searches {
		name, bell, style := "🔎 "+search.Name, "🔔", "success"
		if search.Muted {
			name, bell, style = "🔕 "+search.Name, "🔕", "danger"
		}
		keys.Rows = append(keys.Rows,
			[]telegram.Button{{Text: name, URL: wallapop.WebURL(search.Values())}},
			actionRow(search, bell, style, bot))
	}
	if muted := user.MutedSellerCount(time.Now()); muted > 0 {
		keys.Rows = append(keys.Rows, []telegram.Button{
			{Text: fmt.Sprintf("🤫 Volver a avisar de %s", sellers(muted)), Data: buttonUnmuteSellers},
		})
	}
	if len(keys.Rows) == 0 {
		return nil
	}
	return keys
}

// lastRound is zero until a full round has been saved.
func (b *botState) lastRound() watch.Result {
	res, _ := watch.LoadResult(b.cfg.DataDir)
	return res
}

func searchesText(user users.User, last watch.Result, now time.Time) string {
	if len(user.Searches) == 0 {
		return "🔎 <b>Aún no tienes búsquedas</b>\n\n" + howToAdd
	}
	muted := 0
	for _, search := range user.Searches {
		if search.Muted {
			muted++
		}
	}
	var t strings.Builder
	t.WriteString("🔎 <b>Tus búsquedas</b>")
	if muted > 0 {
		fmt.Fprintf(&t, " - %d silenciadas", muted)
	}
	t.WriteString("\n<i>Toca el nombre para abrirla en Wallapop</i>\n<i>🔔 silenciar - 📋 últimos anuncios - 📤 compartir - ✏️ renombrar - 🗑 eliminar</i>")
	if muted := user.MutedSellerCount(now); muted > 0 {
		fmt.Fprintf(&t, "\n🤫 %s %s", sellers(muted), plural(muted, "silenciado", "silenciados"))
	}
	if !last.StartedAt.IsZero() {
		fmt.Fprintf(&t, "\n\n🕐 Última revisión %s", ago(last.StartedAt.Add(last.Duration), now))
		if !last.OK() {
			t.WriteString(", con errores ⚠️")
		}
	}
	return t.String()
}

func sellers(n int) string {
	if n == 1 {
		return "1 vendedor"
	}
	return fmt.Sprintf("%d vendedores", n)
}

func ago(at, now time.Time) string {
	d := now.Sub(at)
	switch {
	case d < time.Minute:
		return "hace un momento"
	case d < time.Hour:
		return fmt.Sprintf("hace %d min", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("hace %d h", int(d.Hours()))
	}
	return fmt.Sprintf("hace %d días", int(d.Hours()/24))
}
