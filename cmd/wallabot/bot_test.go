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
	b := &botState{cfg: cfg, people: people, log: log}
	fakes[b] = newFakeTelegram(t, b)
	return b
}

type call struct {
	method string
	form   url.Values
}

// fakeTelegram answers every Bot API call and keeps them, numbering sent messages from 1000.
type fakeTelegram struct {
	mu    sync.Mutex
	calls []call
	next  int64
	// gone is a message id whose edits fail as if it had been deleted.
	gone int64
}

var fakes = map[*botState]*fakeTelegram{}

func newFakeTelegram(t *testing.T, b *botState) *fakeTelegram {
	t.Helper()
	fake := &fakeTelegram{next: 1000}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.calls = append(fake.calls, call{method, r.PostForm})
		if method == "editMessageText" && r.PostForm.Get("message_id") == fmt.Sprint(fake.gone) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Request: message to edit not found"}`))
			return
		}
		fake.next++
		_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, fake.next)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { delete(fakes, b) })
	b.bot = telegram.New("token", ownerChat)
	b.bot.APIURL = srv.URL + "/bot"
	return fake
}

// shown is the text of the last panel sent or edited.
func shown(b *botState) string {
	fake := fakes[b]
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for i := len(fake.calls) - 1; i >= 0; i-- {
		if m := fake.calls[i].method; m == "sendMessage" || m == "editMessageText" {
			return fake.calls[i].form.Get("text")
		}
	}
	return ""
}

func calls(b *botState, method string) []url.Values {
	fake := fakes[b]
	fake.mu.Lock()
	defer fake.mu.Unlock()
	var forms []url.Values
	for _, c := range fake.calls {
		if c.method == method {
			forms = append(forms, c.form)
		}
	}
	return forms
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

	if _, err := b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 100}, Args: "mira " + motos + " la moto"}); err != nil {
		t.Fatal(err)
	}
	if text := shown(b); !strings.Contains(text, "Guardada") || !strings.Contains(text, "toda España") {
		t.Fatalf("the answer was %q", text)
	}
	user, _ := b.people.Get(ownerChat)
	if len(user.Searches) != 1 || user.Searches[0].Name != "mira la moto" {
		t.Fatalf("stored %+v", user.Searches)
	}
}

