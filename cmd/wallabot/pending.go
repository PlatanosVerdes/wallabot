package main

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/PlatanosVerdes/wallabot/internal/users"
	"github.com/PlatanosVerdes/wallabot/internal/watch"
)

// later answers a press at once and leaves its work for when the round in progress ends.
// The answer is stored first, so a restart in between does not lose it.
// instead is the other button of the same question, which the last press overrules.
func (b *botState) later(ctx context.Context, chat, data, instead string) error {
	if err := b.people.AddPending(chat, users.Pending{Data: data, At: time.Now()}, instead); err != nil {
		return err
	}
	b.work.Add(1)
	go func() {
		defer b.work.Done()
		b.applyPending(ctx, chat)
	}()
	return nil
}

// resume finishes what a restart left halfway: the answers, and the folders of chats that left.
func (b *botState) resume(ctx context.Context) {
	for _, user := range b.people.Active() {
		if len(user.Pending) > 0 {
			b.applyPending(ctx, user.Chat)
		}
	}
	marks, _ := filepath.Glob(filepath.Join(userDir(b.cfg, "*"), leftMark))
	for _, mark := range marks {
		b.removeLeft(filepath.Base(filepath.Dir(mark)))
	}
}

// leftMark is a file in the folder of a chat that left, so a restart still removes it.
const leftMark = "left"

// forget removes what was seen for a chat that left, once no round can write it back.
func (b *botState) forget(chat string) {
	dir := userDir(b.cfg, chat)
	if err := os.WriteFile(filepath.Join(dir, leftMark), nil, 0o644); err != nil && !os.IsNotExist(err) {
		b.log.Error("could not mark the folder of a chat that left", "chat", chat, "err", err)
	}
	b.work.Add(1)
	go func() {
		defer b.work.Done()
		b.removeLeft(chat)
	}()
}

func (b *botState) removeLeft(chat string) {
	watching.Lock()
	defer watching.Unlock()
	dir := userDir(b.cfg, chat)
	if _, back := b.people.Get(chat); back {
		_ = os.Remove(filepath.Join(dir, leftMark))
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		b.log.Error("could not remove what was seen for a chat that left", "chat", chat, "err", err)
	}
}

func (b *botState) applyPending(ctx context.Context, chat string) {
	watching.Lock()
	defer watching.Unlock()
	user, _ := b.people.Get(chat)
	for _, pending := range user.Pending {
		if ctx.Err() != nil {
			return
		}
		if err := b.apply(ctx, user, pending); err != nil {
			b.log.Error("could not apply an answer", "chat", chat, "data", pending.Data, "err", err)
			return
		}
		if err := b.people.DonePending(chat, pending); err != nil {
			b.log.Error("could not clear an answer", "chat", chat, "data", pending.Data, "err", err)
			return
		}
	}
}

func (b *botState) apply(ctx context.Context, user users.User, pending users.Pending) error {
	if len(pending.Data) < 2 {
		return nil
	}
	seen, err := watch.LoadSeen(userDir(b.cfg, user.Chat))
	if err != nil {
		return err
	}
	switch verb, arg := pending.Data[:2], pending.Data[2:]; verb {
	case buttonBulkSilence:
		search, seller := bulkIDs(arg)
		seen.AnswerBulk(search, seller, true)
		return seen.Save()
	case buttonBulkKeep:
		search, seller := bulkIDs(arg)
		seen.AnswerBulk(search, seller, false)
		if err := seen.Save(); err != nil {
			return err
		}
		b.sendQueue(ctx, user.Chat, seen, seller)
	case buttonSendHeld:
		b.sendQueue(ctx, user.Chat, seen, "")
	case buttonDropHeld:
		var searches []watch.Search
		for _, search := range user.Searches {
			searches = append(searches, watch.Search{ID: search.ID})
		}
		// Only what was there when No was pressed: the round may have held back more since.
		_, err := watch.DropQueue(seen, searches, pending.At)
		return err
	}
	return nil
}
