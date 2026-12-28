package watch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

// flooded answers a search already seeded with a seller's old listings, one over the limit of 3.
func flooded(t *testing.T) (*fakeWallapop, func(*recorder, Options) Result, Options, *Seen) {
	t.Helper()
	searches := []Search{newSearch("s1", "escape")}
	fake := &fakeWallapop{}
	client, opt := newWatcher(t, fake)
	opt.BulkSeller, opt.Drop = 3, 0.05
	seen, _ := LoadSeen(t.TempDir())
	for i := range 4 {
		it := newItem(fmt.Sprintf("old%d", i), fmt.Sprintf("tubo%d marca%d", i, i), float64(100*(i+1)), 48*time.Hour, "")
		it.UserID = "shop"
		fake.items = append(fake.items, it)
	}
	run := func(notify *recorder, opt Options) Result {
		return Run(context.Background(), client, seen, searches, notify, opt, quiet())
	}
	first := &recorder{}
	run(first, opt)
	if len(first.bulk) != 0 {
		t.Fatalf("the silent first round asked about %v", first.bulk)
	}
	return fake, run, opt, seen
}

func (f *fakeWallapop) post(id, title, seller string, price float64) {
	it := newItem(id, title, price, time.Minute, "")
	it.UserID = seller
	f.items = append(f.items, it)
}

func TestABulkSellerIsAskedAboutOnce(t *testing.T) {
	fake, run, opt, seen := flooded(t)
	fake.post("n1", "colector largo", "shop", 700)
	fake.post("n2", "silencioso corto", "person", 60)
	notify := &recorder{}
	res := run(notify, opt)
	if len(notify.bulk) != 1 || notify.bulk[0] != "escape|shop|5" {
		t.Fatalf("asked %v", notify.bulk)
	}
	if len(notify.listings) != 1 || notify.listings[0] != "escape|silencioso corto" || res.FromBulkSellers != 1 {
		t.Fatalf("announced %v, %d kept aside", notify.listings, res.FromBulkSellers)
	}

	fake.post("n3", "racor inox", "shop", 900)
	run(notify, opt)
	if len(notify.bulk) != 1 || len(notify.listings) != 1 {
		t.Fatalf("asked %v and announced %v before an answer", notify.bulk, notify.listings)
	}
	ids := map[string]bool{"s1": true}
	if queue := seen.Queue(ids); len(queue) != 0 {
		t.Fatalf("%d unanswered listings are in the queue", len(queue))
	}

	seen.AnswerBulk("s1", "shop", false)
	if queue := seen.Queue(ids); len(queue) != 2 {
		t.Fatalf("keeping the seller queued %d, expected 2", len(queue))
	}
	fake.post("n4", "abrazadera doble", "shop", 1200)
	run(notify, opt)
	if len(notify.bulk) != 1 || len(notify.listings) != 2 {
		t.Fatalf("after keeping: asked %v, announced %v", notify.bulk, notify.listings)
	}
}

func TestAPriceDropOfABulkSellerWaitsToo(t *testing.T) {
	fake, run, opt, _ := flooded(t)
	fake.items[3].Price.Amount = 200
	notify := &recorder{}
	run(notify, opt)
	if len(notify.cheaper) != 0 || len(notify.bulk) != 1 {
		t.Fatalf("dropped %v, asked %v", notify.cheaper, notify.bulk)
	}
}

func TestAFailedQuestionIsAskedAgain(t *testing.T) {
	fake, run, opt, _ := flooded(t)
	fake.post("n1", "colector largo", "shop", 700)
	if res := run(&recorder{bulkErr: errors.New("down")}, opt); len(res.Failures) != 1 {
		t.Fatalf("failures %v", res.Failures)
	}
	again := &recorder{}
	run(again, opt)
	if len(again.bulk) != 1 {
		t.Fatalf("asked %v", again.bulk)
	}
}

// A silence from another button must not leave the seller held back unseen when it ends.
func TestSilencingElsewhereSettlesTheQuestion(t *testing.T) {
	fake, run, opt, seen := flooded(t)
	fake.post("n1", "colector largo", "shop", 700)
	run(&recorder{}, opt)
	quietOpt := opt
	quietOpt.MutedSeller = func(seller string) bool { return seller == "shop" }
	run(&recorder{}, quietOpt)

	fake.post("n2", "racor inox", "shop", 900)
	notify := &recorder{}
	run(notify, opt)
	if len(notify.listings) != 1 || len(notify.bulk) != 0 || len(seen.Queue(map[string]bool{"s1": true})) != 0 {
		t.Fatalf("announced %v, asked %v", notify.listings, notify.bulk)
	}
}

