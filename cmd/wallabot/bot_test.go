package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallabot/internal/commands"
	"github.com/PlatanosVerdes/wallabot/internal/config"
	"github.com/PlatanosVerdes/wallabot/internal/telegram"
	"github.com/PlatanosVerdes/wallabot/internal/users"
	"github.com/PlatanosVerdes/wallabot/internal/wallapop"
	"github.com/PlatanosVerdes/wallabot/internal/watch"
)

const (
	ownerChat  = "100"
	friendChat = "200"
	motos      = "https://es.wallapop.com/search?brand=Yamaha&model=XSR+900&category_id=14000"
)

func newBot(t *testing.T) *botState {
	t.Helper()
	cfg := config.Config{DataDir: t.TempDir(), TelegramChat: ownerChat, MaxSearches: 3, MaxUsers: 3,
		Scheme: wallapop.SchemeNone}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	people, err := loadUsers(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &botState{cfg: cfg, people: people, log: log}
}

func friend() commands.Request {
	return commands.Request{Chat: telegram.Chat{ID: 200, FirstName: "Ana"}}
}

func TestStartLetsAnybodyIn(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()

	if _, err := b.start(ctx, friend()); err != nil {
		t.Fatal(err)
	}
	if !b.people.IsActive(friendChat) {
		t.Fatal("/start did not let the friend in")
	}

	// Owner and Ana are two of three: the third fits, the fourth does not.
	_, _ = b.start(ctx, commands.Request{Chat: telegram.Chat{ID: 300}})
	reply, _ := b.start(ctx, commands.Request{Chat: telegram.Chat{ID: 400}})
	if b.people.IsActive("400") || !strings.Contains(reply.Text, "lleno") {
		t.Fatalf("the cap was not kept: %q", reply.Text)
	}
}

// The owner exists before writing, so the name arrives with the first /start.
func TestStartKeepsTheNameUpToDate(t *testing.T) {
	b := newBot(t)
	_, _ = b.start(context.Background(), commands.Request{Chat: telegram.Chat{ID: 100, FirstName: "Jorge"}})
	if user, _ := b.people.Get(ownerChat); user.Name != "Jorge" {
		t.Fatalf("the owner is still called %q", user.Name)
	}
}

func TestAPastedAddressBecomesASearch(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()

	reply, err := b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 100}, Args: "mira " + motos + " la moto"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply.Text, "Guardada") || !strings.Contains(reply.Text, "toda España") {
		t.Fatalf("the answer was %q", reply.Text)
	}
	user, _ := b.people.Get(ownerChat)
	if len(user.Searches) != 1 || user.Searches[0].Name != "mira la moto" {
		t.Fatalf("stored %+v", user.Searches)
	}
}

