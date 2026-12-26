package bot

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/elisiei/ahorn/internal/store"
)

// ahorn runs without the privileged members intent, so it learns who is in a server from their
// interactions there, and checks members it has not seen for a while before listing them.

const (
	seenEvery    = 10 * time.Minute   // how often one member's sighting is written
	verifyAfter  = 7 * 24 * time.Hour // unseen this long, membership is checked with Discord
	guildNameTTL = time.Hour
)

type sighting struct{ guild, user snowflake.ID }

// seeMembers records the member behind every interaction in a server.
func (b *Bot) seeMembers(next handler.Handler) handler.Handler {
	return func(e *handler.InteractionEvent) error {
		if gid, m := e.GuildID(), e.Member(); gid != nil && m != nil && e.Type() != discord.InteractionTypeAutocomplete {
			b.see(e.Ctx, *gid, m.Member)
		}
		return next(e)
	}
}

func (b *Bot) see(ctx context.Context, guildID snowflake.ID, m discord.Member) {
	key := sighting{guildID, m.User.ID}
	b.seenMu.Lock()
	last, recent := b.seen[key]
	if !recent || time.Since(last) > seenEvery {
		b.seen[key] = time.Now()
	}
	b.seenMu.Unlock()
	if recent && time.Since(last) <= seenEvery {
		return
	}
	if err := b.Store.SeeGuildUser(ctx, store.SeeGuildUserParams{
		GuildID: guildID.String(), DiscordUserID: m.User.ID.String(), DisplayName: m.EffectiveName(), SeenAt: time.Now().Unix(),
	}); err != nil {
		b.Log.Warn("record server member", "guild", guildID, "err", err)
	}
}

// stillMember checks with Discord whether someone not seen lately is still in the server, and
// forgets them when they left. Unknown answers, such as when only the user installed ahorn, keep
// them.
func (b *Bot) stillMember(ctx context.Context, rst rest.Rest, guildID snowflake.ID, row *store.WhoKnowsGuildRow) bool {
	if time.Since(time.Unix(row.SeenAt, 0)) < verifyAfter || rst == nil {
		return true
	}
	userID, err := snowflake.Parse(row.DiscordUserID)
	if err != nil {
		return true
	}
	m, err := rst.GetMember(guildID, userID, rest.WithCtx(ctx))
	var restErr *rest.Error
	switch {
	case err == nil:
		b.see(ctx, guildID, *m)
		row.DisplayName = m.EffectiveName()
		return true
	case errors.As(err, &restErr) && restErr.Code == rest.JSONErrorCodeUnknownMember:
		if err := b.Store.DeleteGuildUser(ctx, store.DeleteGuildUserParams{GuildID: guildID.String(), DiscordUserID: row.DiscordUserID}); err != nil {
			b.Log.Warn("forget server member", "guild", guildID, "err", err)
		}
		return false
	default:
		return true
	}
}

// verified filters rows to members still in the server, checking stale ones in parallel.
func (b *Bot) verified(ctx context.Context, rst rest.Rest, guildID snowflake.ID, rows []store.WhoKnowsGuildRow) []store.WhoKnowsGuildRow {
	keep := make([]bool, len(rows))
	var wg sync.WaitGroup
	for i := range rows {
		wg.Go(func() { keep[i] = b.stillMember(ctx, rst, guildID, &rows[i]) })
	}
	wg.Wait()
	out := rows[:0:0]
	for i, row := range rows {
		if keep[i] {
			out = append(out, row)
		}
	}
	return out
}

type guildName struct {
	name    string
	expires time.Time
}

// guildName is the server's name, or "this server" when Discord does not tell ahorn, such as
// when only the user installed it.
func (b *Bot) guildName(ctx context.Context, rst rest.Rest, guildID snowflake.ID) string {
	b.seenMu.Lock()
	cached, ok := b.guildNames[guildID]
	b.seenMu.Unlock()
	if ok && time.Now().Before(cached.expires) {
		return cached.name
	}
	name := "this server"
	if rst != nil {
		if g, err := rst.GetGuild(guildID, false, rest.WithCtx(ctx)); err == nil {
			name = g.Name
		}
	}
	b.seenMu.Lock()
	b.guildNames[guildID] = guildName{name: name, expires: time.Now().Add(guildNameTTL)}
	b.seenMu.Unlock()
	return name
}

// Housekeep prunes remembered sightings and server names, and follows presence changes made by
// other processes, until ctx is done. main runs it in every process, so memory stays bounded with
// the indexer off too.
func (b *Bot) Housekeep(ctx context.Context) {
	prune := time.NewTicker(seenEvery)
	defer prune.Stop()
	follow := time.NewTicker(presenceSync)
	defer follow.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-prune.C:
			b.pruneSeen()
		case <-follow.C:
			b.syncPresence(ctx)
		}
	}
}

// pruneSeen forgets sightings old enough to be written again anyway, and expired server names.
func (b *Bot) pruneSeen() {
	b.seenMu.Lock()
	defer b.seenMu.Unlock()
	for k, at := range b.seen {
		if time.Since(at) > seenEvery {
			delete(b.seen, k)
		}
	}
	for id, g := range b.guildNames {
		if time.Now().After(g.expires) {
			delete(b.guildNames, id)
		}
	}
}