func TestZeroNeverAsks(t *testing.T) {
	fake, run, opt, _ := flooded(t)
	opt.BulkSeller = 0
	fake.post("n1", "colector largo", "shop", 700)
	notify := &recorder{}
	run(notify, opt)
	if len(notify.listings) != 1 || len(notify.bulk) != 0 {
		t.Fatalf("announced %v, asked %v", notify.listings, notify.bulk)
	}
}

func TestTwoIgnoredQuestionsSilenceTheSeller(t *testing.T) {
	for _, first := range []string{"asked", bulkAsked + time.Now().Add(-8*24*time.Hour).Format(time.RFC3339)} {
		fake, run, opt, seen := flooded(t)
		muted := map[string]bool{}
		opt.MutedSeller = func(seller string) bool { return muted[seller] }
		opt.MuteSeller = func(seller string) error { muted[seller] = true; return nil }
		notify := &recorder{}
		fake.post("n1", "colector largo", "shop", 700)
		run(notify, opt)

		seen.setBulk("s1", "shop", first)
		fake.post("n2", "racor inox", "shop", 900)
		run(notify, opt)
		fake.post("n3", "abrazadera doble", "shop", 1200)
		run(notify, opt)
		if len(notify.bulk) != 2 || len(notify.ignored) != 0 {
			t.Fatalf("asked %v, silenced %v within the second week", notify.bulk, notify.ignored)
		}

		seen.setBulk("s1", "shop", bulkRepeated+time.Now().Add(-8*24*time.Hour).Format(time.RFC3339))
		fake.post("n4", "tuerca fina", "shop", 1500)
		run(notify, opt)
		if len(notify.ignored) != 1 || !muted["shop"] || len(notify.bulk) != 2 || len(notify.listings) != 0 {
			t.Fatalf("silenced %v, asked %v, announced %v", notify.ignored, notify.bulk, notify.listings)
		}
		for _, rec := range seen.Records {
			if rec.Waiting != nil {
				t.Fatalf("%s is still kept", rec.Title)
			}
		}

		muted["shop"] = false
		fake.post("n5", "muelle corto", "shop", 1900)
		run(notify, opt)
		if len(notify.listings) != 1 || len(notify.bulk) != 2 {
			t.Fatalf("once back: announced %v, asked %v", notify.listings, notify.bulk)
		}
	}
}

func TestWhatWaitsIsBounded(t *testing.T) {
	seen, _ := LoadSeen(t.TempDir())
	now := time.Now()
	for s := range 10 {
		for i := range 50 {
			it := newItem(fmt.Sprintf("%d-%d", s, i), "tubo", 100, 0, "")
			it.UserID = fmt.Sprintf("shop%d", s)
			seen.Add(it, nil, "escape", now.Add(time.Duration(i)*time.Minute))
			seen.Hold(it, "s1")
		}
	}
	seen.trimWaiting()
	queue, perSeller := seen.Queue(map[string]bool{"s1": true}), map[string]int{}
	for _, rec := range queue {
		perSeller[rec.UserID]++
	}
	if len(queue) != waitingPerChat || perSeller["shop0"] > waitingPerSeller || !seen.Records[49].FirstSeen.Equal(queue[len(queue)-1].FirstSeen) {
		t.Fatalf("%d waiting, %v per seller", len(queue), perSeller)
	}
}

func TestAQuietRoundWritesNothing(t *testing.T) {
	_, run, opt, seen := flooded(t)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(seen.path, old, old); err != nil {
		t.Fatal(err)
	}
	run(&recorder{}, opt)
	if info, _ := os.Stat(seen.path); time.Since(info.ModTime()) < time.Minute {
		t.Fatal("the file was written again with nothing new")
	}
}

func TestARenamedSearchKeepsItsCounts(t *testing.T) {
	fake := &fakeWallapop{}
	client, opt := newWatcher(t, fake)
	opt.BulkSeller = 3
	seen, _ := LoadSeen(t.TempDir())
	for i := range 4 {
		it := newItem(fmt.Sprintf("old%d", i), fmt.Sprintf("tubo%d marca%d", i, i), float64(100*(i+1)), 48*time.Hour, "")
		it.UserID = "shop"
		fake.items = append(fake.items, it)
	}
	Run(context.Background(), client, seen, []Search{newSearch("s1", "escape")}, &recorder{}, opt, quiet())
	fake.post("n1", "colector largo", "shop", 700)
	notify := &recorder{}
	Run(context.Background(), client, seen, []Search{newSearch("s1", "tubos")}, notify, opt, quiet())
	if len(notify.bulk) != 1 || len(notify.listings) != 0 {
		t.Fatalf("asked %v, announced %v", notify.bulk, notify.listings)
	}
}