func TestAWrittenSearchIsSaved(t *testing.T) {
	b := newBot(t)
	if _, err := b.onText(context.Background(), commands.Request{Chat: telegram.Chat{ID: 100}, Args: "bici 100-300"}); err != nil {
		t.Fatal(err)
	}
	if text := shown(b); !strings.Contains(text, "Guardada") || !strings.Contains(text, "de 100 a 300") {
		t.Fatalf("the answer was %q", text)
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
		if user, _ := b.people.Get(ownerChat); len(user.Searches) != 0 || reply.Text == "" {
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

	if _, err := b.onText(ctx, commands.Request{Chat: owner, Location: &telegram.Location{Latitude: 41.38, Longitude: 2.17}}); err != nil {
		t.Fatal(err)
	}
	if text := shown(b); !strings.Contains(text, "a 10 km") {
		t.Fatalf("the answer was %q", text)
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

	_, _, _ = b.onPress(ctx, pressOn(nil, buttonPanel+viewAskDrop+search.ID))
	if _, err := b.people.Search(ownerChat, search.ID); err != nil {
		t.Fatal("the bin deleted without asking")
	}
	edits := calls(b, "editMessageText")
	if len(edits) != 1 || !strings.Contains(edits[0].Get("reply_markup"), buttonPanel+viewDrop+search.ID) {
		t.Fatalf("the question was drawn as %v", edits)
	}

	_, _, _ = b.onPress(ctx, pressOn(nil, buttonPanel+viewDrop+search.ID))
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

	if _, _, err := b.onPress(ctx, pressOn(nil, buttonPanel+viewRename+search.ID)); err != nil {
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

	if _, _, err := b.onPress(ctx, pressOn(nil, buttonPanel+viewRun+kallax.ID)); err != nil {
		t.Fatal(err)
	}
	if got := asked(); len(got) != 1 || got[0] != "kallax" {
		t.Fatalf("asked %v, expected kallax alone", got)
	}
	if text := shown(b); !strings.Contains(text, "kallax: 0 mirados") {
		t.Fatalf("the receipt was %q", text)
	}

	// The legacy button of a message sent before the panel still runs every search.
	_, _, _ = b.onButton(ctx, ownerChat, buttonCheck)
	if got := asked(); len(got) != 2 || got[1] != "bici" {
		t.Fatalf("asked %v, expected bici after kallax", got)
	}
}

func TestCheckOffersEverySearchAndAll(t *testing.T) {
	b := newBot(t)
	_, _ = addSearch(context.Background(), b.cfg, b.people, ownerChat, "https://es.wallapop.com/search?keywords=kallax", "")
	_, _ = addSearch(context.Background(), b.cfg, b.people, ownerChat, "https://es.wallapop.com/search?keywords=bici", "")
	keys := b.checkPanel(ownerChat).keys
	if len(keys.Rows) != 4 || keys.Rows[2][0].Data != buttonPanel+viewRun || keys.Rows[3][0].Data != buttonPanel+viewHome {
		t.Fatalf("the choice was drawn as %+v", keys.Rows)
	}
}

func TestTheListSaysWhenTheLastRoundFailed(t *testing.T) {
	b := newBot(t)
	_, _ = addSearch(context.Background(), b.cfg, b.people, ownerChat, "https://es.wallapop.com/search?keywords=kallax", "")
	if text := b.listPanel(ownerChat, "").text; strings.Contains(text, "errores") {
		t.Fatalf("a bot that never ran claims errors: %q", text)
	}
	failed := watch.Result{StartedAt: time.Now(), Failures: []watch.Failure{{Search: "kallax", Error: "403"}}}
	if err := watch.SaveResult(b.cfg.DataDir, failed); err != nil {
		t.Fatal(err)
	}
	if text := b.listPanel(ownerChat, "").text; !strings.Contains(text, "tuvo errores") {
		t.Fatalf("a failed round looks clean: %q", text)
	}
}

func TestTheSignatureLinksTheBotTheRepoAndTheAuthor(t *testing.T) {
	want := `<a href="https://t.me/WuallaBot">wallabot</a> <a href="https://github.com/PlatanosVerdes/wallabot">v2026.10.18.1</a> - hecho por <a href="https://github.com/PlatanosVerdes">@PlatanosVerdes</a>`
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

// oldListingKeys are the buttons of alerts sent before the single 🔕 Silenciar.
func oldListingKeys(search string, item wallapop.SearchItem) *telegram.Keyboard {
	return &telegram.Keyboard{Rows: [][]telegram.Button{
		{{Text: "🔗 Ver anuncio", URL: item.URL()}, {Text: "🔕 Silenciar búsqueda", Data: buttonMute + search}},
		{{Text: "📷 3 fotos", Data: buttonAlbum + item.ID}, askSeller(item.UserID)},
	}}
}

func TestOneSilenceButtonAsksSearchOrSeller(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	search, _ := addSearch(ctx, b.cfg, b.people, ownerChat, motos, "Motos")
	item := spamListing()
	keys := listingKeys(watch.Search{ID: search.ID, Name: search.Name}, item)
	share, _ := url.Parse(keys.Rows[0][1].URL)
	if len(keys.Rows) != 2 || len(keys.Rows[1]) != 1 || share.Query().Get("url") != item.URL() || strings.Contains(share.RawQuery, "+") {
		t.Fatalf("the listing has %+v", keys.Rows)
	}

	_, open, _ := b.onPress(ctx, pressOn(keys, keys.Rows[1][0].Data))
	if len(open.Rows) != 3 || open.Rows[0][1].URL != keys.Rows[0][1].URL || len(open.Rows[1]) != 2 {
		t.Fatalf("the choice is %+v", open.Rows)
	}
	_, back, _ := b.onPress(ctx, pressOn(open, open.Rows[2][0].Data))
	if len(back.Rows) != 2 || back.Rows[1][0].Data != keys.Rows[1][0].Data {
		t.Fatalf("Cancelar left %+v", back.Rows)
	}

	_, lengths, _ := b.onPress(ctx, pressOn(open, open.Rows[1][1].Data))
	if len(lengths.Rows) != 3 || len(lengths.Rows[1]) != len(silences) {
		t.Fatalf("the lengths are %+v", lengths.Rows)
	}
	_, done, _ := b.onPress(ctx, pressOn(lengths, lengths.Rows[1][1].Data))
	user, _ := b.people.Get(ownerChat)
	if !user.SellerMuted(item.UserID, time.Now().Add(6*24*time.Hour)) || user.SellerMuted(item.UserID, time.Now().Add(8*24*time.Hour)) {
		t.Fatalf("muted %v", user.MutedSellers)
	}
	if len(done.Rows) != 2 || done.Rows[0][0].URL != item.URL() || !strings.Contains(done.Rows[1][0].Text, "1 semana") {
		t.Fatalf("after the seller %+v", done.Rows)
	}

	_, done, _ = b.onPress(ctx, pressOn(open, open.Rows[1][0].Data))
	if got, _ := b.people.Search(ownerChat, search.ID); !got.Muted || len(done.Rows) != 2 || !strings.Contains(done.Rows[1][0].Text, "Motos silenciada") {
		t.Fatalf("after the search %+v %+v", got, done.Rows)
	}
}

func TestASellerIsSilencedForAWhile(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	item := spamListing()
	keys := oldListingKeys("s1", item)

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

	if keys := b.listPanel(ownerChat, "").keys; !strings.Contains(keys.Rows[len(keys.Rows)-2][0].Text, "silenciados (1)") {
		t.Fatalf("the list does not lead to the sellers: %+v", keys.Rows)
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

	keys := oldListingKeys("s1", item)
	for _, data := range []string{buttonAlbum + item.ID, buttonPhoto + item.ID + ":1"} {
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
		want := map[string]string{buttonSendHeld: "te los mando", buttonDropHeld: "no te los mando"}[answer]
		if !strings.Contains(keys.Rows[0][0].Text, want) {
			t.Fatalf("%s left %+v", answer, keys.Rows)
		}
		b.work.Wait()
		seen, _ = watch.LoadSeen(userDir(b.cfg, ownerChat))
		if queue := seen.Queue(map[string]bool{search.ID: true}); len(queue) != 0 {
			t.Fatalf("%s kept %d in the queue", answer, len(queue))
		}
		if sent := seen.SentBy(search.ID); (answer == buttonSendHeld) != (len(sent) == 1) {
			t.Fatalf("%s sent %d", answer, len(sent))
		}
	}
}

func TestTheMenuCountsTheActiveSearches(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	if text := b.homePanel(ownerChat, "").text; !strings.Contains(text, "Aún no tienes") {
		t.Fatalf("an empty menu says %q", text)
	}
	_, _ = b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 100}, Args: "bici 100-300"})
	if text := b.homePanel(ownerChat, "").text; !strings.Contains(text, "1 búsqueda activa") {
		t.Fatalf("the menu says %q", text)
	}
	_, _ = b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 100}, Args: "kallax"})
	user, _ := b.people.Get(ownerChat)
	_, _ = b.people.SetMuted(ownerChat, user.Searches[1].ID, true)
	home := b.homePanel(ownerChat, "")
	if !strings.Contains(home.text, "1 de 2 búsquedas activas") || len(home.keys.Rows) != 3 {
		t.Fatalf("the menu is %q with %+v", home.text, home.keys.Rows)
	}
}