func TestAWrittenSearchIsSaved(t *testing.T) {
	b := newBot(t)
	reply, err := b.onText(context.Background(), commands.Request{Chat: telegram.Chat{ID: 100}, Args: "bici 100-300"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply.Text, "Guardada") || !strings.Contains(reply.Text, "de 100 a 300") {
		t.Fatalf("the answer was %q", reply.Text)
	}
	user, _ := b.people.Get(ownerChat)
	if len(user.Searches) != 1 || user.Searches[0].Name != "bici" {
		t.Fatalf("stored %+v", user.Searches)
	}
}

func TestSmallTalkIsNoSearch(t *testing.T) {
	b := newBot(t)
	for _, text := range []string{"hola", "Gracias!!", "jajaja", "👍", "buenas noches"} {
		reply, _ := b.onText(context.Background(), commands.Request{Chat: telegram.Chat{ID: 100}, Args: text})
		if strings.Contains(reply.Text, "Guardada") || reply.Keys != nil {
			t.Errorf("%q was taken as a search: %q", text, reply.Text)
		}
	}
	for _, text := range []string{"bici", "ps5", "no frost"} {
		if smallTalk(text) {
			t.Errorf("%q was taken as small talk", text)
		}
	}
}

// The narrowed search gets a new id, so its first round stays silent.
func TestALocationNarrowsTheLatestSearch(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	owner := telegram.Chat{ID: 100}
	_, _ = addSearch(ctx, b.cfg, b.people, ownerChat, "kallax", "")
	_, _ = addSearch(ctx, b.cfg, b.people, ownerChat, "bici a 10 km", "")
	before, _ := b.people.Get(ownerChat)

	reply, err := b.onText(ctx, commands.Request{Chat: owner, Location: &telegram.Location{Latitude: 41.38, Longitude: 2.17}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply.Text, "hasta 10 km") {
		t.Fatalf("the answer was %q", reply.Text)
	}
	after, _ := b.people.Get(ownerChat)
	if after.Searches[0] != before.Searches[0] {
		t.Errorf("the older search changed: %+v", after.Searches[0])
	}
	bici := after.Searches[1]
	if bici.ID == before.Searches[1].ID || wallapop.RadiusKm(bici.Values()) != "10" {
		t.Errorf("the latest search was not narrowed afresh: %+v", bici)
	}
}

func TestNobodyTouchesAnotherChatsSearch(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	_, _ = b.people.Request(friendChat, "Ana", true, time.Now())
	search, err := addSearch(context.Background(), b.cfg, b.people, ownerChat, motos, "")
	if err != nil {
		t.Fatal(err)
	}

	for _, data := range []string{buttonToggle, buttonMute, buttonDelete} {
		if _, _, err := b.onButton(ctx, friendChat, data+search.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, err := b.people.Search(ownerChat, search.ID)
	if err != nil || got.Muted {
		t.Fatalf("another chat reached the owner's search: %+v, %v", got, err)
	}
}

func TestDeletingAsksFirst(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	search, _ := addSearch(context.Background(), b.cfg, b.people, ownerChat, motos, "Motos")

	_, keys, _ := b.onButton(ctx, ownerChat, buttonAskDelete+search.ID)
	if _, err := b.people.Search(ownerChat, search.ID); err != nil {
		t.Fatal("the bin deleted without asking")
	}
	if keys == nil || len(keys.Rows) != 1 || keys.Rows[0][0].Data != buttonDelete+search.ID {
		t.Fatalf("the question was drawn as %+v", keys)
	}

	_, _, _ = b.onButton(ctx, ownerChat, buttonDelete+search.ID)
	if _, err := b.people.Search(ownerChat, search.ID); err == nil {
		t.Fatal("the search survived its confirmed deletion")
	}
}

func TestLeavingRemovesEverything(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	_, _ = b.people.Request(friendChat, "Ana", true, time.Now())
	_, _ = addSearch(context.Background(), b.cfg, b.people, friendChat, motos, "")

	if _, _, err := b.onButton(ctx, friendChat, buttonLeave); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.people.Get(friendChat); ok {
		t.Fatal("the chat is still there after leaving")
	}
	if _, err := users.Load(b.cfg.DataDir); err != nil {
		t.Fatal(err)
	}
}

func TestTheNameGoesAroundTheAddress(t *testing.T) {
	b := newBot(t)
	coches := "https://es.wallapop.com/search?category_id=100&brand=Citroen&order_by=closest"
	for _, cmd := range b.commands(&commands.Listener{}) {
		if cmd.Name != "nueva" {
			continue
		}
		if _, err := cmd.Run(context.Background(), commands.Request{Chat: telegram.Chat{ID: 100}, Args: "coches top " + coches}); err != nil {
			t.Fatal(err)
		}
	}
	user, _ := b.people.Get(ownerChat)
	if len(user.Searches) != 1 || user.Searches[0].Name != "coches top" {
		t.Fatalf("stored %+v", user.Searches)
	}
	if got := user.Searches[0].Values().Get("order_by"); got != "newest" {
		t.Errorf("order_by = %q", got)
	}
}

func TestThePencilRenames(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	me := commands.Request{Chat: telegram.Chat{ID: 100}}
	search, _ := addSearch(context.Background(), b.cfg, b.people, ownerChat, motos, "Motos")

	if _, _, err := b.onButton(ctx, ownerChat, buttonRename+search.ID); err != nil {
		t.Fatal(err)
	}
	me.Args = "  las   motos  "
	if _, err := b.onText(ctx, me); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.people.Search(ownerChat, search.ID); got.Name != "las motos" {
		t.Fatalf("the search is called %q", got.Name)
	}

	me.Args = "otra cosa"
	_, _ = b.onText(ctx, me)
	if got, _ := b.people.Search(ownerChat, search.ID); got.Name != "las motos" {
		t.Fatalf("a second message renamed it again to %q", got.Name)
	}
}

func TestAnAddressIsNotAName(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	search, _ := addSearch(context.Background(), b.cfg, b.people, ownerChat, motos, "Motos")
	_, _, _ = b.onButton(ctx, ownerChat, buttonRename+search.ID)

	_, err := b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 100},
		Args: "https://es.wallapop.com/search?keywords=kallax"})
	if err != nil {
		t.Fatal(err)
	}
	user, _ := b.people.Get(ownerChat)
	if len(user.Searches) != 2 || user.Searches[0].Name != "Motos" {
		t.Fatalf("searches are %+v", user.Searches)
	}
}

func TestAForgedPencilRenamesNothing(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	_, _ = b.people.Request(friendChat, "Ana", true, time.Now())
	search, _ := addSearch(context.Background(), b.cfg, b.people, ownerChat, motos, "Motos")

	_, _, _ = b.onButton(ctx, friendChat, buttonRename+search.ID)
	_, _ = b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 200}, Args: "mia"})
	if got, _ := b.people.Search(ownerChat, search.ID); got.Name != "Motos" {
		t.Fatalf("another chat renamed the search to %q", got.Name)
	}
}

