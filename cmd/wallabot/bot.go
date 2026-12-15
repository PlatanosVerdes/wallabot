package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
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

func (b *botState) commands(*commands.Listener) []commands.Command {
	// panelCommand opens the menu on one view, replacing the panel and the command just written.
	panelCommand := func(name, help string, view func(chat string) panel) commands.Command {
		return commands.Command{Name: name, Help: help, Run: func(ctx context.Context, req commands.Request) (commands.Reply, error) {
			return commands.Reply{}, b.fresh(ctx, req.ChatID(), req.MessageID, view(req.ChatID()))
		}}
	}
	return []commands.Command{
		panelCommand("menu", "Menú", func(chat string) panel { return b.homePanel(chat, "") }),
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
					return commands.Reply{}, b.fresh(ctx, req.ChatID(), req.MessageID, newPanel())
				}
				return b.onText(ctx, req)
			},
		},
		panelCommand("busquedas", "Ver y editar tus búsquedas", func(chat string) panel { return b.listPanel(chat, "") }),
		{
			Name: "ahora",
			Help: "Buscar ahora",
			Run: func(ctx context.Context, req commands.Request) (commands.Reply, error) {
				chat := req.ChatID()
				if user, _ := b.people.Get(chat); len(user.Searches) == 1 {
					if err := b.fresh(ctx, chat, req.MessageID, panel{text: "🔄 Buscando…"}); err != nil {
						return commands.Reply{}, err
					}
					user, _ = b.people.Get(chat)
					return commands.Reply{}, b.show(ctx, chat, user.Panel, b.runPanel(ctx, chat, user.Searches[0].ID))
				}
				return commands.Reply{}, b.fresh(ctx, chat, req.MessageID, b.checkPanel(chat))
			},
		},
		panelCommand("vendedores", "Vendedores silenciados", func(chat string) panel { return b.sellersPanel(chat, time.Now()) }),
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
		panelCommand("ayuda", "Cómo funciona", func(string) panel { return helpPanel() }),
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
		`</a> - hecho por <a href="https://github.com/` + author + `">@` + author + "</a>"
}

const defaultRadiusKm = 30

// start is the only command open to strangers.
func (b *botState) start(ctx context.Context, req commands.Request) (commands.Reply, error) {
	chat, name := req.ChatID(), req.Chat.Name()
	shared, sharing := strings.CutPrefix(req.Args, sharePrefix)
	if _, ok := b.people.Get(chat); ok {
		if err := b.people.Rename(chat, name); err != nil {
			return commands.Reply{}, err
		}
		if sharing {
			return commands.Reply{}, b.addShared(ctx, chat, req.MessageID, shared)
		}
		return commands.Reply{}, b.fresh(ctx, chat, req.MessageID, b.homePanel(chat, ""))
	}

	if len(b.people.All()) >= b.cfg.MaxUsers {
		b.log.Warn("somebody could not join, the bot is full", "chat", chat, "name", name)
		return commands.Say("El bot está lleno, lo siento."), nil
	}
	if _, err := b.people.Request(chat, name, true, time.Now()); err != nil {
		return commands.Reply{}, err
	}
	b.log.Info("a chat joined", "chat", chat, "name", name)
	if sharing {
		return commands.Reply{}, b.addShared(ctx, chat, req.MessageID, shared)
	}
	return commands.Reply{}, b.fresh(ctx, chat, req.MessageID, b.homePanel(chat, "👋 ¡Hola! "+intro+"\n\n"+howToAdd))
}

// addShared copies a search somebody shared; only its query travels, never whose it was.
func (b *botState) addShared(ctx context.Context, chat string, theirs int64, id string) error {
	search, ok := b.people.FindSearch(id)
	if !ok {
		return b.fresh(ctx, chat, theirs, b.homePanel(chat, "Esa búsqueda ya no existe: quien te la pasó la ha borrado."))
	}
	added, err := b.people.Add(chat, search.Name, search.Place, search.Values(), b.cfg.MaxSearches, time.Now())
	if err != nil {
		return b.fresh(ctx, chat, theirs, b.failurePanel(chat, err))
	}
	b.log.Info("a shared search was added", "chat", chat, "search", added.Name)
	return b.fresh(ctx, chat, theirs, b.searchPanel(chat, added.ID, "✅ <b>Te han compartido una búsqueda</b>\nTe aviso de lo nuevo a partir de ahora."))
}

