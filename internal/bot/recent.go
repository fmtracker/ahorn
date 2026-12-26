package bot

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/elisiei/ahorn/internal/store"
	fmtracker "github.com/fmtracker/libgo"
)

const recentPageSize = 10

func (b *Bot) onRecent(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	target := e.User()
	if u, ok := d.OptUser("user"); ok {
		target = u
	}
	link, ok, err := b.targetLink(e.Ctx, e, target)
	if !ok {
		return err
	}
	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	v, ok := b.recentPage(e.Ctx, e.User().ID, target.ID, link, 1, "")
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

// onFMRecent is the "Recent plays" button under /fm: a private list for whoever pressed it.
func (b *Bot) onFMRecent(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	target, err := snowflake.Parse(e.Vars["target"])
	if err != nil {
		return err
	}
	link, err := b.link(e.Ctx, target)
	if err != nil {
		return e.CreateMessage(notice(colorMuted, "Not linked anymore", "That account was unlinked from ahorn.", "").create(true))
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	v, _ := b.recentPage(e.Ctx, e.User().ID, target, link, 1, "")
	return edit(e, v)
}

// onRecentPage flips pages. Only the person who opened the list may flip it.
func (b *Bot) onRecentPage(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	owner, err1 := snowflake.Parse(e.Vars["owner"])
	target, err2 := snowflake.Parse(e.Vars["target"])
	page, err3 := strconv.Atoi(e.Vars["page"])
	cursor := e.Vars["cursor"]
	if err1 != nil || err2 != nil || err3 != nil || page < 1 || !validCursor(cursor) {
		return fmt.Errorf("bad recent button %q", e.Data.CustomID())
	}
	if cursor == "-" {
		cursor = ""
	}
	if e.User().ID != owner {
		return e.CreateMessage(notice(colorMuted, "Not your list", "Run `/recent` to browse on your own.", "").create(true))
	}
	link, err := b.link(e.Ctx, target)
	if err != nil {
		return e.UpdateMessage(notice(colorMuted, "Not linked anymore", "That account was unlinked from ahorn.", "").update())
	}
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	v, ok := b.recentPage(e.Ctx, owner, target, link, page, cursor)
	if !ok {
		// Keep the current page and explain privately.
		_, err := e.CreateFollowupMessage(v.create(true))
		return err
	}
	return edit(e, v)
}

// validCursor accepts femme's "<micros>_<id>" history cursors and "-" for the newest page.
func validCursor(c string) bool {
	if c == "-" {
		return true
	}
	at, id, ok := strings.Cut(c, "_")
	return ok && digits(at) && digits(id)
}

func digits(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// recentPage loads and renders one page. ok is false when v is an error card.
func (b *Bot) recentPage(ctx context.Context, viewer, target snowflake.ID, link store.Link, page int, cursor string) (v view, ok bool) {
	rd := b.readerFor(ctx, viewer, link)
	history, err := rd.api.History(ctx, link.FmUsername, fmtracker.HistoryOptions{Limit: recentPageSize, Before: cursor})
	if err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	r := recentView{Site: b.site, Owner: viewer, Target: target, Username: link.FmUsername, Page: page, Scrobbles: history.Scrobbles, Next: history.Next}
	if len(history.Scrobbles) > 0 {
		s := history.Scrobbles[0]
		r.Cover = b.cover(ctx, s.Artist, s.Album)
	}
	return fitted(r.Site, func(s site) view { r.Site = s; return renderRecent(r) }), true
}

type recentView struct {
	Site          site
	Owner, Target snowflake.ID
	Username      string
	Page          int
	Scrobbles     []fmtracker.Scrobble
	Next          string // empty on the last page
	Cover         *cover
}

func renderRecent(r recentView) view {
	user := r.Site.user(r.Username, 64)
	base := fmt.Sprintf("/recent/%s/%s", r.Owner, r.Target)
	newest := discord.NewSecondaryButton("Newest", base+"/1/-").WithEmoji(discord.ComponentEmoji{Name: "⏮️"})
	if r.Page == 1 {
		newest = discord.NewSecondaryButton("Refresh", base+"/1/-").WithEmoji(discord.ComponentEmoji{Name: "🔄"})
	}

	if len(r.Scrobbles) == 0 {
		title, body := "No plays yet", "Plays show up here once a player scrobbles to FmTracker."
		if r.Page > 1 {
			title, body = "That's everything", "There are no older plays."
		}
		return card(colorMuted,
			discord.NewTextDisplay(fmt.Sprintf("-# %s\n### %s\n%s", user, title, body)),
			discord.NewActionRow(newest),
		)
	}

	lines := make([]string, len(r.Scrobbles))
	for i, s := range r.Scrobbles {
		sub := timestamp(s.ListenedAt.Unix(), "R")
		if s.Album != nil {
			sub = "*" + r.Site.item(kindAlbum, s.Album.ID, s.Album.Title, 50) + "* · " + sub
		}
		lines[i] = fmt.Sprintf("**%s** — %s\n-# %s", r.Site.item(kindTrack, s.Track.ID, s.Track.Title, 60), r.Site.item(kindArtist, s.Artist.ID, s.Artist.Name, 40), sub)
	}

	older := discord.NewSecondaryButton("Older", fmt.Sprintf("%s/%d/end", base, r.Page+1)).
		WithEmoji(discord.ComponentEmoji{Name: "▶️"}).WithDisabled(true)
	if r.Next != "" && validCursor(r.Next) {
		older = older.WithCustomID(fmt.Sprintf("%s/%d/%s", base, r.Page+1, r.Next)).WithDisabled(false)
	}

	accent := colorBrand
	if r.Cover != nil {
		accent = r.Cover.Color
	}
	parts := section(r.Cover, "-# "+user, "### Recent plays", fmt.Sprintf("-# page %d", r.Page))
	parts = append(parts,
		discord.NewSmallSeparator(),
		discord.NewTextDisplay(strings.Join(lines, "\n")),
		discord.NewSmallSeparator(),
		discord.NewActionRow(newest, older),
	)
	v := card(accent, parts...)
	if r.Cover != nil {
		v.Files = []*discord.File{r.Cover.file()}
	}
	return v
}
