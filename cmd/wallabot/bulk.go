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

func bulkText(search watch.Search, sellers []watch.BulkSeller) string {
	var t strings.Builder
	name := telegram.Escape(search.Name)
	if len(sellers) == 1 {
		fmt.Fprintf(&t, "<b>Este vendedor tiene %d anuncios en %s</b>", sellers[0].Count, name)
	} else {
		fmt.Fprintf(&t, "<b>Estos vendedores tienen muchos anuncios en %s</b>", name)
	}
	for i, seller := range sellers {
		title := seller.Title
		if runes := []rune(title); len(runes) > 70 {
			title = string(runes[:69]) + "…"
		}
		t.WriteString("\n\n")
		if len(sellers) > 1 {
			fmt.Fprintf(&t, "%d. ", i+1)
		}
		fmt.Fprintf(&t, "<a href=\"%s\">%s</a>", telegram.Escape(seller.URL), telegram.Escape(title))
		var about []string
		if len(sellers) > 1 {
			about = append(about, fmt.Sprintf("%d anuncios", seller.Count))
		}
		if seller.City != "" {
			about = append(about, telegram.Escape(seller.City))
		}
		if len(about) > 0 {
			t.WriteString("\n" + strings.Join(about, " - "))
		}
	}
	ask := "¿Los silencio?"
	if len(sellers) == 1 {
		ask = "¿Lo silencio?"
	}
	t.WriteString("\n\n" + ask + " Hasta que contestes, guardo sus anuncios.")
	return t.String()
}

func bulkKeys(search watch.Search, sellers []watch.BulkSeller) *telegram.Keyboard {
	keys := &telegram.Keyboard{}
	for i, seller := range sellers {
		number := ""
		if len(sellers) > 1 {
			number = fmt.Sprintf("%d. ", i+1)
		}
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
	id, seller, _ := strings.Cut(arg, ":")
	if seller == "" {
		return "", nil, nil
	}
	if _, err := b.people.Search(chat, id); err != nil {
		return err.Error(), nil, nil
	}
	if !watching.TryLock() {
		return commands.ErrBusy.Error(), nil, nil
	}
	defer watching.Unlock()
	seen, err := watch.LoadSeen(userDir(b.cfg, chat))
	if err != nil {
		return "", nil, err
	}
	seen.AnswerBulk(id, seller, silence)
	if silence {
		if err := b.people.MuteSeller(chat, seller, time.Time{}, time.Now()); err != nil {
			return "", nil, err
		}
		if err := seen.Save(); err != nil {
			return "", nil, err
		}
		b.log.Info("bulk seller muted", "chat", chat, "seller", seller)
		return "Silenciado. Se reactiva en /vendedores", bulkAnswered(press, "Silenciado"), nil
	}
	b.log.Info("bulk seller kept", "chat", chat, "seller", seller)
	if _, err := b.sendQueue(ctx, chat, seen, seller); err != nil {
		return "", nil, err
	}
	return "Te sigo avisando de este vendedor", bulkAnswered(press, "Te sigo avisando"), nil
}
