package bot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

const whoKnowsShown = 15

// kindOf reads an artist, album or track kind, the kinds the index counts; anything else is an
// artist, so a crafted custom ID cannot ask Who Knows about a genre.
func kindOf(name string) kind {
	if k := topKindOf(name); k <= kindTrack {
		return k
	}
	return kindArtist
}

// topKindOf reads any kind a top list ranks, by its name, singular or plural; anything else is
// an artist.
func topKindOf(name string) kind {
	for k := kindArtist; k <= kindYear; k++ {
		if name == k.String() || name == k.plural() {
			return k
		}
	}
	return kindArtist
}

// asker is who asks and where: what a view needs from an interaction.
type asker struct {
	user   snowflake.ID
	guild  *snowflake.ID
	rest   rest.Rest
	canvas bool // answer with an image card
}

// withCanvas is a with its canvas option set from the command.
func (a asker) withCanvas(on bool) asker {
	a.canvas = on
	return a
}

func askerOf(user discord.User, guild *snowflake.ID, rst rest.Rest) asker {
	return asker{user: user.ID, guild: guild, rest: rst}
}

func (b *Bot) onWhoKnows(global bool) handler.SlashCommandHandler {
	return func(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
		if err := e.DeferCreateMessage(false); err != nil {
			return err
		}
		k := kindOf(*d.SubCommandName)
		v, ok := b.whoKnows(e.Ctx, askerOf(e.User(), e.GuildID(), e.Client().Rest).withCanvas(d.Bool("canvas")), k, d.String("name"), global)
		if !ok {
			return failPublic(e, v)
		}
		return edit(e, v)
	}
}

// onWhoKnowsButton opens Who Knows for an item privately: /wk/{s|g}/{kind}/{id}.
func (b *Bot) onWhoKnowsButton(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	v, _ := b.whoKnows(e.Ctx, askerOf(e.User(), e.GuildID(), e.Client().Rest), kindOf(e.Vars["kind"]), idPrefix+e.Vars["id"], e.Vars["scope"] == "g")
	return edit(e, v)
}

// catalogInfo is femme's view of an item, over all its users.
type catalogInfo struct {
	ID               int64  // as femme answered: an artist joined into another has a new one
	Name             string // the artist's name, or the album's or track's title
	Plays, Listeners int
	Genres           []fmtracker.GenreVotes
	Country          string
	Year             int
	Duration         time.Duration
	Artist           fmtracker.Named
}

// catalog is femme's view of an item over all its users, cached for catalogTTL.
func (b *Bot) catalog(ctx context.Context, it item) (catalogInfo, error) {
	key := fmt.Sprintf("catalog/%s/%d", it.Kind, it.ID)
	return cached(b, key, catalogTTL, func() (catalogInfo, error) {
		switch it.Kind {
		case kindArtist:
			a, err := b.API.Artist(ctx, it.ID)
			if err != nil {
				b.retireIfGone(ctx, it, err)
				return catalogInfo{}, err
			}
			if a.ID != 0 && a.ID != it.ID { // joined into another artist; see joins.go
				b.retire(ctx, kindArtist, it.ID, a.ID, a.Name)
			}
			return catalogInfo{ID: cmp.Or(a.ID, it.ID), Name: a.Name, Plays: a.Plays, Listeners: a.Listeners, Genres: a.Genres, Country: a.Country, Artist: a.Named}, nil
		case kindAlbum:
			a, err := b.API.Album(ctx, it.ID)
			if err != nil {
				b.retireIfGone(ctx, it, err)
				return catalogInfo{}, err
			}
			return catalogInfo{ID: cmp.Or(a.ID, it.ID), Name: a.Title, Plays: a.Plays, Listeners: a.Listeners, Genres: a.Genres, Year: a.ReleaseYear, Artist: a.Artist}, nil
		default:
			t, err := b.API.Track(ctx, it.ID)
			if err != nil {
				b.retireIfGone(ctx, it, err)
				return catalogInfo{}, err
			}
			return catalogInfo{ID: cmp.Or(t.ID, it.ID), Name: t.Title, Plays: t.Plays, Listeners: t.Listeners, Genres: t.Genres, Year: t.ReleaseYear, Duration: t.Duration.Duration, Artist: t.Artist}, nil
		}
	})
}

