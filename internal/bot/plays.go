package bot

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// /plays is how often someone played one artist, album or track; /pace is when they reach their
// next milestone.

func playsSubcommands() []discord.ApplicationCommandOption {
	var subs []discord.ApplicationCommandOption
	for _, k := range []kind{kindArtist, kindAlbum, kindTrack} {
		subs = append(subs, discord.ApplicationCommandOptionSubCommand{
			Name: k.String(), Description: fmt.Sprintf("How often you or someone else played %s", article(k)),
			Options: []discord.ApplicationCommandOption{
				nameOption(k),
				discord.ApplicationCommandOptionUser{Name: "user", Description: "Whose plays (defaults to you)"},
			},
		})
	}
	return subs
}

func (b *Bot) onPlays(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	target := e.User()
	if u, ok := d.OptUser("user"); ok {
		target = u
	}
	link, ok, err := b.targetLink(e.Ctx, e, target)
	if !ok {
		return err
	}
	self := target.ID == e.User().ID
	if link.IsPrivate && !self {
		return e.CreateMessage(errorCard("Profile not visible", fmt.Sprintf("**%s** is private on FmTracker.", md(link.FmUsername, 64))).create(true))
	}
	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	v, ok := b.plays(e.Ctx, askerOf(e.User(), e.GuildID(), e.Client().Rest), link, self, kindOf(*d.SubCommandName), d.String("name"))
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

type playsView struct {
	Site        site
	Item        item
	Username    string
	Self        bool
	Plays       int64
	Total       int64 // all the user's plays, as counted
	ServerRank  int64 // 0 outside servers or without plays
	Scope       string
	GlobalRank  int64
	Catalog     *catalogInfo
	CountedTill int64 // when the counts were last brought up to date
	Cover       *cover
}

func (b *Bot) plays(ctx context.Context, a asker, link store.Link, self bool, k kind, query string) (view, bool) {
	it, err := b.resolve(ctx, a.user, k, query)
	if err != nil {
		return b.resolveFailure(err), false
	}
	artwork := b.fetchArt(ctx, it)
	if self {
		b.freshen(ctx, link)
		if fresh, err := b.link(ctx, a.user); err == nil {
			link = fresh
		}
	}
	p := playsView{Site: b.site, Item: it, Username: link.FmUsername, Self: self, Total: link.PlayTotal, CountedTill: link.UpdatedAt}
	p.Plays = b.userPlays(ctx, link.DiscordUserID, it)
	if p.Plays > 0 && !link.IsPrivate {
		p.GlobalRank = b.rank(ctx, it, p.Plays, "")
		if a.guild != nil {
			p.Scope = b.guildName(ctx, a.rest, *a.guild)
			p.ServerRank = b.rank(ctx, it, p.Plays, a.guild.String())
		}
	}
	art := artwork.wait()
	if moved(ctx, it, art) { // joined into another artist: see joins.go
		return b.plays(followJoin(ctx), a, link, self, k, idPrefix+strconv.FormatInt(art.info.ID, 10))
	}
	if art.err == nil {
		p.Catalog, p.Cover = &art.info, art.cover
		if p.Item.ArtistR.ID == 0 {
			p.Item.ArtistR = art.info.Artist
		}
	}
	return renderPlays(p), true
}

func renderPlays(p playsView) view {
	who := "You have"
	if !p.Self {
		who = p.Site.user(p.Username, 40) + " has"
	}
	head := itemHeading(p.Site, p.Item)
	parts := section(p.Cover, fmt.Sprintf("-# %s Plays · %s", kindIcon[p.Item.Kind], p.Site.user(p.Username, 40)), head[0], strings.Join(head[1:], "\n"))
	parts = append(parts, discord.NewSmallSeparator())

	var lines []string
	switch {
	case p.Plays == 0 && p.Self:
		lines = append(lines, fmt.Sprintf("You haven't played this %s yet.", p.Item.Kind))
	case p.Plays == 0:
		lines = append(lines, fmt.Sprintf("%s hasn't played this %s yet.", p.Site.user(p.Username, 40), p.Item.Kind))
	default:
		line := fmt.Sprintf("%s **%s** of it", who, plural(p.Plays, "play"))
		if p.Total > 0 {
			line += fmt.Sprintf(" · %s of all %s plays", percent(p.Plays, p.Total), map[bool]string{true: "your", false: "their"}[p.Self])
		}
		lines = append(lines, line)
		var ranks []string
		if p.ServerRank > 0 {
			ranks = append(ranks, fmt.Sprintf("%s in %s", ordinal(p.ServerRank), md(p.Scope, 40)))
		}
		if p.GlobalRank > 0 {
			ranks = append(ranks, ordinal(p.GlobalRank)+" on ahorn")
		}
		if len(ranks) > 0 {
			lines = append(lines, "🏅 "+strings.Join(ranks, " · "))
		}
	}
	if c := p.Catalog; c != nil {
		lines = append(lines, fmt.Sprintf("-# 🌍 %s by %s on FmTracker", plural(c.Plays, "play"), plural(c.Listeners, "listener")))
	}
	if p.CountedTill > 0 {
		lines = append(lines, "-# counted up to "+timestamp(p.CountedTill, "R"))
	}
	parts = append(parts, discord.NewTextDisplay(strings.Join(lines, "\n")))

	id := strconv.FormatInt(p.Item.ID, 10)
	parts = append(parts, actionRow(
		discord.NewSecondaryButton("Overview", "/ov/"+p.Item.Kind.String()+"/"+id).WithEmoji(discord.ComponentEmoji{Name: kindIcon[p.Item.Kind]}),
		discord.NewSecondaryButton("Who knows", "/wk/s/"+p.Item.Kind.String()+"/"+id).WithEmoji(discord.ComponentEmoji{Name: "👥"}),
	))
	v := card(colorBrand, parts...)
	if p.Cover != nil {
		v = card(p.Cover.Color, parts...)
		v.Files = []*discord.File{p.Cover.file()}
	}
	return v
}

// percent is part of whole: 2.6%, or <0.1% for a sliver.
func percent(part, whole int64) string {
	share := 100 * float64(part) / float64(whole)
	switch {
	case share < 0.1:
		return "<0.1%"
	case share < 10:
		return fmt.Sprintf("%.1f%%", share)
	default:
		return fmt.Sprintf("%.0f%%", share)
	}
}

// Pace.

const paceWindow = 30 // days the recent pace is measured over

func (b *Bot) onPace(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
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
	goal, _ := d.OptInt("goal")
	v, ok := b.pace(e.Ctx, e.User().ID, target.ID, link, int64(goal))
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

type paceView struct {
	Site       site
	Username   string
	Plays      int64
	Goal       int64
	Recent     float64 // plays a day over the last paceWindow days
	Overall    float64 // plays a day since the first play
	Since      time.Time
	Now        time.Time
	AskedGoal  bool
	ReachedNow bool // the goal asked for is already behind
}

func (b *Bot) pace(ctx context.Context, viewer, target snowflake.ID, link store.Link, goal int64) (view, bool) {
	rd := b.readerFor(ctx, viewer, link)
	profile, err := rd.api.Profile(ctx, link.FmUsername)
	if err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	now := time.Now()
	ver := versionOf(rd, link, profile.Plays)
	recent, err1 := cached(b, ver.key("summary", "pace"), windowTTL, func() (*fmtracker.Summary, error) {
		return rd.api.Summary(ctx, link.FmUsername, fmtracker.TimeRange{From: now.AddDate(0, 0, -paceWindow)})
	})
	all, err2 := cached(b, ver.key("summary", "all"), allTimeTTL, func() (*fmtracker.Summary, error) {
		return rd.api.Summary(ctx, link.FmUsername, fmtracker.TimeRange{})
	})
	if err := cmpErr(err1, err2); err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	p := paceView{Site: b.site, Username: link.FmUsername, Plays: int64(profile.Plays), Now: now, AskedGoal: goal > 0}
	p.Recent = float64(recent.Plays) / paceWindow
	if first := all.FirstAt.Time; !first.IsZero() {
		p.Since = first
		p.Overall = float64(all.Plays) / math.Max(1, now.Sub(first).Hours()/24)
	}
	switch {
	case goal > p.Plays:
		p.Goal = goal
	case goal > 0:
		p.Goal, p.ReachedNow = goal, true
	default:
		p.Goal = nextMilestone(p.Plays)
	}
	return renderPace(p), true
}

func cmpErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// nextMilestone is the next round number of plays: 1,000, 5,000, 10,000, 25,000, 50,000,
// 100,000, then every 100,000 up to a million and every 250,000 after.
func nextMilestone(plays int64) int64 {
	for _, m := range []int64{1_000, 5_000, 10_000, 25_000, 50_000, 75_000, 100_000} {
		if plays < m {
			return m
		}
	}
	step := int64(100_000)
	if plays >= 1_000_000 {
		step = 250_000
	}
	return (plays/step + 1) * step
}

func renderPace(p paceView) view {
	parts := []discord.ContainerSubComponent{discord.NewTextDisplay(fmt.Sprintf("-# 🏁 Pace · %s\n## %s", p.Site.user(p.Username, 40), plural(p.Goal, "play")))}
	var lines []string
	togo := p.Goal - p.Plays
	switch {
	case p.ReachedNow:
		lines = append(lines, fmt.Sprintf("Already there: **%s** now, %s past it.", num(p.Plays), num(-togo)))
	case p.Recent == 0 && p.Overall == 0:
		lines = append(lines, "No plays to measure a pace by yet.")
	default:
		rate, basis := p.Recent, fmt.Sprintf("over the last %d days", paceWindow)
		if rate == 0 {
			rate, basis = p.Overall, "since the first play"
		}
		at := p.Now.Add(time.Duration(float64(togo) / rate * 24 * float64(time.Hour)))
		lines = append(lines, fmt.Sprintf("At **%s plays a day** %s, that's **%s** (%s).", oneDecimal(rate), basis, timestamp(at.Unix(), "D"), timestamp(at.Unix(), "R")))
		if p.Recent > 0 && p.Overall > 0 {
			then := p.Now.Add(time.Duration(float64(togo) / p.Overall * 24 * float64(time.Hour)))
			lines = append(lines, fmt.Sprintf("-# At the %s a day since %s, it would be %s.", oneDecimal(p.Overall), timestamp(p.Since.Unix(), "D"), timestamp(then.Unix(), "D")))
		}
	}
	lines = append(lines, fmt.Sprintf("-# %s now · %s to go", num(p.Plays), num(max(0, togo))))
	parts = append(parts, discord.NewSmallSeparator(), discord.NewTextDisplay(strings.Join(lines, "\n")))
	return card(colorBrand, parts...)
}

// oneDecimal is a rate: 121, 12.5, 0.3.
func oneDecimal(x float64) string {
	if x >= 100 {
		return num(int64(math.Round(x)))
	}
	return strconv.FormatFloat(math.Round(x*10)/10, 'f', -1, 64)
}
