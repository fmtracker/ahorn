package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/elisiei/ahorn/internal/store"
	"github.com/elisiei/ahorn/internal/store/storetest"
	fmtracker "github.com/fmtracker/libgo"
)

func newTestBot(t *testing.T, ctx context.Context, apiURL string) *Bot {
	t.Helper()
	st := storetest.Open(t)
	api, err := fmtracker.NewClient(apiURL, fmtracker.WithAPIKey("app-1"))
	if err != nil {
		t.Fatal(err)
	}
	b := New(ctx, api, "app-1", st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.site = "" // links are tested on their own, in site_test.go
	return b
}

// rendered is the message JSON with Discord's <> escapes undone, for substring checks.
func rendered(t *testing.T, v any) string {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return strings.NewReplacer("\\u003c", "<", "\\u003e", ">", "\\u0026", "&").Replace(string(body))
}

func redPNG(t *testing.T) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := range 32 {
		for x := range 32 {
			img.Set(x, y, color.RGBA{R: 220, G: 30, B: 40, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCommandsAndRoutes(t *testing.T) {
	b := newTestBot(t, context.Background(), "http://unused")
	b.Register(handler.New())
	body := rendered(t, Commands(true))
	for _, want := range []string{`"name":"fm"`, `"name":"recent"`, `"name":"login"`, `"name":"logout"`, `"type":6`, `"integration_types":[0,1]`, `"contexts":[0,1,2]`} {
		if !strings.Contains(body, want) {
			t.Errorf("commands missing %s", want)
		}
	}
}

func TestMarkdownEscapingAndTruncation(t *testing.T) {
	if got := md("**bold** <@1> [x](y) #tag", 100); got != `\*\*bold\*\* \<@1\> \[x\](y) \#tag` {
		t.Fatalf("md escape = %q", got)
	}
	if got := md("abcdefghij", 5); got != "abcd…" {
		t.Fatalf("md truncate = %q", got)
	}
	if got := md("a\n\nb   c", 10); got != "a b c" {
		t.Fatalf("md whitespace = %q", got)
	}
}

func TestAccentColorAndCache(t *testing.T) {
	c := accentColor(redPNG(t))
	if r, g := c>>16&0xff, c>>8&0xff; r < 200 || g > 50 {
		t.Fatalf("accent of red cover = %06x", c)
	}
	if accentColor([]byte("not an image")) != colorBrand {
		t.Fatal("undecodable cover should fall back to brand color")
	}
}

func TestRenderPlaying(t *testing.T) {
	client := "mpd"
	cv := &cover{Ext: ".png", Data: []byte{1}, Color: 0x123456, Alt: "The Sky by Architects"}
	live := renderPlaying(playing{
		Username: "alice", Target: 42, Live: true, Track: "Seeing Red", Artist: "Architects",
		Album: &fmtracker.Titled{ID: 11, Title: "The Sky"}, At: 1700000000, Client: client, Cover: cv,
	})
	msg := live.create(false)
	if msg.Flags != discord.MessageFlagIsComponentsV2 || len(msg.Files) != 1 || msg.Files[0].Name != "cover.png" {
		t.Fatalf("live message flags=%v files=%v", msg.Flags, msg.Files)
	}
	body := rendered(t, msg)
	for _, want := range []string{
		"alice · now playing", "## Seeing Red", "by **Architects**", "on *The Sky*",
		"started <t:1700000000:R>", "via mpd", "attachment://cover.png", `"accent_color":1193046`,
		`"custom_id":"/fmrecent/42"`, `"parse":[]`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("live card missing %q in %s", want, body)
		}
	}

	last := rendered(t, renderPlaying(playing{Username: "alice", Target: 42, Track: "Stranded", Artist: "Gojira", At: 1700000000}).create(false))
	for _, want := range []string{"alice · last played", "## Stranded", "<t:1700000000:R>"} {
		if !strings.Contains(last, want) {
			t.Errorf("last-played card missing %q", want)
		}
	}
	if strings.Contains(last, "attachment://") || strings.Contains(last, "started") {
		t.Error("last-played card without cover should not reference an attachment or say started")
	}

	empty := rendered(t, renderPlaying(playing{Username: "alice"}).create(false))
	if !strings.Contains(empty, "Nothing played yet") {
		t.Error("empty card missing notice")
	}

	canvas := renderPlaying(playing{
		Username: "alice", Target: 42, Live: true, Track: "Seeing Red", Artist: "Architects",
		At: 1700000000, Client: client, Cover: cv, Canvas: []byte{0x89, 'P', 'N', 'G'},
	}).create(false)
	if len(canvas.Files) != 1 || canvas.Files[0].Name != canvasFile {
		t.Fatalf("canvas files = %v, want only the card", canvas.Files)
	}
	body = rendered(t, canvas)
	for _, want := range []string{"attachment://fm.png", "now playing · started <t:1700000000:R> · via mpd", `"custom_id":"/fmrecent/42"`, `"accent_color":1193046`} {
		if !strings.Contains(body, want) {
			t.Errorf("canvas card missing %q in %s", want, body)
		}
	}
	if strings.Contains(body, "## Seeing Red") || strings.Contains(body, "attachment://cover.png") {
		t.Error("canvas card repeats what the image shows")
	}
}

func TestRenderRecentPaging(t *testing.T) {
	var scrobbles []fmtracker.Scrobble
	long := strings.Repeat("*_[]<>#", 40)
	for i := range recentPageSize {
		scrobbles = append(scrobbles, fmtracker.Scrobble{
			ListenedAt: fmtracker.Timestamp{Time: time.Unix(int64(1700000000-i), 0)}, Artist: fmtracker.Named{Name: long}, Track: fmtracker.Titled{Title: long},
			Album: &fmtracker.Titled{Title: long},
		})
	}
	next := "1700000000000000_9"
	v := renderRecent(recentView{Owner: 1, Target: 2, Username: "alice", Page: 1, Scrobbles: scrobbles, Next: next})
	body := rendered(t, v.update())
	for _, want := range []string{`"custom_id":"/recent/1/2/1/-"`, `"custom_id":"/recent/1/2/2/1700000000000000_9"`, "Refresh", "page 1", `"attachments":[]`} {
		if !strings.Contains(body, want) {
			t.Errorf("recent page missing %s", want)
		}
	}
	var text int
	for _, c := range v.Components[0].(discord.ContainerComponent).Components {
		if td, ok := c.(discord.TextDisplayComponent); ok {
			text += len(td.Content)
		}
	}
	if text > 4000 {
		t.Fatalf("page text = %d characters, over Discord's 4000", text)
	}
	for _, id := range []string{"/recent/1/2/1/-", "/recent/1/2/2/1700000000000000_9"} {
		if len(id) > 100 {
			t.Fatalf("custom id too long: %s", id)
		}
	}

	lastPage := rendered(t, renderRecent(recentView{Owner: 1, Target: 2, Username: "alice", Page: 3, Scrobbles: scrobbles[:1]}).update())
	if !strings.Contains(lastPage, `"custom_id":"/recent/1/2/4/end","disabled":true`) || !strings.Contains(lastPage, "Newest") {
		t.Errorf("last page should disable Older: %s", lastPage)
	}
	if !strings.Contains(rendered(t, renderRecent(recentView{Page: 2}).update()), "That's everything") {
		t.Error("empty older page missing notice")
	}
}

func TestValidCursor(t *testing.T) {
	for c, want := range map[string]bool{"-": true, "1700000000000000_9": true, "": false, "1_": false, "a_1": false, "1/2_3": false} {
		if validCursor(c) != want {
			t.Errorf("validCursor(%q) = %v", c, !want)
		}
	}
}

func TestReaderForAndRevokedToken(t *testing.T) {
	ctx := context.Background()
	// femme knows bob's token but no longer alice's.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/me" && r.Header.Get("Authorization") == "Bearer tok-b" {
			_, _ = w.Write([]byte(`{"username":"bob","is_private":true,"created_at":1}`))
			return
		}
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"missing or invalid token"}}`))
	}))
	defer srv.Close()
	b := newTestBot(t, ctx, srv.URL)
	for _, p := range []store.UpsertLinkParams{
		{DiscordUserID: "1", FmUsername: "alice", AccessToken: "tok-a", Scope: string(loginScope), CreatedAt: 1},
		{DiscordUserID: "2", FmUsername: "bob", AccessToken: "tok-b", Scope: string(loginScope), CreatedAt: 1},
	} {
		if err := b.Store.UpsertLink(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	aliceLink, _ := b.link(ctx, 1)
	bobLink, _ := b.link(ctx, 2)

	if rd := b.readerFor(ctx, 2, bobLink); rd.token != "tok-b" || rd.owner != 2 {
		t.Fatalf("self reader = %+v", rd)
	}
	if rd := b.readerFor(ctx, 1, bobLink); rd.token != "tok-a" || rd.owner != 1 {
		t.Fatalf("other reader = %+v, want alice's token", rd)
	}
	if rd := b.readerFor(ctx, 3, bobLink); rd.token != "" || rd.api != b.API {
		t.Fatalf("unlinked viewer reader = %+v, want the bot's own client", rd)
	}

	notFound := &fmtracker.Error{StatusCode: 404, Code: fmtracker.ErrNotFound}
	// femme reads alice's revoked token as none, so her own profile is "not found": her link goes.
	if c := rendered(t, b.apiFailure(ctx, b.readerFor(ctx, 1, aliceLink), "alice", notFound).create(true)); !strings.Contains(c, "revoked") {
		t.Fatalf("revoked card = %s", c)
	}
	if _, err := b.link(ctx, 1); !errors.Is(err, errNoLink) {
		t.Fatalf("alice after revocation = %v", err)
	}
	// Bob's token is fine, so his missing profile is just private.
	if c := rendered(t, b.apiFailure(ctx, b.readerFor(ctx, 2, bobLink), "bob", notFound).create(true)); !strings.Contains(c, "private") {
		t.Fatalf("404 card = %s", c)
	}
	if _, err := b.link(ctx, 2); err != nil {
		t.Fatalf("bob after a 404 = %v", err)
	}
	limited := &fmtracker.Error{StatusCode: 429, Code: fmtracker.ErrRateLimited, RetryAfter: time.Minute}
	if c := rendered(t, b.apiFailure(ctx, reader{api: b.API}, "bob", limited).create(true)); !strings.Contains(c, "busy") {
		t.Fatalf("429 card = %s", c)
	}
}

// fakeOAuth answers the device flow: pending once, then a token (or the given refusal).
type fakeOAuth struct {
	mu      sync.Mutex
	polls   int
	refuse  string
	revoked []string
}

func (f *fakeOAuth) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/oauth/token":
		f.polls++
		if r.FormValue("client_id") != "app-1" || r.FormValue("device_code") == "" {
			got := r.FormValue("client_id")
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"bad client ` + got + `"}`))
			return
		}
		switch {
		case f.refuse != "":
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"` + f.refuse + `","error_description":""}`))
		case f.polls == 1:
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"authorization_pending","error_description":""}`))
		default:
			_, _ = w.Write([]byte(`{"access_token":"new-tok","token_type":"Bearer","scope":"read:private"}`))
		}
	case "/v1/me":
		_, _ = w.Write([]byte(`{"username":"Alice","is_private":true,"created_at":1}`))
	case "/oauth/revoke":
		f.revoked = append(f.revoked, r.FormValue("token"))
		_, _ = w.Write([]byte(`{}`))
	default:
		http.NotFound(w, r)
	}
}

