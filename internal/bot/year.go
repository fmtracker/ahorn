package bot

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// /year is a year in review: totals, favourites, genres and the busiest month, in UTC.

const (
	firstYear  = 2002 // Last.fm's first; older imported plays are rare
	yearListed = 5
)

func (b *Bot) onYear(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	target := e.User()
	if u, ok := d.OptUser("user"); ok {
		target = u
	}
	link, ok, err := b.targetLink(e.Ctx, e, target)
	if !ok {
		return err
	}
	year := time.Now().UTC().Year()
	if y, ok := d.OptInt("year"); ok {
		if y < firstYear || y > year {
			return e.CreateMessage(notice(colorMuted, "Pick another year", fmt.Sprintf("Years from %d to %d.", firstYear, year), "").create(true))
		}
		year = y
	}
	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	v, ok := b.yearInReview(e.Ctx, e.User().ID, target.ID, link, year)
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

type yearView struct {
	Site           site
	Username       string
	Year           int
	Now            time.Time
	Summary        *fmtracker.Summary
	Before         *fmtracker.Summary // the year before, for the change; nil when unknown
	Artists        []fmtracker.TopItem
	Albums, Tracks []fmtracker.TopItem
	Genres         []fmtracker.TopItem
	Busiest        string // "March", empty without plays
	BusiestPlays   int
	Cover          *cover
}

func (b *Bot) yearInReview(ctx context.Context, viewer, target snowflake.ID, link store.Link, year int) (view, bool) {
	rd := b.readerFor(ctx, viewer, link)
	profile, err := rd.api.Profile(ctx, link.FmUsername)
	if err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	now := time.Now().UTC()
	from := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	within := fmtracker.TimeRange{From: from, To: from.AddDate(1, 0, 0), TimeZone: "UTC"}
	ttl := allTimeTTL // a past year only changes with imports, which change the play count too
	if year == now.Year() {
		ttl = windowTTL
	}
	ver := versionOf(rd, link, profile.Plays)
	user := link.FmUsername

	y := yearView{Site: b.site, Username: user, Year: year, Now: now}
	var sumErr error
	var months []fmtracker.Bucket
	var wg sync.WaitGroup
	wg.Go(func() {
		y.Summary, sumErr = cached(b, ver.key("year", year, "summary"), ttl, func() (*fmtracker.Summary, error) {
			return rd.api.Summary(ctx, user, within)
		})
	})
	wg.Go(func() {
		before := fmtracker.TimeRange{From: from.AddDate(-1, 0, 0), To: from, TimeZone: "UTC"}
		y.Before, _ = cached(b, ver.key("year", year-1, "summary"), allTimeTTL, func() (*fmtracker.Summary, error) {
			return rd.api.Summary(ctx, user, before)
		})
	})
	top := func(dst *[]fmtracker.TopItem, k kind) {
		wg.Go(func() {
			*dst, _ = cached(b, ver.key("year", year, k), ttl, func() ([]fmtracker.TopItem, error) {
				return rd.api.Top(ctx, user, k.top(), fmtracker.TopOptions{TimeRange: within, Limit: yearListed})
			})
		})
	}
	top(&y.Artists, kindArtist)
	top(&y.Albums, kindAlbum)
	top(&y.Tracks, kindTrack)
	top(&y.Genres, kindGenre)
	wg.Go(func() {
		months, _ = cached(b, ver.key("year", year, "months"), ttl, func() ([]fmtracker.Bucket, error) {
			return rd.api.Activity(ctx, user, fmtracker.ByMonth, within)
		})
	})
	wg.Wait()
	if sumErr != nil {
		return b.apiFailure(ctx, rd, user, sumErr), false
	}
	for _, m := range months {
		if m.Plays > y.BusiestPlays {
			if t, err := time.Parse("2006-01", string(m.Key)); err == nil {
				y.Busiest, y.BusiestPlays = t.Month().String(), m.Plays
			}
		}
	}
	if len(y.Artists) > 0 {
		y.Cover = b.cover(ctx, fmtracker.Named{ID: y.Artists[0].ID, Name: y.Artists[0].Name}, nil)
	}
	return fitted(y.Site, func(s site) view { y.Site = s; return renderYear(y) }), true
}

func renderYear(y yearView) view {
	title := fmt.Sprint(y.Year)
	if y.Year == y.Now.Year() {
		title += " so far"
	}
	s := y.Summary
	if s == nil || s.Plays == 0 {
		return notice(colorMuted, fmt.Sprintf("No plays in %d", y.Year), fmt.Sprintf("**%s** has no plays from %d on FmTracker.", md(y.Username, 40), y.Year), "")
	}
	head := fmt.Sprintf("**%s** · **%s** listened", plural(s.Plays, "play"), span(s.ListeningTime.Duration))
	if y.Before != nil && y.Before.Plays > 0 {
		change := 100 * (float64(s.Plays) - float64(y.Before.Plays)) / float64(y.Before.Plays)
		arrow := "▲"
		if change < 0 {
			arrow = "▼"
		}
		head += fmt.Sprintf(" · %s %.0f%% on %d", arrow, abs(change), y.Year-1)
	}
	parts := section(y.Cover, "-# 📅 Year in review · "+y.Site.user(y.Username, 40), "## "+title,
		head+fmt.Sprintf("\n%s · %s · %s", plural(s.Artists, "artist"), plural(s.Albums, "album"), plural(s.Tracks, "track")))

	var facts []string
	if s.LongestStreakDays > 0 {
		facts = append(facts, fmt.Sprintf("🔥 best streak %s", plural(s.LongestStreakDays, "day")))
	}
	if y.Busiest != "" {
		facts = append(facts, fmt.Sprintf("📈 busiest month %s, %s", y.Busiest, plural(y.BusiestPlays, "play")))
	}
	if !s.FirstAt.IsZero() {
		facts = append(facts, "first play "+timestamp(s.FirstAt.Unix(), "D"))
	}
	if len(facts) > 0 {
		parts = append(parts, discord.NewTextDisplay("-# "+strings.Join(facts, " · ")))
	}
	parts = append(parts, discord.NewSmallSeparator())

	list := func(title string, k kind, items []fmtracker.TopItem) string {
		if len(items) == 0 {
			return ""
		}
		lines := []string{"**" + title + "**"}
		for i, it := range items {
			name := y.Site.item(k, it.ID, it.Name, 50)
			if it.Artist != "" {
				name += " — " + md(it.Artist, 30)
			}
			lines = append(lines, fmt.Sprintf("%s %s · %s", rankMark(i+1), name, num(it.Plays)))
		}
		return strings.Join(lines, "\n")
	}
	var blocks []string
	for _, b := range []string{list("Top artists", kindArtist, y.Artists), list("Top albums", kindAlbum, y.Albums), list("Top tracks", kindTrack, y.Tracks)} {
		if b != "" {
			blocks = append(blocks, b)
		}
	}
	if len(blocks) > 0 {
		parts = append(parts, discord.NewTextDisplay(strings.Join(blocks, "\n\n")))
	}
	if len(y.Genres) > 0 {
		var g []string
		for _, it := range y.Genres {
			g = append(g, y.Site.item(kindGenre, it.ID, it.Name, 30))
		}
		parts = append(parts, discord.NewSmallSeparator(), discord.NewTextDisplay("🏷️ "+strings.Join(g, " · ")))
	}
	accent := colorBrand
	if y.Cover != nil {
		accent = y.Cover.Color
	}
	v := card(accent, parts...)
	if y.Cover != nil {
		v.Files = []*discord.File{y.Cover.file()}
	}
	return v
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}
