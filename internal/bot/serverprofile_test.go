package bot

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
)

func TestServerProfileCommand(t *testing.T) {
	cmd := serverProfileCommand()
	if p := cmd.DefaultMemberPermissions.Value; p == nil || *p != discord.PermissionManageGuild {
		t.Errorf("default permissions = %v, want Manage Server", p)
	}
	if len(cmd.IntegrationTypes) != 1 || cmd.IntegrationTypes[0] != discord.ApplicationIntegrationTypeGuildInstall {
		t.Errorf("integration types = %v, want server installs only", cmd.IntegrationTypes)
	}
	if len(cmd.Contexts) != 1 || cmd.Contexts[0] != discord.InteractionContextTypeGuild {
		t.Errorf("contexts = %v, want servers only", cmd.Contexts)
	}
	found := false
	for _, c := range Commands(false) {
		found = found || c.(discord.SlashCommandCreate).Name == "server-profile"
	}
	if !found {
		t.Error("/server-profile is not registered without developers")
	}

	for perms, want := range map[discord.Permissions]bool{
		0:                                 false,
		discord.PermissionSendMessages:    false,
		discord.PermissionManageGuild:     true,
		discord.PermissionAdministrator:   true,
		discord.PermissionManageGuild | 1: true,
	} {
		if got := canManage(&discord.ResolvedMember{Permissions: perms}); got != want {
			t.Errorf("canManage(%d) = %v", perms, got)
		}
	}
	if canManage(nil) {
		t.Error("no member can manage")
	}
}

// guildCommand is a /server-profile interaction in server 100 by user 7 with the given permissions.
func guildCommand(perms discord.Permissions, options string) string {
	return fmt.Sprintf(`{"id":"1","application_id":"2","type":2,"token":"t","version":1,"channel_id":"6","guild_id":"100","app_permissions":"0",
		"member":{"user":{"id":"7","username":"u","discriminator":"0"},"roles":[],"joined_at":"2026-01-01T00:00:00Z","permissions":"%d","deaf":false,"mute":false,"flags":0},
		"data":{"id":"9","name":"server-profile","type":1,"options":%s},"locale":"en-US","entitlements":[],"authorizing_integration_owners":{}}`, perms, options)
}

func TestServerProfileNeedsManageServer(t *testing.T) {
	b, _ := devBot(t)
	r := handler.New()
	b.Register(r)
	// Discord offers the command to managers only, but admins can widen that: ahorn checks itself.
	got := rendered(t, dispatch(t, r, guildCommand(discord.PermissionSendMessages, `[{"name":"nick","type":3,"value":"hacked"}]`)))
	if !strings.Contains(got, "Manage Server needed") || !strings.Contains(got, `"flags":32832`) {
		t.Fatalf("a member without Manage Server got %s", got)
	}
}

func TestServerProfileChangesAreChecked(t *testing.T) {
	ctx := context.Background()
	b, _ := devBot(t)
	by := discord.User{ID: 7, Username: "u"}
	for _, c := range []struct{ options, want string }{
		{`[{"name":"nick","type":3,"value":"x"},{"name":"reset","type":5,"value":true}]`, "Reset clears everything"},
		{`[{"name":"reset","type":5,"value":false}]`, "Give a nick, avatar, banner or bio"},
	} {
		// Refused before Discord is asked: no client needed.
		if f := b.changeServerProfile(ctx, nil, 100, by, slash(t, "server", c.options)); f.ok || !strings.Contains(f.text, c.want) {
			t.Errorf("%s: %+v", c.options, f)
		}
	}
}

func TestRenderServerProfile(t *testing.T) {
	v := renderServerProfile(serverProfileView{Flash: devOK("Changed."), Scope: "Drain Gang", Member: true, Name: "ahorn", Nick: "fm",
		Avatar: "https://cdn.discordapp.com/guilds/1/users/2/avatars/a.png", Banner: "https://cdn.discordapp.com/banners/2/b.png", OwnAvatar: true})
	checkLimits(t, "server profile", v)
	contains(t, "server profile", v, "ahorn in Drain Gang", "## fm", "nickname **fm** · avatar its own · banner the global one", "✅ Changed.", "banners/2/b.png")

	plain := renderServerProfile(serverProfileView{Scope: "x", Member: true, Name: "ahorn"})
	checkLimits(t, "plain server profile", plain)
	contains(t, "plain server profile", plain, "## ahorn", "nickname none")

	absent := renderServerProfile(serverProfileView{Flash: devFail("Discord refused it."), Scope: "x"})
	checkLimits(t, "not a member", absent)
	contains(t, "not a member", absent, "not a member here", "⚠️ Discord refused it.")
}
