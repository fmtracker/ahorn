package store_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elisiei/ahorn/internal/store"
	"github.com/elisiei/ahorn/internal/store/storetest"
)

func TestLinkLifecycle(t *testing.T) {
	ctx := context.Background()
	s := storetest.Open(t)

	if _, err := s.GetLink(ctx, "123"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetLink missing = %v", err)
	}
	params := store.UpsertLinkParams{DiscordUserID: "123", FmUsername: "alice", AccessToken: "tok", Scope: "read:private", CreatedAt: 1}
	if err := s.UpsertLink(ctx, params); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetIndexed(ctx, store.SetIndexedParams{IndexedAt: 5, CursorAt: 9, CursorID: 3, IsPrivate: true, DiscordUserID: "123", AccessToken: "tok"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPlays(ctx, store.SetPlaysParams{DiscordUserID: "123", Kind: 0, ItemID: 7, Plays: 4}); err != nil {
		t.Fatal(err)
	}
	// Linking again starts the index over.
	params.AccessToken = "tok2"
	if err := s.UpsertLink(ctx, params); err != nil {
		t.Fatal(err)
	}
	link, err := s.GetLink(ctx, "123")
	if err != nil || link.AccessToken != "tok2" || link.IndexedAt != 0 || link.CursorID != 0 || !link.IsPrivate {
		t.Fatalf("GetLink = %+v, %v", link, err)
	}

	// A stale token must not remove the newer link.
	if _, err := s.DeleteLinkWithToken(ctx, store.DeleteLinkWithTokenParams{DiscordUserID: "123", AccessToken: "tok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetLink(ctx, "123"); err != nil {
		t.Fatalf("stale delete removed the link: %v", err)
	}
	if _, err := s.DeleteLinkWithToken(ctx, store.DeleteLinkWithTokenParams{DiscordUserID: "123", AccessToken: "tok2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetLink(ctx, "123"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetLink after delete = %v", err)
	}
	// Its plays went with it.
	if _, err := s.UserPlays(ctx, store.UserPlaysParams{DiscordUserID: "123", Kind: 0, ItemID: 7}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("plays of a deleted link = %v", err)
	}
}

func TestBulkWrites(t *testing.T) {
	ctx := context.Background()
	s := storetest.Open(t)
	if err := s.UpsertLink(ctx, store.UpsertLinkParams{DiscordUserID: "1", FmUsername: "a", AccessToken: "t", CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertItems(ctx, store.UpsertItemsParams{
		Kinds: []int16{0, 2}, Ids: []int64{7, 9}, Names: []string{"Architects", "Seeing Red"}, Artists: []string{"", "Architects"},
		NameKeys: []string{"architects", "seeing red"}, ArtistKeys: []string{"", "architects"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertItems(ctx, store.UpsertItemsParams{Kinds: []int16{2}, Ids: []int64{9}, Names: []string{"Seeing Red (Live)"}, Artists: []string{"Architects"}, NameKeys: []string{"seeing red (live)"}, ArtistKeys: []string{"architects"}}); err != nil {
		t.Fatal(err)
	}
	if it, err := s.GetItem(ctx, store.GetItemParams{Kind: 2, ID: 9}); err != nil || it.Name != "Seeing Red (Live)" {
		t.Fatalf("renamed item = %+v, %v", it, err)
	}
	if n, err := s.CopyPlays(ctx, []store.CopyPlaysParams{{DiscordUserID: "1", Kind: 0, ItemID: 7, Plays: 10}, {DiscordUserID: "1", Kind: 2, ItemID: 9, Plays: 3}}); err != nil || n != 2 {
		t.Fatalf("CopyPlays = %d, %v", n, err)
	}
	if err := s.AddPlays(ctx, store.AddPlaysParams{DiscordUserID: "1", Kinds: []int16{0, 2, 2}, ItemIds: []int64{7, 9, 10}, Counts: []int64{2, 1, 1}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		kind int16
		id   int64
		want int64
	}{{0, 7, 12}, {2, 9, 4}, {2, 10, 1}} {
		if n, err := s.UserPlays(ctx, store.UserPlaysParams{DiscordUserID: "1", Kind: c.kind, ItemID: c.id}); err != nil || n != c.want {
			t.Errorf("plays of %d/%d = %d, %v; want %d", c.kind, c.id, n, err, c.want)
		}
	}
	// Substring search by name or artist, through the trigram indexes.
	found, err := s.SearchItems(ctx, store.SearchItemsParams{Kind: 2, Pattern: "%architects%", Lim: 25})
	if err != nil || len(found) != 1 {
		t.Fatalf("search by artist = %+v, %v", found, err)
	}
}

func TestAdvanceCursorIsCompareAndSwap(t *testing.T) {
	ctx := context.Background()
	s := storetest.Open(t)
	if err := s.UpsertLink(ctx, store.UpsertLinkParams{DiscordUserID: "1", FmUsername: "a", AccessToken: "t", CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	// Ten updates race from the same cursor; exactly one may move it.
	var wg sync.WaitGroup
	var mu sync.Mutex
	moved := 0
	for i := range 10 {
		wg.Go(func() {
			err := s.Tx(ctx, func(q *store.Queries) error {
				n, err := q.AdvanceCursor(ctx, store.AdvanceCursorParams{NewAt: 100, NewID: int64(i + 1), UpdatedAt: 1, DiscordUserID: "1", AccessToken: "t"})
				if err == nil && n == 1 {
					mu.Lock()
					moved++
					mu.Unlock()
				}
				return err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if moved != 1 {
		t.Fatalf("cursor moved %d times, want 1", moved)
	}
}

func TestConcurrentStartsMigrateOnce(t *testing.T) {
	ctx := context.Background()
	cfg := storetest.Config(t)
	var wg sync.WaitGroup
	stores := make([]*store.Store, 4)
	errs := make([]error, len(stores))
	for i := range stores {
		wg.Go(func() { stores[i], errs[i] = store.OpenConfig(ctx, cfg.Copy()) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		defer stores[i].Close()
	}
	// Every process sees the same, fully migrated schema.
	if err := stores[3].UpsertLink(ctx, store.UpsertLinkParams{DiscordUserID: "1", FmUsername: "a", AccessToken: "t", CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := stores[0].GetLink(ctx, "1"); err != nil {
		t.Fatal(err)
	}
}

func TestUncappedRebuildMigration(t *testing.T) {
	ctx := context.Background()
	cfg := storetest.Config(t)
	s, err := store.OpenConfig(ctx, cfg.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// A production database before 0003: one indexed link, one never indexed.
	for _, id := range []string{"1", "2"} {
		if err := s.UpsertLink(ctx, store.UpsertLinkParams{DiscordUserID: id, FmUsername: "u" + id, AccessToken: "t" + id, CreatedAt: 1}); err != nil {
			t.Fatal(err)
		}
	}
	now := int64(1798200000)
	if _, err := s.SetIndexed(ctx, store.SetIndexedParams{IndexedAt: now, DiscordUserID: "1", AccessToken: "t1"}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("migrations/0003_rebuild_uncapped.sql")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, cfg.ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "SET search_path = "+cfg.ConnConfig.RuntimeParams["search_path"]+"; "+string(body)); err != nil {
		t.Fatal(err)
	}
	due, err := s.LinksDueFull(ctx, store.LinksDueFullParams{Before: now - 86400, Lim: 10})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range due {
		ids = append(ids, l.DiscordUserID)
	}
	if len(ids) != 2 {
		t.Fatalf("due for a rebuild = %v, want both", ids)
	}
	l1, _ := s.GetLink(ctx, "1")
	l2, _ := s.GetLink(ctx, "2")
	if l1.IndexedAt != 1 || l2.IndexedAt != 0 {
		t.Fatalf("indexed_at = %d and %d; the indexed link must stay indexed, the other untouched", l1.IndexedAt, l2.IndexedAt)
	}
}
