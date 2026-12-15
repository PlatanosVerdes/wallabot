package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallabot/internal/commands"
	"github.com/PlatanosVerdes/wallabot/internal/telegram"
	"github.com/PlatanosVerdes/wallabot/internal/users"
	"github.com/PlatanosVerdes/wallabot/internal/wallapop"
	"github.com/PlatanosVerdes/wallabot/internal/watch"
)

// The menu is one message per chat, edited in place as the person moves around it, so browsing
// leaves nothing behind in the history. A command or typed text replaces it with a fresh one at the
// bottom, where the person is looking.
const buttonPanel = "P:"

// Views travel in callback data after buttonPanel; the ones ending in ":" take a search id.
const (
	viewHome    = "home"
	viewList    = "list"
	viewNew     = "new"
	viewCheck   = "check"
	viewSellers = "sellers"
	viewHelp    = "help"
	viewSearch  = "s:"
	viewSent    = "l:"
	viewAskDrop = "x:"
	viewDrop    = "X:"
	viewToggle  = "t:"
	viewRename  = "r:"
	viewRun     = "c:"
)

type panel struct {
	text string
	keys *telegram.Keyboard
}

func nav(label, view string) telegram.Button {
	return telegram.Button{Text: label, Data: buttonPanel + view}
}

func menuRow() []telegram.Button { return []telegram.Button{nav("‹ Menú", viewHome)} }

// fresh deletes the person's message and the old panel, and sends the panel anew at the bottom.
func (b *botState) fresh(ctx context.Context, chat string, theirs int64, p panel) error {
	if b.bot == nil {
		return nil
	}
	bot := b.bot.To(chat)
	if theirs != 0 {
		_ = bot.Delete(ctx, theirs)
	}
	if user, ok := b.people.Get(chat); ok && user.Panel != 0 {
		_ = bot.Delete(ctx, user.Panel)
	}
	id, err := bot.Send(ctx, p.text, p.keys)
	if err != nil {
		return err
	}
	return b.people.SetPanel(chat, id)
}

// show edits the pressed panel, or sends a fresh one when Telegram no longer lets it be edited.
func (b *botState) show(ctx context.Context, chat string, message int64, p panel) error {
	if b.bot == nil {
		return nil
	}
	err := b.bot.To(chat).EditText(ctx, message, p.text, p.keys)
	switch {
	case message == 0, errors.Is(err, telegram.ErrGone):
		return b.fresh(ctx, chat, 0, p)
	case err != nil:
		return err
	}
	return b.people.SetPanel(chat, message)
}

// onPanel answers a press on the panel; the notice is the banner on the phone.
func (b *botState) onPanel(ctx context.Context, press commands.Press, view string) (string, error) {
	chat := press.Chat
	var message int64
	if press.Message != nil {
		message = press.Message.MessageID
	}
	if !strings.HasPrefix(view, viewRename) {
		b.pendingRename(chat)
	}
	verb, id := view, ""
	if at := strings.IndexByte(view, ':'); at >= 0 {
		verb, id = view[:at+1], view[at+1:]
	}

	notice := ""
	var p panel
	switch verb {
	case viewHome:
		p = b.homePanel(chat, "")
	case viewList:
		p = b.listPanel(chat, "")
	case viewNew:
		p = newPanel()
	case viewCheck:
		p = b.checkPanel(chat)
	case viewSellers:
		p = b.sellersPanel(chat, time.Now())
	case viewHelp:
		p = helpPanel()
	case viewSearch:
		p = b.searchPanel(chat, id, "")
	case viewSent:
		p = b.sentPanel(chat, id)
	case viewAskDrop:
		p = b.askDropPanel(chat, id)
	case viewDrop:
		search, err := b.people.Delete(chat, id)
		if err != nil {
			return err.Error(), b.show(ctx, chat, message, b.listPanel(chat, ""))
		}
		b.log.Info("search deleted", "chat", chat, "search", search.Name)
		notice, p = "🗑 Eliminada "+search.Name, b.listPanel(chat, "")
	case viewToggle:
		search, err := b.people.Search(chat, id)
		if err == nil {
			search, err = b.people.SetMuted(chat, id, !search.Muted)
		}
		if err != nil {
			return err.Error(), b.show(ctx, chat, message, b.listPanel(chat, ""))
		}
		notice = "🔔 Activada " + search.Name
		if search.Muted {
			notice = "🔕 Silenciada " + search.Name
		}
		p = b.searchPanel(chat, id, "")
	case viewRename:
		search, err := b.people.Search(chat, id)
		if err != nil {
			return err.Error(), b.show(ctx, chat, message, b.listPanel(chat, ""))
		}
		b.askRename(chat, search.ID)
		p = panel{
			text: "✏️ Escribe el nuevo nombre de <b>" + telegram.Escape(search.Name) + "</b>",
			keys: &telegram.Keyboard{Rows: [][]telegram.Button{{nav("Cancelar", viewSearch+search.ID)}}},
		}
	case viewRun:
		if err := b.show(ctx, chat, message, panel{text: "🔄 Buscando…"}); err != nil {
			return "", err
		}
		p = b.runPanel(ctx, chat, id)
	default:
		return "", nil
	}
	return notice, b.show(ctx, chat, message, p)
}

