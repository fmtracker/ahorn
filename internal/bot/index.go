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
	// Only in top lists: femme ranks them, the index never counts them.
	kindGenre
	kindCountry
	kindYear
)

func (k kind) String() string {
	return [...]string{"artist", "album", "track", "genre", "country", "year"}[k]
}

// plural is the kind's name in a list's title: "artists", "countries".
func (k kind) plural() string {
	return [...]string{"artists", "albums", "tracks", "genres", "countries", "years"}[k]
}

func (k kind) top() fmtracker.TopKind {
	return [...]fmtracker.TopKind{fmtracker.TopArtists, fmtracker.TopAlbums, fmtracker.TopTracks,
		fmtracker.TopGenres, fmtracker.TopCountries, fmtracker.TopYears}[k]
}

const (
	fullEvery     = 24 * time.Hour
	updateEvery   = 15 * time.Minute
	freshFor      = time.Minute      // a viewer's own counts are brought up to date when older
	freshFirst    = 45 * time.Second // how long a command waits for a first index, large libraries included
	freshUpdate   = 5 * time.Second
	indexTick     = 30 * time.Second
	indexWorkers  = 4
	fullPerTick   = 4
	updatePerTick = 100
	topPage       = 200
	topPageFetch  = 4      // concurrent top-list pages per rebuild
	maxTopItems   = 200000 // per kind; only guards against paging without end
	historyPages  = 10     // further behind than this, a full rebuild is cheaper
)

// claim marks a user as being indexed by this process; release when done. Two processes may still
// index one user at once: rebuilds are idempotent and updates compare and swap the cursor.
func (b *Bot) claim(userID string) (release func(), ok bool) {
	b.indexMu.Lock()
	defer b.indexMu.Unlock()
	if _, busy := b.indexing[userID]; busy {
		return nil, false
	}
	done := make(chan struct{})
	b.indexing[userID] = done
	return func() {
		b.indexMu.Lock()
		delete(b.indexing, userID)
		b.indexMu.Unlock()
		close(done)
	}, true
}

