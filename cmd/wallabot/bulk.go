package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallabot/internal/commands"
	"github.com/PlatanosVerdes/wallabot/internal/telegram"
	"github.com/PlatanosVerdes/wallabot/internal/watch"
)

// Both carry "<search>:<seller>".
const (
	buttonBulkSilence = "g:"
	buttonBulkKeep    = "G:"
)

func shorten(s string, limit int) string {
	if runes := []rune(s); len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return s
}

func bulkText(search watch.Search, sellers []watch.BulkSeller) string {
	ask := "¿Los silencio?"
	if len(sellers) == 1 {
		ask = "¿Lo silencio?"
	}
	return "<b>Muchos anuncios en " + telegram.Escape(shorten(search.Name, nameLimit)) + "</b>\n" + sellerLines(sellers) + "\n\n" + ask
}

func ignoredText(search watch.Search, sellers []watch.BulkSeller) string {
	title := "Vendedores silenciados"
	if len(sellers) == 1 {
		title = "Vendedor silenciado"
	}
	return "<b>" + title + " en " + telegram.Escape(shorten(search.Name, nameLimit)) + "</b>\n" + sellerLines(sellers)
}

// sellerLines takes one line per seller: a listing of theirs and how many they have.
func sellerLines(sellers []watch.BulkSeller) string {
	var t strings.Builder
	for i, seller := range sellers {
		fmt.Fprintf(&t, "\n%s<a href=\"%s\">%s</a> (%d)", rowNumber(i, len(sellers)), telegram.Escape(seller.URL),
			telegram.Escape(shorten(seller.Title, nameLimit)), seller.Count)
	}
	return t.String()
}

func rowNumber(i, rows int) string {
	if rows == 1 {
		return ""
	}
	return fmt.Sprintf("%d. ", i+1)
}

func ignoredKeys(sellers []watch.BulkSeller) *telegram.Keyboard {
	keys := &telegram.Keyboard{}
	for i, seller := range sellers {
		keys.Rows = append(keys.Rows, []telegram.Button{
			{Text: rowNumber(i, len(sellers)) + "Volver a avisar", Data: buttonUnmuteSeller + seller.ID}})
	}
	return keys
}

func bulkKeys(search watch.Search, sellers []watch.BulkSeller) *telegram.Keyboard {
	keys := &telegram.Keyboard{}
	for i, seller := range sellers {
		number := rowNumber(i, len(sellers))
		ids := search.ID + ":" + seller.ID
		keys.Rows = append(keys.Rows, []telegram.Button{
			{Text: number + "Silenciar", Data: buttonBulkSilence + ids},
			{Text: number + "Seguir avisando", Data: buttonBulkKeep + ids},
		})
	}
	return keys
}

// bulkAnswered swaps the pressed row for its outcome, keeping the row's number.
func bulkAnswered(press commands.Press, outcome string) *telegram.Keyboard {
	keys := &telegram.Keyboard{}
	if press.Message == nil || press.Message.ReplyMarkup == nil {
		return &telegram.Keyboard{Rows: [][]telegram.Button{{telegram.Off(outcome)}}}
	}
	for _, row := range press.Message.ReplyMarkup.Rows {
		if rowHas(row, press.Data) {
			number := ""
			if n, _, ok := strings.Cut(row[0].Text, ". "); ok {
				number = n + ". "
			}
			row = []telegram.Button{telegram.Off(number + outcome)}
		}
		keys.Rows = append(keys.Rows, row)
	}
	return keys
}

func (b *botState) onBulk(ctx context.Context, press commands.Press, silence bool, arg string) (string, *telegram.Keyboard, error) {
	chat := press.Chat
	id, seller := bulkIDs(arg)
	if seller == "" {
		return "", nil, nil
	}
	// Without its search there is nothing to keep, but silencing the seller still makes sense.
	if _, err := b.people.Search(chat, id); err != nil && !silence {
		return "", bulkAnswered(press, "Esa búsqueda ya no existe"), nil
	}
	if silence {
		// The silence itself is read live, even by a round in progress.
		if err := b.people.MuteSeller(chat, seller, time.Time{}, time.Now()); err != nil {
			return "", nil, err
		}
	} else if err := b.people.UnmuteSeller(chat, seller); err != nil {
		return "", nil, err
	}
	instead := buttonBulkSilence + arg
	if silence {
		instead = buttonBulkKeep + arg
	}
	if err := b.later(ctx, chat, press.Data, instead); err != nil {
		return "", nil, err
	}
	if silence {
		b.log.Info("bulk seller muted", "chat", chat, "seller", seller)
		return "Silenciado. Se reactiva en /vendedores", bulkAnswered(press, "Silenciado"), nil
	}
	b.log.Info("bulk seller kept", "chat", chat, "seller", seller)
	return "Te sigo avisando", bulkAnswered(press, "Te sigo avisando"), nil
}

func bulkIDs(arg string) (search, seller string) {
	search, seller, _ = strings.Cut(arg, ":")
	return search, seller
}