type editRecorder struct {
	mu    sync.Mutex
	edits []string
}

func (r *editRecorder) edit(t *testing.T) editFunc {
	return func(_ context.Context, u discord.MessageUpdate) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.edits = append(r.edits, rendered(t, u))
		return nil
	}
}

func TestDeviceLoginLinksAndRevokesPreviousToken(t *testing.T) {
	ctx := context.Background()
	fake := &fakeOAuth{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	b := newTestBot(t, ctx, srv.URL)
	if err := b.Store.UpsertLink(ctx, store.UpsertLinkParams{DiscordUserID: "7", FmUsername: "old", AccessToken: "old-tok", CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}

	rec := &editRecorder{}
	b.startLogin(snowflake.ID(7), &fmtracker.DeviceAuth{DeviceCode: "dev", ExpiresIn: 600, Interval: 1}, rec.edit(t))
	b.Wait()

	link, err := b.link(ctx, 7)
	if err != nil || link.AccessToken != "new-tok" || link.FmUsername != "Alice" || link.Scope != "read:private" {
		t.Fatalf("link = %+v, %v", link, err)
	}
	if len(fake.revoked) != 1 || fake.revoked[0] != "old-tok" {
		t.Fatalf("revoked = %v, want the previous token", fake.revoked)
	}
	if fake.polls != 2 {
		t.Fatalf("polls = %d, want 2", fake.polls)
	}
	if len(rec.edits) != 1 || !strings.Contains(rec.edits[0], "Linked to Alice") {
		t.Fatalf("edits = %v", rec.edits)
	}
}

func TestDeviceLoginOutcomes(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ refuse, want string }{
		{"access_denied", "declined"},
		{"expired_token", "Code expired"},
		{"invalid_grant", "Sign-in failed"},
	} {
		t.Run(tc.refuse, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(&fakeOAuth{refuse: tc.refuse})
			defer srv.Close()
			b := newTestBot(t, ctx, srv.URL)
			rec := &editRecorder{}
			b.startLogin(1, &fmtracker.DeviceAuth{DeviceCode: "d", ExpiresIn: 600, Interval: 1}, rec.edit(t))
			b.Wait()
			if len(rec.edits) != 1 || !strings.Contains(rec.edits[0], tc.want) {
				t.Fatalf("edits = %v", rec.edits)
			}
			if _, err := b.Store.GetLink(ctx, "1"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("a refused login must not link")
			}
		})
	}

	t.Run("replaced and shutdown", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(&fakeOAuth{refuse: "authorization_pending"})
		defer srv.Close()
		root, shutdown := context.WithCancel(ctx)
		b := newTestBot(t, root, srv.URL)
		first, second := &editRecorder{}, &editRecorder{}
		b.startLogin(2, &fmtracker.DeviceAuth{DeviceCode: "d", ExpiresIn: 600, Interval: 1}, first.edit(t))
		b.startLogin(2, &fmtracker.DeviceAuth{DeviceCode: "d", ExpiresIn: 600, Interval: 1}, second.edit(t))
		shutdown()
		b.Wait()
		if !strings.Contains(first.edits[0], "Sign-in replaced") {
			t.Fatalf("replaced edits = %v", first.edits)
		}
		if !strings.Contains(second.edits[0], "ahorn restarted") {
			t.Fatalf("shutdown edits = %v", second.edits)
		}
	})
}

