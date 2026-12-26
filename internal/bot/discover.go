package bot

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// /recommend is femme's suggestions of what you have not heard; /neighbours the FmTracker users
// whose taste is closest to yours. Both need your own token, so they are about you only.

const discoverShown = 10

// ownLink is the caller's link, or ok false after telling them to /login.
func (b *Bot) ownLink(e *handler.CommandEvent) (store.Link, bool, error) {
	link, err := b.link(e.Ctx, e.User().ID)
	if errors.Is(err, errNoLink) {
		return link, false, e.CreateMessage(notLinked(true, "").create(true))
	}
	if err != nil {
		return link, false, err
	}
	return link, true, nil
}

func (b *Bot) onRecommend(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	link, ok, err := b.ownLink(e)
	if !ok {
		return err
	}
	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	k := fmtracker.RecommendArtists
	if d.String("kind") == string(fmtracker.RecommendTracks) {
		k = fmtracker.RecommendTracks
	}
	v, ok := b.recommend(e.Ctx, link, k)
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

// onRecommendPick opens the overview of a suggestion privately: /recov/{kind}.
func (b *Bot) onRecommendPick(data discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(discord.StringSelectMenuInteractionData)
	if !ok || len(sel.Values) == 0 {
		return fmt.Errorf("bad suggestion menu %q", e.Data.CustomID())
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	v, _ := b.overview(e.Ctx, askerOf(e.User(), e.GuildID(), e.Client().Rest), kindOf(e.Vars["kind"]), idPrefix+sel.Values[0])
	return edit(e, v)
}

type recommendView struct {
	Site     site
	Username string
	Kind     kind // artist or track
	Items    []fmtracker.Recommendation
	Ready    bool
	Cover    *cover
}

func (b *Bot) recommend(ctx context.Context, link store.Link, k fmtracker.RecommendationKind) (view, bool) {
	rd := b.selfReader(link)
	profile, err := rd.api.Profile(ctx, link.FmUsername)
	if err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	recs, err := cached(b, versionOf(rd, link, profile.Plays).key("recommend", k), windowTTL, func() (*fmtracker.Recommendations, error) {
		return rd.api.Recommendations(ctx, k, fmtracker.RecommendationsOptions{Limit: discoverShown})
	})
	if err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	r := recommendView{Site: b.site, Username: link.FmUsername, Kind: kindArtist, Items: recs.Items, Ready: recs.Status != fmtracker.RecommendationsNotEnoughData}
	if k == fmtracker.RecommendTracks {
		r.Kind = kindTrack
	}
	if len(r.Items) > 0 {
		first := r.Items[0].Item
		r.Cover = b.topCover(ctx, r.Kind, fmtracker.TopItem{ID: first.ID, Name: first.Name, Artist: first.Artist})
	}
	return fitted(r.Site, func(s site) view { r.Site = s; return renderRecommend(r) }), true
}

func renderRecommend(r recommendView) view {
	if !r.Ready || len(r.Items) == 0 {
		return notice(colorMuted, "Not enough to go on yet", "FmTracker suggests music once it knows your taste. Keep listening and try again in a few days.", "")
	}
	head := fmt.Sprintf("-# ✨ Suggested %s · for %s", r.Kind.plural(), md(r.Username, 40))
	parts := section(r.Cover, head, "## Music you haven't played", "-# from the genres you play the most")
	parts = append(parts, discord.NewSmallSeparator())
	var lines []string
	var options []discord.StringSelectMenuOption
	for i, rec := range r.Items {
		it := rec.Item
		name, label := "**"+r.Site.item(r.Kind, it.ID, it.Name, 60)+"**", it.Name
		if it.Artist != "" {
			name += " — " + md(it.Artist, 40)
			label += " — " + it.Artist
		}
		line := fmt.Sprintf("`%d` %s", i+1, name)
		if len(rec.BecauseGenres) > 0 {
			line += "\n-# because you play " + genreList(rec.BecauseGenres[:min(3, len(rec.BecauseGenres))])
		}
		lines = append(lines, line)
		if it.ID != 0 {
			options = append(options, discord.NewStringSelectMenuOption(clip(label, 100), strconv.FormatInt(it.ID, 10)))
		}
	}
	parts = append(parts, discord.NewTextDisplay(strings.Join(lines, "\n")))
	if len(options) > 0 {
		parts = append(parts, discord.NewActionRow(discord.NewStringSelectMenu("/recov/"+r.Kind.String(), "Open an overview…", options...)))
	}
	accent := colorBrand
	if r.Cover != nil {
		accent = r.Cover.Color
	}
	v := card(accent, parts...)
	if r.Cover != nil {
		v.Files = []*discord.File{r.Cover.file()}
	}
	return v
}

// Neighbours.

func (b *Bot) onNeighbours(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	link, ok, err := b.ownLink(e)
	if !ok {
		return err
	}
	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	v, ok := b.neighbours(e.Ctx, link, d.Bool("canvas"))
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

type neighbour struct {
	fmtracker.Neighbour
	OnAhorn bool // linked to ahorn with a public profile, so /taste works with them
}

func (b *Bot) neighbours(ctx context.Context, link store.Link, asImage bool) (view, bool) {
	rd := b.selfReader(link)
	profile, err := rd.api.Profile(ctx, link.FmUsername)
	if err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	list, err := cached(b, versionOf(rd, link, profile.Plays).key("neighbours"), windowTTL, func() ([]fmtracker.Neighbour, error) {
		return rd.api.Neighbours(ctx)
	})
	if err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	var out []neighbour
	for _, n := range list[:min(discoverShown, len(list))] {
		out = append(out, neighbour{Neighbour: n, OnAhorn: b.publicLink(ctx, n.Username) != nil})
	}
	if asImage {
		var controls []discord.ContainerSubComponent
		if m := neighbourMenu(out); m != nil {
			controls = append(controls, *m)
		}
		return b.board(neighboursBoard(link.FmUsername, out), colorBrand, controls...), true
	}
	return fitted(b.site, func(s site) view { return renderNeighbours(s, link.FmUsername, out) }), true
}

// publicLink is a link to femme user name with a public profile, or nil. Who it belongs to on
// Discord is not shown anywhere: the femme name alone is what global lists show too.
func (b *Bot) publicLink(ctx context.Context, name string) *store.Link {
	links, err := b.Store.FindLinksByUsername(ctx, name)
	if err != nil {
		return nil
	}
	for _, l := range links {
		if !l.IsPrivate && l.IndexedAt > 0 {
			return &l
		}
	}
	return nil
}

func renderNeighbours(s site, user string, list []neighbour) view {
	parts := []discord.ContainerSubComponent{discord.NewTextDisplay(fmt.Sprintf("-# 🧭 Neighbours · %s\n## Closest taste on FmTracker\n-# over the last year", s.user(user, 40)))}
	parts = append(parts, discord.NewSmallSeparator())
	var lines []string
	for i, n := range list {
		line := fmt.Sprintf("%s **%s** · %.0f%%", rankMark(i+1), s.user(n.Username, 32), n.SharedTaste)
		if n.OnAhorn {
			line += " · on ahorn"
		}
		var shared []string
		for _, a := range n.SharedArtists[:min(3, len(n.SharedArtists))] {
			shared = append(shared, md(a, 30))
		}
		if len(shared) > 0 {
			line += "\n-# both play " + strings.Join(shared, ", ")
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		lines = append(lines, "Nobody close yet. FmTracker matches listeners once both have played enough in the last year.")
	}
	parts = append(parts, discord.NewTextDisplay(strings.Join(lines, "\n")))
	if m := neighbourMenu(list); m != nil {
		parts = append(parts, *m)
	}
	return card(colorBrand, parts...)
}

// neighbourMenu compares taste with the neighbours on ahorn, nil when there are none.
func neighbourMenu(list []neighbour) *discord.ActionRowComponent {
	var options []discord.StringSelectMenuOption
	for _, n := range list {
		if n.OnAhorn {
			options = append(options, discord.NewStringSelectMenuOption(clip(n.Username, 100), clip(n.Username, 100)).
				WithDescription(fmt.Sprintf("%.0f%% taste in common", n.SharedTaste)))
		}
	}
	if len(options) == 0 {
		return nil
	}
	row := discord.NewActionRow(discord.NewStringSelectMenu("/nbtaste", "Compare taste with…", options...))
	return &row
}

// selfReader reads a user's data with their own token.
func (b *Bot) selfReader(link store.Link) reader {
	id, _ := snowflake.Parse(link.DiscordUserID)
	return reader{api: b.API.WithToken(link.AccessToken), owner: id, token: link.AccessToken}
}