func fakeSearch(t *testing.T, b *botState) func() []string {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Query().Get("keywords"))
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"section": map[string]any{
			"payload": map[string]any{"items": []any{}}}}})
	}))
	t.Cleanup(srv.Close)
	b.cfg.BaseURL = srv.URL
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), asked...)
	}
}

// A picked search is read even when silenced; "Todas" skips silenced ones, like a round.
func TestCheckReadsTheSearchPicked(t *testing.T) {
	b := newBot(t)
	asked := fakeSearch(t, b)
	ctx := context.Background()
	kallax, _ := addSearch(context.Background(), b.cfg, b.people, ownerChat, "https://es.wallapop.com/search?keywords=kallax", "")
	_, _ = addSearch(context.Background(), b.cfg, b.people, ownerChat, "https://es.wallapop.com/search?keywords=bici", "")
	_, _ = b.people.SetMuted(ownerChat, kallax.ID, true)

	_, keys, err := b.onButton(ctx, ownerChat, buttonCheck+kallax.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := asked(); len(got) != 1 || got[0] != "kallax" {
		t.Fatalf("asked %v, expected kallax alone", got)
	}
	if keys == nil || !strings.Contains(keys.Rows[0][0].Text, "kallax: 0 mirados") {
		t.Fatalf("the receipt was %+v", keys)
	}

	_, _, _ = b.onButton(ctx, ownerChat, buttonCheck)
	if got := asked(); len(got) != 2 || got[1] != "bici" {
		t.Fatalf("asked %v, expected bici after kallax", got)
	}
}

func TestCheckOffersEverySearchAndAll(t *testing.T) {
	b := newBot(t)
	_, _ = addSearch(context.Background(), b.cfg, b.people, ownerChat, "https://es.wallapop.com/search?keywords=kallax", "")
	_, _ = addSearch(context.Background(), b.cfg, b.people, ownerChat, "https://es.wallapop.com/search?keywords=bici", "")
	user, _ := b.people.Get(ownerChat)
	keys := checkKeys(user)
	if len(keys.Rows) != 3 || keys.Rows[2][0].Data != buttonCheck {
		t.Fatalf("the choice was drawn as %+v", keys.Rows)
	}
}

func TestTheSearchesSayWhenTheyWereLastRead(t *testing.T) {
	user := users.User{Searches: []users.Search{{ID: "a", Name: "kallax"}}}
	now := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)

	if text := searchesText(user, watch.Result{}, now); strings.Contains(text, "Última revisión") {
		t.Fatalf("a bot that never ran claims a round: %q", text)
	}
	last := watch.Result{StartedAt: now.Add(-5 * time.Minute), Duration: time.Minute}
	if text := searchesText(user, last, now); !strings.Contains(text, "hace 4 min") {
		t.Fatalf("the last round is not told: %q", text)
	}
	last.Failures = []watch.Failure{{Search: "kallax", Error: "403"}}
	if text := searchesText(user, last, now); !strings.Contains(text, "con errores") {
		t.Fatalf("a failed round looks clean: %q", text)
	}
}

