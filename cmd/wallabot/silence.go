package main

import (
	"net/url"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallabot/internal/commands"
	"github.com/PlatanosVerdes/wallabot/internal/telegram"
	"github.com/PlatanosVerdes/wallabot/internal/wallapop"
	"github.com/PlatanosVerdes/wallabot/internal/watch"
)

// One 🔕 Silenciar per listing opens, in the same message, the choice between its search and its seller.
// Every step keeps the listing's first row (Ver anuncio, Compartir) and redraws the rows below it.
const (
	// buttonSilence, buttonSilenceBack and buttonSilenceSeller carry "<search>:<seller>".
	buttonSilence       = "z:"
	buttonSilenceBack   = "Z:"
	buttonSilenceSeller = "v:"
	buttonSilenceSearch = "b:"
	// buttonSilenceFor carries the length code and then "<search>:<seller>", so Cancelar can go back.
	buttonSilenceFor = "w:"
)

func shareListing(item wallapop.SearchItem) string {
	// Telegram shows a "+" as a plus, so spaces go as %20.
	text := strings.ReplaceAll(url.QueryEscape("«"+item.Title+"» en Wallapop"), "+", "%20")
	return "https://t.me/share/url?url=" + url.QueryEscape(item.URL()) + "&text=" + text
}

func silenceClosed(search, seller string) []telegram.Button {
	return []telegram.Button{{Text: "🔕 Silenciar", Data: buttonSilence + search + ":" + seller}}
}

func silenceChoice(search, seller string) [][]telegram.Button {
	ids := search + ":" + seller
	choice := []telegram.Button{{Text: "🔎 Esta búsqueda", Data: buttonSilenceSearch + search}}
	if seller != "" {
		choice = append(choice, telegram.Button{Text: "🤫 Este vendedor", Data: buttonSilenceSeller + ids})
	}
	return [][]telegram.Button{choice, {{Text: "‹ Cancelar", Data: buttonSilenceBack + ids}}}
}

func silenceLengths(search, seller string) [][]telegram.Button {
	ids := search + ":" + seller
	var lengths []telegram.Button
	for _, s := range silences {
		lengths = append(lengths, telegram.Button{Text: s.label, Data: buttonSilenceFor + s.code + ids})
	}
	return [][]telegram.Button{lengths, {{Text: "‹ Cancelar", Data: buttonSilenceBack + ids}}}
}

// underTop keeps the pressed message's first row and puts rows below it.
func underTop(press commands.Press, rows ...[]telegram.Button) *telegram.Keyboard {
	keys := &telegram.Keyboard{}
	if press.Message != nil && press.Message.ReplyMarkup != nil && len(press.Message.ReplyMarkup.Rows) > 0 {
		keys.Rows = append(keys.Rows, press.Message.ReplyMarkup.Rows[0])
	}
	keys.Rows = append(keys.Rows, rows...)
	return keys
}

func (b *botState) onSilence(press commands.Press, verb, arg string) (string, *telegram.Keyboard, error) {
	chat := press.Chat
	switch verb {
	case buttonSilence:
		search, seller, _ := strings.Cut(arg, ":")
		return "", underTop(press, silenceChoice(search, seller)...), nil

	case buttonSilenceBack:
		search, seller, _ := strings.Cut(arg, ":")
		return "", underTop(press, silenceClosed(search, seller)), nil

	case buttonSilenceSeller:
		search, seller, _ := strings.Cut(arg, ":")
		return "¿Cuánto tiempo?", underTop(press, silenceLengths(search, seller)...), nil

	case buttonSilenceSearch:
		search, err := b.people.SetMuted(chat, arg, true)
		if err != nil {
			return err.Error(), nil, nil
		}
		return "Silenciada. Se reactiva en Mis búsquedas",
			underTop(press, []telegram.Button{telegram.Off("🔕 Búsqueda " + search.Name + " silenciada")}), nil

	case buttonSilenceFor:
		if len(arg) < 2 {
			return "", nil, nil
		}
		code, ids := arg[:1], arg[1:]
		_, seller, _ := strings.Cut(ids, ":")
		for _, s := range silences {
			if s.code != code || seller == "" {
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
			return "No te mando nada más de este vendedor " + forHowLong(s),
				underTop(press, []telegram.Button{telegram.Off("🤫 Vendedor silenciado " + forHowLong(s))}), nil
		}
	}
	return "", nil, nil
}

func listingKeys(search watch.Search, item wallapop.SearchItem) *telegram.Keyboard {
	return &telegram.Keyboard{Rows: [][]telegram.Button{
		{{Text: "🔗 Ver anuncio", URL: item.URL()}, {Text: "📤 Compartir", URL: shareListing(item)}},
		silenceClosed(search.ID, item.UserID),
	}}
}
