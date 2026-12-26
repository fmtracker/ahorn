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

// slash is the data of a /bot-profile subcommand with options given as JSON.
func slash(t *testing.T, sub, options string) discord.SlashCommandInteractionData {
	t.Helper()
	raw := interactionJSON("42", "2", fmt.Sprintf(`{"id":"9","name":"bot-profile","type":1,"options":[{"name":"%s","type":1,"options":%s}],
		"resolved":{"attachments":{"5":{"id":"5","filename":"a.png","size":100,"url":"https://cdn.discordapp.com/attachments/1/5/a.png","proxy_url":"https://media.discordapp.net/attachments/1/5/a.png"}}}}`, sub, options))
	i, err := discord.UnmarshalInteraction([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return i.(discord.ApplicationCommandInteraction).Data.(discord.SlashCommandInteractionData)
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

func TestPresenceIsStoredAndValidated(t *testing.T) {
	ctx := context.Background()
	b, _ := devBot(t)
	if p, err := b.storedPresence(ctx); err != nil || p != (presence{}) {
		t.Fatalf("before any change: %+v, %v", p, err)
	}
	for _, c := range []struct{ options, want string }{
		{`[{"name":"status","type":3,"value":"online"},{"name":"activity","type":3,"value":"playing"}]`, "needs a text"},
		{`[{"name":"status","type":3,"value":"online"},{"name":"text","type":3,"value":"x"}]`, "Pick an activity"},
		{`[{"name":"status","type":3,"value":"sleeping"}]`, "Unknown status"},
	} {
		if f := b.changeProfile(ctx, nil, nil, "presence", slash(t, "presence", c.options)); f.ok || !strings.Contains(f.text, c.want) {
			t.Errorf("%s: %+v", c.options, f)
		}
	}
	f := b.changeProfile(ctx, nil, nil, "presence", slash(t, "presence",
		`[{"name":"status","type":3,"value":"idle"},{"name":"activity","type":3,"value":"listening"},{"name":"text","type":3,"value":" your scrobbles "}]`))
	if !f.ok {
		t.Fatal(f.text)
	}
	want := presence{Status: "idle", Activity: "listening", Text: "your scrobbles"}
	if p, err := b.storedPresence(ctx); err != nil || p != want {
		t.Fatalf("stored %+v, %v", p, err)
	}
	// "none" clears the activity and its text.
	b.changeProfile(ctx, nil, nil, "presence", slash(t, "presence", `[{"name":"status","type":3,"value":"dnd"},{"name":"activity","type":3,"value":"none"}]`))
	if p, _ := b.storedPresence(ctx); p != (presence{Status: "dnd"}) {
		t.Fatalf("after none: %+v", p)
	}
	b.syncPresence(ctx) // no client yet: nothing to send to, and no panic
}

func TestProfileChangesAreChecked(t *testing.T) {
	ctx := context.Background()
	b, _ := devBot(t)
	if _, f := b.iconOption(ctx, slash(t, "avatar", `[]`), "image"); f == nil || f.ok {
		t.Error("an avatar without image or reset was accepted")
	}
	if _, f := b.iconOption(ctx, slash(t, "avatar", `[{"name":"image","type":11,"value":"5"},{"name":"reset","type":5,"value":true}]`), "image"); f == nil {
		t.Error("an image and reset together were accepted")
	}
	icon, f := b.iconOption(ctx, slash(t, "avatar", `[{"name":"reset","type":5,"value":true}]`), "image")
	if f != nil || icon.IsZero() || icon.Value != nil {
		t.Errorf("reset = %+v, %v; want an explicit null", icon, f)
	}

	if _, f := b.memberUpdate(ctx, slash(t, "server", `[]`)); f == nil {
		t.Error("a server change of nothing was accepted")
	}
	if _, f := b.memberUpdate(ctx, slash(t, "server", `[{"name":"nick","type":3,"value":"x"},{"name":"reset","type":5,"value":true}]`)); f == nil {
		t.Error("reset with a nick was accepted")
	}
	u, f := b.memberUpdate(ctx, slash(t, "server", `[{"name":"reset","type":5,"value":true}]`))
	if f != nil || *u.Nick != "" || *u.Bio != "" || u.Avatar.Value != nil || u.Avatar.IsZero() || u.Banner.IsZero() {
		t.Errorf("reset = %+v, %v", u, f)
	}
	u, f = b.memberUpdate(ctx, slash(t, "server", `[{"name":"nick","type":3,"value":" ahorn bot "},{"name":"bio","type":3,"value":"hi"}]`))
	if f != nil || *u.Nick != "ahorn bot" || *u.Bio != "hi" || !u.Avatar.IsZero() || !u.Banner.IsZero() {
		t.Errorf("nick and bio = %+v, %v; images must be left alone", u, f)
	}

	if f := b.changeProfile(ctx, nil, nil, "about", slash(t, "about", `[]`)); f.ok {
		t.Error("about without text or reset was accepted")
	}
	if f := b.changeProfile(ctx, nil, nil, "server", slash(t, "server", `[{"name":"nick","type":3,"value":"x"}]`)); f.ok || !strings.Contains(f.text, "server") {
		t.Errorf("a server change outside a server: %+v", f)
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

func TestRenderBotProfile(t *testing.T) {
	full := botProfile{Flash: devOK("Renamed."), Name: "ahorn", ID: "123", Avatar: "https://cdn.discordapp.com/avatars/1/a.png",
		Banner: "https://cdn.discordapp.com/banners/1/b.png", About: "line one\n**line two** <@1>", Presence: presence{Status: "idle", Activity: "listening", Text: "scrobbles"},
		InGuild: true, Member: true, Nick: "fm", OwnAvatar: true}
	v := renderBotProfile(full)
	checkLimits(t, "bot profile", v)
	contains(t, "bot profile", v, "## ahorn", "✅ Renamed.", `> line one\n> \\*\\*line two\\*\\* \\<@1\\>`, "🌙 idle · Listening to scrobbles",
		"nickname **fm** · avatar its own · banner the global one", "https://cdn.discordapp.com/banners/1/b.png")
	bare := renderBotProfile(botProfile{Name: "ahorn", InGuild: true})
	checkLimits(t, "bare bot profile", bare)
	contains(t, "bare bot profile", bare, "-# empty", "never set", "not a member here")
}

func TestBotProfileIsForDevelopers(t *testing.T) {
	b, _ := devBot(t)
	r := handler.New()
	b.Register(r)
	got := rendered(t, dispatch(t, r, interactionJSON("7", "2", `{"id":"9","name":"bot-profile","type":1,"options":[{"name":"show","type":1}]}`)))
	if !strings.Contains(got, "for ahorn's developers") {
		t.Fatalf("a non-developer got %s", got)
	}
	names := map[string]bool{}
	for _, c := range Commands(false) {
		names[c.(discord.SlashCommandCreate).Name] = true
	}
	if names["bot-profile"] {
		t.Error("/bot-profile is registered without developers")
	}
}