func TestTheSignatureLinksTheBotTheRepoAndTheAuthor(t *testing.T) {
	want := `<a href="https://t.me/WuallaBot">wallabot</a> <a href="https://github.com/PlatanosVerdes/wallabot">v2026.10.18.1</a> · hecho por <a href="https://github.com/PlatanosVerdes">@PlatanosVerdes</a>`
	if got := signature("v2026.10.18.1"); got != want {
		t.Errorf("got %s", got)
	}
}

func pressOn(keys *telegram.Keyboard, data string) commands.Press {
	return commands.Press{Chat: ownerChat, Data: data, Message: &telegram.Message{MessageID: 7, ReplyMarkup: keys}}
}

func spamListing() wallapop.SearchItem {
	item := wallapop.SearchItem{ID: "e65q452qgp6o", UserID: "xzo8d9lo5769", Title: "Escape Mivv", WebSlug: "escape-mivv-1"}
	item.Images = make([]wallapop.Image, 3)
	for i := range item.Images {
		item.Images[i].URLs.Big = fmt.Sprintf("https://cdn/%d.jpg", i)
	}
	return item
}

func TestASellerIsSilencedForAWhile(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	item := spamListing()
	keys := listingKeys(watch.Search{ID: "s1", Name: "escape xsr 900"}, item)
	if len(keys.Rows) != 2 || keys.Rows[1][0].Text != "📷 3 fotos" || !sellerButton(keys.Rows[1][1]) {
		t.Fatalf("the listing has %+v", keys.Rows)
	}

	_, asked, _ := b.onPress(ctx, pressOn(keys, buttonAskSeller+item.UserID))
	if asked.Rows[0][0].URL != item.URL() || len(asked.Rows) != 3 {
		t.Fatalf("the choice lost the other buttons: %+v", asked.Rows)
	}
	if last := asked.Rows[2]; last[0].Data != buttonAlbum+item.ID || last[1].Data != buttonKeepSeller+item.UserID {
		t.Fatalf("the photos did not stay next to Cancelar: %+v", last)
	}

	_, back, _ := b.onPress(ctx, pressOn(asked, buttonKeepSeller+item.UserID))
	if len(back.Rows) != 2 || back.Rows[1][0].Data != buttonAlbum+item.ID || back.Rows[1][1].Data != buttonAskSeller+item.UserID {
		t.Fatalf("cancel did not bring the buttons back: %+v", back.Rows)
	}
	if user, _ := b.people.Get(ownerChat); user.MutedSellerCount(time.Now()) != 0 {
		t.Fatal("cancel muted the seller")
	}

	_, done, _ := b.onPress(ctx, pressOn(asked, buttonMuteSeller+"w"+item.UserID))
	if len(done.Rows) != 2 || done.Rows[1][0].Data != buttonAlbum+item.ID || !strings.Contains(done.Rows[1][1].Text, "1 semana") {
		t.Fatalf("the silence was not shown: %+v", done.Rows)
	}
	user, _ := b.people.Get(ownerChat)
	if !user.SellerMuted(item.UserID, time.Now().Add(6*24*time.Hour)) || user.SellerMuted(item.UserID, time.Now().Add(8*24*time.Hour)) {
		t.Fatalf("muted %v", user.MutedSellers)
	}

	if keys := searchKeys(user, "WuallaBot"); !strings.Contains(keys.Rows[len(keys.Rows)-1][0].Text, "1 vendedor") {
		t.Fatalf("/busquedas does not offer to undo it: %+v", keys.Rows)
	}
	_, _, _ = b.onPress(ctx, commands.Press{Chat: ownerChat, Data: buttonUnmuteSellers})
	if user, _ := b.people.Get(ownerChat); user.MutedSellerCount(time.Now()) != 0 {
		t.Fatalf("still muted %v", user.MutedSellers)
	}
}