// itemCover is the album cover for albums and tracks on one, else the artist's image.
func (b *Bot) itemCover(ctx context.Context, it item, info catalogInfo) *cover {
	artist := info.Artist
	if artist.ID == 0 {
		artist = it.ArtistR
	}
	switch {
	case it.Kind == kindArtist:
		return b.cover(ctx, fmtracker.Named{ID: it.ID, Name: it.Name}, nil)
	case it.Kind == kindAlbum:
		return b.cover(ctx, artist, &fmtracker.Titled{ID: it.ID, Title: it.Name})
	case artist.ID != 0 || it.Album != nil:
		return b.cover(ctx, artist, it.Album)
	}
	return nil
}

type wkRow struct {
	UserID string
	Name   string // the server display name, or the FmTracker name in global lists
	FmName string // the FmTracker name, linked to the profile
	Plays  int64
}

type whoKnowsView struct {
	Site        site
	Item        item
	Global      bool
	InGuild     bool
	Scope       string // the server's name, for server lists
	Rows        []wkRow
	Viewer      string // the viewer's Discord ID
	ViewerName  string
	ViewerPlays int64
	ViewerRank  int64 // set when the viewer is listed below the shown rows
	Listeners   int64
	Plays       int64
	Catalog     *catalogInfo
	Cover       *cover
}

func (b *Bot) resolveFailure(err error) view {
	var re *resolveError
	if errors.As(err, &re) {
		return notice(colorMuted, re.title, re.body, "")
	}
	b.Log.Warn("resolve item", "err", err)
	return errorCard("FmTracker is unreachable", "Try again in a moment.")
}

// userPlays is a user's count of an item, 0 when they have none.
func (b *Bot) userPlays(ctx context.Context, userID string, it item) int64 {
	n, err := b.Store.UserPlays(ctx, store.UserPlaysParams{DiscordUserID: userID, Kind: int16(it.Kind), ItemID: it.ID})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		b.Log.Warn("read plays", "err", err)
	}
	return n
}

// rank is 1 + how many listeners (in guildID, or everywhere when empty) have more plays.
func (b *Bot) rank(ctx context.Context, it item, plays int64, guildID string) int64 {
	above, err := b.Store.CountAbove(ctx, store.CountAboveParams{Kind: int16(it.Kind), ItemID: it.ID, Plays: plays, GuildID: guildID})
	if err != nil {
		b.Log.Warn("rank listener", "err", err)
	}
	return above + 1
}

// guildTop is the members of a server with the most plays of an item, checked to still be there.
func (b *Bot) guildTop(ctx context.Context, a asker, it item, n int) ([]wkRow, error) {
	rows, err := b.Store.WhoKnowsGuild(ctx, store.WhoKnowsGuildParams{
		GuildID: a.guild.String(), Kind: int16(it.Kind), ItemID: it.ID, Viewer: a.user.String(), Lim: int32(n + 10),
	})
	if err != nil {
		return nil, err
	}
	rows = b.verified(ctx, a.rest, *a.guild, rows)
	out := make([]wkRow, 0, n)
	for _, r := range rows[:min(n, len(rows))] {
		out = append(out, wkRow{UserID: r.DiscordUserID, Name: r.DisplayName, FmName: r.FmUsername, Plays: r.Plays})
	}
	return out, nil
}

