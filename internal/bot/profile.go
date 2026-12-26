package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/color"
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

const activityWeeks = 12

func (b *Bot) onProfile(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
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
	v, ok := b.profile(e.Ctx, e.User().ID, target.ID, link)
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

type profileView struct {
	Site        site
	Target      snowflake.ID
	Profile     *fmtracker.Profile
	Private     bool
	All, Week   *fmtracker.Summary
	TopArtist   *fmtracker.TopItem
	TopAlbum    *fmtracker.TopItem
	TopTrack    *fmtracker.TopItem
	Activity    *chart.Activity
	Chart       []byte // the activity image, PNG
	SharedTaste *float64
	Cover       *cover
}

func (b *Bot) profile(ctx context.Context, viewer, target snowflake.ID, link store.Link) (view, bool) {
	rd := b.readerFor(ctx, viewer, link)
	user := link.FmUsername
	// Live every time: it has what is playing and the play count that keys everything else.
	profile, err := rd.api.Profile(ctx, user)
	if err != nil {
		return b.apiFailure(ctx, rd, user, err), false
	}
	p := profileView{Site: b.site, Target: target, Profile: profile, Private: link.IsPrivate}
	v := versionOf(rd, link, profile.Plays)

	// The rest is extra detail: each part is left out when it fails.
	now := time.Now()
	today := now.UTC().Format(time.DateOnly)
	var wg sync.WaitGroup
	wg.Go(func() {
		p.All, _ = cached(b, v.key("summary", "all"), allTimeTTL, func() (*fmtracker.Summary, error) {
			return rd.api.Summary(ctx, user, fmtracker.TimeRange{})
		})
	})
	wg.Go(func() {
		p.Week, _ = cached(b, v.key("summary", "7d"), windowTTL, func() (*fmtracker.Summary, error) {
			return rd.api.Summary(ctx, user, fmtracker.TimeRange{From: now.AddDate(0, 0, -7)})
		})
	})
	first := func(k kind) *fmtracker.TopItem {
		item, _ := cached(b, v.key("first", k), allTimeTTL, func() (*fmtracker.TopItem, error) {
			items, err := rd.api.Top(ctx, user, k.top(), fmtracker.TopOptions{Limit: 1})
			if err != nil || len(items) == 0 {
				return nil, err
			}
			return &items[0], nil
		})
		return item
	}
	wg.Go(func() { p.TopArtist = first(kindArtist) })
	wg.Go(func() { p.TopAlbum = first(kindAlbum) })
	wg.Go(func() { p.TopTrack = first(kindTrack) })
	wg.Go(func() {
		p.Activity, _ = cached(b, v.key("activity", today), windowTTL, func() (*chart.Activity, error) {
			if a := b.activity(ctx, rd.api, user, now); a != nil {
				return a, nil
			}
			return nil, errNoActivity // not kept: ask again next time
		})
	})
	if viewer != target {
		if own, err := b.link(ctx, viewer); err == nil {
			wg.Go(func() {
				// Keyed by the target's plays; the viewer's own new plays move it within allTimeTTL.
				s, err := cached(b, v.key("taste", viewer), allTimeTTL, func() (*fmtracker.Similarity, error) {
					return b.API.WithToken(own.AccessToken).Similarity(ctx, user)
				})
				if err == nil {
					p.SharedTaste = s.SharedTaste
				}
			})
		}
	}
	wg.Wait()
	if a := p.TopArtist; a != nil {
		p.Cover = b.cover(ctx, fmtracker.Named{ID: a.ID, Name: a.Name}, nil)
	}
	if p.Activity != nil && hasPlays(p.Activity) {
		accent := colorBrand
		if p.Cover != nil {
			accent = p.Cover.Color
		}
		p.Chart, err = cached(b, v.key("chart", today, accent), windowTTL, func() ([]byte, error) {
			a := *p.Activity // the cached activity is shared: colour a copy
			a.Accent = color.RGBA{uint8(accent >> 16), uint8(accent >> 8), uint8(accent), 0xff}
			return chart.Render(a)
		})
		if err != nil {
			b.Log.Warn("render activity chart", "err", err)
		}
	}
	return renderProfile(p), true
}

var errNoActivity = errors.New("femme gave no activity")

func hasPlays(a *chart.Activity) bool {
	for _, n := range a.Weeks {
		if n > 0 {
			return true
		}
	}
	for _, n := range a.Days {
		if n > 0 {
			return true
		}
	}
	return false
}

// activity is the last activityWeeks weeks of plays per week and chart.HeatWeeks weeks of plays
// per day, in UTC, or nil when femme cannot say.
func (b *Bot) activity(ctx context.Context, api *fmtracker.Client, user string, now time.Time) *chart.Activity {
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	monday := today.AddDate(0, 0, -((int(today.Weekday()) + 6) % 7))
	weekStart := monday.AddDate(0, 0, -7*(activityWeeks-1))
	dayStart := monday.AddDate(0, 0, -7*(chart.HeatWeeks-1))

	var weekly, daily []fmtracker.Bucket
	var weekErr, dayErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		weekly, weekErr = api.Activity(ctx, user, fmtracker.ByWeek, fmtracker.TimeRange{From: weekStart, TimeZone: "UTC"})
	})
	wg.Go(func() {
		daily, dayErr = api.Activity(ctx, user, fmtracker.ByDay, fmtracker.TimeRange{From: dayStart, TimeZone: "UTC"})
	})
	wg.Wait()
	if weekErr != nil || dayErr != nil {
		return nil
	}

	a := &chart.Activity{WeekStart: weekStart, Today: today, Days: map[string]int{}, Weeks: make([]int, activityWeeks)}
	byWeek := map[string]int{}
	for _, bk := range weekly {
		byWeek[string(bk.Key)] = bk.Plays
	}
	for i := range a.Weeks {
		a.Weeks[i] = byWeek[weekStart.AddDate(0, 0, 7*i).Format(time.DateOnly)]
	}
	for _, bk := range daily {
		a.Days[string(bk.Key)] = bk.Plays
	}
	return a
}

