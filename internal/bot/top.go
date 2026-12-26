package bot

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/elisiei/ahorn/internal/store"
)

const topPageSize = 10

type period struct {
	Key, Label string
	Days       int // 0 is all time
}

var periods = []period{
	{"7d", "Last 7 days", 7},
	{"30d", "Last 30 days", 30},
	{"365d", "Last 12 months", 365},
	{"all", "All time", 0},
}

func periodOf(key string) period {
	for _, p := range periods {
		if p.Key == key {
			return p
		}
	}
	return periods[len(periods)-1]
}

func (p period) since(now time.Time) time.Time {
	if p.Days == 0 {
		return time.Time{}
	}
	return now.AddDate(0, 0, -p.Days)
}

func periodChoices() []discord.ApplicationCommandOptionChoiceString {
	out := make([]discord.ApplicationCommandOptionChoiceString, len(periods))
	for i, p := range periods {
		out[i] = discord.ApplicationCommandOptionChoiceString{Name: p.Label, Value: p.Key}
	}
	return out
}

func (b *Bot) onTop(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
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
	k := topKindOf(*d.SubCommandName)
	v, ok := b.topPage(e.Ctx, e.User().ID, target.ID, link, k, periodOf(d.String("period")), 1)
	if !ok {
		return failPublic(e, v)
	}
	return edit(e, v)
}

// onTopButton pages through a list: /top/{owner}/{target}/{kind}/{period}/{page}. Owner 0 is a
// button on someone's profile, which opens a private list for whoever presses it.
func (b *Bot) onTopButton(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	page, err := strconv.Atoi(e.Vars["page"])
	if err != nil || page < 1 {
		return fmt.Errorf("bad top button %q", e.Data.CustomID())
	}
	return b.flipTop(e, e.Vars["owner"], periodOf(e.Vars["period"]), page)
}

// onTopPeriod switches a list's period: /topp/{owner}/{target}/{kind}.
func (b *Bot) onTopPeriod(data discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(discord.StringSelectMenuInteractionData)
	if !ok || len(sel.Values) == 0 {
		return fmt.Errorf("bad period menu %q", e.Data.CustomID())
	}
	return b.flipTop(e, e.Vars["owner"], periodOf(sel.Values[0]), 1)
}

func (b *Bot) flipTop(e *handler.ComponentEvent, ownerVar string, p period, page int) error {
	owner, err1 := snowflake.Parse(ownerVar)
	target, err2 := snowflake.Parse(e.Vars["target"])
	if err1 != nil || err2 != nil {
		return fmt.Errorf("bad top component %q", e.Data.CustomID())
	}
	opened := owner == 0
	if opened {
		owner = e.User().ID
	} else if owner != e.User().ID {
		return e.CreateMessage(notice(colorMuted, "Not your list", "Run `/top` to browse on your own.", "").create(true))
	}
	link, err := b.link(e.Ctx, target)
	if err != nil {
		return e.CreateMessage(notice(colorMuted, "Not linked anymore", "That account was unlinked from ahorn.", "").create(true))
	}
	if opened {
		err = e.DeferCreateMessage(true)
	} else {
		err = e.DeferUpdateMessage()
	}
	if err != nil {
		return err
	}
	v, ok := b.topPage(e.Ctx, owner, target, link, topKindOf(e.Vars["kind"]), p, page)
	if !ok && !opened {
		_, err := e.CreateFollowupMessage(v.create(true))
		return err
	}
	return edit(e, v)
}

type topView struct {
	Site          site
	Owner, Target snowflake.ID
	Username      string
	Kind          kind
	Period        period
	Page          int
	Items         []fmtracker.TopItem
	More          bool
	Cover         *cover
}

func (b *Bot) topPage(ctx context.Context, viewer, target snowflake.ID, link store.Link, k kind, p period, page int) (view, bool) {
	rd := b.readerFor(ctx, viewer, link)
	// The play count keys the cached page, so paging and switching periods reuse answers until a
	// play is added or removed.
	profile, err := rd.api.Profile(ctx, link.FmUsername)
	if err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	ttl := windowTTL
	if p.Days == 0 {
		ttl = allTimeTTL
	}
	key := versionOf(rd, link, profile.Plays).key("top", k, p.Key, page)
	items, err := cached(b, key, ttl, func() ([]fmtracker.TopItem, error) {
		return rd.api.Top(ctx, link.FmUsername, k.top(), fmtracker.TopOptions{
			TimeRange: fmtracker.TimeRange{From: p.since(time.Now())},
			Limit:     topPageSize + 1, // one more tells whether there is a next page
			Offset:    (page - 1) * topPageSize,
		})
	})
	if err != nil {
		return b.apiFailure(ctx, rd, link.FmUsername, err), false
	}
	t := topView{Site: b.site, Owner: viewer, Target: target, Username: link.FmUsername, Kind: k, Period: p, Page: page, Items: items}
	if len(items) > topPageSize {
		t.Items, t.More = items[:topPageSize], true
	}
	if len(t.Items) > 0 {
		t.Cover = b.topCover(ctx, k, t.Items[0])
	}
	return fitted(t.Site, func(s site) view { t.Site = s; return renderTop(t) }), true
}

