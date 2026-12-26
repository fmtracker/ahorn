package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"
)

// /bot-profile changes ahorn's own profile, for its developers: its username, avatar and banner
// (the bot user), its about me (the application's description), its presence, and its profile in
// one server. Every change is logged like the /dev panel's.

const (
	maxIconBytes = 10 << 20 // Discord's limit for avatars and banners
	maxAbout     = 400
	maxMemberBio = 190
)

func botProfileCommand() discord.SlashCommandCreate {
	image := func(what string) []discord.ApplicationCommandOption {
		return []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionAttachment{Name: "image", Description: "PNG, JPEG, GIF, WebP or AVIF, up to 10 MB"},
			discord.ApplicationCommandOptionBool{Name: "reset", Description: "Remove the " + what + " instead"},
		}
	}
	statusChoices := make([]discord.ApplicationCommandOptionChoiceString, len(statuses))
	for i, s := range statuses {
		statusChoices[i] = discord.ApplicationCommandOptionChoiceString{Name: map[string]string{"online": "Online", "idle": "Idle", "dnd": "Do not disturb", "invisible": "Invisible"}[s], Value: s}
	}
	activityChoices := []discord.ApplicationCommandOptionChoiceString{{Name: "None", Value: "none"}}
	for _, a := range activities {
		label := map[string]string{"playing": "Playing …", "listening": "Listening to …", "watching": "Watching …", "competing": "Competing in …", "custom": "Custom status"}[a]
		activityChoices = append(activityChoices, discord.ApplicationCommandOptionChoiceString{Name: label, Value: a})
	}
	return discord.SlashCommandCreate{
		Name:        "bot-profile",
		Description: "Change ahorn's profile: username, avatar, banner, about me, presence, server profile",
		Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionSubCommand{Name: "show", Description: "The bot's profile as it is"},
			discord.ApplicationCommandOptionSubCommand{Name: "username", Description: "Rename the bot (Discord allows two changes an hour)", Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{Name: "name", Description: "The new username", Required: true, MinLength: ptr(2), MaxLength: ptr(32)},
			}},
			discord.ApplicationCommandOptionSubCommand{Name: "avatar", Description: "The bot's avatar everywhere", Options: image("avatar")},
			discord.ApplicationCommandOptionSubCommand{Name: "banner", Description: "The bot's profile banner everywhere", Options: image("banner")},
			discord.ApplicationCommandOptionSubCommand{Name: "about", Description: "The bot's about me", Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{Name: "text", Description: "Markdown, up to 400 characters", MaxLength: ptr(maxAbout)},
				discord.ApplicationCommandOptionBool{Name: "reset", Description: "Empty it instead"},
			}},
			discord.ApplicationCommandOptionSubCommand{Name: "presence", Description: "The bot's status and activity, on every shard", Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{Name: "status", Description: "Online, idle, do not disturb or invisible", Required: true, Choices: statusChoices},
				discord.ApplicationCommandOptionString{Name: "activity", Description: "What the activity says it does (defaults to none)", Choices: activityChoices},
				discord.ApplicationCommandOptionString{Name: "text", Description: "The activity's text, such as \"your scrobbles\"", MaxLength: ptr(maxActivity)},
			}},
			discord.ApplicationCommandOptionSubCommand{Name: "server", Description: "The bot's profile in this server only", Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{Name: "nick", Description: "Its nickname here", MaxLength: ptr(32)},
				discord.ApplicationCommandOptionAttachment{Name: "avatar", Description: "Its avatar here"},
				discord.ApplicationCommandOptionAttachment{Name: "banner", Description: "Its banner here"},
				discord.ApplicationCommandOptionString{Name: "bio", Description: "Its about me here", MaxLength: ptr(maxMemberBio)},
				discord.ApplicationCommandOptionBool{Name: "reset", Description: "Remove everything set for this server instead"},
			}},
		},
		IntegrationTypes: installable,
		Contexts:         everywhere,
	}
}

func (b *Bot) onBotProfile(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	sub := *d.SubCommandName
	ctx, cancel := context.WithTimeout(e.Ctx, 30*time.Second)
	defer cancel()
	var f *flash
	if sub != "show" {
		b.Log.Warn("dev action", "dev", e.User().ID, "action", "bot-profile "+sub)
		f = b.changeProfile(ctx, e.Client(), e.GuildID(), sub, d)
	}
	return edit(e, b.botProfile(ctx, e.Client(), e.GuildID(), f))
}

