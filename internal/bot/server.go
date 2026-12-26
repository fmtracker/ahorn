package bot

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// Server charts: what a server's members play the most, and who holds each artist's crown. Both
// come from the index of the members ahorn has seen there, so they cover all time, and are kept
// for serverTTL: summing every member's counts is the heaviest read ahorn makes.

const (
	serverTTL      = 5 * time.Minute
	serverPageSize = 10
	crownMinPlays  = 30 // fewer plays than this hold no crown
	crownsPerPage  = 10
)

func notInServer(e interaction) error {
	return e.CreateMessage(notice(colorMuted, "Only in servers", "Run this in a server to see what its members play.", "").create(true))
}

func (b *Bot) onServer(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if e.GuildID() == nil {
		return notInServer(e)
	}
	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	v, ok := b.serverTop(e.Ctx, askerOf(e.User(), e.GuildID(), e.Client().Rest).withCanvas(d.Bool("canvas")), kindOf(*d.SubCommandName), 1)
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

// ownedPage reads /…/{owner}/…/{page} of a list button and turns away anyone but its owner,
// answering them privately; ok is false then.
func ownedPage(e *handler.ComponentEvent, again string) (page int, ok bool, err error) {
	owner, err1 := snowflake.Parse(e.Vars["owner"])
	page, err2 := strconv.Atoi(e.Vars["page"])
	if err1 != nil || err2 != nil || page < 1 {
		return 0, false, fmt.Errorf("bad list button %q", e.Data.CustomID())
	}
	if owner != e.User().ID {
		return 0, false, e.CreateMessage(notice(colorMuted, "Not your list", "Run `"+again+"` to browse on your own.", "").create(true))
	}
	return page, true, nil
}

// onServerPage flips a server chart: /srv/{owner}/{kind}/{page}, or /srvc/… for an image one.
func (b *Bot) onServerPage(canvas bool) handler.ButtonComponentHandler {
	return func(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
		page, ok, err := ownedPage(e, "/server")
		if !ok || e.GuildID() == nil {
			return err
		}
		if err := e.DeferUpdateMessage(); err != nil {
			return err
		}
		v, _ := b.serverTop(e.Ctx, askerOf(e.User(), e.GuildID(), e.Client().Rest).withCanvas(canvas), kindOf(e.Vars["kind"]), page)
		return edit(e, v)
	}
}

// onServerWhoKnows opens Who Knows privately for an entry of a server chart: /srvwk/{kind}.
func (b *Bot) onServerWhoKnows(data discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(discord.StringSelectMenuInteractionData)
	if !ok || len(sel.Values) == 0 {
		return fmt.Errorf("bad server menu %q", e.Data.CustomID())
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	v, _ := b.whoKnows(e.Ctx, askerOf(e.User(), e.GuildID(), e.Client().Rest), kindOf(e.Vars["kind"]), idPrefix+sel.Values[0], false)
	return edit(e, v)
}

type serverChart struct {
	Site    site
	Canvas  bool
	Owner   snowflake.ID
	Scope   string
	Kind    kind
	Page    int
	Members int64
	Rows    []store.GuildTopRow
	More    bool
	Cover   *cover
}

func (b *Bot) serverTop(ctx context.Context, a asker, k kind, page int) (view, bool) {
	type answer struct {
		rows    []store.GuildTopRow
		members int64
	}
	gid := a.guild.String()
	got, err := cached(b, fmt.Sprintf("server/%s/%s/%d", gid, k, page), serverTTL, func() (answer, error) {
		rows, err := b.Store.GuildTop(ctx, store.GuildTopParams{Kind: int16(k), GuildID: gid, Lim: serverPageSize + 1, Off: int32((page - 1) * serverPageSize)})
		if err != nil {
			return answer{}, err
		}
		members, err := b.Store.GuildMembers(ctx, gid)
		return answer{rows, members}, err
	})
	if err != nil {
		return b.indexFailure(err), false
	}
	c := serverChart{Site: b.site, Canvas: a.canvas, Owner: a.user, Scope: b.guildName(ctx, a.rest, *a.guild), Kind: k, Page: page, Members: got.members, Rows: got.rows}
	if len(c.Rows) > serverPageSize {
		c.Rows, c.More = c.Rows[:serverPageSize], true
	}
	if len(c.Rows) > 0 {
		r := c.Rows[0]
		c.Cover = b.topCover(ctx, k, fmtracker.TopItem{ID: r.ID, Name: r.Name, Artist: r.Artist})
	}
	if c.Canvas {
		return b.board(serverBoard(c), coverAccent(c.Cover), serverControls(c)...), true
	}
	return fitted(c.Site, func(s site) view { c.Site = s; return renderServerChart(c) }), true
}

func renderServerChart(c serverChart) view {
	head := fmt.Sprintf("-# %s Server top %s · all time", kindIcon[c.Kind], c.Kind.plural())
	parts := section(c.Cover, head, "## "+md(c.Scope, 60),
		fmt.Sprintf("-# from %s ahorn knows · page %d", plural(c.Members, "member"), c.Page))
	parts = append(parts, discord.NewSmallSeparator())

	var lines []string
	for i, r := range c.Rows {
		n := (c.Page-1)*serverPageSize + i + 1
		name := "**" + c.Site.item(c.Kind, r.ID, r.Name, 60) + "**"
		if r.Artist != "" {
			name += " — " + md(r.Artist, 40)
		}
		lines = append(lines, fmt.Sprintf("%s %s · %s · %s", rankMark(n), name, plural(r.Plays, "play"), plural(r.Listeners, "listener")))
	}
	switch {
	case len(lines) > 0:
	case c.Page > 1:
		lines = append(lines, "That's everything.")
	default:
		lines = append(lines, "Nobody here has plays ahorn knows of yet. Members show up once they use ahorn in this server.")
	}
	parts = append(parts, discord.NewTextDisplay(strings.Join(lines, "\n")), discord.NewSmallSeparator())
	parts = append(parts, serverControls(c)...)
	parts = append(parts, discord.NewTextDisplay("-# Members who have used ahorn here, private profiles left out. Refreshed every few minutes."))

	v := card(colorBrand, parts...)
	if c.Cover != nil {
		v = card(c.Cover.Color, parts...)
		v.Files = []*discord.File{c.Cover.file()}
	}
	return v
}

// serverControls are a server chart's Who Knows menu and page buttons; an image chart pages on
// as images.
func serverControls(c serverChart) []discord.ContainerSubComponent {
	var out []discord.ContainerSubComponent
	var options []discord.StringSelectMenuOption
	for i, r := range c.Rows {
		label := r.Name
		if r.Artist != "" {
			label += " — " + r.Artist
		}
		options = append(options, discord.NewStringSelectMenuOption(clip(label, 100), strconv.FormatInt(r.ID, 10)).
			WithDescription(clip(fmt.Sprintf("#%d · %s plays here", (c.Page-1)*serverPageSize+i+1, num(r.Plays)), 100)))
	}
	if len(options) > 0 {
		out = append(out, discord.NewActionRow(discord.NewStringSelectMenu("/srvwk/"+c.Kind.String(), "Who knows…", options...)))
	}
	route := "/srv"
	if c.Canvas {
		route = "/srvc"
	}
	return append(out, pager(fmt.Sprintf("%s/%s/%s", route, c.Owner, c.Kind), c.Page, c.More))
}

// pager is Previous and Next for a list whose pages are base/1, base/2 and so on.
func pager(base string, page int, more bool) discord.ActionRowComponent {
	prev := discord.NewSecondaryButton("Previous", fmt.Sprintf("%s/%d", base, max(1, page-1))).
		WithEmoji(discord.ComponentEmoji{Name: "◀️"}).WithDisabled(page == 1)
	if page == 1 {
		prev = prev.WithCustomID(base + "/0") // unique while disabled
	}
	next := discord.NewSecondaryButton("Next", fmt.Sprintf("%s/%d", base, page+1)).
		WithEmoji(discord.ComponentEmoji{Name: "▶️"}).WithDisabled(!more)
	return discord.NewActionRow(prev, next)
}

// Crowns.

type crown struct {
	ArtistID  int64
	Artist    string
	Plays     int64
	Next      string // who comes second, by server name; empty when nobody does
	NextFm    string // their FmTracker name
	NextPlays int64
}

type crownHolder struct {
	UserID, Name string // Name is the server display name
	FmName       string
	Crowns       int
}

// crownBoard is a server's crowns: each member's, and who holds the most.
type crownBoard struct {
	byUser  map[string][]crown // most played first
	holders []crownHolder      // most crowns first
}

func (b *Bot) crowns(ctx context.Context, guildID string) (*crownBoard, error) {
	return cached(b, "crowns/"+guildID, serverTTL, func() (*crownBoard, error) {
		rows, err := b.Store.GuildCrowns(ctx, store.GuildCrownsParams{MinPlays: crownMinPlays, GuildID: guildID})
		if err != nil {
			return nil, err
		}
		return boardOf(rows), nil
	})
}

// boardOf builds the board from rows ordered by artist, then place.
func boardOf(rows []store.GuildCrownsRow) *crownBoard {
	board := &crownBoard{byUser: map[string][]crown{}}
	names, fmNames := map[string]string{}, map[string]string{}
	var holder string
	for _, r := range rows {
		names[r.DiscordUserID], fmNames[r.DiscordUserID] = r.DisplayName, r.FmUsername
		if r.Place == 1 {
			holder = r.DiscordUserID
			board.byUser[holder] = append(board.byUser[holder], crown{ArtistID: r.ItemID, Artist: r.Name, Plays: r.Plays})
			continue
		}
		if own := board.byUser[holder]; len(own) > 0 && own[len(own)-1].ArtistID == r.ItemID {
			own[len(own)-1].Next, own[len(own)-1].NextFm, own[len(own)-1].NextPlays = r.DisplayName, r.FmUsername, r.Plays
		}
	}
	for id, list := range board.byUser {
		slices.SortFunc(list, func(a, b crown) int {
			if a.Plays != b.Plays {
				return int(b.Plays - a.Plays)
			}
			return strings.Compare(a.Artist, b.Artist)
		})
		board.holders = append(board.holders, crownHolder{UserID: id, Name: names[id], FmName: fmNames[id], Crowns: len(list)})
	}
	slices.SortFunc(board.holders, func(a, b crownHolder) int {
		if a.Crowns != b.Crowns {
			return b.Crowns - a.Crowns
		}
		return strings.Compare(a.UserID, b.UserID)
	})
	return board
}

func (b *Bot) onCrowns(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if e.GuildID() == nil {
		return notInServer(e)
	}
	target := e.User()
	if u, ok := d.OptUser("user"); ok {
		target = u
	}
	if target.Bot {
		return e.CreateMessage(notice(colorMuted, "Bots don't scrobble", "Pick a person instead.", "").create(true))
	}
	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	v, ok := b.crownsPage(e.Ctx, askerOf(e.User(), e.GuildID(), e.Client().Rest).withCanvas(d.Bool("canvas")), target.ID, target.EffectiveName(), 1)
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

// onCrownsPage flips a member's crowns: /crowns/{owner}/{target}/{page}, or /crownsc/… for an
// image.
func (b *Bot) onCrownsPage(canvas bool) handler.ButtonComponentHandler {
	return func(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
		page, ok, err := ownedPage(e, "/crowns")
		if !ok || e.GuildID() == nil {
			return err
		}
		target, err := snowflake.Parse(e.Vars["target"])
		if err != nil {
			return err
		}
		if err := e.DeferUpdateMessage(); err != nil {
			return err
		}
		v, _ := b.crownsPage(e.Ctx, askerOf(e.User(), e.GuildID(), e.Client().Rest).withCanvas(canvas), target, "", page)
		return edit(e, v)
	}
}

type crownsView struct {
	Canvas        bool
	Cover         *cover // the top crown's artist, for the image
	Owner, Target snowflake.ID
	Name, Scope   string
	FmName        string // the target's FmTracker name, linked to their profile
	Site          site
	Private       bool
	Crowns        []crown
	Page          int
	Holders       []crownHolder
}

func (b *Bot) crownsPage(ctx context.Context, a asker, target snowflake.ID, name string, page int) (view, bool) {
	board, err := b.crowns(ctx, a.guild.String())
	if err != nil {
		return b.indexFailure(err), false
	}
	c := crownsView{Site: b.site, Canvas: a.canvas, Owner: a.user, Target: target, Name: name, Scope: b.guildName(ctx, a.rest, *a.guild), Crowns: board.byUser[target.String()], Page: page, Holders: board.holders}
	for _, h := range board.holders {
		if h.UserID == target.String() && c.Name == "" {
			c.Name = h.Name
		}
	}
	if l, err := b.link(ctx, target); err == nil {
		c.Private, c.FmName = l.IsPrivate, l.FmUsername
		if c.Name == "" {
			c.Name = l.FmUsername
		}
	}
	if c.Canvas {
		if len(c.Crowns) > 0 {
			top := c.Crowns[0]
			c.Cover = b.cover(ctx, fmtracker.Named{ID: top.ArtistID, Name: top.Artist}, nil)
		}
		var controls []discord.ContainerSubComponent
		if p := crownsPager(c); p != nil {
			controls = append(controls, *p)
		}
		accent := crownGold
		if c.Cover != nil {
			accent = c.Cover.Color
		}
		return b.board(crownsBoard(c), accent, controls...), true
	}
	return fitted(c.Site, func(s site) view { c.Site = s; return renderCrowns(c) }), true
}

const crownGold = 0xf5c542

// crownsPager is the page buttons of a member's crowns, nil when they fit on one page.
func crownsPager(c crownsView) *discord.ActionRowComponent {
	pages := max(1, (len(c.Crowns)+crownsPerPage-1)/crownsPerPage)
	if pages == 1 {
		return nil
	}
	route := "/crowns"
	if c.Canvas {
		route = "/crownsc"
	}
	page := min(c.Page, pages)
	p := pager(fmt.Sprintf("%s/%s/%s", route, c.Owner, c.Target), page, page < pages)
	return &p
}

// member is a member's FmTracker name linked to their profile, or their server name without one.
func (c crownsView) member(fmName, serverName string) string {
	if fmName == "" {
		return md(serverName, 24)
	}
	return c.Site.user(fmName, 24)
}

// whoLine is the target's mention and FmTracker name, linked to their profile.
func (c crownsView) whoLine() string {
	line := "<@" + c.Target.String() + ">"
	if c.FmName != "" {
		line += " " + c.Site.user(c.FmName, 32)
	}
	return line
}

func renderCrowns(c crownsView) view {
	who := md(c.Name, 40)
	if who == "" {
		who = "<@" + c.Target.String() + ">"
	}
	pages := max(1, (len(c.Crowns)+crownsPerPage-1)/crownsPerPage)
	page := min(c.Page, pages)
	parts := []discord.ContainerSubComponent{discord.NewTextDisplay(fmt.Sprintf("-# 👑 Crowns · %s\n## %s · %s\n-# %s · artists they play more than anyone else here, with at least %d plays",
		md(c.Scope, 60), who, plural(len(c.Crowns), "crown"), c.whoLine(), crownMinPlays))}
	parts = append(parts, discord.NewSmallSeparator())

	var lines []string
	from := (page - 1) * crownsPerPage
	for i, cr := range c.Crowns[from:min(from+crownsPerPage, len(c.Crowns))] {
		lead := "unchallenged"
		if cr.Next != "" {
			lead = fmt.Sprintf("ahead of %s by %s", c.member(cr.NextFm, cr.Next), num(cr.Plays-cr.NextPlays))
		}
		lines = append(lines, fmt.Sprintf("`%d` **%s** · %s · %s", from+i+1, c.Site.item(kindArtist, cr.ArtistID, cr.Artist, 50), plural(cr.Plays, "play"), lead))
	}
	switch {
	case c.Private:
		lines = append(lines, "Private profiles hold no crowns.")
	case len(lines) == 0:
		lines = append(lines, fmt.Sprintf("No crowns yet: play an artist more than anyone else here, at least %d times.", crownMinPlays))
	}
	parts = append(parts, discord.NewTextDisplay(strings.Join(lines, "\n")))

	if len(c.Holders) > 0 {
		var top []string
		for i, h := range c.Holders[:min(5, len(c.Holders))] {
			name := c.member(h.FmName, h.Name)
			if h.UserID == c.Target.String() {
				name = "**" + name + "**"
			}
			top = append(top, fmt.Sprintf("%s <@%s> %s · %s", rankMark(i+1), h.UserID, name, num(h.Crowns)))
		}
		parts = append(parts, discord.NewSmallSeparator(), discord.NewTextDisplay("**Most crowns here**\n"+strings.Join(top, "\n")))
	}
	if p := crownsPager(c); p != nil {
		parts = append(parts, *p)
	}
	parts = append(parts, discord.NewTextDisplay("-# Members who have used ahorn here, private profiles left out. Refreshed every few minutes."))
	return card(crownGold, parts...)
}