func (b *botState) askRename(chat, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.renaming == nil {
		b.renaming = map[string]renaming{}
	}
	b.renaming[chat] = renaming{search: id, asked: time.Now()}
}

func (b *botState) homePanel(chat, note string) panel {
	user, _ := b.people.Get(chat)
	active := 0
	for _, search := range user.Searches {
		if !search.Muted {
			active++
		}
	}
	var t strings.Builder
	if note != "" {
		t.WriteString(note + "\n\n")
	}
	t.WriteString("🔎 <b>wallabot</b>\n")
	switch {
	case len(user.Searches) == 0:
		t.WriteString("Aún no tienes búsquedas")
	case active == len(user.Searches):
		fmt.Fprintf(&t, "%d %s", active, plural(active, "búsqueda activa", "búsquedas activas"))
	default:
		fmt.Fprintf(&t, "%d de %d búsquedas activas", active, len(user.Searches))
	}
	return panel{text: t.String(), keys: &telegram.Keyboard{Rows: [][]telegram.Button{
		{nav("➕ Nueva búsqueda", viewNew), nav("📋 Mis búsquedas", viewList)},
		{nav("🔄 Buscar ahora", viewCheck), nav("🤫 Vendedores", viewSellers)},
		{nav("❓ Ayuda", viewHelp)},
	}}}
}

func (b *botState) listPanel(chat, note string) panel {
	user, _ := b.people.Get(chat)
	var t strings.Builder
	if note != "" {
		t.WriteString(note + "\n\n")
	}
	t.WriteString("📋 <b>Tus búsquedas</b>")
	if last := b.lastRound(); !last.StartedAt.IsZero() && !last.OK() {
		t.WriteString("\n⚠️ La última revisión tuvo errores")
	}
	keys := &telegram.Keyboard{}
	for _, search := range user.Searches {
		keys.Rows = append(keys.Rows, []telegram.Button{nav(searchLabel(search), viewSearch+search.ID)})
	}
	if len(user.Searches) == 0 {
		t.WriteString("\nAún no tienes ninguna")
		keys.Rows = append(keys.Rows, []telegram.Button{nav("➕ Nueva búsqueda", viewNew)})
	}
	if muted := user.MutedSellerCount(time.Now()); muted > 0 {
		keys.Rows = append(keys.Rows, []telegram.Button{nav(fmt.Sprintf("🤫 Vendedores silenciados (%d)", muted), viewSellers)})
	}
	keys.Rows = append(keys.Rows, menuRow())
	return panel{text: t.String(), keys: keys}
}

func searchLabel(search users.Search) string {
	if search.Muted {
		return "🔕 " + search.Name
	}
	return "🔎 " + search.Name
}