func TestRecentPageAndCoverFromAPI(t *testing.T) {
	ctx := context.Background()
	art := redPNG(t)
	var artFetches int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/users/bob/scrobbles":
			if r.Header.Get("Authorization") != "Bearer tok-a" {
				t.Errorf("viewing bob should use alice's token, got %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"scrobbles":[{"id":1,"listened_at":1700000100,"artist":{"id":7,"name":"Architects"},"track":{"id":9,"title":"Seeing Red"},"album":{"id":11,"title":"The Sky"},"source":"native"}],"next":"1700000100000000_1"}`))
		case "/v1/art/albums/11":
			artFetches++
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(art)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	b := newTestBot(t, ctx, srv.URL)
	for _, p := range []store.UpsertLinkParams{
		{DiscordUserID: "1", FmUsername: "alice", AccessToken: "tok-a", CreatedAt: 1},
		{DiscordUserID: "2", FmUsername: "bob", AccessToken: "tok-b", CreatedAt: 1},
	} {
		if err := b.Store.UpsertLink(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	bob, _ := b.link(ctx, 2)
	for range 2 {
		v, ok := b.recentPage(ctx, 1, 2, bob, 1, "")
		if !ok || len(v.Files) != 1 {
			t.Fatalf("recent page ok=%v files=%d", ok, len(v.Files))
		}
		body := rendered(t, v.update())
		if !strings.Contains(body, "**Seeing Red** — Architects") || !strings.Contains(body, `"/recent/1/2/2/1700000100000000_1"`) {
			t.Fatalf("recent page = %s", body)
		}
	}
	if artFetches != 1 {
		t.Fatalf("art fetches = %d, want 1 (cached)", artFetches)
	}
}