// indexingDone is closed when the index work running for a user ends; nil when none is.
func (b *Bot) indexingDone(userID string) <-chan struct{} {
	b.indexMu.Lock()
	defer b.indexMu.Unlock()
	return b.indexing[userID]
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
	if b.ops.indexPaused.Load() {
		return
	}
	now := time.Now()
	defer func() {
		b.ops.passTook.Store(int64(time.Since(now)))
		b.ops.passEnded.Store(time.Now().UnixNano())
	}()
	full, err := b.Store.LinksDueFull(ctx, store.LinksDueFullParams{Before: now.Add(-fullEvery).Unix(), Now: now.Unix(), Lim: fullPerTick})
	if err != nil {
		b.Log.Error("list links to index", "err", err)
		return
	}
	update, err := b.Store.LinksDueUpdate(ctx, store.LinksDueUpdateParams{Before: now.Add(-updateEvery).Unix(), Now: now.Unix(), Lim: updatePerTick})
	if err != nil {
		b.Log.Error("list links to update", "err", err)
		return
	}
	jobs := make(chan func(), len(full)+len(update))
	for _, l := range full {
		jobs <- func() { b.jobDone(ctx, l, b.fullIndex(ctx, l)) }
	}
	for _, l := range update {
		jobs <- func() { b.jobDone(ctx, l, b.updateIndex(ctx, l)) }
	}
	close(jobs)
	b.ops.indexJobs.Add(int64(len(full) + len(update)))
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

// indexFailure reports whether err is a real failure, worth logging and backing off from, rather
// than work already done elsewhere, a link that is gone or changed, or shutting down.
func indexFailure(err error) bool {
	return err != nil && !errors.Is(err, errBusy) && !errors.Is(err, errRevoked) &&
		!errors.Is(err, errLinkChanged) && !errors.Is(err, context.Canceled)
}

func (b *Bot) logIndexErr(l store.Link, err error) {
	if indexFailure(err) {
		b.ops.indexFailed.Add(1)
		b.Log.Warn("index user", "user", l.DiscordUserID, "err", err)
	}
}

// Backoff after a failed index job: a minute, doubling per failure in a row, at most retryMax.
const retryMax = 6 * time.Hour

func retryDelay(failures int32) time.Duration {
	if failures >= 9 { // 2⁹ minutes is past retryMax already
		return retryMax
	}
	return min(time.Minute<<failures, retryMax)
}

// jobDone logs an indexer job's failure and backs the link off, so links that keep failing do not
// take the queue's first places on every pass.
func (b *Bot) jobDone(ctx context.Context, l store.Link, err error) {
	b.logIndexErr(l, err)
	if !indexFailure(err) {
		return
	}
	retry := time.Now().Add(retryDelay(l.IndexFailures)).Unix()
	if err := b.Store.IndexFailed(context.WithoutCancel(ctx), store.IndexFailedParams{
		RetryAt: retry, DiscordUserID: l.DiscordUserID, AccessToken: l.AccessToken,
	}); err != nil {
		b.Log.Warn("record index failure", "user", l.DiscordUserID, "err", err)
	}
}

var (
	errBusy    = errors.New("already being indexed")
	errRevoked = errors.New("femme no longer knows the token")
)

// freshen brings a viewer's own counts up to date before they are shown, best effort.
func (b *Bot) freshen(ctx context.Context, l store.Link) {
	limit, work := freshUpdate, b.updateIndex
	switch {
	case l.IndexedAt == 0:
		limit, work = freshFirst, b.fullIndex
	case time.Since(time.Unix(l.UpdatedAt, 0)) <= freshFor:
		return
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err := work(ctx, l)
	if errors.Is(err, errBusy) {
		// The indexer is on it already, such as right after /login: wait for it rather than
		// answer without the viewer's plays.
		if done := b.indexingDone(l.DiscordUserID); done != nil {
			select {
			case <-done:
			case <-ctx.Done():
			}
		}
		return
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
	me, err := b.account(ctx, api, l)
	if err != nil {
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

	lists, err := b.allTop(ctx, api, me.Username)
	if err != nil {
		return err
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
	return err // errLinkChanged: unlinked or linked again meanwhile; the new link gets its own rebuild
}

var errLinkChanged = errors.New("link changed while indexing")

// account is whose a link's token is, as femme says now. A token femme no longer knows drops the
// link, and its index by cascade, with errRevoked. A token that may read but not tell whose it is
// keeps what the link knows.
func (b *Bot) account(ctx context.Context, api *fmtracker.Client, l store.Link) (*fmtracker.User, error) {
	me, err := api.Me(ctx)
	switch {
	case errors.Is(err, fmtracker.ErrUnauthorized):
		if _, err := b.Store.DeleteLinkWithToken(ctx, store.DeleteLinkWithTokenParams{DiscordUserID: l.DiscordUserID, AccessToken: l.AccessToken}); err != nil {
			return nil, err
		}
		b.Log.Info("dropped revoked link", "user", l.DiscordUserID)
		return nil, errRevoked
	case errors.Is(err, fmtracker.ErrForbidden):
		return &fmtracker.User{Username: l.FmUsername, IsPrivate: l.IsPrivate}, nil
	case err != nil:
		return nil, err
	}
	return me, nil
}

// updateIndex counts the plays since the cursor.
func (b *Bot) updateIndex(ctx context.Context, l store.Link) error {
	release, ok := b.claim(l.DiscordUserID)
	if !ok {
		return errBusy
	}
	api := b.API.WithToken(l.AccessToken)
	// The privacy setting on every update, not only daily: a profile made private leaves other
	// people's lists within minutes.
	me, err := b.account(ctx, api, l)
	if err != nil {
		release()
		return err
	}
	if me.IsPrivate != l.IsPrivate {
		if err := b.Store.SetPrivate(ctx, store.SetPrivateParams{IsPrivate: me.IsPrivate, DiscordUserID: l.DiscordUserID, AccessToken: l.AccessToken}); err != nil {
			release()
			return err
		}
		l.IsPrivate = me.IsPrivate
	}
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

// allTop is every artist, album and track a user has played, with all-time counts. femme's summary
// says how many there are, so the pages are fetched a few at a time in parallel; femme orders them
// with a unique tiebreak, so offsets neither skip nor repeat entries. Without the summary it pages
// until a short page.
func (b *Bot) allTop(ctx context.Context, api *fmtracker.Client, user string) ([][]fmtracker.TopItem, error) {
	kinds := []kind{kindArtist, kindAlbum, kindTrack}
	counts := []int{-1, -1, -1}
	if s, err := api.Summary(ctx, user, fmtracker.TimeRange{}); err == nil {
		counts = []int{s.Artists, s.Albums, s.Tracks}
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	pages := make([][][]fmtracker.TopItem, len(kinds))
	sem := make(chan struct{}, topPageFetch)
	var wg sync.WaitGroup
	fetch := func(k, page int) ([]fmtracker.TopItem, error) {
		sem <- struct{}{}
		defer func() { <-sem }()
		items, err := api.Top(ctx, user, kinds[k].top(), fmtracker.TopOptions{Limit: topPage, Offset: page * topPage})
		if err != nil {
			cancel(err)
		}
		return items, err
	}
	for k := range kinds {
		if counts[k] < 0 {
			wg.Go(func() { // unknown size: one page after another
				for page := 0; page*topPage < maxTopItems; page++ {
					items, err := fetch(k, page)
					if err != nil {
						return
					}
					pages[k] = append(pages[k], items)
					if len(items) < topPage {
						return
					}
				}
			})
			continue
		}
		n := min(counts[k], maxTopItems)
		pages[k] = make([][]fmtracker.TopItem, (n+topPage-1)/topPage)
		for page := range pages[k] {
			wg.Go(func() { pages[k][page], _ = fetch(k, page) })
		}
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}

	lists := make([][]fmtracker.TopItem, len(kinds))
	for k := range kinds {
		for _, items := range pages[k] {
			lists[k] = append(lists[k], items...)
		}
		if counts[k] >= 0 && len(lists[k]) < min(counts[k], maxTopItems) {
			// Plays changing while the pages were read; the next rebuild catches up.
			b.Log.Warn("top list shorter than the summary", "user", user, "kind", kinds[k], "got", len(lists[k]), "want", counts[k])
		}
	}
	return lists, nil
}