// changeProfile makes the change a subcommand asks for and says how it went.
func (b *Bot) changeProfile(ctx context.Context, c *disgobot.Client, guild *snowflake.ID, sub string, d discord.SlashCommandInteractionData) *flash {
	refused := func(err error) *flash { return devFail("Discord refused it: %s", md(discordError(err), 300)) }
	switch sub {
	case "username":
		name := strings.TrimSpace(d.String("name"))
		if _, err := c.Rest.UpdateCurrentUser(discord.UserUpdate{Username: name}, rest.WithCtx(ctx)); err != nil {
			return refused(err)
		}
		return devOK("Renamed to **%s**.", md(name, 32))

	case "avatar", "banner":
		icon, f := b.iconOption(ctx, d, "image")
		if f != nil {
			return f
		}
		update := discord.UserUpdate{Avatar: icon}
		if sub == "banner" {
			update = discord.UserUpdate{Banner: icon}
		}
		if _, err := c.Rest.UpdateCurrentUser(update, rest.WithCtx(ctx)); err != nil {
			return refused(err)
		}
		if icon.Value == nil {
			return devOK("The %s is removed.", sub)
		}
		return devOK("The %s is changed.", sub)

	case "about":
		text, reset := strings.TrimSpace(d.String("text")), d.Bool("reset")
		if text == "" && !reset {
			return devFail("Give a text, or reset to empty it.")
		}
		if reset {
			text = ""
		}
		if _, err := c.Rest.UpdateCurrentApplication(discord.ApplicationUpdate{Description: &text}, rest.WithCtx(ctx)); err != nil {
			return refused(err)
		}
		if text == "" {
			return devOK("The about me is empty.")
		}
		return devOK("The about me is changed.")

	case "presence":
		p := presence{Status: d.String("status"), Activity: d.String("activity"), Text: strings.TrimSpace(d.String("text"))}
		if p.Activity == "none" {
			p.Activity, p.Text = "", ""
		}
		switch {
		case !slices.Contains(statuses, p.Status):
			return devFail("Unknown status.")
		case p.Activity != "" && !slices.Contains(activities, p.Activity):
			return devFail("Unknown activity.")
		case p.Activity != "" && p.Text == "":
			return devFail("An activity needs a text.")
		case p.Activity == "" && p.Text != "":
			return devFail("Pick an activity for the text.")
		}
		if err := b.setPresence(ctx, c, p); err != nil {
			return devFail("Stored, but not every shard took it: %s. They get it when they next connect.", md(err.Error(), 200))
		}
		return devOK("Presence is now %s on every shard; other processes follow within a minute.", md(p.String(), 160))

	case "server":
		if guild == nil {
			return devFail("Run it in the server whose profile to change.")
		}
		update, f := b.memberUpdate(ctx, d)
		if f != nil {
			return f
		}
		if _, err := c.Rest.UpdateCurrentMember(*guild, update, rest.WithCtx(ctx)); err != nil {
			return refused(err)
		}
		if d.Bool("reset") {
			return devOK("The profile in this server is back to the global one.")
		}
		return devOK("The profile in this server is changed.")
	}
	return devFail("Unknown change.")
}

// iconOption reads an image option for an avatar or banner: the image, or null with reset.
func (b *Bot) iconOption(ctx context.Context, d discord.SlashCommandInteractionData, name string) (omit.Omit[*discord.Icon], *flash) {
	attachment, attached := d.OptAttachment(name)
	switch {
	case d.Bool("reset") && attached:
		return omit.Omit[*discord.Icon]{}, devFail("Attach an image or reset, not both.")
	case d.Bool("reset"):
		return omit.NewNilPtr[discord.Icon](), nil
	case !attached:
		return omit.Omit[*discord.Icon]{}, devFail("Attach an image, or reset to remove it.")
	}
	icon, err := fetchIcon(ctx, attachment)
	if err != nil {
		return omit.Omit[*discord.Icon]{}, devFail("%s", md(err.Error(), 200))
	}
	return omit.New(icon), nil
}