func (b *botState) searchPanel(chat, id, note string) panel {
	search, err := b.people.Search(chat, id)
	if err != nil {
		return b.listPanel(chat, "Esa búsqueda ya no existe")
	}
	var t strings.Builder
	if note != "" {
		t.WriteString(note + "\n\n")
	}
	icon := "🔎"
	if search.Muted {
		icon = "🔕"
	}
	fmt.Fprintf(&t, "%s <b>%s</b>\n%s", icon, telegram.Escape(search.Name), summary(search))
	if seen, err := watch.LoadSeen(userDir(b.cfg, chat)); err == nil {
		if sent := seen.SentBy(search.ID); len(sent) > 0 {
			fmt.Fprintf(&t, "\n📋 %d %s, el último %s", len(sent), plural(len(sent), "enviado", "enviados"),
				ago(sent[0].Sent, time.Now()))
		}
	}
	bell := telegram.Button{Text: "🔕 Silenciar", Data: buttonPanel + viewToggle + search.ID, Style: "danger"}
	if search.Muted {
		bell = telegram.Button{Text: "🔔 Activar", Data: buttonPanel + viewToggle + search.ID, Style: "success"}
	}
	keys := &telegram.Keyboard{Rows: [][]telegram.Button{
		{{Text: "🔗 Abrir en Wallapop", URL: wallapop.WebURL(search.Values())}, bell},
		{nav("📋 Últimos", viewSent+search.ID)},
		{nav("✏️ Renombrar", viewRename+search.ID), nav("🗑 Eliminar", viewAskDrop+search.ID)},
		{nav("‹ Volver", viewList)},
	}}
	if b.cfg.BotName != "" {
		keys.Rows[1] = append(keys.Rows[1], telegram.Button{Text: "📤 Compartir", URL: shareURL(b.cfg.BotName, search)})
	}
	return panel{text: t.String(), keys: keys}
}

// summary says where and for how much, in one line.
func summary(search users.Search) string {
	query := search.Values()
	km := wallapop.RadiusKm(query)
	var where string
	switch {
	case km != "" && search.Place != "":
		where = fmt.Sprintf("📍 %s, %s km", telegram.Escape(search.Place), telegram.Escape(km))
	case km != "":
		where = fmt.Sprintf("📍 a %s km", telegram.Escape(km))
	default:
		where = "📍 toda España"
	}
	if price := priceRange(query.Get("min_sale_price"), query.Get("max_sale_price")); price != "" {
		where += " - " + telegram.Escape(price)
	}
	return where
}

func (b *botState) sentPanel(chat, id string) panel {
	search, err := b.people.Search(chat, id)
	if err != nil {
		return b.listPanel(chat, "Esa búsqueda ya no existe")
	}
	back := &telegram.Keyboard{Rows: [][]telegram.Button{{nav("‹ Volver", viewSearch+id)}}}
	seen, err := watch.LoadSeen(userDir(b.cfg, chat))
	if err != nil {
		return panel{text: "⚠️ No he podido leer lo enviado", keys: back}
	}
	text, any := sentText(search, seen.SentBy(id), time.Now())
	if !any {
		text = "📋 <b>" + telegram.Escape(search.Name) + "</b>\nAún no te he mandado nada"
	}
	return panel{text: text, keys: back}
}

func (b *botState) askDropPanel(chat, id string) panel {
	search, err := b.people.Search(chat, id)
	if err != nil {
		return b.listPanel(chat, "Esa búsqueda ya no existe")
	}
	return panel{
		text: "🗑 ¿Eliminar <b>" + telegram.Escape(search.Name) + "</b>?",
		keys: &telegram.Keyboard{Rows: [][]telegram.Button{{
			{Text: "🗑 Eliminar", Data: buttonPanel + viewDrop + search.ID, Style: "danger"},
			nav("Cancelar", viewSearch+search.ID),
		}}},
	}
}

func newPanel() panel {
	return panel{
		text: "➕ <b>Nueva búsqueda</b>\nEscríbeme qué busco, por ejemplo <b>bici 100-300 en Sant Cugat</b>.\n" +
			"<i>También vale un enlace de Wallapop o un anuncio compartido.</i>",
		keys: &telegram.Keyboard{Rows: [][]telegram.Button{menuRow()}},
	}
}