// Browsing edits the one panel; a command deletes it and the command, and sends it again below.
func TestThePanelIsOneMessage(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	search, _ := addSearch(ctx, b.cfg, b.people, ownerChat, motos, "Motos")
	run := func(name string, message int64) {
		for _, cmd := range b.commands(&commands.Listener{}) {
			if cmd.Name == name {
				if _, err := cmd.Run(ctx, commands.Request{Chat: telegram.Chat{ID: 100}, MessageID: message}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	run("menu", 50)
	user, _ := b.people.Get(ownerChat)
	first := user.Panel
	if first == 0 || len(calls(b, "sendMessage")) != 1 || len(calls(b, "deleteMessage")) != 1 {
		t.Fatalf("/menu sent %d, deleted %d, panel %d", len(calls(b, "sendMessage")), len(calls(b, "deleteMessage")), first)
	}

	press := func(view string) {
		user, _ := b.people.Get(ownerChat)
		if _, _, err := b.onPress(ctx, commands.Press{Chat: ownerChat, Data: buttonPanel + view,
			Message: &telegram.Message{MessageID: user.Panel}}); err != nil {
			t.Fatal(err)
		}
	}
	press(viewList)
	press(viewSearch + search.ID)
	press(viewSent + search.ID)
	press(viewSearch + search.ID)
	edits := calls(b, "editMessageText")
	if len(edits) != 4 || len(calls(b, "sendMessage")) != 1 {
		t.Fatalf("browsing edited %d and sent %d", len(edits), len(calls(b, "sendMessage")))
	}
	for _, edit := range edits {
		if edit.Get("message_id") != fmt.Sprint(first) {
			t.Fatalf("an edit went to message %s", edit.Get("message_id"))
		}
	}
	if !strings.Contains(shown(b), "<b>Motos</b>") || !strings.Contains(shown(b), "toda España") {
		t.Fatalf("the search panel says %q", shown(b))
	}

	run("busquedas", 51)
	deleted := calls(b, "deleteMessage")
	if len(deleted) != 3 || deleted[1].Get("message_id") != "51" || deleted[2].Get("message_id") != fmt.Sprint(first) {
		t.Fatalf("deleted %v", deleted)
	}
	if user, _ := b.people.Get(ownerChat); user.Panel == first {
		t.Fatal("the panel id was not replaced")
	}

	// A panel Telegram no longer edits is sent again instead.
	user, _ = b.people.Get(ownerChat)
	fakes[b].gone = user.Panel
	press(viewHome)
	if after, _ := b.people.Get(ownerChat); after.Panel == user.Panel || len(calls(b, "sendMessage")) != 3 {
		t.Fatalf("a gone panel was not replaced: %d", after.Panel)
	}
}

func TestOldButtonsOpenThePanel(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	search, _ := addSearch(ctx, b.cfg, b.people, ownerChat, motos, "Motos")
	_, _, _ = b.onPress(ctx, pressOn(nil, buttonMenu+"busquedas"))
	if !strings.Contains(shown(b), "Tus búsquedas") {
		t.Fatalf("📋 showed %q", shown(b))
	}
	_, _, _ = b.onPress(ctx, pressOn(nil, buttonToggle+search.ID))
	edits := calls(b, "editMessageText")
	if got, _ := b.people.Search(ownerChat, search.ID); !got.Muted || !strings.Contains(edits[len(edits)-1].Get("reply_markup"), "🔔 Activar") {
		t.Fatalf("the old bell left %+v showing %v", got, edits[len(edits)-1])
	}
}

func TestSilencedSellersAreListedByWhatTheySell(t *testing.T) {
	b := newBot(t)
	now := time.Now()
	if p := b.sellersPanel(ownerChat, now); !strings.Contains(p.text, "No tienes") {
		t.Fatalf("with none it said %q", p.text)
	}

	item := spamListing()
	_ = os.MkdirAll(userDir(b.cfg, ownerChat), 0o755)
	seen, _ := watch.LoadSeen(userDir(b.cfg, ownerChat))
	seen.Add(item, nil, "escape", now)
	_ = seen.Save()
	_ = b.people.MuteSeller(ownerChat, item.UserID, now.Add(30*time.Hour), now)
	_ = b.people.MuteSeller(ownerChat, "other", time.Time{}, now)

	list := b.sellersPanel(ownerChat, now).keys
	if len(list.Rows) != 4 || !strings.Contains(list.Rows[1][0].Text, "30 h: Escape Mivv") ||
		!strings.Contains(list.Rows[0][0].Text, "♾️: Vendedor other") || list.Rows[3][0].Data != buttonPanel+viewHome {
		t.Fatalf("the list is %+v", list.Rows)
	}

	ctx := context.Background()
	notice, on, _ := b.onPress(ctx, pressOn(list, buttonUnmuteSeller+item.UserID))
	if len(on.Rows) != 4 || !strings.Contains(on.Rows[1][0].Text, "Avisando: Escape Mivv") || !strings.Contains(notice, "Vuelvo") {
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
	if strings.Contains(off.Rows[1][0].Text, "Avisando") || !strings.Contains(notice, "Silenciado hasta") {
		t.Fatalf("after the remute %q %+v", notice, off.Rows)
	}

	_, all, _ := b.onPress(ctx, pressOn(off, buttonUnmuteSellers))
	if len(all.Rows) != 3 || all.Rows[2][0].Data != buttonPanel+viewHome || !strings.Contains(all.Rows[0][0].Text, "Avisando") || !strings.Contains(all.Rows[1][0].Text, "Avisando") {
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
	keys := b.listPanel(ownerChat, "").keys
	if len(keys.Rows) != 2 || keys.Rows[0][0].Text != "🔎 mitsubishi outlander turbo 2004" ||
		keys.Rows[0][0].Data != buttonPanel+viewSearch+user.Searches[0].ID {
		t.Fatalf("the list is %+v", keys.Rows)
	}
}

func TestASharedSearchIsCopiedByWhoeverOpensTheLink(t *testing.T) {
	b := newBot(t)
	ctx := context.Background()
	_, _ = b.onText(ctx, commands.Request{Chat: telegram.Chat{ID: 100}, Args: "escape xsr 900 hasta 1000"})
	owner, _ := b.people.Get(ownerChat)
	search := owner.Searches[0]

	b.cfg.BotName = "WuallaBot"
	share, err := url.Parse(b.searchPanel(ownerChat, search.ID, "").keys.Rows[1][1].URL)
	if err != nil || share.Host != "t.me" || share.Path != "/share/url" ||
		share.Query().Get("url") != "https://t.me/WuallaBot?start=s_"+search.ID {
		t.Fatalf("the share link is %v", share)
	}
	if strings.Contains(share.RawQuery, "+") || !strings.Contains(share.Query().Get("text"), "«escape xsr 900»") {
		t.Fatalf("the share text is %q", share.RawQuery)
	}

	// A stranger joins through the link and gets the search, not the owner's other data.
	if _, err := b.start(ctx, commands.Request{Chat: telegram.Chat{ID: 200, FirstName: "Ana"}, Args: "s_" + search.ID}); err != nil || !strings.Contains(shown(b), "compartido") {
		t.Fatalf("the friend got %q, %v", shown(b), err)
	}
	ana, _ := b.people.Get(friendChat)
	if len(ana.Searches) != 1 || ana.Searches[0].Query != search.Query || ana.Searches[0].ID == search.ID {
		t.Fatalf("the friend has %+v", ana.Searches)
	}

	_, _ = b.start(ctx, commands.Request{Chat: telegram.Chat{ID: 200}, Args: "s_" + search.ID})
	if ana, _ := b.people.Get(friendChat); len(ana.Searches) != 1 || !strings.Contains(shown(b), "Ya tienes esa búsqueda") {
		t.Fatalf("opening the link twice gave %d searches and %q", len(ana.Searches), shown(b))
	}
	_, _ = b.start(ctx, commands.Request{Chat: telegram.Chat{ID: 200}, Args: "s_gone"})
	if !strings.Contains(shown(b), "ya no existe") {
		t.Fatalf("a dead link said %q", shown(b))
	}
}
