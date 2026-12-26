package bot

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"

	"github.com/elisiei/ahorn/internal/store"
)

const (
	updateCooldown = 2 * time.Minute
	updateTimeout  = 2 * time.Minute
)

// onUpdate rebuilds the caller's index now, for when plays were synced or imported with past dates.
func (b *Bot) onUpdate(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	link, err := b.link(e.Ctx, e.User().ID)
	if errors.Is(err, errNoLink) {
		return e.CreateMessage(notLinked(true, "").create(true))
	}
	if err != nil {
		return err
	}
	if since := time.Since(time.Unix(link.IndexedAt, 0)); since < updateCooldown {
		return e.CreateMessage(notice(colorMuted, "Already up to date",
			fmt.Sprintf("Your plays were indexed %s. Try again %s.", timestamp(link.IndexedAt, "R"),
				timestamp(time.Unix(link.IndexedAt, 0).Add(updateCooldown).Unix(), "R")), "").create(true))
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(e.Ctx, updateTimeout)
	defer cancel()
	start := time.Now()
	err = b.fullIndex(ctx, link)
	switch {
	case errors.Is(err, errBusy):
		return edit(e, notice(colorMuted, "Already updating", "Your plays are being indexed right now. Try again in a minute.", ""))
	case errors.Is(err, errRevoked):
		return edit(e, revokedCard)
	case errors.Is(err, errLinkChanged):
		return edit(e, notice(colorMuted, "Your link changed", "Your account was unlinked or linked again while updating. Run `/update` again if you need to.", ""))
	case err != nil:
		b.Log.Warn("update index", "user", link.DiscordUserID, "err", err)
		return edit(e, b.apiFailure(ctx, reader{api: b.API.WithToken(link.AccessToken), owner: e.User().ID, token: link.AccessToken}, link.FmUsername, err))
	}
	counts, err := b.Store.CountIndexed(e.Ctx, link.DiscordUserID)
	if err != nil {
		return err
	}
	return edit(e, renderUpdated(counts, time.Since(start)))
}

func renderUpdated(counts []store.CountIndexedRow, took time.Duration) view {
	n := map[kind]int64{}
	for _, c := range counts {
		n[kind(c.Kind)] = c.Items
	}
	return notice(colorOK, "Plays updated",
		fmt.Sprintf("Indexed **%s** artists, **%s** albums and **%s** tracks. Who Knows and overviews use them now.",
			num(n[kindArtist]), num(n[kindAlbum]), num(n[kindTrack])),
		fmt.Sprintf("Took %.1fs. ahorn notices synced, imported and deleted plays by itself within 15 minutes; corrections at the next daily rebuild.", took.Seconds()))
}