// The arrows of listings sent before the album send the album too.
func TestThePhotosArriveAsOneAlbum(t *testing.T) {
	b := newBot(t)
	got := make(chan url.Values, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if strings.HasSuffix(r.URL.Path, "/sendMediaGroup") {
			got <- r.PostForm
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	b.bot = telegram.New("token", ownerChat)
	b.bot.APIURL = srv.URL + "/bot"

	item := spamListing()
	seen, _ := watch.LoadSeen(userDir(b.cfg, ownerChat))
	seen.Add(item, nil, "escape", time.Now())
	seen.MarkSent(item, "s1", time.Now())
	_ = os.MkdirAll(userDir(b.cfg, ownerChat), 0o755)
	if err := seen.Save(); err != nil {
		t.Fatal(err)
	}

	keys := listingKeys(watch.Search{ID: "s1", Name: "escape"}, item)
	for _, data := range []string{keys.Rows[1][0].Data, buttonPhoto + item.ID + ":1"} {
		notice, _, err := b.onPress(context.Background(), pressOn(keys, data))
		if err != nil || !strings.Contains(notice, "3 fotos") {
			t.Fatalf("%s answered %q, %v", data, notice, err)
		}
		select {
		case form := <-got:
			var media []struct{ Media string }
			_ = json.Unmarshal([]byte(form.Get("media")), &media)
			if len(media) != 3 || media[2].Media != "https://cdn/2.jpg" || !strings.Contains(form.Get("reply_parameters"), `"message_id":7`) {
				t.Fatalf("%s sent %v", data, form)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s sent no album", data)
		}
	}
}

func TestTheListShowsWhatASearchSent(t *testing.T) {
	now := time.Now()
	search := users.Search{ID: "s1", Name: "escape <xsr>"}
	var sent []watch.Record
	for i := range sentShown + 2 {
		sent = append(sent, watch.Record{Title: fmt.Sprintf("Escape %d", i), Price: 269, City: "Sabadell",
			URL: "https://es.wallapop.com/item/x", Sent: now.Add(-time.Duration(i) * time.Hour)})
	}
	text, any := sentText(search, sent, now)
	if !any || !strings.Contains(text, "escape &lt;xsr&gt;") || !strings.Contains(text, "15 de 17") {
		t.Fatalf("the list was %q", text)
	}
	if !strings.Contains(text, `<a href="https://es.wallapop.com/item/x">Escape 0</a>`) || strings.Contains(text, "Escape 16") {
		t.Fatalf("the list was %q", text)
	}
	if _, any := sentText(search, nil, now); any {
		t.Fatal("an empty list was offered")
	}
}

func TestHeldListingsWaitForAYes(t *testing.T) {
	for _, answer := range []string{buttonSendHeld, buttonDropHeld} {
		b := newBot(t)
		ctx := context.Background()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		t.Cleanup(srv.Close)
		b.bot = telegram.New("token", ownerChat)
		b.bot.APIURL = srv.URL + "/bot"
		b.cfg.BaseURL = srv.URL
		_, _ = b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 100}, Args: "escape xsr 900"})
		user, _ := b.people.Get(ownerChat)
		search := user.Searches[0]

		item := spamListing()
		_ = os.MkdirAll(userDir(b.cfg, ownerChat), 0o755)
		seen, _ := watch.LoadSeen(userDir(b.cfg, ownerChat))
		seen.Add(item, nil, search.Name, time.Now())
		seen.Hold(item, search.ID)
		if err := seen.Save(); err != nil {
			t.Fatal(err)
		}

		_, keys, err := b.onButton(ctx, ownerChat, answer)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{buttonSendHeld: "1 enviado", buttonDropHeld: "no te los mando"}[answer]
		if !strings.Contains(keys.Rows[0][0].Text, want) {
			t.Fatalf("%s left %+v", answer, keys.Rows)
		}
		seen, _ = watch.LoadSeen(userDir(b.cfg, ownerChat))
		if queue := seen.Queue(map[string]bool{search.ID: true}); len(queue) != 0 {
			t.Fatalf("%s kept %d in the queue", answer, len(queue))
		}
		if sent := seen.SentBy(search.ID); (answer == buttonSendHeld) != (len(sent) == 1) {
			t.Fatalf("%s sent %d", answer, len(sent))
		}
	}
}

