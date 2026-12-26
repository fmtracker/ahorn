package bot

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/handler"
)

// profileData is the data of /bot-profile with options given as JSON; attachment 5 is an image
// on Discord's servers.
func profileData(t *testing.T, options string) discord.SlashCommandInteractionData {
	t.Helper()
	raw := interactionJSON("42", "2", fmt.Sprintf(`{"id":"9","name":"bot-profile","type":1,"options":%s,
		"resolved":{"attachments":{"5":{"id":"5","filename":"a.png","size":100,"url":"https://cdn.discordapp.com/attachments/1/5/a.png","proxy_url":"https://media.discordapp.net/attachments/1/5/a.png"}}}}`, options))
	i, err := discord.UnmarshalInteraction([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return i.(discord.ApplicationCommandInteraction).Data.(discord.SlashCommandInteractionData)
}

func TestBotProfileCommand(t *testing.T) {
	cmd := botProfileCommand()
	if p := cmd.DefaultMemberPermissions.Value; p == nil || *p != discord.PermissionManageGuild {
		t.Errorf("default permissions = %v, want Manage Server", p)
	}
	if len(cmd.IntegrationTypes) != 1 || cmd.IntegrationTypes[0] != discord.ApplicationIntegrationTypeGuildInstall {
		t.Errorf("integration types = %v, want server installs only", cmd.IntegrationTypes)
	}
	if len(cmd.Contexts) != 1 || cmd.Contexts[0] != discord.InteractionContextTypeGuild {
		t.Errorf("contexts = %v, want servers only", cmd.Contexts)
	}
	// One command for everyone, the same with developers or without.
	for _, dev := range []bool{false, true} {
		n := 0
		for _, c := range Commands(dev) {
			switch c.(discord.SlashCommandCreate).Name {
			case "bot-profile":
				n++
			case "server-profile":
				t.Error("/server-profile is still registered")
			}
		}
		if n != 1 {
			t.Errorf("dev %v: /bot-profile registered %d times", dev, n)
		}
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

// guildCommand is a /bot-profile interaction in server 100 by user 7 with the given permissions.
func guildCommand(perms discord.Permissions, options string) string {
	return fmt.Sprintf(`{"id":"1","application_id":"2","type":2,"token":"t","version":1,"channel_id":"6","guild_id":"100","app_permissions":"0",
		"member":{"user":{"id":"7","username":"u","discriminator":"0"},"roles":[],"joined_at":"2026-01-01T00:00:00Z","permissions":"%d","deaf":false,"mute":false,"flags":0},
		"data":{"id":"9","name":"bot-profile","type":1,"options":%s},"locale":"en-US","entitlements":[],"authorizing_integration_owners":{}}`, perms, options)
}

func TestBotProfileNeedsManageServer(t *testing.T) {
	b, _ := devBot(t)
	r := handler.New()
	b.Register(r)
	// Discord offers the command to managers only, but admins can widen that: ahorn checks itself.
	got := rendered(t, dispatch(t, r, guildCommand(discord.PermissionSendMessages, `[{"name":"nick","type":3,"value":"hacked"}]`)))
	if !strings.Contains(got, "Manage Server needed") || !strings.Contains(got, `"flags":32832`) {
		t.Fatalf("a member without Manage Server got %s", got)
	}
}

func TestBotProfileChangesAreChecked(t *testing.T) {
	ctx := context.Background()
	b, _ := devBot(t)
	by := discord.User{ID: 7, Username: "u"}
	for _, c := range []struct{ options, want string }{
		{`[{"name":"nick","type":3,"value":"x"},{"name":"reset","type":5,"value":true}]`, "Reset clears everything"},
		{`[{"name":"reset","type":5,"value":false}]`, "Give a nick, avatar, banner or bio"},
	} {
		// Refused before Discord is asked: no client needed.
		if f := b.changeBotProfile(ctx, nil, 100, by, profileData(t, c.options)); f.ok || !strings.Contains(f.text, c.want) {
			t.Errorf("%s: %+v", c.options, f)
		}
	}
	u, f := b.memberUpdate(ctx, profileData(t, `[{"name":"reset","type":5,"value":true}]`))
	if f != nil || *u.Nick != "" || *u.Bio != "" || u.Avatar.Value != nil || u.Avatar.IsZero() || u.Banner.IsZero() {
		t.Errorf("reset = %+v, %v", u, f)
	}
	u, f = b.memberUpdate(ctx, profileData(t, `[{"name":"nick","type":3,"value":" ahorn bot "},{"name":"bio","type":3,"value":"hi"}]`))
	if f != nil || *u.Nick != "ahorn bot" || *u.Bio != "hi" || !u.Avatar.IsZero() || !u.Banner.IsZero() {
		t.Errorf("nick and bio = %+v, %v; images must be left alone", u, f)
	}
}

func TestRenderBotProfile(t *testing.T) {
	v := renderBotProfile(botProfileView{Flash: devOK("Changed."), Scope: "Drain Gang", Member: true, Name: "ahorn", Nick: "fm",
		Avatar: "https://cdn.discordapp.com/guilds/1/users/2/avatars/a.png", Banner: "https://cdn.discordapp.com/banners/2/b.png", OwnAvatar: true})
	checkLimits(t, "bot profile", v)
	contains(t, "bot profile", v, "ahorn in Drain Gang", "## fm", "nickname **fm** · avatar its own · banner the global one", "✅ Changed.", "banners/2/b.png", "`/bot-profile`")

	plain := renderBotProfile(botProfileView{Scope: "x", Member: true, Name: "ahorn"})
	checkLimits(t, "plain bot profile", plain)
	contains(t, "plain bot profile", plain, "## ahorn", "nickname none")

	absent := renderBotProfile(botProfileView{Flash: devFail("Discord refused it."), Scope: "x"})
	checkLimits(t, "not a member", absent)
	contains(t, "not a member", absent, "not a member here", "⚠️ Discord refused it.")
}

func TestDevPresence(t *testing.T) {
	ctx := context.Background()
	b, _ := devBot(t)
	page := b.devView(ctx, nil, "presence", "-", nil)
	checkLimits(t, "presence page", page)
	contains(t, "presence page", page, "Never set", `"/dev/status"`, `"/dev/activity"`, `"/dev/do/clear-activity/-","disabled":true`)

	// The status keeps the activity, the activity keeps the status; no client, so only stored.
	if f := b.changePresence(ctx, nil, func(p *presence) { p.Activity, p.Text = "listening", "your scrobbles" }); !f.ok {
		t.Fatal(f.text)
	}
	if f := b.changePresence(ctx, nil, func(p *presence) { p.Status = "dnd" }); !f.ok {
		t.Fatal(f.text)
	}
	if p, _ := b.storedPresence(ctx); p != (presence{Status: "dnd", Activity: "listening", Text: "your scrobbles"}) {
		t.Fatalf("stored %+v", p)
	}
	contains(t, "presence page", b.devView(ctx, nil, "presence", "-", nil), "⛔ do not disturb · Listening to your scrobbles", `"value":"dnd","emoji":{"name":"⛔"},"default":true`)
	if _, _, f := b.devAct(ctx, nil, "clear-activity", "-"); !f.ok {
		t.Fatal(f.text)
	}
	if p, _ := b.storedPresence(ctx); p != (presence{Status: "dnd"}) {
		t.Fatalf("after clearing: %+v", p)
	}

	// The activity form, through the router, for a developer.
	r := handler.New()
	b.Register(r)
	got := rendered(t, dispatch(t, r, interactionJSON("42", "3", clicked("/dev/activity"))))
	for _, want := range []string{`"custom_id":"/dev/m/activity"`, `"custom_id":"activity"`, `"custom_id":"text"`, `"value":"listening","default":true`} {
		if !strings.Contains(got, want) {
			t.Errorf("activity form missing %s in %s", want, got)
		}
	}
}

func TestPresence(t *testing.T) {
	apply := func(p presence) gateway.MessageDataPresenceUpdate {
		var u gateway.MessageDataPresenceUpdate
		for _, opt := range p.opts() {
			opt(&u)
		}
		return u
	}
	u := apply(presence{Status: "dnd", Activity: "listening", Text: "your scrobbles"})
	if u.Status != discord.OnlineStatusDND || len(u.Activities) != 1 || u.Activities[0].Type != discord.ActivityTypeListening || u.Activities[0].Name != "your scrobbles" {
		t.Fatalf("presence = %+v", u)
	}
	// No activity is an empty list, which clears one; null would be refused.
	if u := apply(presence{Status: "idle"}); u.Activities == nil || len(u.Activities) != 0 || u.Status != discord.OnlineStatusIdle {
		t.Fatalf("no activity = %+v", u)
	}
	if u := apply(presence{Activity: "custom", Text: "hi"}); u.Status != discord.OnlineStatusOnline || *u.Activities[0].State != "hi" {
		t.Fatalf("custom = %+v", u)
	}
	for p, want := range map[presence]string{
		{Status: "online", Activity: "listening", Text: "music"}: "🟢 online · Listening to music",
		{Status: "dnd"}: "⛔ do not disturb",
		{Status: "idle", Activity: "playing", Text: "chess"}:        "🌙 idle · Playing chess",
		{Status: "invisible", Activity: "competing", Text: "a cup"}: "⚫ invisible · Competing in a cup",
	} {
		if got := p.String(); got != want {
			t.Errorf("%+v = %q, want %q", p, got, want)
		}
	}
}

func TestFetchIcon(t *testing.T) {
	ctx := context.Background()
	var pngData bytes.Buffer
	_ = png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 4, 4)))
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.png":
			_, _ = w.Write(pngData.Bytes())
		case "/a.txt":
			_, _ = w.Write([]byte("just text"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host, _ := url.Parse(srv.URL)
	oldHosts, oldClient := iconHosts, iconClient
	iconHosts, iconClient = append(oldHosts, host.Hostname()), srv.Client()
	defer func() { iconHosts, iconClient = oldHosts, oldClient }()

	icon, err := fetchIcon(ctx, discord.Attachment{URL: srv.URL + "/a.png", Size: pngData.Len()})
	if err != nil || icon.Type != discord.IconTypePNG {
		t.Fatalf("png = %+v, %v", icon, err)
	}
	for _, c := range []struct {
		a    discord.Attachment
		want string
	}{
		{discord.Attachment{URL: srv.URL + "/a.txt"}, "not a PNG"},
		{discord.Attachment{URL: srv.URL + "/missing"}, "HTTP 404"},
		{discord.Attachment{URL: "https://evil.example/a.png"}, "not a Discord attachment"},
		{discord.Attachment{URL: "http://cdn.discordapp.com/a.png"}, "not a Discord attachment"},
		{discord.Attachment{URL: srv.URL + "/a.png", Size: maxIconBytes + 1}, "larger than 10 MB"},
	} {
		if _, err := fetchIcon(ctx, c.a); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.a.URL, err, c.want)
		}
	}
	avif := append([]byte{0, 0, 0, 0x1c}, []byte("ftypavif")...)
	if got := iconType(append(avif, make([]byte, 20)...)); got != discord.IconTypeAVIF {
		t.Errorf("avif = %q", got)
	}
}
