package bot

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// checkLimits fails on what Discord would reject in a Components V2 message: more than 40
// components, 4000 characters of text, empty text, too long labels and IDs, too many options,
// repeated custom IDs.
func checkLimits(t *testing.T, name string, v view) {
	t.Helper()
	count, text := 0, 0
	ids := map[string]bool{}
	id := func(s string) {
		if s == "" || len(s) > 100 {
			t.Errorf("%s: custom ID %q is empty or too long", name, s)
		}
		if ids[s] {
			t.Errorf("%s: custom ID %q repeats", name, s)
		}
		ids[s] = true
	}
	var walk func(c discord.Component)
	walk = func(c discord.Component) {
		count++
		switch c := c.(type) {
		case discord.ContainerComponent:
			for _, sub := range c.Components {
				walk(sub)
			}
		case discord.ActionRowComponent:
			if len(c.Components) == 0 || len(c.Components) > 5 {
				t.Errorf("%s: action row with %d components", name, len(c.Components))
			}
			for _, sub := range c.Components {
				walk(sub)
			}
		case discord.SectionComponent:
			for _, sub := range c.Components {
				walk(sub)
			}
		case discord.TextDisplayComponent:
			if strings.TrimSpace(c.Content) == "" {
				t.Errorf("%s: empty text display", name)
			}
			text += utf8.RuneCountInString(c.Content)
		case discord.ButtonComponent:
			if utf8.RuneCountInString(c.Label) > 80 {
				t.Errorf("%s: button label %q too long", name, c.Label)
			}
			id(c.CustomID)
		case discord.StringSelectMenuComponent:
			id(c.CustomID)
			if len(c.Options) == 0 || len(c.Options) > 25 {
				t.Errorf("%s: menu %s has %d options", name, c.CustomID, len(c.Options))
			}
			for _, o := range c.Options {
				if utf8.RuneCountInString(o.Label) > 100 || utf8.RuneCountInString(o.Description) > 100 || len(o.Value) > 100 {
					t.Errorf("%s: menu option %q too long", name, o.Label)
				}
			}
		case discord.UserSelectMenuComponent:
			id(c.CustomID)
		}
	}
	for _, c := range v.Components {
		walk(c)
	}
	if count > 40 {
		t.Errorf("%s: %d components, Discord allows 40", name, count)
	}
	if text > 4000 {
		t.Errorf("%s: %d characters of text, Discord allows 4000", name, text)
	}
}

func devBot(t *testing.T) (*Bot, *fakeCatalog) {
	t.Helper()
	alice := &fakeUser{name: "alice", total: 50, history: []fmtracker.Scrobble{scrobble(2, 200, architects, seeingRed, &theSky)},
		top: map[string][]fmtracker.TopItem{"artists": {{ID: 7, Name: "Architects", Totals: fmtracker.Totals{Plays: 50}}}}}
	fc := &fakeCatalog{users: map[string]*fakeUser{"tok-alice-0123456789": alice}, revoked: map[string]bool{}}
	srv := httptest.NewServer(fc)
	t.Cleanup(srv.Close)
	b := newTestBot(t, context.Background(), srv.URL)
	b.DevIDs = map[snowflake.ID]bool{42: true}
	b.APIURL = srv.URL
	return b, fc
}