func TestTheMenuCountsAndRunsTheCommands(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	var sent []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		sent = append(sent, r.PostForm)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	b.bot = telegram.New("token", ownerChat)
	b.bot.APIURL = srv.URL + "/bot"

	_, _ = b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 100}, Args: "bici 100-300"})
	_, _ = b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 100}, Args: "kallax"})
	user, _ := b.people.Get(ownerChat)
	_, _ = b.people.SetMuted(ownerChat, user.Searches[1].ID, true)
	_ = b.people.MuteSeller(ownerChat, "xzo8d9lo5769", time.Now().Add(24*time.Hour), time.Now())

	menu := b.menu(ownerChat)
	for _, want := range []string{"1 búsqueda activa", "🔕 1 silenciada", "🤫 1 vendedor silenciado"} {
		if !strings.Contains(menu.Text, want) {
			t.Fatalf("the menu says %q, missing %q", menu.Text, want)
		}
	}
	if strings.Contains(menu.Text, "·") || len(menu.Keys.Rows) != 3 {
		t.Fatalf("the menu is %q with %+v", menu.Text, menu.Keys.Rows)
	}

	if _, _, err := b.onButton(ctx, ownerChat, buttonMenu+"busquedas"); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || !strings.Contains(sent[0].Get("text"), "Tus búsquedas") {
		t.Fatalf("📋 sent %v", sent)
	}
}

func TestSilencedSellersAreListedByWhatTheySell(t *testing.T) {
	b := newBot(t)
	now := time.Now()
	if reply := b.sellers(ownerChat, now); !strings.Contains(reply.Text, "No tienes") {
		t.Fatalf("with none it said %q", reply.Text)
	}

	item := spamListing()
	_ = os.MkdirAll(userDir(b.cfg, ownerChat), 0o755)
	seen, _ := watch.LoadSeen(userDir(b.cfg, ownerChat))
	seen.Add(item, nil, "escape", now)
	_ = seen.Save()
	_ = b.people.MuteSeller(ownerChat, item.UserID, now.Add(30*time.Hour), now)
	_ = b.people.MuteSeller(ownerChat, "other", time.Time{}, now)

	reply := b.sellers(ownerChat, now)
	if len(reply.Keys.Rows) != 3 || !strings.Contains(reply.Keys.Rows[1][0].Text, "30 h: Escape Mivv") ||
		!strings.Contains(reply.Keys.Rows[0][0].Text, "siempre: Vendedor other") {
		t.Fatalf("the list is %+v", reply.Keys.Rows)
	}

	ctx := context.Background()
	notice, on, _ := b.onPress(ctx, pressOn(reply.Keys, buttonUnmuteSeller+item.UserID))
	if len(on.Rows) != 3 || !strings.Contains(on.Rows[1][0].Text, "Avisando: Escape Mivv") || !strings.Contains(notice, "Vuelvo") {
		t.Fatalf("after the unmute %q %+v", notice, on.Rows)
	}
	if user, _ := b.people.Get(ownerChat); user.SellerMuted(item.UserID, now) {
		t.Fatal("still muted")
	}

	// Pressed again, the switch puts back the silence it had.
	notice, off, _ := b.onPress(ctx, pressOn(on, on.Rows[1][0].Data))
	user, _ := b.people.Get(ownerChat)
	if !user.SellerMuted(item.UserID, now.Add(29*time.Hour)) || user.SellerMuted(item.UserID, now.Add(31*time.Hour)) {
		t.Fatalf("muted %v", user.MutedSellers)
	}
	if !strings.Contains(off.Rows[1][0].Text, "🤫") || !strings.Contains(notice, "Silenciado hasta") {
		t.Fatalf("after the remute %q %+v", notice, off.Rows)
	}

	_, all, _ := b.onPress(ctx, pressOn(off, buttonUnmuteSellers))
	if len(all.Rows) != 2 || !strings.Contains(all.Rows[0][0].Text, "Avisando") || !strings.Contains(all.Rows[1][0].Text, "Avisando") {
		t.Fatalf("after Quitar todos %+v", all.Rows)
	}
	if !strings.HasSuffix(all.Rows[0][0].Data, ":0") {
		t.Fatalf("the silence for good was not kept to put back: %s", all.Rows[0][0].Data)
	}
}