func (b *Bot) whoKnows(ctx context.Context, a asker, k kind, query string, global bool) (view, bool) {
	it, err := b.resolve(ctx, a.user, k, query)
	if err != nil {
		return b.resolveFailure(err), false
	}
	artwork := b.fetchArt(ctx, it) // while the index is read
	if own, err := b.link(ctx, a.user); err == nil {
		b.freshen(ctx, own)
	}
	w := whoKnowsView{Site: b.site, Item: it, Global: global || a.guild == nil, InGuild: a.guild != nil, Viewer: a.user.String()}

	guildID := ""
	if w.Global {
		rows, err := b.Store.WhoKnowsGlobal(ctx, store.WhoKnowsGlobalParams{Kind: int16(k), ItemID: it.ID, Viewer: w.Viewer, Lim: whoKnowsShown})
		if err != nil {
			return b.indexFailure(err), false
		}
		for _, r := range rows {
			w.Rows = append(w.Rows, wkRow{UserID: r.DiscordUserID, Name: r.FmUsername, FmName: r.FmUsername, Plays: r.Plays})
		}
	} else {
		guildID = a.guild.String()
		w.Scope = b.guildName(ctx, a.rest, *a.guild)
		if w.Rows, err = b.guildTop(ctx, a, it, whoKnowsShown); err != nil {
			return b.indexFailure(err), false
		}
	}
	stats, err := b.Store.ListenerStats(ctx, store.ListenerStatsParams{Kind: int16(k), ItemID: it.ID, Viewer: w.Viewer, GuildID: guildID})
	if err != nil {
		return b.indexFailure(err), false
	}
	w.Listeners, w.Plays = stats.Listeners, stats.Plays

	if own, err := b.link(ctx, a.user); err == nil {
		w.ViewerName = own.FmUsername
		w.ViewerPlays = b.userPlays(ctx, w.Viewer, it)
		listed := false
		for _, r := range w.Rows {
			listed = listed || r.UserID == w.Viewer
		}
		if w.ViewerPlays > 0 && !listed {
			w.ViewerRank = b.rank(ctx, it, w.ViewerPlays, guildID)
		}
	}
	art := artwork.wait()
	if moved(ctx, it, art) {
		// femme joined it into another artist meanwhile, and the index was just put right: ask
		// again under the id it has now.
		return b.whoKnows(followJoin(ctx), a, k, idPrefix+strconv.FormatInt(art.info.ID, 10), global)
	}
	if art.err == nil {
		w.Catalog, w.Cover = &art.info, art.cover
		if w.Item.ArtistR.ID == 0 {
			w.Item.ArtistR = art.info.Artist
		}
	}
	if a.canvas {
		bd := whoKnowsBoard(w)
		artist := w.Item.ArtistR.ID
		if w.Item.Kind == kindArtist {
			artist = w.Item.ID
		}
		bd.Lang = b.artistLang(ctx, artist)
		return b.board(bd, coverAccent(w.Cover), whoKnowsButtons(w)), true
	}
	return fitted(w.Site, func(s site) view { w.Site = s; return renderWhoKnows(w) }), true
}

func (b *Bot) indexFailure(err error) view {
	b.Log.Error("read play index", "err", err)
	return errorCard("Something went wrong", "Try again in a moment.")
}

var kindIcon = [...]string{kindArtist: "🎤", kindAlbum: "💿", kindTrack: "🎵", kindGenre: "🏷️", kindCountry: "🗺️", kindYear: "📅"}

// itemHeading is the title lines of an item: its name, then its artist for albums and tracks,
// linked to their pages when their ids are known.
func itemHeading(s site, it item) []string {
	lines := []string{"## " + s.item(it.Kind, it.ID, it.Name, 90)}
	if it.Kind != kindArtist {
		lines = append(lines, "by **"+s.item(kindArtist, it.ArtistR.ID, it.Artist, 80)+"**")
	}
	return lines
}

// listener is a Who Knows entry's name: in a server, the member's mention, then their FmTracker
// name linked to their profile; elsewhere the name alone. The viewer's name is in bold.
func (w whoKnowsView) listener(r wkRow) string {
	name := w.Site.user(r.FmName, 32)
	if r.UserID == w.Viewer {
		name = "**" + name + "**"
	}
	if w.InGuild && !w.Global {
		return "<@" + r.UserID + "> " + name
	}
	return name
}