// topCover is the art of a list's first entry.
func (b *Bot) topCover(ctx context.Context, k kind, first fmtracker.TopItem) *cover {
	switch k {
	case kindArtist:
		return b.cover(ctx, fmtracker.Named{ID: first.ID, Name: first.Name}, nil)
	case kindAlbum:
		return b.cover(ctx, fmtracker.Named{Name: first.Artist}, &fmtracker.Titled{ID: first.ID, Title: first.Name})
	case kindTrack:
		if info, err := b.catalog(ctx, item{Kind: kindTrack, ID: first.ID}); err == nil {
			return b.cover(ctx, info.Artist, nil)
		}
	}
	return nil // genres, countries and years have no art
}

// topName is how an entry of a top list reads: a country with its flag and English name, the
// others by their name.
func topName(k kind, it fmtracker.TopItem) string {
	if k != kindCountry {
		return md(it.Name, 60)
	}
	name := it.Name
	if region, err := language.ParseRegion(it.Name); err == nil {
		if n := display.English.Regions().Name(region); n != "" {
			name = n
		}
	}
	return strings.TrimSpace(flag(it.Name) + " " + md(name, 60))
}

func renderTop(t topView) view {
	head := fmt.Sprintf("-# %s Top %s · %s", kindIcon[t.Kind], t.Kind.plural(), strings.ToLower(t.Period.Label))
	parts := section(t.Cover, head, "## "+t.Site.user(t.Username, 40), fmt.Sprintf("-# page %d", t.Page))
	parts = append(parts, discord.NewSmallSeparator())

	if len(t.Items) == 0 {
		msg := "Nothing played in this period."
		if t.Page > 1 {
			msg = "That's everything."
		}
		parts = append(parts, discord.NewTextDisplay(msg))
	} else {
		lines := make([]string, len(t.Items))
		for i, it := range t.Items {
			n := (t.Page-1)*topPageSize + i + 1
			name := "**" + linked(topName(t.Kind, it), t.Site.itemURL(t.Kind, it.ID)) + "**"
			if it.Artist != "" {
				name += " — " + md(it.Artist, 40)
			}
			lines[i] = fmt.Sprintf("%s %s · %s", rankMark(n), name, plural(it.Plays, "play"))
		}
		parts = append(parts, discord.NewTextDisplay(strings.Join(lines, "\n")))
	}
	parts = append(parts, discord.NewSmallSeparator())

	ids := fmt.Sprintf("%s/%s/%s", t.Owner, t.Target, t.Kind)
	options := make([]discord.StringSelectMenuOption, len(periods))
	for i, p := range periods {
		options[i] = discord.NewStringSelectMenuOption(p.Label, p.Key).WithDefault(p.Key == t.Period.Key)
	}
	parts = append(parts, discord.NewActionRow(discord.NewStringSelectMenu("/topp/"+ids, "Period", options...)))
	base := fmt.Sprintf("/top/%s/%s", ids, t.Period.Key)
	prev := discord.NewSecondaryButton("Previous", fmt.Sprintf("%s/%d", base, max(1, t.Page-1))).
		WithEmoji(discord.ComponentEmoji{Name: "◀️"}).WithDisabled(t.Page == 1)
	next := discord.NewSecondaryButton("Next", fmt.Sprintf("%s/%d", base, t.Page+1)).
		WithEmoji(discord.ComponentEmoji{Name: "▶️"}).WithDisabled(!t.More)
	if t.Page == 1 {
		prev = prev.WithCustomID(base + "/0") // unique while disabled
	}
	parts = append(parts, discord.NewActionRow(prev, next))

	v := card(colorBrand, parts...)
	if t.Cover != nil {
		v = card(t.Cover.Color, parts...)
		v.Files = []*discord.File{t.Cover.file()}
	}
	return v
}
