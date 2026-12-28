package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallabot/internal/commands"
	"github.com/PlatanosVerdes/wallabot/internal/telegram"
	"github.com/PlatanosVerdes/wallabot/internal/watch"
)

func TestTheBulkQuestionIsAnsweredPerSeller(t *testing.T) {
	for _, verb := range []string{buttonBulkSilence, buttonBulkKeep} {
		b := newBot(t)
		ctx := context.Background()
		fakeSearch(t, b)
		_, _ = b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 100}, Args: "escape xsr 900"})
		user, _ := b.people.Get(ownerChat)
		search := user.Searches[0]

		item := spamListing()
		_ = os.MkdirAll(userDir(b.cfg, ownerChat), 0o755)
		seen, _ := watch.LoadSeen(userDir(b.cfg, ownerChat))
		seen.Add(item, nil, search.Name, time.Now())
		seen.Hold(item, search.ID)
		seen.Bulk = map[string]string{search.ID + ":" + item.UserID: "asked"}
		if err := seen.Save(); err != nil {
			t.Fatal(err)
		}

		keys := bulkKeys(watch.Search{ID: search.ID}, []watch.BulkSeller{{ID: "another"}, {ID: item.UserID}})
		data := verb + search.ID + ":" + item.UserID
		if len(data) > 64 {
			t.Fatalf("callback data is %d bytes", len(data))
		}
		_, after, err := b.onPress(ctx, pressOn(keys, data))
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{buttonBulkSilence: "2. Silenciado", buttonBulkKeep: "2. Te sigo avisando"}[verb]
		if len(after.Rows) != 2 || len(after.Rows[0]) != 2 || after.Rows[1][0].Text != want {
			raw, _ := json.Marshal(after)
			t.Fatalf("%s left %s", verb, raw)
		}
		b.work.Wait()
		user, _ = b.people.Get(ownerChat)
		if len(user.Pending) != 0 {
			t.Fatalf("%s is still pending", verb)
		}
		if user.SellerMuted(item.UserID, time.Now()) != (verb == buttonBulkSilence) {
			t.Fatalf("%s: muted sellers %v", verb, user.MutedSellers)
		}
		seen, _ = watch.LoadSeen(userDir(b.cfg, ownerChat))
		if sent := seen.SentBy(search.ID); (verb == buttonBulkKeep) != (len(sent) == 1) {
			t.Fatalf("%s sent %d", verb, len(sent))
		}
		if queue := seen.Queue(map[string]bool{search.ID: true}); len(queue) != 0 {
			t.Fatalf("%s left %d waiting", verb, len(queue))
		}
	}
}

func TestTheBulkQuestionReadsWellForOneAndForMany(t *testing.T) {
	search := watch.Search{ID: "s1", Name: "escape <xsr>"}
	one := []watch.BulkSeller{{ID: "a", Title: "Escape Arrow", URL: "https://x/a", City: "Madrid", Count: 249}}
	if text := bulkText(search, one); !strings.Contains(text, "tiene 249 anuncios en escape &lt;xsr&gt;") || !strings.Contains(text, "¿Lo silencio?") {
		t.Fatal(text)
	}
	many := append(one, watch.BulkSeller{ID: "b", Title: "Tubo", URL: "https://x/b", Count: 55})
	if text := bulkText(search, many); !strings.Contains(text, "2. <a") || !strings.Contains(text, "55 anuncios") || !strings.Contains(text, "¿Los silencio?") {
		t.Fatal(text)
	}
}
