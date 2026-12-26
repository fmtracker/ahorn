package bot

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/chart"
	"github.com/elisiei/ahorn/internal/store"
)

// /chart is a grid of a user's most played album covers over a period.

const (
	collageFile  = "chart.jpg"
	coverFetches = 8 // covers fetched at once for a collage
)

func collageSizeChoices() []discord.ApplicationCommandOptionChoiceInt {
	var out []discord.ApplicationCommandOptionChoiceInt
	for n := 3; n <= 5; n++ {
		out = append(out, discord.ApplicationCommandOptionChoiceInt{Name: fmt.Sprintf("%d×%d", n, n), Value: n})
	}
	return out
}

func (b *Bot) onChart(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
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
	size := 3
	if n, ok := d.OptInt("size"); ok && n >= 3 && n <= 5 {
		size = n
	}
	p := periodOf("7d") // as fmbot: the week, unless asked otherwise
	if key, ok := d.OptString("period"); ok {
		p = periodOf(key)
	}
	v, ok := b.collage(e.Ctx, e.User().ID, target.ID, link, size, p)
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

// onChartPeriod switches a chart's period: /chartp/{owner}/{target}/{size}.
func (b *Bot) onChartPeriod(data discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(discord.StringSelectMenuInteractionData)
	owner, err1 := snowflake.Parse(e.Vars["owner"])
	target, err2 := snowflake.Parse(e.Vars["target"])
	size, err3 := strconv.Atoi(e.Vars["size"])
	if !ok || len(sel.Values) == 0 || err1 != nil || err2 != nil || err3 != nil || size < 3 || size > 5 {
		return fmt.Errorf("bad chart menu %q", e.Data.CustomID())
	}
	if owner != e.User().ID {
		return e.CreateMessage(notice(colorMuted, "Not your chart", "Run `/chart` to make your own.", "").create(true))
	}
	link, err := b.link(e.Ctx, target)
	if err != nil {
		return e.CreateMessage(notice(colorMuted, "Not linked anymore", "That account was unlinked from ahorn.", "").create(true))
	}
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	v, ok := b.collage(e.Ctx, owner, target, link, size, periodOf(sel.Values[0]))
	if !ok {
		_, err := e.CreateFollowupMessage(v.create(true))
		return err
	}
	return edit(e, v)
}

type collageView struct {
	Site          site
	Owner, Target snowflake.ID
	Username      string
	Size          int
	Period        period
	Albums        []fmtracker.TopItem
	Image         []byte
}

func (b *Bot) collage(ctx context.Context, viewer, target snowflake.ID, link store.Link, size int, p period) (view, bool) {
	rd := b.readerFor(ctx, viewer, link)
	profile, err := rd.api.Profile(ctx, link.FmUsername)
	if err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	ttl := windowTTL
	if p.Days == 0 {
		ttl = allTimeTTL
	}
	ver := versionOf(rd, link, profile.Plays)
	albums, err := cached(b, ver.key("collage-top", p.Key, size), ttl, func() ([]fmtracker.TopItem, error) {
		return rd.api.Top(ctx, link.FmUsername, fmtracker.TopAlbums, fmtracker.TopOptions{
			TimeRange: fmtracker.TimeRange{From: p.since(time.Now())}, Limit: size * size,
		})
	})
	if err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	c := collageView{Site: b.site, Owner: viewer, Target: target, Username: link.FmUsername, Size: size, Period: p, Albums: albums}
	if len(albums) > 0 {
		// The same albums give the same image, so it is kept as long as the list is.
		c.Image, err = cached(b, ver.key("collage", p.Key, size), ttl, func() ([]byte, error) {
			tiles := b.collageTiles(ctx, albums)
			return b.render(func() ([]byte, error) { return chart.Collage(tiles, size) })
		})
		if err != nil {
			b.Log.Warn("render chart", "err", err)
			return errorCard("Chart unavailable", "The image could not be made. Try again in a moment."), false
		}
	}
	return renderCollage(c), true
}

// collageTiles fetches the albums' covers a few at a time; covers femme lacks get a placeholder.
func (b *Bot) collageTiles(ctx context.Context, albums []fmtracker.TopItem) []chart.Tile {
	tiles := make([]chart.Tile, len(albums))
	sem := make(chan struct{}, coverFetches)
	var wg sync.WaitGroup
	for i, a := range albums {
		tiles[i] = chart.Tile{Title: a.Name, Subtitle: a.Artist, Note: plural(a.Plays, "play")}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			if cv := b.cover(ctx, fmtracker.Named{Name: a.Artist}, &fmtracker.Titled{ID: a.ID, Title: a.Name}); cv != nil {
				tiles[i].Cover = cv.Data
			}
		})
	}
	wg.Wait()
	return tiles
}

func renderCollage(c collageView) view {
	var total int
	for _, a := range c.Albums {
		total += a.Plays
	}
	parts := []discord.ContainerSubComponent{discord.NewTextDisplay(fmt.Sprintf("-# 🖼️ Album chart · %s\n## %s\n-# %d×%d · %s · %s",
		strings.ToLower(c.Period.Label), c.Site.user(c.Username, 40), c.Size, c.Size, plural(len(c.Albums), "album"), plural(total, "play")))}
	if c.Image != nil {
		var alt []string
		for _, a := range c.Albums {
			alt = append(alt, a.Name+" by "+a.Artist)
		}
		parts = append(parts, discord.NewMediaGallery(discord.MediaGalleryItem{
			Media:       discord.UnfurledMediaItem{URL: "attachment://" + collageFile},
			Description: clip("Covers of "+strings.Join(alt, ", "), maxAltText),
		}))
	} else {
		parts = append(parts, discord.NewTextDisplay("No albums played in this period."))
	}
	options := make([]discord.StringSelectMenuOption, len(periods))
	for i, p := range periods {
		options[i] = discord.NewStringSelectMenuOption(p.Label, p.Key).WithDefault(p.Key == c.Period.Key)
	}
	parts = append(parts, discord.NewActionRow(discord.NewStringSelectMenu(fmt.Sprintf("/chartp/%s/%s/%d", c.Owner, c.Target, c.Size), "Period", options...)))
	v := card(colorBrand, parts...)
	if c.Image != nil {
		v.Files = []*discord.File{discord.NewFile(collageFile, "", bytes.NewReader(c.Image))}
	}
	return v
}
