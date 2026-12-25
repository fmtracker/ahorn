package bot

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

func cachingSetup(t *testing.T) (*Bot, *fakeCatalog, *fakeUser, *fakeUser) {
	t.Helper()
	now := time.Now().UTC()
	alice := &fakeUser{name: "alice", total: 100, private: true,
		top: map[string][]fmtracker.TopItem{
			"artists": {{ID: 7, Name: "Architects", Totals: fmtracker.Totals{Plays: 60}}},
			"albums":  {{ID: 11, Name: "The Sky", Artist: "Architects", Totals: fmtracker.Totals{Plays: 30}}},
			"tracks":  {{ID: 9, Name: "Seeing Red", Artist: "Architects", Totals: fmtracker.Totals{Plays: 12}}},
		},
		activity: map[string]map[string]int{"week": {}, "day": {now.Format(time.DateOnly): 5}},
	}
	bob := &fakeUser{name: "bob", total: 10}
	fake := &fakeCatalog{users: map[string]*fakeUser{"tok-a": alice, "tok-b": bob}, revoked: map[string]bool{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	b := newTestBot(t, context.Background(), srv.URL)
	link(t, b, "1", "alice", "tok-a")
	link(t, b, "2", "bob", "tok-b")
	return b, fake, alice, bob
}

func TestProfileIsCachedUntilAPlayChangesIt(t *testing.T) {
	ctx := context.Background()
	b, fake, alice, _ := cachingSetup(t)
	l, _ := b.Store.GetLink(ctx, "1")
	summary := "/v1/users/alice/stats/summary"

	mustView(t)(b.profile(ctx, 1, 1, l))
	mustView(t)(b.profile(ctx, 1, 1, l))
	if n := fake.count(summary); n != 2 { // all time and the last 7 days, once each
		t.Fatalf("summary requests after two profiles = %d, want 2", n)
	}
	if n := fake.count("/v1/users/alice"); n != 2 {
		t.Fatalf("profile requests = %d, want 2: it is live every time", n)
	}
	if n := fake.count("/v1/users/alice/stats/activity?day"); n != 1 {
		t.Fatalf("activity requests = %d, want 1", n)
	}

	// One new play: nothing may come from before it.
	fake.mu.Lock()
	alice.total++
	alice.top["artists"][0].Plays++
	fake.mu.Unlock()
	body := rendered(t, mustView(t)(b.profile(ctx, 1, 1, l)).update())
	if n := fake.count(summary); n != 4 {
		t.Fatalf("summary requests after a new play = %d, want 4", n)
	}
	if !strings.Contains(body, "**101** plays") || !strings.Contains(body, "🎤 **Architects** · 61 plays") {
		t.Fatalf("profile after a new play is stale: %s", body)
	}
}

func TestPrivateAnswersStayWithTheirOwner(t *testing.T) {
	ctx := context.Background()
	b, fake, _, _ := cachingSetup(t)
	alice, _ := b.Store.GetLink(ctx, "1")

	// alice sees her private profile, which fills the cache.
	mustView(t)(b.profile(ctx, 1, 1, alice))
	mustView(t)(b.topPage(ctx, 1, 1, alice, kindArtist, periodOf("all"), 1))
	// bob asks for the same profile and top list with his own token: femme hides them from him,
	// and the owner's cached answers must not leak.
	if v, ok := b.profile(ctx, 2, 1, alice); ok || !strings.Contains(rendered(t, v.update()), "private") {
		t.Fatalf("bob saw alice's private profile: %s", rendered(t, v.update()))
	}
	if _, ok := b.topPage(ctx, 2, 1, alice, kindArtist, periodOf("all"), 1); ok {
		t.Fatal("bob saw alice's private top list")
	}
	if n := fake.count("/v1/users/alice/top/artists"); n < 1 {
		t.Fatal("no top request")
	}
}

func TestTopPagesAndCatalogAreShared(t *testing.T) {
	ctx := context.Background()
	b, fake, _, _ := cachingSetup(t)
	alice, _ := b.Store.GetLink(ctx, "1")

	for range 3 { // paging back and forth, switching nothing
		mustView(t)(b.topPage(ctx, 1, 1, alice, kindArtist, periodOf("all"), 1))
	}
	if n := fake.count("/v1/users/alice/top/artists"); n != 1 {
		t.Fatalf("top requests = %d, want 1", n)
	}
	mustView(t)(b.topPage(ctx, 1, 1, alice, kindArtist, periodOf("7d"), 1))
	if n := fake.count("/v1/users/alice/top/artists"); n != 2 {
		t.Fatalf("another period must ask again; top requests = %d", n)
	}

	// The track list's cover and an overview of that track share one catalog request.
	mustView(t)(b.topPage(ctx, 1, 1, alice, kindTrack, periodOf("all"), 1))
	mustView(t)(b.overview(ctx, asker{user: 1}, kindTrack, "id:9"))
	if n := fake.count("/v1/tracks/9"); n != 1 {
		t.Fatalf("track catalog requests = %d, want 1", n)
	}
}

func TestVersionKeys(t *testing.T) {
	owner := versionOf(reader{token: "t"}, store.Link{FmUsername: "Alice", AccessToken: "t"}, 5)
	public := versionOf(reader{token: "other"}, store.Link{FmUsername: "alice", AccessToken: "t"}, 5)
	anon := versionOf(reader{}, store.Link{FmUsername: "alice", AccessToken: "t"}, 5)
	if owner.key("top", kindArtist, "all", 1) == public.key("top", kindArtist, "all", 1) {
		t.Fatal("owner and public answers share a key")
	}
	if public.key("x") != anon.key("x") {
		t.Fatal("two outsiders see the same and should share")
	}
	if owner.key("top1", "artist") == owner.key("top", "1artist") {
		t.Fatal("keys collide")
	}
	if versionOf(reader{token: "t"}, store.Link{FmUsername: "alice", AccessToken: "t"}, 6).key("x") == owner.key("x") {
		t.Fatal("a new play keeps the key")
	}
}
