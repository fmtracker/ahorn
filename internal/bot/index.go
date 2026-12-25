package bot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// The play index: femme has no "plays of user X for artist Y" call, so ahorn keeps each linked
// user's counts locally. A full rebuild reads their exact all-time top lists; in between, new
// plays are counted from their history. The daily rebuild corrects what history cannot see, such
// as deleted or back-dated plays.

// kind is what an index row counts.
type kind int16

const (
	kindArtist kind = iota
	kindAlbum
	kindTrack
)

func (k kind) String() string { return [...]string{"artist", "album", "track"}[k] }

func (k kind) top() fmtracker.TopKind {
	return [...]fmtracker.TopKind{fmtracker.TopArtists, fmtracker.TopAlbums, fmtracker.TopTracks}[k]
}

const (
	fullEvery     = 24 * time.Hour
	updateEvery   = 15 * time.Minute
	freshFor      = time.Minute // a viewer's own counts are brought up to date when older
	indexTick     = 30 * time.Second
	indexWorkers  = 4
	fullPerTick   = 4
	updatePerTick = 100
	topPage       = 200
	historyPages  = 10 // further behind than this, a full rebuild is cheaper
)

// How many entries of each top list a full rebuild keeps.
var topCap = [...]int{kindArtist: 2000, kindAlbum: 2000, kindTrack: 3000}

// claim marks a user as being indexed by this process; release when done. Two processes may still
// index one user at once: rebuilds are idempotent and updates compare and swap the cursor.
func (b *Bot) claim(userID string) (release func(), ok bool) {
	b.indexMu.Lock()
	defer b.indexMu.Unlock()
	if b.indexing[userID] {
		return nil, false
	}
	b.indexing[userID] = true
	return func() {
		b.indexMu.Lock()
		delete(b.indexing, userID)
		b.indexMu.Unlock()
	}, true
}

// RunIndexer keeps the index current until ctx is done.
func (b *Bot) RunIndexer(ctx context.Context) {
	ticker := time.NewTicker(indexTick)
	defer ticker.Stop()
	for {
		b.indexDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-b.kick:
		}
	}
}

func (b *Bot) indexDue(ctx context.Context) {
	b.pruneSeen()
	now := time.Now()
	full, err := b.Store.LinksDueFull(ctx, store.LinksDueFullParams{Before: now.Add(-fullEvery).Unix(), Lim: fullPerTick})
	if err != nil {
		b.Log.Error("list links to index", "err", err)
		return
	}
	update, err := b.Store.LinksDueUpdate(ctx, store.LinksDueUpdateParams{Before: now.Add(-updateEvery).Unix(), Lim: updatePerTick})
	if err != nil {
		b.Log.Error("list links to update", "err", err)
		return
	}
	jobs := make(chan func(), len(full)+len(update))
	for _, l := range full {
		jobs <- func() { b.logIndexErr(l, b.fullIndex(ctx, l)) }
	}
	for _, l := range update {
		jobs <- func() { b.logIndexErr(l, b.updateIndex(ctx, l)) }
	}
	close(jobs)
	var wg sync.WaitGroup
	for range indexWorkers {
		wg.Go(func() {
			for job := range jobs {
				job()
			}
		})
	}
	wg.Wait()
}

func (b *Bot) logIndexErr(l store.Link, err error) {
	if err != nil && !errors.Is(err, errBusy) && !errors.Is(err, context.Canceled) {
		b.Log.Warn("index user", "user", l.DiscordUserID, "err", err)
	}
}

var errBusy = errors.New("already being indexed")

// freshen brings a viewer's own counts up to date before they are shown, best effort.
func (b *Bot) freshen(ctx context.Context, l store.Link) {
	var err error
	switch {
	case l.IndexedAt == 0:
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		err = b.fullIndex(ctx, l)
	case time.Since(time.Unix(l.UpdatedAt, 0)) > freshFor:
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		err = b.updateIndex(ctx, l)
	}
	b.logIndexErr(l, err)
}