// failurePanel tells a repeated search as the good news it is, and anything else as an error.
func (b *botState) failurePanel(chat string, err error) panel {
	if errors.Is(err, users.ErrAlreadyExists) {
		return b.listPanel(chat, "✅ Ya tienes esa búsqueda")
	}
	return errorPanel(err)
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
			keys.Rows = append(keys.Rows, row)
			continue
		}
		seller := toggleSeller(row[0].Data)
		switch {
		case row[0].Data == buttonUnmuteSellers:
			continue
		case seller == "":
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

// onText replaces the panel with the outcome and deletes what was written, so the chat stays tidy.
func (b *botState) onText(ctx context.Context, req commands.Request) (commands.Reply, error) {
	chat := req.ChatID()
	if req.Location != nil {
		return commands.Reply{}, b.fresh(ctx, chat, req.MessageID, b.near(chat, *req.Location))
	}
	id, renamingOne := b.pendingRename(chat)
	for _, word := range strings.Fields(req.Args) {
		if !strings.Contains(word, "wallapop.com") {
			continue
		}
		name := strings.Join(strings.Fields(strings.Replace(req.Args, word, "", 1)), " ")
		return commands.Reply{}, b.fresh(ctx, chat, req.MessageID, b.add(ctx, chat, word, name))
	}
	switch {
	case renamingOne:
		return commands.Reply{}, b.fresh(ctx, chat, req.MessageID, b.rename(chat, id, req.Args))
	case strings.TrimSpace(req.Args) == "":
		return commands.Reply{}, b.fresh(ctx, chat, req.MessageID, newPanel())
	case smallTalk(req.Args):
		return commands.Say(joke()), nil
	}
	return commands.Reply{}, b.fresh(ctx, chat, req.MessageID, b.add(ctx, chat, req.Args, ""))
}

func (b *botState) near(chat string, at telegram.Location) panel {
	user, _ := b.people.Get(chat)
	if len(user.Searches) == 0 {
		return panel{text: "Primero dime qué busco, y luego mándame la ubicación.", keys: newPanel().keys}
	}
	latest := user.Searches[len(user.Searches)-1]
	query := wallapop.Near(latest.Values(), at.Latitude, at.Longitude, defaultRadiusKm)
	search, err := b.people.SetQuery(chat, latest.ID, "", query)
	if err != nil {
		return b.failurePanel(chat, err)
	}
	return b.searchPanel(chat, search.ID, "📍 <b>Ahora cerca de ti</b>")
}

func (b *botState) rename(chat, id, name string) panel {
	name = strings.Join(strings.Fields(name), " ")
	if runes := []rune(name); len(runes) > nameLimit {
		name = string(runes[:nameLimit])
	}
	if name == "" {
		return b.searchPanel(chat, id, "Necesito un nombre. Pulsa ✏️ Renombrar otra vez.")
	}
	search, err := b.people.RenameSearch(chat, id, name)
	if err != nil {
		return b.failurePanel(chat, err)
	}
	return b.searchPanel(chat, search.ID, "✏️ <b>Renombrada</b>")
}

func (b *botState) add(ctx context.Context, chat, address, name string) panel {
	search, err := addSearch(ctx, b.cfg, b.people, chat, address, name)
	if err != nil {
		return b.failurePanel(chat, err)
	}
	note := "✅ <b>Guardada</b>\nTe aviso de lo nuevo a partir de ahora."
	if wallapop.RadiusKm(search.Values()) == "" {
		note += "\n<i>¿Solo cerca de ti? Mándame tu ubicación 📎</i>"
	}
	return b.searchPanel(chat, search.ID, note)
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

	if view, ok := legacyViews[verb]; ok {
		verb, arg = buttonPanel, view+arg
	}
	if verb == buttonMenu {
		verb, arg = buttonPanel, legacyMenu[arg]
	}
	if verb == buttonKeep {
		verb, arg = buttonPanel, viewList
	}

	switch verb {
	case buttonPanel:
		notice, err := b.onPanel(ctx, press, arg)
		return notice, nil, err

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
		var message int64
		if press.Message != nil {
			message = press.Message.MessageID
		}
		return "🔔 Vuelvo a avisarte de todos los vendedores", nil, b.show(ctx, chat, message, b.listPanel(chat, ""))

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

	case buttonMute:
		search, err := b.people.SetMuted(chat, arg, true)
		if err != nil {
			return err.Error(), nil, nil
		}
		done := &telegram.Keyboard{Rows: [][]telegram.Button{{telegram.Off("🔕 " + search.Name + " silenciada")}}}
		return "Silenciada. Se reactiva en Mis búsquedas", done, nil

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

// lastRound is zero until a full round has been saved.
func (b *botState) lastRound() watch.Result {
	res, _ := watch.LoadResult(b.cfg.DataDir)
	return res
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
