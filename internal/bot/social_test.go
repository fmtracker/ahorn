package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// fakeCatalog is a femme with users, their history and top lists, and a catalog.
type fakeCatalog struct {
	mu      sync.Mutex
	users   map[string]*fakeUser // by token
	revoked map[string]bool
	joined  map[int64]int64 // artist id → the artist femme joined it into
	gone    map[int64]bool  // album and track ids merged away
	calls   map[string]int  // requests by path, with the bucket or kind they asked for
}

func (f *fakeCatalog) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path]
}

type fakeUser struct {
	name       string
	private    bool
	history    []fmtracker.Scrobble // newest first
	top        map[string][]fmtracker.TopItem
	total      int                       // what femme reports as the user's plays
	activity   map[string]map[string]int // bucket kind → key → plays
	noSummary  bool                      // femme cannot answer the summary
	slowTop    time.Duration             // how long each top-list page takes
	broken     bool                      // femme fails every request about this user
	neighbours []fmtracker.Neighbour
	recs       *fmtracker.Recommendations
	taste      *float64 // the similarity femme gives anyone comparing with this user
}

func (f *fakeCatalog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	u := f.users[token]
	if f.revoked[token] {
		u = nil
	}
	write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	q := r.URL.Query()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[strings.TrimSuffix(r.URL.Path+"?"+q.Get("bucket"), "?")]++
	// /v1/users/{name}/...: the user named, hidden like femme does when private and not the caller.
	if len(parts) >= 3 && parts[1] == "users" {
		var target *fakeUser
		for _, cand := range f.users {
			if cand.name == parts[2] {
				target = cand
			}
		}
		if target == nil || target.private && target != u {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no such user"}}`))
			return
		}
		u = target
	}
	switch {
	case r.URL.Path == "/oauth/revoke":
		_ = r.ParseForm()
		f.revoked[r.PostForm.Get("token")] = true
		w.WriteHeader(200)
		_, _ = w.Write([]byte("{}"))
	case u != nil && u.broken && r.URL.Path != "/v1/me":
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":{"code":"server_error","message":"broken"}}`))
	case r.URL.Path == "/v1/me":
		if u == nil {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"missing or invalid token"}}`))
			return
		}
		write(fmtracker.User{Username: u.name, IsPrivate: u.private})
	case r.URL.Path == "/v1/me/neighbours" && u != nil:
		write(u.neighbours)
	case r.URL.Path == "/v1/me/recommendations" && u != nil:
		recs := u.recs
		if recs == nil {
			recs = &fmtracker.Recommendations{Status: fmtracker.RecommendationsNotEnoughData}
		}
		write(recs)
	case len(parts) == 4 && parts[1] == "users" && parts[3] == "similarity":
		write(fmtracker.Similarity{Username: u.name, SharedTaste: u.taste})
	case len(parts) == 3 && parts[1] == "users":
		write(fmtracker.Profile{Username: u.name, Totals: fmtracker.Totals{Plays: u.total}})
	case len(parts) == 5 && parts[3] == "stats" && parts[4] == "summary":
		if u.noSummary {
			w.WriteHeader(500)
			return
		}
		write(fmtracker.Summary{Totals: fmtracker.Totals{Plays: u.total}, Artists: len(u.top["artists"]), Albums: len(u.top["albums"]), Tracks: len(u.top["tracks"])})
	case len(parts) == 5 && parts[3] == "stats" && parts[4] == "activity":
		var out []fmtracker.Bucket
		for key, n := range u.activity[q.Get("bucket")] {
			out = append(out, fmtracker.Bucket{Key: fmtracker.BucketKey(key), Totals: fmtracker.Totals{Plays: n}})
		}
		write(out)
	case len(parts) == 4 && parts[3] == "scrobbles":
		limit, _ := strconv.Atoi(q.Get("limit"))
		start := 0
		if before := q.Get("before"); before != "" {
			start, _ = strconv.Atoi(before)
		}
		end := min(start+limit, len(u.history))
		page := fmtracker.History{Scrobbles: u.history[start:end]}
		if end < len(u.history) {
			page.Next = strconv.Itoa(end)
		}
		write(page)
	case len(parts) == 5 && parts[3] == "top":
		if u.slowTop > 0 {
			f.mu.Unlock()
			time.Sleep(u.slowTop)
			f.mu.Lock()
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		list := u.top[parts[4]]
		offset = min(offset, len(list))
		write(map[string]any{"items": list[offset:min(offset+limit, len(list))]})
	case len(parts) == 3 && parts[1] == "artists":
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		if into, ok := f.joined[id]; ok { // as femme: the old id answers with the artist it is now
			id = into
		}
		write(fmtracker.Artist{Named: fmtracker.Named{ID: id, Name: fmt.Sprintf("Artist %d", id)}, Plays: 9000, Listeners: 300, Country: "fr",
			Genres: []fmtracker.GenreVotes{{Named: fmtracker.Named{Name: "metalcore"}, Votes: 5}, {Named: fmtracker.Named{Name: "djent"}, Votes: 9}}})
	case len(parts) == 3 && (parts[1] == "albums" || parts[1] == "tracks"):
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		if f.gone[id] {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no such item"}}`))
			return
		}
		write(fmtracker.Track{Titled: fmtracker.Titled{ID: id, Title: fmt.Sprintf("Item %d", id)}, Artist: fmtracker.Named{ID: 7, Name: "Architects"}, Plays: 900, Listeners: 30, ReleaseYear: 2022})
	case len(parts) >= 3 && parts[1] == "art":
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write([]byte("<svg/>"))
	default:
		http.NotFound(w, r)
	}
}

