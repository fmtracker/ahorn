package bot

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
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
	b, fc := devBot(t)
	l := link(t, b, "1", "alice", "tok-alice-0123456789")
	if err := b.fullIndex(ctx, l); err != nil {
		t.Fatal(err)
	}
	link(t, b, "2", "bob", "tok-bob-0123456789")
	if err := b.Store.SeeGuildUser(ctx, store.SeeGuildUserParams{GuildID: "900", DiscordUserID: "1", DisplayName: "Alice", SeenAt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := b.Store.SeeGuildUser(ctx, store.SeeGuildUserParams{GuildID: "900", DiscordUserID: "77", DisplayName: "Nobody", SeenAt: 1}); err != nil {
		t.Fatal(err)
	}
	b.seen[sighting{900, 1}] = time.Now()
	b.seen[sighting{900, 77}] = time.Now()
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
	if f := act("wipe", "1"); !f.ok {
		t.Fatalf("wipe: %v", f)
	}
	if w := get(); w.IndexedAt != 0 || w.UpdatedAt != 0 || w.CursorAt != 0 || w.CursorID != 0 || w.PlayTotal != 0 || plays(t, b, "1", kindArtist, 7) != 0 {
		t.Fatalf("wipe left %+v and %d plays", w, plays(t, b, "1", kindArtist, 7))
	}
	if f := act("rebuild", "1"); !f.ok {
		t.Fatalf("rebuild after wipe: %v", f)
	}
	// bob was never indexed: only alice is queued.
	if f := act("queueall", "-"); !f.ok || !strings.Contains(f.text, "1 link") {
		t.Fatalf("queueall: %v", f)
	}
	if f := act("forget", "1"); !f.ok || !strings.Contains(f.text, "1 server") {
		t.Fatalf("forget: %v", f)
	}
	if _, ok := b.seen[sighting{900, 1}]; ok {
		t.Fatal("forget kept the remembered sighting")
	}
	if f := act("prune-guilds", "-"); !f.ok || !strings.Contains(f.text, "1 sighting") || len(b.seen) != 0 {
		t.Fatalf("prune guilds: %v, %d remembered", f, len(b.seen))
	}
	// Architects is counted; a name nobody counts goes.
	if err := upsertItems(ctx, b.Store.Queries, []itemRow{{itemKey{kindArtist, 99}, "Unplayed", ""}}); err != nil {
		t.Fatal(err)
	}
	if f := act("prune-items", "-"); !f.ok || !strings.Contains(f.text, "1 unused name") {
		t.Fatalf("prune items: %v", f)
	}
	if _, err := b.Store.GetItem(ctx, store.GetItemParams{Kind: int16(kindArtist), ID: 7}); err != nil {
		t.Fatalf("prune deleted a counted name: %v", err)
	}
	b.reads.Set("x", 1, time.Hour)
	if f := act("clear-all", "-"); !f.ok || b.reads.Len() != 0 {
		t.Fatalf("clear: %v", f)
	}
	if act("pause", "-"); !b.ops.indexPaused.Load() {
		t.Fatal("pause did not pause")
	}
	b.IndexerOn = true
	if f := act("kick", "-"); f.ok {
		t.Fatal("kick claimed a pass while paused")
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
	if f := act("cancel-login", "1"); f.ok {
		t.Fatal("cancelled a sign-in that was not there")
	}
	if f := act("unlink", "1"); !f.ok || !strings.Contains(f.text, "revoked") {
		t.Fatalf("unlink: %v", f)
	}
	if _, err := b.Store.GetLink(ctx, "1"); err == nil {
		t.Fatal("unlink kept the link")
	}
	fc.mu.Lock()
	revoked := fc.revoked["tok-alice-0123456789"]
	fc.mu.Unlock()
	if !revoked {
		t.Fatal("unlink did not revoke the token")
	}
	for _, bad := range [][2]string{{"wipe", "-"}, {"wipe", "x"}, {"rebuild", "0"}, {"gc", "1"}, {"nope", "-"}, {"unlink", "1"}} {
		if f := act(bad[0], bad[1]); f.ok {
			t.Errorf("%s/%s was accepted", bad[0], bad[1])
		}
	}
}

// Both writers lock the link row before plays, so a wipe during a rebuild waits for it instead of
// deadlocking with it.
func TestWipeDuringARebuild(t *testing.T) {
	ctx := context.Background()
	b, _ := devBot(t)
	l := link(t, b, "1", "alice", "tok-alice-0123456789")
	if err := b.fullIndex(ctx, l); err != nil {
		t.Fatal(err)
	}
	l, _ = b.Store.GetLink(ctx, "1")
	locked, wiped := make(chan struct{}), make(chan *flash, 1)
	err := b.Store.Tx(ctx, func(q *store.Queries) error {
		// A rebuild's transaction: the link row first...
		if _, err := q.SetIndexed(ctx, store.SetIndexedParams{IndexedAt: time.Now().Unix(), DiscordUserID: "1", AccessToken: l.AccessToken}); err != nil {
			return err
		}
		close(locked)
		go func() { _, _, f := b.devAct(ctx, nil, "wipe", "1"); wiped <- f }()
		time.Sleep(200 * time.Millisecond) // the wipe is waiting now
		// ...then plays.
		return q.DeletePlays(ctx, "1")
	})
	<-locked
	if err != nil {
		t.Fatalf("rebuild transaction: %v", err)
	}
	if f := <-wiped; !f.ok {
		t.Fatalf("wipe: %s", f.text)
	}
}

// A prune running while an index write counts a name again keeps that name.
func TestPruneDuringAnIndexWrite(t *testing.T) {
	ctx := context.Background()
	b, _ := devBot(t)
	link(t, b, "1", "alice", "tok-alice-0123456789")
	row := []itemRow{{itemKey{kindArtist, 99}, "Comeback", ""}}
	if err := upsertItems(ctx, b.Store.Queries, row); err != nil { // named, counted by nobody yet
		t.Fatal(err)
	}
	pruned := make(chan error, 1)
	err := b.Store.Tx(ctx, func(q *store.Queries) error {
		// An update counting it again, as updateIndex writes: items, then plays.
		if err := upsertItems(ctx, q, row); err != nil {
			return err
		}
		if err := q.AddPlays(ctx, store.AddPlaysParams{DiscordUserID: "1", Kinds: []int16{int16(kindArtist)}, ItemIds: []int64{99}, Counts: []int64{1}}); err != nil {
			return err
		}
		go func() { _, err := b.Store.PruneUnusedItems(ctx); pruned <- err }()
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-pruned; err != nil {
		t.Fatal(err)
	}
	if _, err := b.Store.GetItem(ctx, store.GetItemParams{Kind: int16(kindArtist), ID: 99}); err != nil {
		t.Fatalf("prune deleted a name counted meanwhile: %v", err)
	}
}

// dispatch runs a raw interaction through the router and returns what it answered with.
type answer struct {
	Type discord.InteractionResponseType
	Data discord.InteractionResponseData
}

func dispatch(t *testing.T, r *handler.Mux, raw string) []answer {
	t.Helper()
	i, err := discord.UnmarshalInteraction([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []answer
	r.OnEvent(&events.InteractionCreate{GenericEvent: events.NewGenericEvent(nil, 0, 0), Interaction: i,
		Respond: func(rt discord.InteractionResponseType, d discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, answer{rt, d})
			return nil
		}})
	return got
}

func interactionJSON(user, kind, data string) string {
	return fmt.Sprintf(`{"id":"1","application_id":"2","type":%s,"token":"t","version":1,"channel_id":"6","app_permissions":"0",
		"user":{"id":"%s","username":"u","discriminator":"0"},"data":%s,"locale":"en-US","entitlements":[],"authorizing_integration_owners":{}}`, kind, user, data)
}

func command(name string) string { return fmt.Sprintf(`{"id":"9","name":"%s","type":1}`, name) }

func clicked(id string) string { return fmt.Sprintf(`{"custom_id":"%s","component_type":2}`, id) }

func picked(id string, menu int, value string) string {
	return fmt.Sprintf(`{"custom_id":"%s","component_type":%d,"values":["%s"]}`, id, menu, value)
}

func submitted(id, field, value string) string {
	return fmt.Sprintf(`{"custom_id":"%s","components":[{"type":18,"id":1,"component":{"type":4,"id":2,"custom_id":"%s","value":"%s"}}]}`, id, field, value)
}

// Every /dev route refuses everyone but developers, whatever the interaction.
func TestDevGate(t *testing.T) {
	ctx := context.Background()
	b, _ := devBot(t)
	link(t, b, "1", "alice", "tok-alice-0123456789")
	r := handler.New()
	b.Register(r)
	for _, c := range []struct{ kind, data string }{
		{"2", command("dev")},
		{"3", clicked("/dev/p/home/-")},
		{"3", clicked("/dev/p/user/1")},
		{"3", clicked("/dev/ask/unlink/1")},
		{"3", clicked("/dev/do/unlink/1")},
		{"3", clicked("/dev/do/maint-off/-")},
		{"3", clicked("/dev/find")},
		{"3", clicked("/dev/maint")},
		{"3", picked("/dev/nav", 3, "users")},
		{"3", picked("/dev/user", 5, "1")},
		{"3", picked("/dev/pick", 3, "1")},
		{"3", picked("/dev/guild", 3, "900")},
		{"3", picked("/dev/loglevel", 3, "DEBUG")},
		{"3", picked("/dev/status", 3, "invisible")},
		{"3", clicked("/dev/activity")},
		{"5", submitted("/dev/m/activity", "text", "hijacked")},
		{"5", submitted("/dev/m/find", "username", "alice")},
		{"5", submitted("/dev/m/maint", "message", "locked out")},
	} {
		got := dispatch(t, r, interactionJSON("7", c.kind, c.data))
		if body := rendered(t, got); len(got) != 1 || !strings.Contains(body, "for ahorn's developers") {
			t.Errorf("a non-developer got through %s: %s", c.data, body)
		}
	}
	if _, on := b.ops.maintenanceMessage(); on {
		t.Fatal("a non-developer turned maintenance on")
	}
	if p, _ := b.storedPresence(ctx); p != (presence{}) {
		t.Fatalf("a non-developer set the presence: %+v", p)
	}
	if _, err := b.Store.GetLink(ctx, "1"); err != nil {
		t.Fatal("a non-developer unlinked someone")
	}
	if got := rendered(t, dispatch(t, r, interactionJSON("42", "3", clicked("/dev/find")))); !strings.Contains(got, `"custom_id":"/dev/m/find"`) {
		t.Errorf("the developer did not get the search modal: %s", got)
	}
	if got := rendered(t, dispatch(t, r, interactionJSON("42", "3", clicked("/dev/maint")))); !strings.Contains(got, `"custom_id":"/dev/m/maint"`) {
		t.Errorf("the developer did not get the maintenance modal: %s", got)
	}
}

func TestMaintenance(t *testing.T) {
	b, _ := devBot(t)
	r := handler.New()
	b.Register(r)
	b.ops.setMaintenance("Moving house\nback at noon")
	since := b.ops.maintenanceSince.Load()
	for _, c := range []struct{ kind, data string }{
		{"2", command("fm")},
		{"3", clicked("/botstats")},
		{"5", submitted("/anything", "x", "y")},
	} {
		got := rendered(t, dispatch(t, r, interactionJSON("7", c.kind, c.data)))
		if !strings.Contains(got, "under maintenance") || !strings.Contains(got, `Moving house\nback at noon`) {
			t.Errorf("maintenance let %s through: %s", c.data, got)
		}
	}
	auto := dispatch(t, r, interactionJSON("7", "4", `{"id":"9","name":"artist","type":1,"options":[{"name":"name","type":3,"value":"arc","focused":true}]}`))
	if len(auto) != 1 || auto[0].Type != discord.InteractionResponseTypeAutocompleteResult {
		t.Errorf("autocomplete during maintenance answered %v", auto)
	}
	if got := rendered(t, dispatch(t, r, interactionJSON("42", "2", command("fm")))); !strings.Contains(got, "Link FmTracker first") {
		t.Errorf("maintenance turned the developer away: %s", got)
	}
	b.ops.setMaintenance("Edited")
	if b.ops.maintenanceSince.Load() != since {
		t.Error("editing the message moved \"on since\"")
	}
	b.ops.setMaintenance("")
	if got := rendered(t, dispatch(t, r, interactionJSON("7", "2", command("fm")))); !strings.Contains(got, "Link FmTracker first") {
		t.Errorf("after maintenance /fm is still refused: %s", got)
	}
	if uses, total := b.ops.topCommands(5); total != 3 || uses[0].Name != "/fm" || uses[0].Uses != 3 {
		t.Errorf("counted %v, %d commands", uses, total)
	}
}

// A handler that fails tells the user rather than leaving them without an answer.
func TestFailuresAreAnswered(t *testing.T) {
	b, _ := devBot(t)
	r := handler.New()
	b.Register(r)
	got := rendered(t, dispatch(t, r, interactionJSON("7", "3", clicked("/top/x/y/artist/all/1"))))
	if !strings.Contains(got, "Something went wrong") {
		t.Fatalf("a failing button got %s", got)
	}
	if b.ops.failures.Load() != 1 {
		t.Fatalf("failures = %d", b.ops.failures.Load())
	}
}

// Links that keep failing back off instead of taking the queue's first places on every pass.
func TestFailingLinksBackOff(t *testing.T) {
	ctx := context.Background()
	b, fc := devBot(t)
	for i := range 4 {
		tok := fmt.Sprintf("tok-broken-%d", i)
		fc.mu.Lock()
		fc.users[tok] = &fakeUser{name: fmt.Sprintf("broken%d", i), broken: true}
		fc.mu.Unlock()
		link(t, b, fmt.Sprint(i+1), fmt.Sprintf("broken%d", i), tok)
	}
	link(t, b, "5", "alice", "tok-alice-0123456789")
	b.indexDue(ctx) // the four broken links come first and fail
	for i := range 4 {
		l, _ := b.Store.GetLink(ctx, fmt.Sprint(i+1))
		if l.IndexFailures != 1 || l.RetryAt <= time.Now().Unix() {
			t.Fatalf("broken link %d: %d failures, retry at %d", i+1, l.IndexFailures, l.RetryAt)
		}
	}
	b.indexDue(ctx) // backing off, so alice gets her turn
	if l, _ := b.Store.GetLink(ctx, "5"); l.IndexedAt <= 1 {
		t.Fatal("a working link starved behind failing ones")
	}
	// Mended and due again, a link indexes and forgets its failures.
	fc.mu.Lock()
	fc.users["tok-broken-0"].broken = false
	fc.mu.Unlock()
	if err := b.Store.ResetLinkIndex(ctx, "1"); err != nil { // never indexed again, so it is due
		t.Fatal(err)
	}
	b.indexDue(ctx)
	if l, _ := b.Store.GetLink(ctx, "1"); l.IndexedAt <= 1 || l.IndexFailures != 0 || l.RetryAt != 0 {
		t.Fatalf("mended link: %+v", l)
	}
	for _, c := range []struct {
		failures int32
		want     time.Duration
	}{{0, time.Minute}, {1, 2 * time.Minute}, {5, 32 * time.Minute}, {9, retryMax}, {40, retryMax}} {
		if got := retryDelay(c.failures); got != c.want {
			t.Errorf("retryDelay(%d) = %s, want %s", c.failures, got, c.want)
		}
	}
}

// Making a profile private takes it out of other people's lists at the next update.
func TestUpdateNoticesPrivacy(t *testing.T) {
	ctx := context.Background()
	b, fc := devBot(t)
	l := link(t, b, "1", "alice", "tok-alice-0123456789")
	if err := b.fullIndex(ctx, l); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	fc.users["tok-alice-0123456789"].private = true
	fc.mu.Unlock()
	l, _ = b.Store.GetLink(ctx, "1")
	if err := b.updateIndex(ctx, l); err != nil {
		t.Fatal(err)
	}
	if l, _ := b.Store.GetLink(ctx, "1"); !l.IsPrivate {
		t.Fatal("update kept a now private profile public")
	}
	rows, err := b.Store.WhoKnowsGlobal(ctx, store.WhoKnowsGlobalParams{Kind: int16(kindArtist), ItemID: 7, Viewer: "2", Lim: 10})
	if err != nil || len(rows) != 0 {
		t.Fatalf("someone else still sees the private profile: %v %v", rows, err)
	}
	// A revoked token now ends the update and drops the link.
	fc.mu.Lock()
	fc.revoked["tok-alice-0123456789"] = true
	fc.mu.Unlock()
	if err := b.updateIndex(ctx, l); !errors.Is(err, errRevoked) {
		t.Fatalf("update with a revoked token = %v", err)
	}
}

func TestHousekeepingPrunes(t *testing.T) {
	b, _ := devBot(t)
	b.seen[sighting{1, 2}] = time.Now().Add(-2 * seenEvery)
	b.guildNames[1] = guildName{name: "x", expires: time.Now().Add(-time.Second)}
	b.pruneSeen()
	if len(b.seen) != 0 || len(b.guildNames) != 0 {
		t.Fatal("prune kept stale entries")
	}
}

func TestOpsFormatting(t *testing.T) {
	long := strings.Repeat("é", 2000)
	for _, c := range []struct{ got, want string }{
		{bytesize(int64(512)), "512 B"}, {bytesize(uint64(3 << 20)), "3.0 MiB"}, {bytesize(int64(1536)), "1.5 KiB"},
		{compact(950), "950"}, {compact(12_345), "12.3k"}, {compact(1_250_000), "1.2M"},
		{specVersion([]byte("openapi: 3.1.0\ninfo:\n  title: femme\n  version: \"1.4.0\"\npaths: {}\n")), "1.4.0"},
		{specVersion([]byte("openapi: 3.1.0\npaths: {}\n")), "unknown"},
		{masked("64587a5c6b2337068e2502fecc4eaea7"), "`6458…` (32 chars)"}, {masked("short"), "`••••`"},
		{multiline("one *two*\n  three  ", 100), "one \\*two\\*\nthree"},
		{fmt.Sprint(utf8.RuneCountInString(withAlt(&cover{}, long).Alt)), "1024"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}
