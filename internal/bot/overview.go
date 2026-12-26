package bot

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

func (b *Bot) onOverview(k kind) handler.SlashCommandHandler {
	return func(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
		if err := e.DeferCreateMessage(false); err != nil {
			return err
		}
		v, ok := b.overview(e.Ctx, askerOf(e.User(), e.GuildID(), e.Client().Rest), k, d.String("name"))
		if !ok {
			return failPublic(e, v)
		}
		return edit(e, v)
	}
}

// onOverviewButton opens an overview privately: /ov/{kind}/{id}.
func (b *Bot) onOverviewButton(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	v, _ := b.overview(e.Ctx, askerOf(e.User(), e.GuildID(), e.Client().Rest), kindOf(e.Vars["kind"]), idPrefix+e.Vars["id"])
	return edit(e, v)
}

// ranked is an entry of a short ranking.
type ranked struct {
	ID    int64
	Name  string
	Plays int64
}

type overviewView struct {
	Site   site
	Item   item
	Info   catalogInfo
	Cover  *cover
	Scope  string // server name; empty outside servers
	Linked bool
	Plays  int64 // the viewer's
	Rank   int64 // the viewer's in the server, 0 without plays or server
	Server store.ListenerStatsRow
	Ahorn  store.ListenerStatsRow
	Top    []wkRow  // the server's top listeners
	Tracks []ranked // for artists
	Albums []ranked
	Mine   bool // Tracks and Albums are the viewer's rather than everyone's
}

func (b *Bot) overview(ctx context.Context, a asker, k kind, query string) (view, bool) {
	it, err := b.resolve(ctx, a.user, k, query)
	if err != nil {
		return b.resolveFailure(err), false
	}
	artwork := b.fetchArt(ctx, it) // while the index is read
	o := overviewView{Site: b.site, Item: it}
	viewer := a.user.String()
	if own, err := b.link(ctx, a.user); err == nil {
		b.freshen(ctx, own)
		o.Linked, o.Plays = true, b.userPlays(ctx, viewer, it)
	}
	stats := func(guildID string) store.ListenerStatsRow {
		s, err := b.Store.ListenerStats(ctx, store.ListenerStatsParams{Kind: int16(k), ItemID: it.ID, Viewer: viewer, GuildID: guildID})
		if err != nil {
			b.Log.Warn("listener stats", "err", err)
		}
		return s
	}
	o.Ahorn = stats("")
	if a.guild != nil {
		o.Scope = b.guildName(ctx, a.rest, *a.guild)
		o.Server = stats(a.guild.String())
		if o.Plays > 0 {
			o.Rank = b.rank(ctx, it, o.Plays, a.guild.String())
		}
		if o.Top, err = b.guildTop(ctx, a, it, 3); err != nil {
			b.Log.Warn("server top listeners", "err", err)
		}
	}
	if k == kindArtist {
		o.Tracks, o.Albums, o.Mine = b.artistTops(ctx, viewer, it.Name, o.Plays > 0)
	}
	art := artwork.wait()
	if moved(ctx, it, art) { // joined into another artist: see joins.go
		return b.overview(followJoin(ctx), a, k, idPrefix+strconv.FormatInt(art.info.ID, 10))
	}
	if art.err != nil {
		if errors.Is(art.err, fmtracker.ErrNotFound) {
			return notice(colorMuted, "Nothing found", "FmTracker does not know that "+k.String()+".", ""), false
		}
		return b.resolveFailure(art.err), false
	}
	o.Info, o.Cover = art.info, art.cover
	if o.Item.ArtistR.ID == 0 {
		o.Item.ArtistR = art.info.Artist
	}
	return fitted(o.Site, func(s site) view { o.Site = s; return renderOverview(o) }), true
}

// artistTops is an artist's most played tracks and albums: the viewer's when they listen to it,
// otherwise everyone's on ahorn.
func (b *Bot) artistTops(ctx context.Context, viewer, artist string, mine bool) (tracks, albums []ranked, isMine bool) {
	get := func(k kind, n int32) []ranked {
		var out []ranked
		if mine {
			rows, err := b.Store.UserTopByArtist(ctx, store.UserTopByArtistParams{DiscordUserID: viewer, Kind: int16(k), ArtistKey: strings.ToLower(artist), Lim: n})
			if err != nil {
				b.Log.Warn("artist tops", "err", err)
			}
			for _, r := range rows {
				out = append(out, ranked{r.ID, r.Name, r.Plays})
			}
			return out
		}
		rows, err := b.Store.TopByArtist(ctx, store.TopByArtistParams{Kind: int16(k), ArtistKey: strings.ToLower(artist), Lim: n})
		if err != nil {
			b.Log.Warn("artist tops", "err", err)
		}
		for _, r := range rows {
			out = append(out, ranked{r.ID, r.Name, r.Plays})
		}
		return out
	}
	return get(kindTrack, 5), get(kindAlbum, 3), mine
}

