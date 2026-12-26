package bot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// /taste compares two users: femme's taste score, the artists both play and the genres they share.

const (
	tasteArtists = 100 // of each top list, compared
	tasteGenres  = 10
	tasteShown   = 12
)

func (b *Bot) onTaste(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	other := d.User("user")
	if other.ID == e.User().ID {
		return e.CreateMessage(notice(colorMuted, "That's you", "Pick someone else to compare your taste with.", "").create(true))
	}
	mine, err := b.link(e.Ctx, e.User().ID)
	if errors.Is(err, errNoLink) {
		return e.CreateMessage(notLinked(true, "").create(true))
	} else if err != nil {
		return err
	}
	theirs, ok, err := b.targetLink(e.Ctx, e, other)
	if !ok {
		return err
	}
	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	v, ok := b.taste(e.Ctx, e.User().ID, mine, theirs, periodOf(d.String("period")), d.Bool("canvas"))
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

// onNeighbourTaste compares taste with a neighbour on ahorn, privately: /nbtaste, the femme name
// as the value.
func (b *Bot) onNeighbourTaste(data discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(discord.StringSelectMenuInteractionData)
	if !ok || len(sel.Values) == 0 {
		return fmt.Errorf("bad neighbour menu %q", e.Data.CustomID())
	}
	mine, err := b.link(e.Ctx, e.User().ID)
	theirs := b.publicLink(e.Ctx, sel.Values[0])
	if err != nil || theirs == nil {
		return e.CreateMessage(notice(colorMuted, "Not on ahorn anymore", "One of you is no longer linked to ahorn, or went private.", "").create(true))
	}
	if theirs.DiscordUserID == mine.DiscordUserID {
		return e.CreateMessage(notice(colorMuted, "That's you", "Pick someone else to compare your taste with.", "").create(true))
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	v, _ := b.taste(e.Ctx, e.User().ID, mine, *theirs, periodOf("all"), false)
	return edit(e, v)
}

type sharedArtist struct {
	ID          int64
	Name        string
	Mine, Their int
}

type tasteView struct {
	Site          site
	Me, Them      string
	Period        period
	Score         *float64
	Compared      int // the shorter of the two artist lists
	Shared        []sharedArtist
	SharedGenres  []string
	OnlyMine      []string
	OnlyTheirs    []string
	GenresCounted int
	Cover         *cover
}

func (b *Bot) taste(ctx context.Context, viewer snowflake.ID, mine, theirs store.Link, p period, asImage bool) (view, bool) {
	type side struct {
		rd      reader
		link    store.Link
		artists []fmtracker.TopItem
		genres  []fmtracker.TopItem
		ver     playsVersion
		err     error
	}
	sides := []*side{{rd: b.readerFor(ctx, viewer, mine), link: mine}, {rd: b.readerFor(ctx, viewer, theirs), link: theirs}}
	ttl := windowTTL
	if p.Days == 0 {
		ttl = allTimeTTL
	}
	var wg sync.WaitGroup
	for _, s := range sides {
		wg.Go(func() {
			profile, err := s.rd.api.Profile(ctx, s.link.FmUsername)
			if err != nil {
				s.err = err
				return
			}
			s.ver = versionOf(s.rd, s.link, profile.Plays)
			top := func(k kind, n int) ([]fmtracker.TopItem, error) {
				return cached(b, s.ver.key("taste-top", k, p.Key, n), ttl, func() ([]fmtracker.TopItem, error) {
					return s.rd.api.Top(ctx, s.link.FmUsername, k.top(), fmtracker.TopOptions{TimeRange: fmtracker.TimeRange{From: p.since(time.Now())}, Limit: n})
				})
			}
			if s.artists, s.err = top(kindArtist, tasteArtists); s.err == nil {
				s.genres, _ = top(kindGenre, tasteGenres) // a detail: left out when it fails
			}
		})
	}
	wg.Wait()
	for _, s := range sides {
		if s.err != nil {
			return b.apiFailure(ctx, s.rd, s.link.FmUsername, s.err), false
		}
	}

	t := tasteView{Site: b.site, Me: mine.FmUsername, Them: theirs.FmUsername, Period: p}
	// femme scores over the last year whatever the period; keyed like /profile's, so they share it.
	if s, err := cached(b, sides[1].ver.key("taste", viewer), allTimeTTL, func() (*fmtracker.Similarity, error) {
		return b.API.WithToken(mine.AccessToken).Similarity(ctx, theirs.FmUsername)
	}); err == nil {
		t.Score = s.SharedTaste
	}
	t.Compared = min(len(sides[0].artists), len(sides[1].artists))
	t.Shared = sharedArtists(sides[0].artists, sides[1].artists)
	t.SharedGenres, t.OnlyMine, t.OnlyTheirs = compareGenres(sides[0].genres, sides[1].genres)
	t.GenresCounted = min(len(sides[0].genres), len(sides[1].genres))
	if len(t.Shared) > 0 {
		t.Cover = b.cover(ctx, fmtracker.Named{ID: t.Shared[0].ID, Name: t.Shared[0].Name}, nil)
	}
	if asImage {
		return b.board(tasteBoard(t), coverAccent(t.Cover)), true
	}
	return fitted(t.Site, func(s site) view { t.Site = s; return renderTaste(t) }), true
}

// sharedArtists is the artists in both lists, the ones both play a lot first.
func sharedArtists(mine, theirs []fmtracker.TopItem) []sharedArtist {
	their := map[int64]int{}
	for _, a := range theirs {
		their[a.ID] = a.Plays
	}
	var out []sharedArtist
	for _, a := range mine {
		if n, ok := their[a.ID]; ok && a.ID != 0 {
			out = append(out, sharedArtist{a.ID, a.Name, a.Plays, n})
		}
	}
	slices.SortStableFunc(out, func(a, b sharedArtist) int {
		return cmp.Or(cmp.Compare(min(b.Mine, b.Their), min(a.Mine, a.Their)), cmp.Compare(b.Mine+b.Their, a.Mine+a.Their))
	})
	return out
}

// compareGenres splits two genre lists into the shared ones and each side's own, in rank order.
func compareGenres(mine, theirs []fmtracker.TopItem) (shared, onlyMine, onlyTheirs []string) {
	in := func(list []fmtracker.TopItem, name string) bool {
		return slices.ContainsFunc(list, func(g fmtracker.TopItem) bool { return strings.EqualFold(g.Name, name) })
	}
	for _, g := range mine {
		if in(theirs, g.Name) {
			shared = append(shared, g.Name)
		} else {
			onlyMine = append(onlyMine, g.Name)
		}
	}
	for _, g := range theirs {
		if !in(mine, g.Name) {
			onlyTheirs = append(onlyTheirs, g.Name)
		}
	}
	return
}

func renderTaste(t tasteView) view {
	score := "### Not enough recent plays for a taste score"
	if t.Score != nil {
		score = fmt.Sprintf("### %.0f%% taste in common", *t.Score)
	}
	summary := fmt.Sprintf("-# %s of your top %d artists are shared", num(len(t.Shared)), t.Compared)
	if t.GenresCounted > 0 {
		summary += fmt.Sprintf(" · %d of your top %d genres", len(t.SharedGenres), t.GenresCounted)
	}
	parts := section(t.Cover, fmt.Sprintf("-# 🤝 Taste · %s", strings.ToLower(t.Period.Label)),
		fmt.Sprintf("## %s & %s", t.Site.user(t.Me, 32), t.Site.user(t.Them, 32)), score+"\n"+summary)
	parts = append(parts, discord.NewSmallSeparator())

	lines := []string{fmt.Sprintf("**Artists you share** · %s vs %s", md(t.Me, 24), md(t.Them, 24))}
	for i, a := range t.Shared[:min(tasteShown, len(t.Shared))] {
		mine, theirs := num(a.Mine), num(a.Their)
		switch {
		case a.Mine > a.Their:
			mine = "**" + mine + "**"
		case a.Their > a.Mine:
			theirs = "**" + theirs + "**"
		}
		lines = append(lines, fmt.Sprintf("`%d` %s · %s vs %s", i+1, t.Site.item(kindArtist, a.ID, a.Name, 40), mine, theirs))
	}
	if len(t.Shared) == 0 {
		lines = append(lines, "None of your top artists are the same.")
	} else if more := len(t.Shared) - tasteShown; more > 0 {
		lines = append(lines, fmt.Sprintf("-# and %d more", more))
	}
	parts = append(parts, discord.NewTextDisplay(strings.Join(lines, "\n")))

	if t.GenresCounted > 0 {
		var g []string
		if len(t.SharedGenres) > 0 {
			g = append(g, "**Genres you share** · "+genreList(t.SharedGenres))
		}
		if len(t.OnlyMine) > 0 {
			g = append(g, fmt.Sprintf("-# only %s: %s", md(t.Me, 24), genreList(t.OnlyMine)))
		}
		if len(t.OnlyTheirs) > 0 {
			g = append(g, fmt.Sprintf("-# only %s: %s", md(t.Them, 24), genreList(t.OnlyTheirs)))
		}
		parts = append(parts, discord.NewSmallSeparator(), discord.NewTextDisplay(strings.Join(g, "\n")))
	}
	accent := colorBrand
	if t.Cover != nil {
		accent = t.Cover.Color
	}
	v := card(accent, parts...)
	if t.Cover != nil {
		v.Files = []*discord.File{t.Cover.file()}
	}
	return v
}

func genreList(names []string) string {
	out := make([]string, 0, len(names))
	for _, n := range names[:min(6, len(names))] {
		out = append(out, md(n, 30))
	}
	return strings.Join(out, " · ")
}