func renderProfile(p profileView) view {
	pr := p.Profile
	sub := "-# Member since " + timestamp(pr.CreatedAt.Unix(), "D")
	if p.Private {
		sub += " · 🔒 private"
	}
	parts := section(p.Cover, "-# 👤 FmTracker profile", "## "+p.Site.user(pr.Username, 40), sub)
	parts = append(parts, discord.NewSmallSeparator())

	var stats []string
	if np := pr.NowPlaying; np != nil {
		stats = append(stats, fmt.Sprintf("▶️ **%s** — %s", p.Site.item(kindTrack, np.Track.ID, np.Track.Title, 60), p.Site.item(kindArtist, np.Artist.ID, np.Artist.Name, 40)))
	}
	stats = append(stats, fmt.Sprintf("**%s** plays · **%s** listened", num(pr.Plays), span(pr.ListeningTime.Duration)))
	if s := p.All; s != nil {
		stats = append(stats, fmt.Sprintf("**%s** artists · **%s** albums · **%s** tracks", num(s.Artists), num(s.Albums), num(s.Tracks)))
		if s.LongestStreakDays > 0 {
			stats = append(stats, fmt.Sprintf("🔥 **%d**-day streak · best **%d**", s.CurrentStreakDays, s.LongestStreakDays))
		}
	}
	if w := p.Week; w != nil {
		stats = append(stats, fmt.Sprintf("-# This week: %s · %s", plural(w.Plays, "play"), plural(w.Artists, "artist")))
	}
	parts = append(parts, discord.NewTextDisplay(strings.Join(stats, "\n")))

	var favs []string
	if a := p.TopArtist; a != nil {
		favs = append(favs, fmt.Sprintf("🎤 **%s** · %s", p.Site.item(kindArtist, a.ID, a.Name, 60), plural(a.Plays, "play")))
	}
	if a := p.TopAlbum; a != nil {
		favs = append(favs, fmt.Sprintf("💿 **%s** — %s · %s", p.Site.item(kindAlbum, a.ID, a.Name, 50), md(a.Artist, 40), plural(a.Plays, "play")))
	}
	if t := p.TopTrack; t != nil {
		favs = append(favs, fmt.Sprintf("🎵 **%s** — %s · %s", p.Site.item(kindTrack, t.ID, t.Name, 50), md(t.Artist, 40), plural(t.Plays, "play")))
	}
	if len(favs) > 0 {
		parts = append(parts, discord.NewSmallSeparator(), discord.NewTextDisplay("**All-time favourites**\n"+strings.Join(favs, "\n")))
	}

	if p.Chart != nil {
		parts = append(parts, discord.NewMediaGallery(discord.MediaGalleryItem{
			Media:       discord.UnfurledMediaItem{URL: "attachment://" + chartFile},
			Description: fmt.Sprintf("Plays per week over the last %d weeks, and plays per day over the last %d weeks, in UTC", activityWeeks, chart.HeatWeeks),
		}))
	}
	if st := p.SharedTaste; st != nil {
		parts = append(parts, discord.NewTextDisplay(fmt.Sprintf("-# 🤝 %.0f%% taste in common with you", *st)))
	}

	t := p.Target.String()
	buttons := []discord.InteractiveComponent{
		discord.NewSecondaryButton("Artists", "/top/0/"+t+"/artist/all/1").WithEmoji(discord.ComponentEmoji{Name: "🎤"}),
		discord.NewSecondaryButton("Albums", "/top/0/"+t+"/album/all/1").WithEmoji(discord.ComponentEmoji{Name: "💿"}),
		discord.NewSecondaryButton("Tracks", "/top/0/"+t+"/track/all/1").WithEmoji(discord.ComponentEmoji{Name: "🎵"}),
		discord.NewSecondaryButton("Recent", "/fmrecent/"+t).WithEmoji(discord.ComponentEmoji{Name: "🕘"}),
	}
	if page := p.Site.userURL(pr.Username); page != "" {
		buttons = append(buttons, discord.NewLinkButton("FmTracker", page).WithEmoji(discord.ComponentEmoji{Name: "🔗"}))
	}
	parts = append(parts, actionRow(buttons...))

	v := card(colorBrand, parts...)
	if p.Cover != nil {
		v = card(p.Cover.Color, parts...)
		v.Files = append(v.Files, p.Cover.file())
	}
	if p.Chart != nil {
		v.Files = append(v.Files, discord.NewFile(chartFile, "", bytes.NewReader(p.Chart)))
	}
	return v
}

const chartFile = "activity.png"