func renderOverview(o overviewView) view {
	it, info := o.Item, o.Info
	var sub []string
	if f := flag(info.Country); f != "" {
		sub = append(sub, f)
	}
	if info.Duration > 0 {
		sub = append(sub, clock(info.Duration))
	}
	if info.Year > 0 {
		sub = append(sub, strconv.Itoa(info.Year))
	}
	if g := genres(info.Genres, 3); g != "" {
		sub = append(sub, g)
	}
	head := itemHeading(o.Site, it)
	if len(sub) > 0 {
		head = append(head, "-# "+strings.Join(sub, " · "))
	}
	parts := section(o.Cover, "-# "+kindIcon[it.Kind]+" "+capitalize(it.Kind.String()), head[0], strings.Join(head[1:], "\n"))
	parts = append(parts, discord.NewSmallSeparator())

	var stats []string
	switch {
	case !o.Linked:
		stats = append(stats, "🎧 **You** · `/login` to see your plays")
	case o.Plays == 0:
		stats = append(stats, "🎧 **You** · not played yet")
	case o.Rank > 0:
		stats = append(stats, fmt.Sprintf("🎧 **You** · %s · %s in the server", plural(o.Plays, "play"), ordinal(o.Rank)))
	default:
		stats = append(stats, "🎧 **You** · "+plural(o.Plays, "play"))
	}
	if o.Scope != "" {
		stats = append(stats, fmt.Sprintf("👥 **%s** · %s · %s", md(o.Scope, 40), plural(o.Server.Listeners, "listener"), plural(o.Server.Plays, "play")))
	}
	stats = append(stats, fmt.Sprintf("🌍 **FmTracker** · %s · %s", plural(info.Listeners, "listener"), plural(info.Plays, "play")))
	if len(o.Top) > 0 {
		var top []string
		for i, r := range o.Top {
			top = append(top, fmt.Sprintf("%s <@%s> %s %s", rankMark(i+1), r.UserID, o.Site.user(r.FmName, 24), num(r.Plays)))
		}
		stats = append(stats, "-# "+strings.Join(top, "  ·  "))
	}
	parts = append(parts, discord.NewTextDisplay(strings.Join(stats, "\n")))

	if len(o.Tracks)+len(o.Albums) > 0 {
		label := func(what string) string {
			if o.Mine {
				return "**Your top " + what + "**"
			}
			return "**Top " + what + " on ahorn**"
		}
		var lines []string
		if len(o.Tracks) > 0 {
			lines = append(lines, label("tracks"))
			lines = append(lines, rankedLines(o.Site, kindTrack, o.Tracks)...)
		}
		if len(o.Albums) > 0 {
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, label("albums"))
			lines = append(lines, rankedLines(o.Site, kindAlbum, o.Albums)...)
		}
		parts = append(parts, discord.NewSmallSeparator(), discord.NewTextDisplay(strings.Join(lines, "\n")))
	}

	id := strconv.FormatInt(it.ID, 10)
	var buttons []discord.InteractiveComponent
	if o.Scope != "" {
		buttons = append(buttons, discord.NewSecondaryButton("Who knows", "/wk/s/"+it.Kind.String()+"/"+id).WithEmoji(discord.ComponentEmoji{Name: "👥"}))
	}
	buttons = append(buttons, discord.NewSecondaryButton("Global who knows", "/wk/g/"+it.Kind.String()+"/"+id).WithEmoji(discord.ComponentEmoji{Name: "🌍"}))
	if page := o.Site.itemURL(it.Kind, it.ID); page != "" {
		buttons = append(buttons, discord.NewLinkButton("FmTracker", page).WithEmoji(discord.ComponentEmoji{Name: "🔗"}))
	}
	parts = append(parts, actionRow(buttons...))

	v := card(colorBrand, parts...)
	if o.Cover != nil {
		v = card(o.Cover.Color, parts...)
		v.Files = []*discord.File{o.Cover.file()}
	}
	return v
}

func rankedLines(s site, k kind, rs []ranked) []string {
	lines := make([]string, len(rs))
	for i, r := range rs {
		lines[i] = fmt.Sprintf("`%d` %s · %s", i+1, s.item(k, r.ID, r.Name, 60), plural(r.Plays, "play"))
	}
	return lines
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