func TestDevPagesFitDiscord(t *testing.T) {
	ctx := context.Background()
	b, _ := devBot(t)
	l := link(t, b, "1", "alice", "tok-alice-0123456789")
	if err := b.fullIndex(ctx, l); err != nil {
		t.Fatal(err)
	}
	// A crowded panel: many links, servers and sign-ins, maintenance on.
	for i := range 30 {
		id := fmt.Sprint(100 + i)
		link(t, b, id, strings.Repeat("long_name_", 4)+id, "tok-"+id)
		for g := range 3 {
			if err := b.Store.SeeGuildUser(ctx, store.SeeGuildUserParams{GuildID: fmt.Sprint(900 + g + i%7), DiscordUserID: id, DisplayName: "member " + id, SeenAt: 1}); err != nil {
				t.Fatal(err)
			}
		}
		b.logins[snowflake.ID(100+i)] = &pendingLogin{cancel: func() {}}
	}
	b.ops.setMaintenance(strings.Repeat("Back soon. ", 50))
	b.ops.countCommand("/fm")

	pages := []struct{ key, arg string }{{"user", "1"}, {"user", "100"}, {"user", "555"}, {"users", "1"}, {"users", "3"}, {"users", "99"}}
	for _, p := range devPages {
		pages = append(pages, struct{ key, arg string }{p.Key, "-"})
	}
	f := devOK("%s", strings.Repeat("A long outcome. ", 30))
	for _, p := range pages {
		v := b.devView(ctx, nil, p.key, p.arg, f)
		checkLimits(t, p.key+"/"+p.arg, v)
	}
	for action := range devQuestions {
		arg := "-"
		if validArg(action, "1") {
			arg = "1"
		}
		checkLimits(t, "ask "+action, b.devAsk(ctx, nil, action, arg))
	}
	checkLimits(t, "bot-stats", renderBotStats(b.snapshot(ctx, nil), true, b.Store.Describe()))
	checkLimits(t, "bot-stats public", renderBotStats(b.snapshot(ctx, nil), false, b.Store.Describe()))

	user := rendered(t, b.devView(ctx, nil, "user", "1", nil).update())
	for _, want := range []string{"alice", "token works", "50 plays on femme · 50 counted · in sync", "1 artist · 0 albums", `"/dev/ask/unlink/1"`, "`tok-…`"} {
		if !strings.Contains(user, want) {
			t.Errorf("user page missing %q in %s", want, user)
		}
	}
	if strings.Contains(user, "tok-alice-0123456789") {
		t.Error("user page shows the whole token")
	}
}

func TestBotStatsHidesWhereItRuns(t *testing.T) {
	b, _ := devBot(t)
	s := b.snapshot(context.Background(), nil)
	public := rendered(t, renderBotStats(s, false, "ahorn@db.internal:5432/ahorn").update())
	dev := rendered(t, renderBotStats(s, true, "ahorn@db.internal:5432/ahorn").update())
	for _, secret := range []string{"db.internal", b.APIURL, "Dev panel"} {
		if strings.Contains(public, secret) {
			t.Errorf("public stats show %q", secret)
		}
		if !strings.Contains(dev, secret) {
			t.Errorf("dev stats miss %q", secret)
		}
	}
	for _, want := range []string{"**Database** · PostgreSQL", "**FmTracker** · unreachable", "**Indexer**", "**Caches**", "**Process**", "**Host**"} {
		if !strings.Contains(public, want) {
			t.Errorf("stats missing %q", want)
		}
	}
}

func TestDevActions(t *testing.T) {
	ctx := context.Background()
	b, _ := devBot(t)
	l := link(t, b, "1", "alice", "tok-alice-0123456789")
	if err := b.fullIndex(ctx, l); err != nil {
		t.Fatal(err)
	}
	if err := b.Store.SeeGuildUser(ctx, store.SeeGuildUserParams{GuildID: "900", DiscordUserID: "1", DisplayName: "Alice", SeenAt: 1}); err != nil {
		t.Fatal(err)
	}
	act := func(action, arg string) *flash {
		t.Helper()
		_, _, f := b.devAct(ctx, nil, action, arg)
		return f
	}
	get := func() store.Link {
		t.Helper()
		l, err := b.Store.GetLink(ctx, "1")
		if err != nil {
			t.Fatal(err)
		}
		return l
	}

	if f := act("queue", "1"); !f.ok || get().IndexedAt != 1 {
		t.Fatalf("queue: %v, indexed_at %d", f, get().IndexedAt)
	}
	if f := act("rebuild", "1"); !f.ok || get().IndexedAt <= 1 {
		t.Fatalf("rebuild: %v", f)
	}
	if f := act("wipe", "1"); !f.ok || get().IndexedAt != 0 || plays(t, b, "1", kindArtist, 7) != 0 {
		t.Fatalf("wipe: %v", f)
	}
	if f := act("queueall", "-"); !f.ok {
		t.Fatalf("queueall: %v", f)
	}
	if f := act("forget", "1"); !f.ok || !strings.Contains(f.text, "1 server") {
		t.Fatalf("forget: %v", f)
	}
	if f := act("prune-guilds", "-"); !f.ok {
		t.Fatalf("prune guilds: %v", f)
	}
	if f := act("prune-items", "-"); !f.ok || !strings.Contains(f.text, "unused name") {
		t.Fatalf("prune items: %v", f)
	}
	b.reads.Set("x", 1, 1<<40)
	if f := act("clear-all", "-"); !f.ok || b.reads.Len() != 0 {
		t.Fatalf("clear: %v", f)
	}
	if act("pause", "-"); !b.ops.indexPaused.Load() {
		t.Fatal("pause did not pause")
	}
	b.indexDue(ctx) // paused: no pass
	if b.ops.passEnded.Load() != 0 {
		t.Fatal("a paused indexer ran a pass")
	}
	if act("resume", "-"); b.ops.indexPaused.Load() {
		t.Fatal("resume did not resume")
	}
	if f := act("shutdown", "-"); f.ok {
		t.Fatal("shutdown without a Shutdown func claimed to work")
	}
	if f := act("unlink", "1"); !f.ok {
		t.Fatalf("unlink: %v", f)
	}
	if _, err := b.Store.GetLink(ctx, "1"); err == nil {
		t.Fatal("unlink kept the link")
	}
	for _, bad := range [][2]string{{"wipe", "-"}, {"wipe", "x"}, {"rebuild", "0"}, {"gc", "1"}, {"nope", "-"}} {
		if f := act(bad[0], bad[1]); f.ok {
			t.Errorf("%s/%s was accepted", bad[0], bad[1])
		}
	}
}

