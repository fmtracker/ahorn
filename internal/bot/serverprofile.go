package bot

import (
	"context"
	"fmt"
	"time"

	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"
)

// /server-profile lets a server's managers change ahorn's profile in their server: its nickname,
// avatar, banner and bio there. Discord offers it to members with Manage Server only (admins can
// change that in the server's settings), and ahorn checks again; the server's audit log names who
// made each change.

func serverProfileCommand() discord.SlashCommandCreate {
	return discord.SlashCommandCreate{
		Name:        "server-profile",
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

func (b *Bot) onServerProfile(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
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
		f = b.changeServerProfile(ctx, e.Client(), *guild, e.User(), d)
	}
	return edit(e, b.serverProfile(ctx, e.Client(), *guild, f))
}

// changeServerProfile makes the change and says how it went.
func (b *Bot) changeServerProfile(ctx context.Context, c *disgobot.Client, guild snowflake.ID, by discord.User, d discord.SlashCommandInteractionData) *flash {
	update, f := b.memberUpdate(ctx, d)
	if f != nil {
		return f
	}
	reason := rest.WithReason(fmt.Sprintf("/server-profile by %s (%s)", by.Username, by.ID))
	if _, err := c.Rest.UpdateCurrentMember(guild, update, rest.WithCtx(ctx), reason); err != nil {
		hint := ""
		if update.Nick != nil {
			hint = " A nickname needs ahorn to have the Change Nickname permission here."
		}
		return devFail("Discord refused it: %s.%s", md(discordError(err), 300), hint)
	}
	b.Log.Info("server profile changed", "guild", guild, "by", by.ID, "reset", d.Bool("reset"))
	if d.Bool("reset") {
		return devOK("ahorn uses its global profile here again.")
	}
	return devOK("Changed. It can take a moment to show everywhere.")
}

type serverProfileView struct {
	Flash          *flash
	Scope          string
	Member         bool
	Name, Nick     string
	Avatar, Banner string // what shows here: its own, else the global one
	OwnAvatar      bool
	OwnBanner      bool
}

func (b *Bot) serverProfile(ctx context.Context, c *disgobot.Client, guild snowflake.ID, f *flash) view {
	p := serverProfileView{Flash: f, Scope: b.guildName(ctx, c.Rest, guild)}
	if m, err := c.Rest.GetMember(guild, c.ID(), rest.WithCtx(ctx)); err == nil {
		p.Member, p.Name = true, m.User.Username
		if m.Nick != nil {
			p.Nick = *m.Nick
		}
		p.OwnAvatar, p.OwnBanner = m.Avatar != nil, m.Banner != nil
		p.Avatar = m.EffectiveAvatarURL(discord.WithSize(256))
		p.Banner = m.EffectiveBannerURL(discord.WithSize(1024))
	}
	return renderServerProfile(p)
}

func renderServerProfile(p serverProfileView) view {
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
		parts = append(parts, discord.NewTextDisplay(head[0]+"\n"+head[1]+"\n"+head[2]))
	}
	if p.Flash != nil {
		parts = append(parts, discord.NewTextDisplay(p.Flash.line()))
	}
	if p.Banner != "" {
		parts = append(parts, discord.NewMediaGallery(discord.MediaGalleryItem{Media: discord.UnfurledMediaItem{URL: p.Banner}, Description: "ahorn's banner in this server"}))
	}
	parts = append(parts, discord.NewSmallSeparator(),
		discord.NewTextDisplay("-# Change it with `/server-profile` and a `nick`, `avatar`, `banner` or `bio`, or `reset` for the global profile. The server's audit log names who changed it."))
	return card(accent, parts...)
}