// memberUpdate is the change of /bot-profile server: what was given, or everything cleared.
func (b *Bot) memberUpdate(ctx context.Context, d discord.SlashCommandInteractionData) (discord.CurrentMemberUpdate, *flash) {
	var u discord.CurrentMemberUpdate
	nick, hasNick := d.OptString("nick")
	bio, hasBio := d.OptString("bio")
	avatar, hasAvatar := d.OptAttachment("avatar")
	banner, hasBanner := d.OptAttachment("banner")
	if d.Bool("reset") {
		if hasNick || hasBio || hasAvatar || hasBanner {
			return u, devFail("Reset clears everything: give nothing else with it.")
		}
		empty := ""
		return discord.CurrentMemberUpdate{Nick: &empty, Bio: &empty, Avatar: omit.NewNilPtr[discord.Icon](), Banner: omit.NewNilPtr[discord.Icon]()}, nil
	}
	if !hasNick && !hasBio && !hasAvatar && !hasBanner {
		return u, devFail("Give a nick, avatar, banner or bio, or reset.")
	}
	if hasNick {
		nick = strings.TrimSpace(nick)
		u.Nick = &nick
	}
	if hasBio {
		bio = strings.TrimSpace(bio)
		u.Bio = &bio
	}
	for _, img := range []struct {
		ok   bool
		a    discord.Attachment
		dest *omit.Omit[*discord.Icon]
	}{{hasAvatar, avatar, &u.Avatar}, {hasBanner, banner, &u.Banner}} {
		if !img.ok {
			continue
		}
		icon, err := fetchIcon(ctx, img.a)
		if err != nil {
			return u, devFail("%s", md(err.Error(), 200))
		}
		*img.dest = omit.New(icon)
	}
	return u, nil
}

// Attachments are fetched from Discord's own servers only, so an option cannot make ahorn fetch
// any address it is given.
var (
	iconHosts  = []string{"cdn.discordapp.com", "media.discordapp.net"}
	iconClient = &http.Client{Timeout: 20 * time.Second}
)

// fetchIcon downloads an attached image as an icon Discord takes.
func fetchIcon(ctx context.Context, a discord.Attachment) (*discord.Icon, error) {
	if a.Size > maxIconBytes {
		return nil, errors.New("the image is larger than 10 MB")
	}
	u, err := url.Parse(a.URL)
	if err != nil || u.Scheme != "https" || !slices.Contains(iconHosts, u.Hostname()) {
		return nil, errors.New("the image is not a Discord attachment")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := iconClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the image could not be downloaded: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the image could not be downloaded: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxIconBytes+1))
	if err != nil {
		return nil, fmt.Errorf("the image could not be downloaded: %w", err)
	}
	if len(data) > maxIconBytes {
		return nil, errors.New("the image is larger than 10 MB")
	}
	t := iconType(data)
	if t == "" {
		return nil, errors.New("the file is not a PNG, JPEG, GIF, WebP or AVIF image")
	}
	return discord.NewIconRaw(t, data), nil
}

// iconType is the kind of image data is, from its first bytes; empty for one Discord does not take.
func iconType(data []byte) discord.IconType {
	if sniffed := http.DetectContentType(data); slices.Contains(discord.IconTypes, discord.IconType(sniffed)) {
		return discord.IconType(sniffed)
	}
	if len(data) >= 12 && (string(data[4:12]) == "ftypavif" || string(data[4:12]) == "ftypavis") {
		return discord.IconTypeAVIF
	}
	return ""
}

// discordError is what Discord said about a refused change, without the request around it.
func discordError(err error) string {
	var re *rest.Error
	if errors.As(err, &re) && re.Message != "" {
		if len(re.Errors) > 0 {
			return re.Message + ": " + string(re.Errors)
		}
		return re.Message
	}
	return err.Error()
}

// The profile as it is.

type botProfile struct {
	Flash           *flash
	Name, ID        string
	Avatar, Banner  string // addresses; Banner empty without one
	About           string
	Presence        presence
	InGuild         bool
	Member          bool // the bot is in this server
	Nick            string
	OwnAvatar       bool // in this server
	OwnBanner       bool
	ProfileFailures []string
}