func helpPanel() panel {
	return panel{
		text: intro + "\n\n" + howToAdd + "\n\n" + signature(buildVersion),
		keys: &telegram.Keyboard{Rows: [][]telegram.Button{menuRow()}},
	}
}

func errorPanel(err error) panel {
	return panel{
		text: "⚠️ " + telegram.Escape(capitalize(err.Error())),
		keys: &telegram.Keyboard{Rows: [][]telegram.Button{menuRow()}},
	}
}

func (b *botState) checkPanel(chat string) panel {
	user, _ := b.people.Get(chat)
	if len(user.Searches) == 0 {
		return panel{text: "🔄 Aún no tienes búsquedas", keys: &telegram.Keyboard{Rows: [][]telegram.Button{
			{nav("➕ Nueva búsqueda", viewNew)}, menuRow(),
		}}}
	}
	keys := &telegram.Keyboard{}
	for _, search := range user.Searches {
		keys.Rows = append(keys.Rows, []telegram.Button{nav(searchLabel(search), viewRun+search.ID)})
	}
	keys.Rows = append(keys.Rows,
		[]telegram.Button{{Text: "Todas", Data: buttonPanel + viewRun, Style: "primary"}},
		menuRow())
	return panel{text: "🔄 <b>Buscar ahora</b>", keys: keys}
}

func (b *botState) runPanel(ctx context.Context, chat, id string) panel {
	again := &telegram.Keyboard{Rows: [][]telegram.Button{{nav("🔄 Otra vez", viewRun+id), nav("‹ Menú", viewHome)}}}
	text, err := b.check(ctx, chat, id)
	if err != nil {
		return panel{text: "⚠️ " + telegram.Escape(capitalize(err.Error())), keys: again}
	}
	return panel{text: text, keys: again}
}

// sellersPanel lists the silenced sellers by the last listing seen from each, since their ids say nothing.
func (b *botState) sellersPanel(chat string, now time.Time) panel {
	user, _ := b.people.Get(chat)
	var ids []string
	for seller := range user.MutedSellers {
		if user.SellerMuted(seller, now) {
			ids = append(ids, seller)
		}
	}
	if len(ids) == 0 {
		return panel{
			text: "🤫 <b>No tienes vendedores silenciados</b>\n<i>Pulsa 🤫 Vendedor en un anuncio para silenciarlo.</i>",
			keys: &telegram.Keyboard{Rows: [][]telegram.Button{menuRow()}},
		}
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
	keys.Rows = append(keys.Rows, menuRow())
	return panel{text: "🤫 <b>Vendedores silenciados</b>\n<i>Pulsa uno para activarlo o silenciarlo</i>", keys: keys}
}

// legacyViews sends the buttons of messages sent before the panel to the view that replaced them.
var legacyViews = map[string]string{
	buttonToggle:    viewToggle,
	buttonRename:    viewRename,
	buttonAskDelete: viewAskDrop,
	buttonDelete:    viewDrop,
	buttonSent:      viewSent,
	buttonCheck:     viewRun,
}

var legacyMenu = map[string]string{
	"nueva": viewNew, "busquedas": viewList, "ahora": viewCheck, "vendedores": viewSellers, "ayuda": viewHelp,
}

// shareURL opens Telegram's share sheet with a link that adds the search to whoever opens it.
func shareURL(bot string, search users.Search) string {
	link := "https://t.me/" + bot + "?start=" + sharePrefix + search.ID
	text := "Te comparto mi búsqueda de Wallapop «" + search.Name + "». " +
		"Abre el enlace, pulsa Iniciar y wallabot te avisará de cada anuncio nuevo."
	// Telegram shows a "+" as a plus, so spaces go as %20.
	return "https://t.me/share/url?url=" + url.QueryEscape(link) + "&text=" + strings.ReplaceAll(url.QueryEscape(text), "+", "%20")
}
