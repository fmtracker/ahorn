package bot

import (
	"context"
	"errors"
	"slices"

	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// femme joins an artist that is there under several names into one, for everyone: the old id
// answers with the new id and name, the old artist's albums and tracks move over, and those of a
// title both had are merged and their old ids go. Nobody's play total changes, so updates cannot
// tell; the index would hold the old ids until each user's daily rebuild. ahorn notices instead
// when femme answers for an item it asked about by id.

// retire puts right an index item femme no longer has: id joined into the artist into, or, with
// into 0, merged away. Counts of a joined artist move to the new id at once, so Who Knows stays
// right; everyone who counted it is rebuilt, which fixes their albums and tracks too. Best effort:
// the daily rebuild catches what this misses.
func (b *Bot) retire(ctx context.Context, k kind, id, into int64, name string) {
	ctx = context.WithoutCancel(ctx) // the asker leaving must not stop it halfway
	var queued int64
	err := b.Store.Tx(ctx, func(q *store.Queries) error {
		// Index writers lock links, then items, then plays; so does this.
		var err error
		if queued, err = q.QueueRebuildForItem(ctx, store.QueueRebuildForItemParams{Kind: int16(k), ItemID: id}); err != nil {
			return err
		}
		ids := []int64{id}
		if into != 0 {
			ids = append(ids, into)
		}
		slices.Sort(ids)
		if _, err := q.LockItems(ctx, store.LockItemsParams{Kind: int16(k), Ids: ids}); err != nil {
			return err
		}
		if into != 0 {
			if err := upsertItems(ctx, q, []itemRow{{itemKey{k, into}, name, ""}}); err != nil {
				return err
			}
			if err := q.MovePlays(ctx, store.MovePlaysParams{IntoID: into, Kind: int16(k), ItemID: id}); err != nil {
				return err
			}
		}
		if err := q.DeleteItemPlays(ctx, store.DeleteItemPlaysParams{Kind: int16(k), ItemID: id}); err != nil {
			return err
		}
		return q.DeleteItem(ctx, store.DeleteItemParams{Kind: int16(k), ID: id})
	})
	if err != nil {
		b.Log.Warn("retire joined item", "kind", k, "id", id, "into", into, "err", err)
		return
	}
	if queued > 0 {
		b.Log.Info("femme joined an item", "kind", k, "id", id, "into", into, "rebuilding", queued)
		b.wake()
	}
}

// retireIfGone retires an item femme says does not exist: an album or track merged away by a
// join. Nothing happens for items the index never had.
func (b *Bot) retireIfGone(ctx context.Context, it item, err error) {
	if errors.Is(err, fmtracker.ErrNotFound) && it.Kind <= kindTrack {
		b.retire(ctx, it.Kind, it.ID, 0, "")
	}
}