func (b *Bot) botProfile(ctx context.Context, c *disgobot.Client, guild *snowflake.ID, f *flash) view {
	p := botProfile{Flash: f, InGuild: guild != nil}
	if user, err := c.Rest.GetCurrentUser("", rest.WithCtx(ctx)); err == nil {
		p.Name, p.ID = user.Username, user.ID.String()
		p.Avatar = user.EffectiveAvatarURL(discord.WithSize(256))
		if banner := user.BannerURL(discord.WithSize(1024)); banner != nil {
			p.Banner = *banner
		}
	} else {
		p.ProfileFailures = append(p.ProfileFailures, "user: "+discordError(err))
	}
	if app, err := c.Rest.GetCurrentApplication(rest.WithCtx(ctx)); err == nil {
		p.About = app.Description
	} else {
		p.ProfileFailures = append(p.ProfileFailures, "about me: "+discordError(err))
	}
	if pr, err := b.storedPresence(ctx); err == nil {
		p.Presence = pr
	}
	if guild != nil {
		if m, err := c.Rest.GetMember(*guild, c.ID(), rest.WithCtx(ctx)); err == nil {
			p.Member = true
			if m.Nick != nil {
				p.Nick = *m.Nick
			}
			p.OwnAvatar, p.OwnBanner = m.Avatar != nil, m.Banner != nil
		}
	}
	return renderBotProfile(p)
}

func renderBotProfile(p botProfile) view {
	head := []string{"-# 🪪 Bot profile", "## " + md(cmpOr(p.Name, "ahorn"), 32), "-# `" + cmpOr(p.ID, "?") + "`"}
	var parts []discord.ContainerSubComponent
	if p.Avatar != "" {
		subs := make([]discord.SectionSubComponent, len(head))
		for i, t := range head {
			subs[i] = discord.NewTextDisplay(t)
		}
		parts = append(parts, discord.NewSection(subs...).WithAccessory(discord.NewThumbnail(p.Avatar).WithDescription("The bot's avatar")))
	} else {
		parts = append(parts, discord.NewTextDisplay(strings.Join(head, "\n")))
	}
	if p.Flash != nil {
		parts = append(parts, discord.NewTextDisplay(p.Flash.line()))
	}

	about := "-# empty"
	if strings.TrimSpace(p.About) != "" {
		about = quote(p.About)
	}
	status := "-# never set: Discord's default, online with no activity"
	if p.Presence != (presence{}) {
		status = md(p.Presence.String(), 200)
	}
	parts = append(parts, discord.NewSmallSeparator(),
		discord.NewTextDisplay("**About me**\n"+about),
		discord.NewTextDisplay("**Presence**\n"+status))

	if p.InGuild {
		here := "-# ahorn is not a member here, only installed by users: it has no profile in this server"
		if p.Member {
			nick := "none"
			if p.Nick != "" {
				nick = "**" + md(p.Nick, 32) + "**"
			}
			here = fmt.Sprintf("nickname %s · avatar %s · banner %s", nick, ownOrGlobal(p.OwnAvatar), ownOrGlobal(p.OwnBanner))
		}
		parts = append(parts, discord.NewSmallSeparator(), discord.NewTextDisplay("**In this server**\n"+here))
	}
	if p.Banner != "" {
		parts = append(parts, discord.NewMediaGallery(discord.MediaGalleryItem{Media: discord.UnfurledMediaItem{URL: p.Banner}, Description: "The bot's banner"}))
	}
	if len(p.ProfileFailures) > 0 {
		parts = append(parts, discord.NewTextDisplay("-# Discord did not answer for "+md(strings.Join(p.ProfileFailures, "; "), 300)))
	}
	parts = append(parts, discord.NewTextDisplay("-# Change it with `/bot-profile username`, `avatar`, `banner`, `about`, `presence` or `server`."))
	accent := colorBrand
	if p.Flash != nil && !p.Flash.ok {
		accent = colorWarn
	}
	return card(accent, parts...)
}

func ownOrGlobal(own bool) string {
	if own {
		return "its own"
	}
	return "the global one"
}

// quote is text as a block quote, escaped, its lines kept.
func quote(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i, l := range lines {
		lines[i] = "> " + md(l, maxAbout)
	}
	return strings.Join(lines, "\n")
}