func TestUntilSaysTheDay(t *testing.T) {
	now := time.Date(2026, 12, 15, 16, 0, 0, 0, time.Local)
	for until, want := range map[time.Time]string{
		{}:                       "para siempre",
		now.Add(2 * time.Hour):   "hasta las 18:00",
		now.Add(22 * time.Hour):  "hasta mañana a las 14:00",
		now.Add(170 * time.Hour): "hasta el 22/12 a las 18:00",
	} {
		if got := untilText(until, now); got != want {
			t.Errorf("%v: %q, want %q", until, got, want)
		}
	}
}

// The name gets a row of its own, so a long one is not cut to three letters.
func TestEachSearchHasItsNameOnARow(t *testing.T) {
	b := newBot(t)
	_, _ = b.onText(context.Background(), commands.Request{Chat: telegram.Chat{ID: 100}, Args: "mitsubishi outlander turbo 2004"})
	user, _ := b.people.Get(ownerChat)
	keys := searchKeys(user, "WuallaBot")
	if len(keys.Rows) != 2 || keys.Rows[0][0].Text != "🔎 mitsubishi outlander turbo 2004" || keys.Rows[0][0].URL == "" {
		t.Fatalf("the name row is %+v", keys.Rows)
	}
	if row := keys.Rows[1]; len(row) != 5 || row[0].Data != buttonToggle+user.Searches[0].ID || row[2].Text != "📤" {
		t.Fatalf("the action row is %+v", row)
	}
}

func TestASharedSearchIsCopiedByWhoeverOpensTheLink(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	_, _ = b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 100}, Args: "escape xsr 900 hasta 1000"})
	owner, _ := b.people.Get(ownerChat)
	search := owner.Searches[0]

	share, err := url.Parse(searchKeys(owner, "WuallaBot").Rows[1][2].URL)
	if err != nil || share.Host != "t.me" || share.Path != "/share/url" ||
		share.Query().Get("url") != "https://t.me/WuallaBot?start=s_"+search.ID {
		t.Fatalf("the share link is %v", share)
	}
	if strings.Contains(share.RawQuery, "+") || !strings.Contains(share.Query().Get("text"), "«escape xsr 900»") {
		t.Fatalf("the share text is %q", share.RawQuery)
	}

	// A stranger joins through the link and gets the search, not the owner's other data.
	reply, err := b.start(ctx, commands.Request{Chat: telegram.Chat{ID: 200, FirstName: "Ana"}, Args: "s_" + search.ID})
	if err != nil || !strings.Contains(reply.Text, "compartido") {
		t.Fatalf("the friend got %q, %v", reply.Text, err)
	}
	ana, _ := b.people.Get(friendChat)
	if len(ana.Searches) != 1 || ana.Searches[0].Query != search.Query || ana.Searches[0].ID == search.ID {
		t.Fatalf("the friend has %+v", ana.Searches)
	}

	if _, err := b.start(ctx, commands.Request{Chat: telegram.Chat{ID: 200}, Args: "s_" + search.ID}); err == nil {
		t.Fatal("the same search was added twice")
	}
	reply, _ = b.start(ctx, commands.Request{Chat: telegram.Chat{ID: 200}, Args: "s_gone"})
	if !strings.Contains(reply.Text, "ya no existe") {
		t.Fatalf("a dead link said %q", reply.Text)
	}
}
