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

// /bot-profile lets a server's managers change ahorn's profile in their server: its nickname,
// avatar, banner and bio there. Discord offers it to members with Manage Server only (admins can
// change that in the server's settings), and ahorn checks again; the server's audit log names who
// made each change. The bot's presence is the developers', in /dev.

const (
	maxIconBytes = 10 << 20 // Discord's limit for avatars and banners
	maxMemberBio = 190
)

func botProfileCommand() discord.SlashCommandCreate {
	return discord.SlashCommandCreate{
		Name:        "bot-profile",
		Description: "ahorn's nickname, avatar, banner and bio in this server; nothing given shows them",
		Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionString{Name: "nick", Description: "Its nickname here", MaxLength: ptr(32)},
			discord.ApplicationCommandOptionAttachment{Name: "avatar", Description: "Its avatar here: PNG, JPEG, GIF, WebP or AVIF, up to 10 MB"},
			discord.ApplicationCommandOptionAttachment{Name: "banner", Description: "Its profile banner here, same formats"},
			discord.ApplicationCommandOptionString{Name: "bio", Description: "Its about me here", MaxLength: ptr(maxMemberBio)},
			discord.ApplicationCommandOptionBool{Name: "reset", Description: "Go back to the global profile: clears everything set here"},
		},
		DefaultMemberPermissions: omit.NewPtr(discord.PermissionManageGuild),
		// Only where ahorn is a member: a user install has no profile in a server.
		IntegrationTypes: []discord.ApplicationIntegrationType{discord.ApplicationIntegrationTypeGuildInstall},
		Contexts:         inServers,
	}
}

// canManage reports whether the member may change the server's settings.
func canManage(m *discord.ResolvedMember) bool {
	return m != nil && (m.Permissions.Has(discord.PermissionManageGuild) || m.Permissions.Has(discord.PermissionAdministrator))
}

func (b *Bot) onBotProfile(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guild := e.GuildID()
	if guild == nil {
		return notInServer(e)
	}
	if !canManage(e.Member()) {
		return e.CreateMessage(notice(colorMuted, "Manage Server needed", "Only members who can manage this server change ahorn's profile here.", "").create(true))
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(e.Ctx, 30*time.Second)
	defer cancel()
	var f *flash
	if len(d.Options) > 0 { // nothing given: show the profile
		f = b.changeBotProfile(ctx, e.Client(), *guild, e.User(), d)
	}
	return edit(e, b.botProfile(ctx, e.Client(), *guild, f))
}

// changeBotProfile makes the change and says how it went.
func (b *Bot) changeBotProfile(ctx context.Context, c *disgobot.Client, guild snowflake.ID, by discord.User, d discord.SlashCommandInteractionData) *flash {
	update, f := b.memberUpdate(ctx, d)
	if f != nil {
		return f
	}
	reason := rest.WithReason(fmt.Sprintf("/bot-profile by %s (%s)", by.Username, by.ID))
	if _, err := c.Rest.UpdateCurrentMember(guild, update, rest.WithCtx(ctx), reason); err != nil {
		hint := ""
		if update.Nick != nil {
			hint = " A nickname needs ahorn to have the Change Nickname permission here."
		}
		return devFail("Discord refused it: %s.%s", md(discordError(err), 300), hint)
	}
	b.Log.Info("bot profile changed", "guild", guild, "by", by.ID, "reset", d.Bool("reset"))
	if d.Bool("reset") {
		return devOK("ahorn uses its global profile here again.")
	}
	return devOK("Changed. It can take a moment to show everywhere.")
}

// memberUpdate is the change asked for: what was given, or everything cleared with reset.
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

type botProfileView struct {
	Flash          *flash
	Scope          string
	Member         bool
	Name, Nick     string
	Avatar, Banner string // what shows here: its own, else the global one
	OwnAvatar      bool
	OwnBanner      bool
}

func (b *Bot) botProfile(ctx context.Context, c *disgobot.Client, guild snowflake.ID, f *flash) view {
	p := botProfileView{Flash: f, Scope: b.guildName(ctx, c.Rest, guild)}
	if m, err := c.Rest.GetMember(guild, c.ID(), rest.WithCtx(ctx)); err == nil {
		p.Member, p.Name = true, m.User.Username
		if m.Nick != nil {
			p.Nick = *m.Nick
		}
		p.OwnAvatar, p.OwnBanner = m.Avatar != nil, m.Banner != nil
		p.Avatar = m.EffectiveAvatarURL(discord.WithSize(256))
		p.Banner = m.EffectiveBannerURL(discord.WithSize(1024))
	}
	return renderBotProfile(p)
}

func renderBotProfile(p botProfileView) view {
	accent := colorBrand
	if p.Flash != nil && !p.Flash.ok {
		accent = colorWarn
	}
	if !p.Member {
		text := "### ahorn is not a member here\nIt was only installed by users in this server, so it has no profile to change. Add it to the server to give it one."
		if p.Flash != nil {
			text = p.Flash.line() + "\n" + text
		}
		return card(colorMuted, discord.NewTextDisplay(text))
	}
	nick := "none"
	if p.Nick != "" {
		nick = "**" + md(p.Nick, 32) + "**"
	}
	head := []string{
		"-# 🪪 ahorn in " + md(p.Scope, 60),
		"## " + md(cmpOr(p.Nick, p.Name), 32),
		fmt.Sprintf("-# nickname %s · avatar %s · banner %s", nick, ownOrGlobal(p.OwnAvatar), ownOrGlobal(p.OwnBanner)),
	}
	var parts []discord.ContainerSubComponent
	if p.Avatar != "" {
		subs := make([]discord.SectionSubComponent, len(head))
		for i, t := range head {
			subs[i] = discord.NewTextDisplay(t)
		}
		parts = append(parts, discord.NewSection(subs...).WithAccessory(discord.NewThumbnail(p.Avatar).WithDescription("ahorn's avatar in this server")))
	} else {
		parts = append(parts, discord.NewTextDisplay(strings.Join(head, "\n")))
	}
	if p.Flash != nil {
		parts = append(parts, discord.NewTextDisplay(p.Flash.line()))
	}
	if p.Banner != "" {
		parts = append(parts, discord.NewMediaGallery(discord.MediaGalleryItem{Media: discord.UnfurledMediaItem{URL: p.Banner}, Description: "ahorn's banner in this server"}))
	}
	parts = append(parts, discord.NewSmallSeparator(),
		discord.NewTextDisplay("-# Change it with `/bot-profile` and a `nick`, `avatar`, `banner` or `bio`, or `reset` for the global profile. The server's audit log names who changed it."))
	return card(accent, parts...)
}

func ownOrGlobal(own bool) string {
	if own {
		return "its own"
	}
	return "the global one"
}
