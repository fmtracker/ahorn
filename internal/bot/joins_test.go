package bot

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elisiei/ahorn/internal/store"
)

// femme joined artist 7 into artist 70 and merged album 11 away; ahorn's index still has both.
func TestFemmeJoins(t *testing.T) {
	ctx := context.Background()
	fc := &fakeCatalog{users: map[string]*fakeUser{}, revoked: map[string]bool{}, joined: map[int64]int64{7: 70}, gone: map[int64]bool{11: true}}
	srv := httptest.NewServer(fc)
	defer srv.Close()
	b := newTestBot(t, ctx, srv.URL)
	now := time.Now().Unix()
	for _, u := range []struct{ id, name string }{{"1", "alice"}, {"2", "bob"}, {"3", "cara"}} {
		link(t, b, u.id, u.name, "tok-"+u.id)
		if _, err := b.Store.SetIndexed(ctx, store.SetIndexedParams{IndexedAt: now, DiscordUserID: u.id, AccessToken: "tok-" + u.id}); err != nil {
			t.Fatal(err)
		}
	}
	set := func(user string, k kind, id, n int64) {
		t.Helper()
		if err := b.Store.SetPlays(ctx, store.SetPlaysParams{DiscordUserID: user, Kind: int16(k), ItemID: id, Plays: n}); err != nil {
			t.Fatal(err)
		}
	}
	set("1", kindArtist, 7, 50) // alice played both names before the join
	set("1", kindArtist, 70, 5)
	set("2", kindArtist, 7, 80)
	set("1", kindAlbum, 11, 3)
	set("3", kindArtist, 8, 9) // cara never played either
	if err := upsertItems(ctx, b.Store.Queries, []itemRow{
		{itemKey{kindArtist, 7}, "Ke$ha", ""}, {itemKey{kindArtist, 70}, "Kesha", ""}, {itemKey{kindAlbum, 11}, "Animal", "Ke$ha"},
	}); err != nil {
		t.Fatal(err)
	}

	// Who Knows for the old name, as autocomplete still offers it: answered under the new artist.
	v, ok := b.whoKnows(ctx, asker{user: 1}, kindArtist, "id:7", true)
	if !ok {
		t.Fatal(rendered(t, v.update()))
	}
	contains(t, "who knows", v, "## Artist 70", "2 listeners · 135 plays", "👑 **bob** · 80 plays", "🥈 __**alice**__ · 55 plays", `"/ov/artist/70"`)
	if plays(t, b, "1", kindArtist, 7) != 0 {
		t.Fatal("counts stayed under the old id")
	}
	if _, err := b.Store.GetItem(ctx, store.GetItemParams{Kind: int16(kindArtist), ID: 7}); err == nil {
		t.Fatal("autocomplete still offers the old name")
	}
	for id, want := range map[string]int64{"1": 1, "2": 1, "3": now} {
		if got := linkOf(t, b, id).IndexedAt; got != want {
			t.Errorf("link %s indexed_at = %d, want %d: only those who had the artist are rebuilt", id, got, want)
		}
	}

	// The old id, no longer in the index, finds the artist it is now.
	it, err := b.resolve(ctx, 1, kindArtist, "id:7")
	if err != nil || it.ID != 70 {
		t.Fatalf("resolve old id = %+v, %v", it, err)
	}

	// An album merged away: not found, and its counts go.
	if v, ok := b.overview(ctx, asker{user: 1}, kindAlbum, "id:11"); ok {
		t.Fatalf("overview of a merged album: %s", rendered(t, v.update()))
	}
	if plays(t, b, "1", kindAlbum, 11) != 0 {
		t.Fatal("a merged album kept its counts")
	}

	// A view follows one join at most.
	if moved(followJoin(ctx), item{Kind: kindArtist, ID: 7}, &art{info: catalogInfo{ID: 70}}) {
		t.Fatal("followed a second join")
	}
	if moved(ctx, item{Kind: kindAlbum, ID: 7}, &art{info: catalogInfo{ID: 70}}) {
		t.Fatal("only artists are joined")
	}
}
