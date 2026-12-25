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
	Target      snowflake.ID
	Profile     *fmtracker.Profile
	Private     bool
	All, Week   *fmtracker.Summary
	TopArtist   *fmtracker.TopItem
	TopAlbum    *fmtracker.TopItem
	TopTrack    *fmtracker.TopItem
	Weeks       []int // plays per week, oldest first
	SharedTaste *float64
	Cover       *cover
}

func (b *Bot) profile(ctx context.Context, viewer, target snowflake.ID, link store.Link) (view, bool) {
	rd := b.readerFor(ctx, viewer, link)
	user := link.FmUsername
	profile, err := rd.api.Profile(ctx, user)
	if err != nil {
		return b.apiFailure(ctx, rd, user, err), false
	}
	p := profileView{Target: target, Profile: profile, Private: link.IsPrivate}

	// The rest is extra detail: each part is left out when it fails.
	now := time.Now()
	var wg sync.WaitGroup
	wg.Go(func() { p.All, _ = rd.api.Summary(ctx, user, fmtracker.TimeRange{}) })
	wg.Go(func() { p.Week, _ = rd.api.Summary(ctx, user, fmtracker.TimeRange{From: now.AddDate(0, 0, -7)}) })
	first := func(k kind) *fmtracker.TopItem {
		items, err := rd.api.Top(ctx, user, k.top(), fmtracker.TopOptions{Limit: 1})
		if err != nil || len(items) == 0 {
			return nil
		}
		return &items[0]
	}
	wg.Go(func() { p.TopArtist = first(kindArtist) })
	wg.Go(func() { p.TopAlbum = first(kindAlbum) })
	wg.Go(func() { p.TopTrack = first(kindTrack) })
	wg.Go(func() { p.Weeks = b.weeklyPlays(ctx, rd.api, user, now) })
	if viewer != target {
		if own, err := b.link(ctx, viewer); err == nil {
			wg.Go(func() {
				if s, err := b.API.WithToken(own.AccessToken).Similarity(ctx, user); err == nil {
					p.SharedTaste = s.SharedTaste
				}
			})
		}
	}
	wg.Wait()
	if a := p.TopArtist; a != nil {
		p.Cover = b.cover(ctx, fmtracker.Named{ID: a.ID, Name: a.Name}, nil)
	}
	return renderProfile(p), true
}

// weeklyPlays is plays per week over the last activityWeeks weeks, with empty weeks as 0.
func (b *Bot) weeklyPlays(ctx context.Context, api *fmtracker.Client, user string, now time.Time) []int {
	now = now.UTC()
	monday := now.AddDate(0, 0, -((int(now.Weekday()) + 6) % 7)).Truncate(24 * time.Hour)
	start := monday.AddDate(0, 0, -7*(activityWeeks-1))
	buckets, err := api.Activity(ctx, user, fmtracker.ByWeek, fmtracker.TimeRange{From: start, TimeZone: "UTC"})
	if err != nil {
		return nil
	}
	byKey := map[string]int{}
	for _, bk := range buckets {
		byKey[string(bk.Key)] = bk.Plays
	}
	weeks := make([]int, activityWeeks)
	for i := range weeks {
		weeks[i] = byKey[start.AddDate(0, 0, 7*i).Format(time.DateOnly)]
	}
	return weeks
}

func renderProfile(p profileView) view {
	pr := p.Profile
	sub := "-# Member since " + timestamp(pr.CreatedAt.Unix(), "D")
	if p.Private {
		sub += " · 🔒 private"
	}
	parts := section(p.Cover, "-# 👤 FmTracker profile", "## "+md(pr.Username, 40), sub)
	parts = append(parts, discord.NewSmallSeparator())

	var stats []string
	if np := pr.NowPlaying; np != nil {
		stats = append(stats, fmt.Sprintf("▶️ **%s** — %s", md(np.Track.Title, 60), md(np.Artist.Name, 40)))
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
		favs = append(favs, fmt.Sprintf("🎤 **%s** · %s", md(a.Name, 60), plural(a.Plays, "play")))
	}
	if a := p.TopAlbum; a != nil {
		favs = append(favs, fmt.Sprintf("💿 **%s** — %s · %s", md(a.Name, 50), md(a.Artist, 40), plural(a.Plays, "play")))
	}
	if t := p.TopTrack; t != nil {
		favs = append(favs, fmt.Sprintf("🎵 **%s** — %s · %s", md(t.Name, 50), md(t.Artist, 40), plural(t.Plays, "play")))
	}
	if len(favs) > 0 {
		parts = append(parts, discord.NewSmallSeparator(), discord.NewTextDisplay("**All-time favourites**\n"+strings.Join(favs, "\n")))
	}

	var extra []string
	if len(p.Weeks) > 0 {
		total := 0
		for _, n := range p.Weeks {
			total += n
		}
		extra = append(extra, fmt.Sprintf("**Last %d weeks** `%s` %s", activityWeeks, sparkline(p.Weeks), plural(total, "play")))
	}
	if st := p.SharedTaste; st != nil {
		extra = append(extra, fmt.Sprintf("-# 🤝 %.0f%% taste in common with you", *st))
	}
	if len(extra) > 0 {
		parts = append(parts, discord.NewSmallSeparator(), discord.NewTextDisplay(strings.Join(extra, "\n")))
	}

	t := p.Target.String()
	parts = append(parts, actionRow(
		discord.NewSecondaryButton("Artists", "/top/0/"+t+"/artist/all/1").WithEmoji(discord.ComponentEmoji{Name: "🎤"}),
		discord.NewSecondaryButton("Albums", "/top/0/"+t+"/album/all/1").WithEmoji(discord.ComponentEmoji{Name: "💿"}),
		discord.NewSecondaryButton("Tracks", "/top/0/"+t+"/track/all/1").WithEmoji(discord.ComponentEmoji{Name: "🎵"}),
		discord.NewSecondaryButton("Recent", "/fmrecent/"+t).WithEmoji(discord.ComponentEmoji{Name: "🕘"}),
	))

	v := card(colorBrand, parts...)
	if p.Cover != nil {
		v = card(p.Cover.Color, parts...)
		v.Files = []*discord.File{p.Cover.file()}
	}
	return v
}