// fullIndex rebuilds a user's counts from their all-time top lists.
func (b *Bot) fullIndex(ctx context.Context, l store.Link) error {
	release, ok := b.claim(l.DiscordUserID)
	if !ok {
		return errBusy
	}
	defer release()

	api := b.API.WithToken(l.AccessToken)
	me, err := api.Me(ctx)
	switch {
	case errors.Is(err, fmtracker.ErrUnauthorized):
		// Revoked on femme: the link and, by cascade, its index go.
		return b.Store.DeleteLinkWithToken(ctx, store.DeleteLinkWithTokenParams{DiscordUserID: l.DiscordUserID, AccessToken: l.AccessToken})
	case errors.Is(err, fmtracker.ErrForbidden):
		// A token that may read but not tell whose it is: keep what the link knows.
		me = &fmtracker.User{Username: l.FmUsername, IsPrivate: l.IsPrivate}
	case err != nil:
		return err
	}
	// The total and the newest play before reading the lists; later plays are counted by updates.
	profile, err := api.Profile(ctx, me.Username)
	if err != nil {
		return err
	}
	newest, err := api.History(ctx, me.Username, fmtracker.HistoryOptions{Limit: 1})
	if err != nil {
		return err
	}
	var cursorAt, cursorID int64
	if len(newest.Scrobbles) > 0 {
		cursorAt, cursorID = newest.Scrobbles[0].ListenedAt.Unix(), newest.Scrobbles[0].ID
	}

	lists := make([][]fmtracker.TopItem, len(topCap))
	for k := range topCap {
		for offset := 0; offset < topCap[k]; offset += topPage {
			page, err := api.Top(ctx, me.Username, kind(k).top(), fmtracker.TopOptions{Limit: topPage, Offset: offset})
			if err != nil {
				return err
			}
			lists[k] = append(lists[k], page...)
			if len(page) < topPage {
				break
			}
		}
	}

	var names []itemRow
	var counts []store.CopyPlaysParams
	seen := map[itemKey]bool{}
	for k, list := range lists {
		for _, it := range list {
			key := itemKey{kind(k), it.ID}
			// Offset paging can repeat an entry when ranks shift between pages; COPY would refuse it.
			if it.ID == 0 || seen[key] {
				continue
			}
			seen[key] = true
			names = append(names, itemRow{key, it.Name, it.Artist})
			counts = append(counts, store.CopyPlaysParams{DiscordUserID: l.DiscordUserID, Kind: int16(k), ItemID: it.ID, Plays: int64(it.Plays)})
		}
	}

	now := time.Now().Unix()
	err = b.Store.Tx(ctx, func(q *store.Queries) error {
		// Every index writer locks in the same order: the link row, then items, then plays. The
		// link row also serializes rebuilds of one user across processes.
		n, err := q.SetIndexed(ctx, store.SetIndexedParams{
			IndexedAt: now, CursorAt: cursorAt, CursorID: cursorID, IsPrivate: me.IsPrivate, PlayTotal: int64(profile.Plays),
			DiscordUserID: l.DiscordUserID, AccessToken: l.AccessToken,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return errLinkChanged
		}
		if err := upsertItems(ctx, q, names); err != nil {
			return err
		}
		if err := q.DeletePlays(ctx, l.DiscordUserID); err != nil {
			return err
		}
		_, err = q.CopyPlays(ctx, counts)
		return err
	})
	if errors.Is(err, errLinkChanged) {
		return nil // unlinked or linked again meanwhile; the new link gets its own rebuild
	}
	return err
}

var errLinkChanged = errors.New("link changed while indexing")

// updateIndex counts the plays since the cursor.
func (b *Bot) updateIndex(ctx context.Context, l store.Link) error {
	release, ok := b.claim(l.DiscordUserID)
	if !ok {
		return errBusy
	}
	api := b.API.WithToken(l.AccessToken)
	// femme's total first: plays arriving after it can only make the new ones more, not fewer.
	profile, err := api.Profile(ctx, l.FmUsername)
	if err != nil {
		release()
		return err
	}
	fresh, reached, err := newPlays(ctx, api, l)
	if err != nil {
		release()
		return err
	}
	if reason := stale(l, int64(profile.Plays), reached, len(fresh)); reason != "" {
		release()
		b.Log.Info("rebuilding index", "user", l.DiscordUserID, "why", reason)
		return b.fullIndex(ctx, l)
	}
	defer release()
	now := time.Now().Unix()
	if len(fresh) == 0 {
		return b.Store.TouchUpdated(ctx, store.TouchUpdatedParams{UpdatedAt: now, DiscordUserID: l.DiscordUserID})
	}
	names, adds := tally(fresh)
	return b.Store.Tx(ctx, func(q *store.Queries) error {
		moved, err := q.AdvanceCursor(ctx, store.AdvanceCursorParams{
			NewAt: fresh[0].ListenedAt.Unix(), NewID: fresh[0].ID, UpdatedAt: now, Added: int64(len(fresh)),
			DiscordUserID: l.DiscordUserID, AccessToken: l.AccessToken, OldAt: l.CursorAt, OldID: l.CursorID,
		})
		if err != nil || moved == 0 {
			return err // someone else counted them, or the link changed
		}
		if err := upsertItems(ctx, q, names); err != nil {
			return err
		}
		adds.DiscordUserID = l.DiscordUserID
		return q.AddPlays(ctx, adds)
	})
}

// newPlays pages through history, newest first, down to the cursor. reached is false when the
// cursor is further back than historyPages.
func newPlays(ctx context.Context, api *fmtracker.Client, l store.Link) (fresh []fmtracker.Scrobble, reached bool, err error) {
	opts := fmtracker.HistoryOptions{Limit: topPage}
	for range historyPages {
		page, err := api.History(ctx, l.FmUsername, opts)
		if err != nil {
			return nil, false, err
		}
		for _, s := range page.Scrobbles {
			// The cursor play itself, or anything older if it was deleted, ends the new ones.
			if s.ID == l.CursorID || s.ListenedAt.Unix() < l.CursorAt {
				return fresh, true, nil
			}
			fresh = append(fresh, s)
		}
		if page.Next == "" {
			return fresh, true, nil
		}
		opts.Before = page.Next
	}
	return nil, false, nil
}

type itemKey struct {
	kind kind
	id   int64
}

type itemRow struct {
	itemKey
	name, artist string
}

// tally turns plays into the items they name and the counts to add, one row per item, in key order.
func tally(plays []fmtracker.Scrobble) ([]itemRow, store.AddPlaysParams) {
	names := map[itemKey]itemRow{}
	counts := map[itemKey]int64{}
	add := func(k kind, id int64, name, artist string) {
		if id == 0 { // femme has not identified it; one shared row would mix them all up
			return
		}
		key := itemKey{k, id}
		if _, ok := names[key]; !ok { // history is newest first, so the newest name wins
			names[key] = itemRow{key, name, artist}
		}
		counts[key]++
	}
	for _, s := range plays {
		add(kindArtist, s.Artist.ID, s.Artist.Name, "")
		add(kindTrack, s.Track.ID, s.Track.Title, s.Artist.Name)
		if s.Album != nil {
			add(kindAlbum, s.Album.ID, s.Album.Title, s.Artist.Name)
		}
	}
	rows := slices.Collect(maps.Values(names))
	sortItems(rows)
	var adds store.AddPlaysParams
	for _, r := range rows {
		adds.Kinds = append(adds.Kinds, int16(r.kind))
		adds.ItemIds = append(adds.ItemIds, r.id)
		adds.Counts = append(adds.Counts, counts[r.itemKey])
	}
	return rows, adds
}

func sortItems(rows []itemRow) {
	slices.SortFunc(rows, func(a, b itemRow) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.id, b.id))
	})
}