func scrobble(id int64, at int64, artist fmtracker.Named, track fmtracker.Titled, album *fmtracker.Titled) fmtracker.Scrobble {
	return fmtracker.Scrobble{ID: id, ListenedAt: fmtracker.Timestamp{Time: time.Unix(at, 0)}, Artist: artist, Track: track, Album: album}
}

var (
	architects = fmtracker.Named{ID: 7, Name: "Architects"}
	gojira     = fmtracker.Named{ID: 8, Name: "Gojira"}
	seeingRed  = fmtracker.Titled{ID: 9, Title: "Seeing Red"}
	theSky     = fmtracker.Titled{ID: 11, Title: "The Sky"}
)

func link(t *testing.T, b *Bot, userID, name, token string) store.Link {
	t.Helper()
	ctx := context.Background()
	if err := b.Store.UpsertLink(ctx, store.UpsertLinkParams{DiscordUserID: userID, FmUsername: name, AccessToken: token, CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	l, err := b.Store.GetLink(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func plays(t *testing.T, b *Bot, userID string, k kind, id int64) int64 {
	t.Helper()
	return b.userPlays(context.Background(), userID, item{Kind: k, ID: id})
}

func TestIndexRebuildAndIncrementalUpdate(t *testing.T) {
	ctx := context.Background()
	alice := &fakeUser{
		name:    "alice",
		total:   43,
		history: []fmtracker.Scrobble{scrobble(2, 200, architects, seeingRed, &theSky)},
		top: map[string][]fmtracker.TopItem{
			"artists": {{ID: 7, Name: "Architects", Totals: fmtracker.Totals{Plays: 40}}, {ID: 8, Name: "Gojira", Totals: fmtracker.Totals{Plays: 3}}},
			"albums":  {{ID: 11, Name: "The Sky", Artist: "Architects", Totals: fmtracker.Totals{Plays: 25}}},
			"tracks":  {{ID: 9, Name: "Seeing Red", Artist: "Architects", Totals: fmtracker.Totals{Plays: 12}}},
		},
	}
	fake := &fakeCatalog{users: map[string]*fakeUser{"tok-a": alice}, revoked: map[string]bool{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	b := newTestBot(t, ctx, srv.URL)
	l := link(t, b, "1", "alice", "tok-a")

	if err := b.fullIndex(ctx, l); err != nil {
		t.Fatal(err)
	}
	if got := plays(t, b, "1", kindArtist, 7); got != 40 {
		t.Fatalf("artist plays after rebuild = %d", got)
	}
	if got := plays(t, b, "1", kindAlbum, 11); got != 25 {
		t.Fatalf("album plays after rebuild = %d", got)
	}
	l, _ = b.Store.GetLink(ctx, "1")
	if l.IndexedAt == 0 || l.CursorID != 2 || l.CursorAt != 200 {
		t.Fatalf("index state = %+v", l)
	}

	// Two new plays arrive; the play at the cursor and older ones are not counted again.
	fake.mu.Lock()
	alice.total += 2
	alice.history = append([]fmtracker.Scrobble{
		scrobble(4, 400, gojira, fmtracker.Titled{ID: 10, Title: "Stranded"}, nil),
		scrobble(3, 300, architects, seeingRed, &theSky),
	}, alice.history...)
	fake.mu.Unlock()
	stale := l
	if err := b.updateIndex(ctx, l); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		k    kind
		id   int64
		want int64
	}{{kindArtist, 7, 41}, {kindArtist, 8, 4}, {kindTrack, 9, 13}, {kindTrack, 10, 1}, {kindAlbum, 11, 26}} {
		if got := plays(t, b, "1", c.k, c.id); got != c.want {
			t.Errorf("%s %d plays = %d, want %d", c.k, c.id, got, c.want)
		}
	}
	if it, err := b.Store.GetItem(ctx, store.GetItemParams{Kind: int16(kindTrack), ID: 10}); err != nil || it.Name != "Stranded" || it.Artist != "Gojira" {
		t.Fatalf("new track item = %+v, %v", it, err)
	}
	// Another process with the old cursor must not count them twice.
	if err := b.updateIndex(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if got := plays(t, b, "1", kindArtist, 7); got != 41 {
		t.Fatalf("plays after a stale update = %d, want 41", got)
	}

	// A revoked token drops the link and its index.
	fake.mu.Lock()
	fake.revoked["tok-a"] = true
	fake.mu.Unlock()
	if err := b.fullIndex(ctx, l); !errors.Is(err, errRevoked) {
		t.Fatalf("rebuild with a revoked token = %v, want errRevoked", err)
	}
	if _, err := b.link(ctx, 1); err == nil {
		t.Fatal("revoked link survived")
	}
	if got := plays(t, b, "1", kindArtist, 7); got != 0 {
		t.Fatalf("index of a revoked link = %d plays", got)
	}
}

// socialBot has four linked users. alice, bob and cara were seen in server 100; dan was not.
// cara's profile is private.
func socialBot(t *testing.T) *Bot {
	t.Helper()
	ctx := context.Background()
	srv := httptest.NewServer(&fakeCatalog{users: map[string]*fakeUser{}})
	t.Cleanup(srv.Close)
	b := newTestBot(t, ctx, srv.URL)
	now := time.Now().Unix()
	for i, u := range []struct {
		id, name string
		plays    int64
		private  bool
		guild    bool
	}{{"1", "alice", 50, false, true}, {"2", "bob", 80, false, true}, {"3", "cara", 99, true, true}, {"4", "dan", 120, false, false}} {
		link(t, b, u.id, u.name, "tok-"+u.id)
		if _, err := b.Store.SetIndexed(ctx, store.SetIndexedParams{IndexedAt: now, IsPrivate: u.private, DiscordUserID: u.id, AccessToken: "tok-" + u.id}); err != nil {
			t.Fatal(err)
		}
		if err := b.Store.SetPlays(ctx, store.SetPlaysParams{DiscordUserID: u.id, Kind: int16(kindArtist), ItemID: 7, Plays: u.plays}); err != nil {
			t.Fatal(err)
		}
		if err := b.Store.SetPlays(ctx, store.SetPlaysParams{DiscordUserID: u.id, Kind: int16(kindTrack), ItemID: 9, Plays: int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
		if u.guild {
			if err := b.Store.SeeGuildUser(ctx, store.SeeGuildUserParams{GuildID: "100", DiscordUserID: u.id, DisplayName: strings.ToUpper(u.name), SeenAt: now}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := upsertItems(ctx, b.Store.Queries, []itemRow{
		{itemKey{kindArtist, 7}, "Architects", ""},
		{itemKey{kindTrack, 9}, "Seeing Red", "Architects"},
		{itemKey{kindTrack, 10}, "Red Rising", "Other"},
		{itemKey{kindAlbum, 11}, "The Sky", "Architects"},
	}); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestWhoKnowsServerAndGlobal(t *testing.T) {
	ctx := context.Background()
	b := socialBot(t)
	guild := snowflake.ID(100)

	// alice asks in the server: cara is private, dan is elsewhere.
	v, ok := b.whoKnows(ctx, asker{user: 1, guild: &guild}, kindArtist, "Architects", false)
	if !ok {
		t.Fatalf("who knows failed: %s", rendered(t, v.update()))
	}
	body := rendered(t, v.update())
	// In a server: the mention, then the FmTracker name; the viewer in bold.
	bob, alice := strings.Index(body, "👑 <@2> bob · 80 plays"), strings.Index(body, "🥈 <@1> **alice** · 50 plays")
	if bob < 0 || alice < 0 || strings.Contains(body, "cara") || strings.Contains(body, "<@3>") || strings.Contains(body, "<@4>") {
		t.Fatalf("server list = %s", body)
	}
	for _, want := range []string{"Who knows in this server", "2 listeners · 130 plays", "All of FmTracker, on ahorn or not: 300 listeners", `"custom_id":"/wk/g/artist/7"`, `"custom_id":"/ov/artist/7"`} {
		if !strings.Contains(body, want) {
			t.Errorf("server list missing %q", want)
		}
	}

	// cara sees herself, private or not.
	if body := rendered(t, mustView(t)(b.whoKnows(ctx, asker{user: 3, guild: &guild}, kindArtist, "id:7", false)).update()); !strings.Contains(body, "👑 <@3> **cara** · 99 plays") {
		t.Fatalf("private viewer list = %s", body)
	}

	// Globally dan leads, and names are FmTracker usernames without mentions.
	body = rendered(t, mustView(t)(b.whoKnows(ctx, asker{user: 1}, kindArtist, "architects", false)).update())
	for _, want := range []string{"Who knows on ahorn", "👑 dan · 120 plays", "🥈 bob", "🥉 **alice**", "3 listeners"} {
		if !strings.Contains(body, want) {
			t.Errorf("global list missing %q in %s", want, body)
		}
	}
	if strings.Contains(body, "cara") || strings.Contains(body, "/wk/s/") || strings.Contains(body, "<@") {
		t.Errorf("global list outside a server shows cara or a server button: %s", body)
	}
}

func mustView(t *testing.T) func(view, bool) view {
	return func(v view, ok bool) view {
		t.Helper()
		if !ok {
			t.Fatalf("view failed: %s", rendered(t, v.update()))
		}
		return v
	}
}

func TestWhoKnowsViewerBelowTheList(t *testing.T) {
	ctx := context.Background()
	b := socialBot(t)
	// 20 more listeners above alice push her off the list.
	for i := range 20 {
		id := strconv.Itoa(10 + i)
		link(t, b, id, "u"+id, "tok-"+id)
		if err := b.Store.SetPlays(ctx, store.SetPlaysParams{DiscordUserID: id, Kind: int16(kindArtist), ItemID: 7, Plays: int64(200 + i)}); err != nil {
			t.Fatal(err)
		}
	}
	v := mustView(t)(b.whoKnows(ctx, asker{user: 1}, kindArtist, "id:7", true))
	body := rendered(t, v.update())
	if !strings.Contains(body, "`23` **alice** · 50 plays") || strings.Count(body, " plays") < whoKnowsShown {
		t.Fatalf("viewer row = %s", body)
	}
}

func TestResolveAndSearch(t *testing.T) {
	ctx := context.Background()
	b := socialBot(t)
	for _, c := range []struct {
		k     kind
		query string
		want  int64
	}{{kindArtist, "architects", 7}, {kindTrack, "Architects - Seeing Red", 9}, {kindTrack, "id:10", 10}, {kindAlbum, "the sky", 11}} {
		it, err := b.resolve(ctx, 1, c.k, c.query)
		if err != nil || it.ID != c.want {
			t.Errorf("resolve(%s %q) = %+v, %v", c.k, c.query, it, err)
		}
	}
	if _, err := b.resolve(ctx, 1, kindArtist, "Nobody Played This"); err == nil {
		t.Fatal("unknown name resolved")
	}

	own, err := b.Store.SearchUserItems(ctx, store.SearchUserItemsParams{DiscordUserID: "1", Kind: int16(kindTrack), Pattern: likePattern("red"), Lim: 25})
	if err != nil || len(own) != 1 || own[0].ID != 9 {
		t.Fatalf("own search = %+v, %v", own, err)
	}
	anyone, err := b.Store.SearchItems(ctx, store.SearchItemsParams{Kind: int16(kindTrack), Pattern: likePattern("red"), Lim: 25})
	if err != nil || len(anyone) != 2 || anyone[0].Name != "Seeing Red" && anyone[0].Name != "Red Rising" {
		t.Fatalf("catalog search = %+v, %v", anyone, err)
	}
	// Matching the artist finds its albums and tracks too.
	if byArtist, _ := b.Store.SearchItems(ctx, store.SearchItemsParams{Kind: int16(kindAlbum), Pattern: likePattern("architects"), Lim: 25}); len(byArtist) != 1 {
		t.Fatalf("search by artist = %+v", byArtist)
	}
}

// memberRest answers GetMember for one user and says everyone else left.
type memberRest struct {
	rest.Rest
	present snowflake.ID
}

func (m memberRest) GetMember(_ snowflake.ID, userID snowflake.ID, _ ...rest.RequestOpt) (*discord.Member, error) {
	if userID == m.present {
		return &discord.Member{User: discord.User{ID: userID, Username: "bob"}}, nil
	}
	return nil, &rest.Error{Code: rest.JSONErrorCodeUnknownMember}
}

func TestStaleMembersAreChecked(t *testing.T) {
	ctx := context.Background()
	b := socialBot(t)
	old := time.Now().Add(-2 * verifyAfter).Unix()
	for _, id := range []string{"1", "2"} {
		if err := b.Store.SeeGuildUser(ctx, store.SeeGuildUserParams{GuildID: "100", DiscordUserID: id, DisplayName: "x" + id, SeenAt: old}); err != nil {
			t.Fatal(err)
		}
	}
	guild := snowflake.ID(100)
	rows, err := b.guildTop(ctx, asker{user: 3, guild: &guild, rest: memberRest{present: 2}}, item{Kind: kindArtist, ID: 7}, 10)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	// alice left and is forgotten; bob is still there, with his name refreshed.
	if strings.Join(names, ",") != "CARA,bob" {
		t.Fatalf("rows = %v", names)
	}
}

func TestOverviewProfileAndTopRendering(t *testing.T) {
	ctx := context.Background()
	b := socialBot(t)
	guild := snowflake.ID(100)
	body := rendered(t, mustView(t)(b.overview(ctx, asker{user: 1, guild: &guild}, kindArtist, "id:7")).update())
	for _, want := range []string{"🎤 Artist", "## Architects", "🇫🇷", "djent · metalcore", "**You** · 50 plays · 2nd in the server", "300 listeners · 9,000 plays", "👑 <@2> bob 80", "**Your top tracks**", "Seeing Red · 1 play", `"/wk/s/artist/7"`} {
		if !strings.Contains(body, want) {
			t.Errorf("overview missing %q in %s", want, body)
		}
	}

	taste := 73.4
	body = rendered(t, renderProfile(profileView{
		Target:      42,
		Profile:     &fmtracker.Profile{Username: "alice", CreatedAt: fmtracker.Timestamp{Time: time.Unix(1700000000, 0)}, Totals: fmtracker.Totals{Plays: 12345, ListeningTime: fmtracker.Duration{Duration: 50 * time.Hour}}},
		All:         &fmtracker.Summary{Artists: 1024, Albums: 2048, Tracks: 4096, CurrentStreakDays: 3, LongestStreakDays: 40},
		TopArtist:   &fmtracker.TopItem{ID: 7, Name: "Architects", Totals: fmtracker.Totals{Plays: 900}},
		Chart:       []byte("png"),
		SharedTaste: &taste,
	}).create(false))
	for _, want := range []string{"## alice", "<t:1700000000:D>", "**12,345** plays · **2d 2h** listened", "**1,024** artists", "🔥 **3**-day streak · best **40**", "🎤 **Architects** · 900 plays", "attachment://activity.png", "73% taste in common", `"/top/0/42/artist/all/1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("profile missing %q in %s", want, body)
		}
	}

	items := make([]fmtracker.TopItem, topPageSize)
	for i := range items {
		items[i] = fmtracker.TopItem{ID: int64(i), Name: fmt.Sprintf("Track %d", i), Artist: "Architects", Totals: fmtracker.Totals{Plays: 100 - i}}
	}
	body = rendered(t, renderTop(topView{Owner: 1, Target: 2, Username: "alice", Kind: kindTrack, Period: periodOf("30d"), Page: 2, Items: items, More: true}).update())
	for _, want := range []string{"Top tracks · last 30 days", "`11` **Track 0** — Architects · 100 plays", `"custom_id":"/topp/1/2/track"`, `"value":"30d","default":true`, `"/top/1/2/track/30d/1"`, `"/top/1/2/track/30d/3"`} {
		if !strings.Contains(body, want) {
			t.Errorf("top missing %q in %s", want, body)
		}
	}
}

func TestFormatting(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{num(1234567), "1,234,567"}, {num(-1000), "-1,000"}, {num(999), "999"},
		{plural(1, "play"), "1 play"}, {plural(2000, "play"), "2,000 plays"},
		{clock(220 * time.Second), "3:40"}, {clock(3723 * time.Second), "1:02:03"},
		{span(50 * time.Hour), "2d 2h"}, {span(90 * time.Minute), "1h 30m"}, {span(5 * time.Minute), "5m"},
		{flag("se"), "🇸🇪"}, {flag("XYZ"), ""},
		{ordinal(1), "1st"}, {ordinal(12), "12th"}, {ordinal(23), "23rd"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestCommandsAreValid(t *testing.T) {
	for _, c := range Commands(true) {
		cmd := c.(discord.SlashCommandCreate)
		if len(cmd.Description) > 100 || len(cmd.Name) > 32 {
			t.Errorf("/%s: name or description too long", cmd.Name)
		}
		for _, o := range cmd.Options {
			if sub, ok := o.(discord.ApplicationCommandOptionSubCommand); ok && len(sub.Description) > 100 {
				t.Errorf("/%s %s: description too long", cmd.Name, sub.Name)
			}
		}
	}
}

func TestNoEmptyTextDisplays(t *testing.T) {
	v := renderOverview(overviewView{Item: item{Kind: kindArtist, ID: 7, Name: "Architects"}, Linked: true})
	if body := rendered(t, v.update()); strings.Contains(body, `"content":""`) {
		t.Fatalf("empty text display: %s", body)
	}
	if body := rendered(t, renderWhoKnows(whoKnowsView{Item: item{Kind: kindArtist, ID: 7, Name: "Architects"}, Global: true}).update()); strings.Contains(body, `"content":""`) {
		t.Fatalf("empty text display: %s", body)
	}
}

func TestSearchIsUnicodeAware(t *testing.T) {
	ctx := context.Background()
	b := socialBot(t)
	if err := upsertItems(ctx, b.Store.Queries, []itemRow{{itemKey{kindArtist, 50}, "ÉCOLE Ångström", ""}}); err != nil {
		t.Fatal(err)
	}
	// femme gives names in any case; matching must not depend on the database's locale.
	if it, err := b.resolve(ctx, 1, kindArtist, "école ångström"); err != nil || it.ID != 50 {
		t.Fatalf("resolve = %+v, %v", it, err)
	}
	found, err := b.Store.SearchItems(ctx, store.SearchItemsParams{Kind: int16(kindArtist), Pattern: likePattern("ångs"), Lim: 25})
	if err != nil || len(found) != 1 {
		t.Fatalf("search = %+v, %v", found, err)
	}
	// LIKE wildcards in what people type are literal.
	if found, _ := b.Store.SearchItems(ctx, store.SearchItemsParams{Kind: int16(kindArtist), Pattern: likePattern("%"), Lim: 25}); len(found) != 0 {
		t.Fatalf("%% matched %+v", found)
	}
}

func TestConcurrentIndexWritersDoNotDeadlock(t *testing.T) {
	ctx := context.Background()
	// Many users who all play the same items, indexed at once from both ends of the item list.
	users := map[string]*fakeUser{}
	for i := range 12 {
		var artists []fmtracker.TopItem
		for j := range 300 {
			id := int64(j)
			if i%2 == 1 {
				id = int64(299 - j)
			}
			artists = append(artists, fmtracker.TopItem{ID: id + 1, Name: fmt.Sprintf("A%d-%d", id, i), Totals: fmtracker.Totals{Plays: 300 - j}})
		}
		users[fmt.Sprintf("tok-%d", i)] = &fakeUser{name: fmt.Sprintf("u%d", i), top: map[string][]fmtracker.TopItem{"artists": artists}}
	}
	srv := httptest.NewServer(&fakeCatalog{users: users, revoked: map[string]bool{}})
	defer srv.Close()
	b := newTestBot(t, ctx, srv.URL)
	var links []store.Link
	for i := range 12 {
		links = append(links, link(t, b, strconv.Itoa(i+1), fmt.Sprintf("u%d", i), fmt.Sprintf("tok-%d", i)))
	}
	var wg sync.WaitGroup
	for _, l := range links {
		wg.Go(func() {
			if err := b.fullIndex(ctx, l); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for i := range 12 {
		if got := plays(t, b, strconv.Itoa(i+1), kindArtist, 1); got == 0 {
			t.Errorf("user %d not indexed", i)
		}
	}
}

func TestRelinkDropsTheOldIndex(t *testing.T) {
	ctx := context.Background()
	fake := &fakeOAuth{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	b := newTestBot(t, ctx, srv.URL)
	link(t, b, "7", "old", "old-tok")
	if err := b.Store.SetPlays(ctx, store.SetPlaysParams{DiscordUserID: "7", Kind: int16(kindArtist), ItemID: 1, Plays: 99}); err != nil {
		t.Fatal(err)
	}
	b.finishLogin(ctx, 7, &fmtracker.AppToken{AccessToken: "new-tok"})
	if got := plays(t, b, "7", kindArtist, 1); got != 0 {
		t.Fatalf("plays of the previous account survived relinking: %d", got)
	}
}

func TestUnidentifiedItemsAreNotCounted(t *testing.T) {
	names, adds := tally([]fmtracker.Scrobble{
		scrobble(1, 1, fmtracker.Named{Name: "Unknown"}, fmtracker.Titled{Title: "Unmatched"}, nil),
		scrobble(2, 2, architects, seeingRed, nil),
	})
	if len(names) != 2 || len(adds.ItemIds) != 2 {
		t.Fatalf("tally kept unidentified items: %+v %+v", names, adds)
	}
	for _, id := range adds.ItemIds {
		if id == 0 {
			t.Fatal("ID 0 counted")
		}
	}
}

func TestUpdateForAReplacedLinkCountsNothing(t *testing.T) {
	ctx := context.Background()
	old := &fakeUser{name: "old", history: []fmtracker.Scrobble{scrobble(1, 100, architects, seeingRed, nil)}}
	srv := httptest.NewServer(&fakeCatalog{users: map[string]*fakeUser{"old-tok": old}, revoked: map[string]bool{}})
	defer srv.Close()
	b := newTestBot(t, ctx, srv.URL)
	stale := link(t, b, "7", "old", "old-tok") // cursor (0, 0)
	stale.IndexedAt = 1
	// The user links another account while an update for the old one is under way.
	link(t, b, "7", "new", "new-tok")
	if err := b.updateIndex(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if got := plays(t, b, "7", kindArtist, architects.ID); got != 0 {
		t.Fatalf("the old account's plays landed on the new link: %d", got)
	}
}

func TestArticles(t *testing.T) {
	for k, want := range map[kind]string{kindArtist: "an artist", kindAlbum: "an album", kindTrack: "a track"} {
		if got := article(k); got != want {
			t.Errorf("article(%s) = %q", k, got)
		}
	}
}

func TestSyncedOrDeletedPlaysTriggerARebuild(t *testing.T) {
	ctx := context.Background()
	u := &fakeUser{
		name: "alice", total: 10,
		history: []fmtracker.Scrobble{scrobble(5, 500, architects, seeingRed, nil)},
		top:     map[string][]fmtracker.TopItem{"artists": {{ID: 7, Name: "Architects", Totals: fmtracker.Totals{Plays: 10}}}},
	}
	fake := &fakeCatalog{users: map[string]*fakeUser{"tok-a": u}, revoked: map[string]bool{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	b := newTestBot(t, ctx, srv.URL)
	l := link(t, b, "1", "alice", "tok-a")
	if err := b.fullIndex(ctx, l); err != nil {
		t.Fatal(err)
	}
	l, _ = b.Store.GetLink(ctx, "1")
	if l.PlayTotal != 10 {
		t.Fatalf("play total after rebuild = %d", l.PlayTotal)
	}

	// A sync adds 1,000 plays dated before the cursor: history updates cannot see them.
	fake.mu.Lock()
	u.total = 1010
	u.history = append(u.history, scrobble(6, 100, gojira, fmtracker.Titled{ID: 10, Title: "Stranded"}, nil))
	u.top["artists"] = append(u.top["artists"], fmtracker.TopItem{ID: 8, Name: "Gojira", Totals: fmtracker.Totals{Plays: 1000}})
	fake.mu.Unlock()
	if err := b.updateIndex(ctx, l); err != nil {
		t.Fatal(err)
	}
	if got := plays(t, b, "1", kindArtist, 8); got != 1000 {
		t.Fatalf("synced plays = %d, want the rebuild's 1000", got)
	}
	l, _ = b.Store.GetLink(ctx, "1")
	if l.PlayTotal != 1010 {
		t.Fatalf("play total after the sync = %d", l.PlayTotal)
	}

	// Deleting plays shrinks femme's total, which also rebuilds.
	fake.mu.Lock()
	u.total = 10
	u.top["artists"] = u.top["artists"][:1]
	fake.mu.Unlock()
	if err := b.updateIndex(ctx, l); err != nil {
		t.Fatal(err)
	}
	if got := plays(t, b, "1", kindArtist, 8); got != 0 {
		t.Fatalf("deleted plays still indexed: %d", got)
	}
}

func TestStale(t *testing.T) {
	l := store.Link{PlayTotal: 100}
	for _, c := range []struct {
		total   int64
		reached bool
		fresh   int
		rebuild bool
	}{
		{100, true, 0, false}, // nothing new
		{105, true, 5, false}, // five new plays, all seen
		{104, true, 5, false}, // a play arrived after femme's total was read
		{150, true, 5, true},  // 45 plays from the past
		{90, true, 0, true},   // deleted plays
		{100, false, 0, true}, // too far behind
	} {
		if got := stale(l, c.total, c.reached, c.fresh) != ""; got != c.rebuild {
			t.Errorf("stale(total %d, reached %v, fresh %d) = %v, want %v", c.total, c.reached, c.fresh, got, c.rebuild)
		}
	}
}

func TestUpdatedCard(t *testing.T) {
	body := rendered(t, renderUpdated([]store.CountIndexedRow{{Kind: 0, Items: 1483}, {Kind: 1, Items: 2000}, {Kind: 2, Items: 3000}}, 3200*time.Millisecond).create(true))
	if !strings.Contains(body, "**1,483** artists, **2,000** albums and **3,000** tracks") || !strings.Contains(body, "3.2s") {
		t.Fatalf("updated card = %s", body)
	}
}

func TestProfileChartFromActivity(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC) // Friday
	u := &fakeUser{name: "alice", total: 300, activity: map[string]map[string]int{
		// femme keys weeks by their Monday and days by date, and leaves empty ones out.
		"week": {"2026-10-05": 40, "2026-12-14": 90, "2026-12-21": 25},
		"day":  {"2026-12-24": 20, "2026-12-22": 5, "2026-07-01": 3},
	}}
	srv := httptest.NewServer(&fakeCatalog{users: map[string]*fakeUser{"tok-a": u}, revoked: map[string]bool{}})
	defer srv.Close()
	b := newTestBot(t, ctx, srv.URL)

	a := b.activity(ctx, b.API.WithToken("tok-a"), "alice", now)
	if a == nil {
		t.Fatal("no activity")
	}
	want := make([]int, activityWeeks)
	want[0], want[10], want[11] = 40, 90, 25 // Oct 5 is the first of the 12 weeks, Dec 21 the current
	for i := range want {
		if a.Weeks[i] != want[i] {
			t.Fatalf("weeks = %v, want %v", a.Weeks, want)
		}
	}
	if !a.WeekStart.Equal(time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)) || a.Days["2026-12-24"] != 20 || !a.Today.Equal(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("activity = %+v", a)
	}

	link(t, b, "1", "alice", "tok-a")
	l, _ := b.Store.GetLink(ctx, "1")
	v := mustView(t)(b.profile(ctx, 1, 1, l))
	var chartPNG []byte
	for _, f := range v.Files {
		if f.Name == "activity.png" {
			chartPNG, _ = io.ReadAll(f.Reader)
		}
	}
	if len(chartPNG) < 1000 || !bytes.HasPrefix(chartPNG, []byte("\x89PNG")) {
		t.Fatalf("no activity chart attached (%d bytes)", len(chartPNG))
	}
	if body := rendered(t, v.update()); !strings.Contains(body, `"url":"attachment://activity.png"`) || !strings.Contains(body, "in UTC") {
		t.Fatalf("profile does not show the chart: %s", body)
	}
	if out := os.Getenv("CHART_OUT"); out != "" {
		_ = os.WriteFile(out, chartPNG, 0o644)
	}
}

func TestRebuildIndexesEveryItem(t *testing.T) {
	ctx := context.Background()
	for _, noSummary := range []bool{false, true} {
		t.Run(fmt.Sprintf("summary unavailable %v", noSummary), func(t *testing.T) {
			// More artists than a few pages, and a long tail of single plays like real libraries.
			var artists, tracks []fmtracker.TopItem
			for i := range 1234 {
				artists = append(artists, fmtracker.TopItem{ID: int64(i + 1), Name: fmt.Sprintf("A%d", i), Totals: fmtracker.Totals{Plays: max(1, 2000-i*3)}})
			}
			for i := range 401 {
				tracks = append(tracks, fmtracker.TopItem{ID: int64(i + 1), Name: fmt.Sprintf("T%d", i), Artist: "A0", Totals: fmtracker.Totals{Plays: 1}})
			}
			u := &fakeUser{name: "big", total: 9999, noSummary: noSummary, top: map[string][]fmtracker.TopItem{"artists": artists, "albums": nil, "tracks": tracks}}
			srv := httptest.NewServer(&fakeCatalog{users: map[string]*fakeUser{"tok": u}, revoked: map[string]bool{}})
			defer srv.Close()
			b := newTestBot(t, ctx, srv.URL)
			l := link(t, b, "1", "big", "tok")
			if err := b.fullIndex(ctx, l); err != nil {
				t.Fatal(err)
			}
			counts, err := b.Store.CountIndexed(ctx, "1")
			if err != nil {
				t.Fatal(err)
			}
			got := map[int16]int64{}
			for _, c := range counts {
				got[c.Kind] = c.Items
			}
			if got[int16(kindArtist)] != 1234 || got[int16(kindTrack)] != 401 || got[int16(kindAlbum)] != 0 {
				t.Fatalf("indexed = %v, want every artist and track", got)
			}
			// The last artist, with a single play, is in Who Knows.
			if n := plays(t, b, "1", kindArtist, 1234); n != 1 {
				t.Fatalf("long-tail artist plays = %d", n)
			}
		})
	}
}

func TestCommandsWaitForAnIndexInProgress(t *testing.T) {
	ctx := context.Background()
	u := &fakeUser{name: "alice", total: 3, slowTop: 150 * time.Millisecond,
		top: map[string][]fmtracker.TopItem{"artists": {{ID: 7, Name: "Architects", Totals: fmtracker.Totals{Plays: 3}}}}}
	srv := httptest.NewServer(&fakeCatalog{users: map[string]*fakeUser{"tok": u}, revoked: map[string]bool{}})
	defer srv.Close()
	b := newTestBot(t, ctx, srv.URL)
	l := link(t, b, "1", "alice", "tok")

	// The indexer starts right after /login; a command comes in while it runs.
	indexed := make(chan error, 1)
	go func() { indexed <- b.fullIndex(ctx, l) }()
	for b.indexingDone("1") == nil {
		time.Sleep(time.Millisecond)
	}
	b.freshen(ctx, l)
	if got := plays(t, b, "1", kindArtist, 7); got != 3 {
		t.Fatalf("freshen returned before the running index finished: %d plays", got)
	}
	if err := <-indexed; err != nil {
		t.Fatal(err)
	}
}