// dispatch runs a raw interaction through the router and returns what it answered with.
func dispatch(t *testing.T, r *handler.Mux, raw string) []discord.InteractionResponseData {
	t.Helper()
	i, err := discord.UnmarshalInteraction([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	var got []discord.InteractionResponseData
	r.OnEvent(&events.InteractionCreate{GenericEvent: events.NewGenericEvent(nil, 0, 0), Interaction: i,
		Respond: func(_ discord.InteractionResponseType, d discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			got = append(got, d)
			return nil
		}})
	return got
}

func interactionJSON(user, kind, data string) string {
	return fmt.Sprintf(`{"id":"1","application_id":"2","type":%s,"token":"t","version":1,"channel_id":"6","app_permissions":"0",
		"user":{"id":"%s","username":"u","discriminator":"0"},"data":%s,"locale":"en-US","entitlements":[],"authorizing_integration_owners":{}}`, kind, user, data)
}

func TestDevGateAndMaintenance(t *testing.T) {
	b, _ := devBot(t)
	r := handler.New()
	b.Register(r)
	button := `{"custom_id":"/dev/find","component_type":2}`
	command := func(name string) string { return fmt.Sprintf(`{"id":"9","name":"%s","type":1}`, name) }

	for _, raw := range []string{
		interactionJSON("7", "3", button),
		interactionJSON("7", "3", `{"custom_id":"/dev/do/wipe/1","component_type":2}`),
		interactionJSON("7", "2", command("dev")),
	} {
		got := rendered(t, dispatch(t, r, raw))
		if !strings.Contains(got, "for ahorn's developers") {
			t.Errorf("a non-developer got through: %s", got)
		}
	}
	if got := rendered(t, dispatch(t, r, interactionJSON("42", "3", button))); !strings.Contains(got, `"custom_id":"/dev/m/find"`) {
		t.Errorf("the developer did not get the search modal: %s", got)
	}

	b.ops.setMaintenance("Moving house")
	if got := rendered(t, dispatch(t, r, interactionJSON("7", "2", command("fm")))); !strings.Contains(got, "under maintenance") || !strings.Contains(got, "Moving house") {
		t.Errorf("maintenance let /fm through: %s", got)
	}
	if got := rendered(t, dispatch(t, r, interactionJSON("42", "2", command("fm")))); !strings.Contains(got, "Link FmTracker first") {
		t.Errorf("maintenance turned the developer away: %s", got)
	}
	b.ops.setMaintenance("")
	if got := rendered(t, dispatch(t, r, interactionJSON("7", "2", command("fm")))); !strings.Contains(got, "Link FmTracker first") {
		t.Errorf("after maintenance /fm is still refused: %s", got)
	}
	if uses, total := b.ops.topCommands(5); total != 4 || uses[0].Name != "/fm" || uses[0].Uses != 3 {
		t.Errorf("counted %v, %d commands", uses, total)
	}
}

func TestOpsFormatting(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{bytesize(int64(512)), "512 B"}, {bytesize(uint64(3 << 20)), "3.0 MiB"}, {bytesize(int64(1536)), "1.5 KiB"},
		{compact(950), "950"}, {compact(12_345), "12.3k"}, {compact(1_250_000), "1.2M"},
		{specVersion([]byte("openapi: 3.1.0\ninfo:\n  title: femme\n  version: \"1.4.0\"\npaths: {}\n")), "1.4.0"},
		{specVersion([]byte("openapi: 3.1.0\npaths: {}\n")), "unknown"},
		{masked("64587a5c6b2337068e2502fecc4eaea7"), "`6458…` (32 chars)"}, {masked("short"), "`••••`"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}