// upsertItems names items in one statement. Rows go in key order, so concurrent transactions lock
// shared items in the same order and cannot deadlock. Each key must appear once.
func upsertItems(ctx context.Context, q *store.Queries, rows []itemRow) error {
	if len(rows) == 0 {
		return nil
	}
	sortItems(rows)
	p := store.UpsertItemsParams{}
	for _, r := range rows {
		p.Kinds = append(p.Kinds, int16(r.kind))
		p.Ids = append(p.Ids, r.id)
		p.Names = append(p.Names, r.name)
		p.Artists = append(p.Artists, r.artist)
		p.NameKeys = append(p.NameKeys, strings.ToLower(r.name))
		p.ArtistKeys = append(p.ArtistKeys, strings.ToLower(r.artist))
	}
	return q.UpsertItems(ctx, p)
}

// article is "an artist", "an album" or "a track".
func article(k kind) string {
	if k == kindTrack {
		return "a track"
	}
	return "an " + k.String()
}

// stale says why updating from history is not enough, or "" when it is. Updates only see plays
// newer than the cursor; femme's total also counts plays synced or imported with past dates, and
// drops deleted ones.
func stale(l store.Link, femmeTotal int64, reached bool, fresh int) string {
	switch {
	case !reached:
		return "too far behind"
	case femmeTotal > l.PlayTotal+int64(fresh):
		return fmt.Sprintf("femme has %d plays the index cannot see, such as synced or imported ones", femmeTotal-l.PlayTotal-int64(fresh))
	case femmeTotal < l.PlayTotal:
		return fmt.Sprintf("%d plays were deleted", l.PlayTotal-femmeTotal)
	}
	return ""
}