func renderWhoKnows(w whoKnowsView) view {
	where := "in " + md(w.Scope, 60)
	if w.Global {
		where = "on ahorn"
	}
	head := append([]string{fmt.Sprintf("-# %s Who knows %s", kindIcon[w.Item.Kind], where)}, itemHeading(w.Site, w.Item)...)
	parts := section(w.Cover, head[0], strings.Join(head[1:], "\n"),
		fmt.Sprintf("-# %s · %s", plural(w.Listeners, "listener"), plural(w.Plays, "play")))
	parts = append(parts, discord.NewSmallSeparator())

	var lines []string
	for i, r := range w.Rows {
		lines = append(lines, fmt.Sprintf("%s %s · %s", rankMark(i+1), w.listener(r), plural(r.Plays, "play")))
	}
	if len(lines) == 0 {
		where := "here"
		if w.Global {
			where = "on ahorn"
		}
		lines = append(lines, fmt.Sprintf("Nobody %s has played this yet.", where))
	}
	if w.ViewerRank > 0 {
		you := wkRow{UserID: w.Viewer, FmName: w.ViewerName}
		lines = append(lines, "-# ⋯", fmt.Sprintf("`%d` %s · %s", w.ViewerRank, w.listener(you), plural(w.ViewerPlays, "play")))
	}
	parts = append(parts, discord.NewTextDisplay(strings.Join(lines, "\n")))

	if c := w.Catalog; c != nil {
		parts = append(parts, discord.NewSmallSeparator(),
			discord.NewTextDisplay(fmt.Sprintf("-# All of FmTracker, on ahorn or not: %s · %s", plural(c.Listeners, "listener"), plural(c.Plays, "play"))))
	}

	parts = append(parts, whoKnowsButtons(w))

	accent := colorBrand
	v := card(accent, parts...)
	if w.Cover != nil {
		v = card(w.Cover.Color, parts...)
		v.Files = []*discord.File{w.Cover.file()}
	}
	return v
}

// whoKnowsButtons switch between the server and everyone, and open the overview.
func whoKnowsButtons(w whoKnowsView) discord.ActionRowComponent {
	id := strconv.FormatInt(w.Item.ID, 10)
	var buttons []discord.InteractiveComponent
	switch {
	case w.Global && w.InGuild:
		buttons = append(buttons, discord.NewSecondaryButton("In this server", "/wk/s/"+w.Item.Kind.String()+"/"+id).WithEmoji(discord.ComponentEmoji{Name: "👥"}))
	case !w.Global:
		buttons = append(buttons, discord.NewSecondaryButton("Globally", "/wk/g/"+w.Item.Kind.String()+"/"+id).WithEmoji(discord.ComponentEmoji{Name: "🌍"}))
	}
	buttons = append(buttons, discord.NewSecondaryButton("Overview", "/ov/"+w.Item.Kind.String()+"/"+id).WithEmoji(discord.ComponentEmoji{Name: kindIcon[w.Item.Kind]}))
	return actionRow(buttons...)
}

func actionRow(buttons ...discord.InteractiveComponent) discord.ActionRowComponent {
	subs := make([]discord.ActionRowSubComponent, len(buttons))
	for i, btn := range buttons {
		subs[i] = btn.(discord.ActionRowSubComponent)
	}
	return discord.NewActionRow(subs...)
}

// art is an item's catalog entry and cover, fetched alongside other work: start it, then wait.
type art struct {
	done  chan struct{}
	info  catalogInfo
	cover *cover
	err   error
}

func (b *Bot) fetchArt(ctx context.Context, it item) *art {
	a := &art{done: make(chan struct{})}
	go func() {
		defer close(a.done)
		if a.info, a.err = b.catalog(ctx, it); a.err == nil {
			a.cover = b.itemCover(ctx, it, a.info)
		}
	}()
	return a
}

func (a *art) wait() *art {
	<-a.done
	return a
}

// moved reports whether femme answered for it under another id, an artist joined into another,
// and the view should be asked for again under that id. A view follows one join at most, so ids
// that pointed at each other could not loop.
func moved(ctx context.Context, it item, a *art) bool {
	return a.err == nil && it.Kind == kindArtist && a.info.ID != 0 && a.info.ID != it.ID && ctx.Value(followedJoin{}) == nil
}

type followedJoin struct{}

// followJoin marks ctx as having followed a join.
func followJoin(ctx context.Context) context.Context {
	return context.WithValue(ctx, followedJoin{}, true)
}
