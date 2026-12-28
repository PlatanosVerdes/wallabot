package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallabot/internal/commands"
	"github.com/PlatanosVerdes/wallabot/internal/telegram"
	"github.com/PlatanosVerdes/wallabot/internal/users"
	"github.com/PlatanosVerdes/wallabot/internal/wallapop"
	"github.com/PlatanosVerdes/wallabot/internal/watch"
)

func holdOne(t *testing.T, b *botState, item wallapop.SearchItem, at time.Time, bulk bool) users.Search {
	t.Helper()
	user, _ := b.people.Get(ownerChat)
	if len(user.Searches) == 0 {
		fakeSearch(t, b)
		_, _ = b.onText(context.Background(), commands.Request{Chat: telegram.Chat{ID: 100}, Args: "escape xsr 900"})
		user, _ = b.people.Get(ownerChat)
	}
	search := user.Searches[0]
	_ = os.MkdirAll(userDir(b.cfg, ownerChat), 0o755)
	seen, _ := watch.LoadSeen(userDir(b.cfg, ownerChat))
	seen.Add(item, nil, search.Name, at)
	seen.Hold(item, search.ID)
	if bulk {
		seen.Bulk = map[string]string{search.ID + ":" + item.UserID: "asked"}
	}
	if err := seen.Save(); err != nil {
		t.Fatal(err)
	}
	return search
}

func queued(b *botState, search users.Search) (queue, sent int) {
	seen, _ := watch.LoadSeen(userDir(b.cfg, ownerChat))
	return len(seen.Queue(map[string]bool{search.ID: true})), len(seen.SentBy(search.ID))
}

// The round holds the lock here: the press must answer without waiting for it.
func TestAnAnswerDuringARoundIsTakenAtOnce(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	item := spamListing()
	search := holdOne(t, b, item, time.Now(), true)
	data := buttonBulkKeep + search.ID + ":" + item.UserID
	keys := bulkKeys(watch.Search{ID: search.ID}, []watch.BulkSeller{{ID: item.UserID}})

	watching.Lock()
	for range 2 {
		_, after, err := b.onPress(ctx, pressOn(keys, data))
		if err != nil || after.Rows[0][0].Text != "Te sigo avisando" {
			watching.Unlock()
			t.Fatalf("answered %+v, %v", after, err)
		}
	}
	user, _ := b.people.Get(ownerChat)
	_, sent := queued(b, search)
	watching.Unlock()
	if len(user.Pending) != 1 || sent != 0 {
		t.Fatalf("pending %v, sent %d during the round", user.Pending, sent)
	}

	b.work.Wait()
	user, _ = b.people.Get(ownerChat)
	if _, sent := queued(b, search); sent != 1 || len(user.Pending) != 0 {
		t.Fatalf("after the round: sent %d, pending %v", sent, user.Pending)
	}
}

func TestAnAnswerSurvivesARestart(t *testing.T) {
	b := newBot(t)
	item := spamListing()
	search := holdOne(t, b, item, time.Now(), true)
	data := buttonBulkKeep + search.ID + ":" + item.UserID
	if err := b.people.AddPending(ownerChat, users.Pending{Data: data, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	again, err := loadUsers(b.cfg)
	if err != nil {
		t.Fatal(err)
	}
	b.people = again
	b.resume(context.Background())
	if _, sent := queued(b, search); sent != 1 {
		t.Fatalf("sent %d", sent)
	}
}

func TestANoKeepsWhatCameAfterIt(t *testing.T) {
	b := newBot(t)
	search := holdOne(t, b, spamListing(), time.Now().Add(-time.Minute), false)
	watching.Lock()
	_, _, err := b.onButton(context.Background(), ownerChat, buttonDropHeld)
	later := spamListing()
	later.ID = "later"
	holdOne(t, b, later, time.Now().Add(time.Second), false)
	watching.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	b.work.Wait()
	if queue, sent := queued(b, search); queue != 1 || sent != 0 {
		t.Fatalf("queue %d, sent %d", queue, sent)
	}
}
