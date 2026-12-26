package bot

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

func contains(t *testing.T, name string, v view, wants ...string) {
	t.Helper()
	body := rendered(t, v.update())
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing %q in %s", name, want, body)
		}
	}
}

// featureBot is a femme with alice and bob, both linked; alice listens to more.
func featureBot(t *testing.T) (*Bot, *fakeCatalog) {
	t.Helper()
	score := 72.4
	top := func(names ...string) []fmtracker.TopItem {
		var out []fmtracker.TopItem
		for i, n := range names {
			out = append(out, fmtracker.TopItem{ID: int64(i + 1), Name: n, Artist: "Band " + n, Totals: fmtracker.Totals{Plays: 100 - i*10}})
		}
		return out
	}
	alice := &fakeUser{name: "alice", total: 1200,
		top: map[string][]fmtracker.TopItem{
			"artists": {{ID: 7, Name: "Architects", Totals: fmtracker.Totals{Plays: 300}}, {ID: 8, Name: "Gojira", Totals: fmtracker.Totals{Plays: 40}}, {ID: 20, Name: "Only Alice", Totals: fmtracker.Totals{Plays: 30}}},
			"albums":  top("The Sky", "Fortitude", "Lost Forever"),
			"genres":  {{ID: 1, Name: "metalcore", Totals: fmtracker.Totals{Plays: 300}}, {ID: 2, Name: "djent", Totals: fmtracker.Totals{Plays: 80}}},
			"tracks":  top("Seeing Red"),
		},
		activity:   map[string]map[string]int{"month": {fmt.Sprintf("%d-03", time.Now().Year()): 400, fmt.Sprintf("%d-01", time.Now().Year()): 90}},
		neighbours: []fmtracker.Neighbour{{Username: "bob", SharedTaste: 72.4, SharedArtists: []string{"Architects", "Gojira"}}, {Username: "carol", SharedTaste: 40}},
		recs: &fmtracker.Recommendations{Status: fmtracker.RecommendationsReady, Items: []fmtracker.Recommendation{
			{Item: fmtracker.RecommendedItem{Named: fmtracker.Named{ID: 30, Name: "Spiritbox"}}, BecauseGenres: []string{"metalcore", "djent"}},
		}},
	}
	bob := &fakeUser{name: "bob", total: 500, taste: &score,
		top: map[string][]fmtracker.TopItem{
			"artists": {{ID: 8, Name: "Gojira", Totals: fmtracker.Totals{Plays: 200}}, {ID: 7, Name: "Architects", Totals: fmtracker.Totals{Plays: 90}}, {ID: 21, Name: "Only Bob", Totals: fmtracker.Totals{Plays: 5}}},
			"genres":  {{ID: 3, Name: "progressive metal", Totals: fmtracker.Totals{Plays: 200}}, {ID: 1, Name: "Metalcore", Totals: fmtracker.Totals{Plays: 90}}},
		}}
	fc := &fakeCatalog{users: map[string]*fakeUser{"tok-a": alice, "tok-b": bob}, revoked: map[string]bool{}}
	srv := httptest.NewServer(fc)
	t.Cleanup(srv.Close)
	b := newTestBot(t, context.Background(), srv.URL)
	for id, u := range map[string]string{"1": "alice", "2": "bob"} {
		tok := map[string]string{"alice": "tok-a", "bob": "tok-b"}[u]
		link(t, b, id, u, tok)
		if _, err := b.Store.SetIndexed(context.Background(), store.SetIndexedParams{IndexedAt: time.Now().Unix(), DiscordUserID: id, AccessToken: tok}); err != nil {
			t.Fatal(err)
		}
	}
	return b, fc
}

func linkOf(t *testing.T, b *Bot, id string) store.Link {
	t.Helper()
	l, err := b.Store.GetLink(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestTaste(t *testing.T) {
	b, _ := featureBot(t)
	v, ok := b.taste(context.Background(), 1, linkOf(t, b, "1"), linkOf(t, b, "2"), periodOf("all"), false)
	if !ok {
		t.Fatal(rendered(t, v.update()))
	}
	checkLimits(t, "taste", v)
	// Architects is the bigger shared artist for both: min(300, 90) beats min(40, 200).
	contains(t, "taste", v, "alice & bob", "72% taste in common", "2 of your top 3 artists are shared",
		"`1` Architects · **300** vs 90", "`2` Gojira · 40 vs **200**", "1 of your top 2 genres",
		"**Genres you share** · metalcore", "only alice: djent", "only bob: progressive metal")

	shared := sharedArtists([]fmtracker.TopItem{{ID: 0, Name: "unknown"}, {ID: 5, Name: "x", Totals: fmtracker.Totals{Plays: 3}}},
		[]fmtracker.TopItem{{ID: 0, Name: "unknown"}, {ID: 5, Name: "x", Totals: fmtracker.Totals{Plays: 9}}})
	if len(shared) != 1 || shared[0].Mine != 3 || shared[0].Their != 9 {
		t.Fatalf("shared = %+v; unidentified artists must not match", shared)
	}
}

func TestChartCollage(t *testing.T) {
	b, _ := featureBot(t)
	v, ok := b.collage(context.Background(), 1, 1, linkOf(t, b, "1"), 3, periodOf("7d"))
	if !ok {
		t.Fatal(rendered(t, v.update()))
	}
	checkLimits(t, "chart", v)
	contains(t, "chart", v, "Album chart · last 7 days", "3×3 · 3 albums · 270 plays", "attachment://chart.jpg", `"/chartp/1/1/3"`)
	if len(v.Files) != 1 {
		t.Fatalf("files = %v", v.Files)
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(v.Files[0].Reader); err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(&buf)
	if err != nil {
		t.Fatal(err)
	}
	// Three albums on a 3×3 grid: one row of three tiles.
	if b := img.Bounds(); b.Dx() != 900 || b.Dy() != 300 {
		t.Fatalf("collage is %v", b)
	}
	empty := renderCollage(collageView{Owner: 1, Target: 1, Username: "alice", Size: 4, Period: periodOf("7d")})
	contains(t, "empty chart", empty, "No albums played in this period.")
}

func TestServerChartAndCrowns(t *testing.T) {
	ctx := context.Background()
	b := socialBot(t)
	guild := snowflake.ID(100)
	// alice holds Gojira alone; bob's 20 plays are under the crown threshold.
	for _, p := range []struct {
		id    string
		plays int64
	}{{"1", 40}, {"2", 20}} {
		if err := b.Store.SetPlays(ctx, store.SetPlaysParams{DiscordUserID: p.id, Kind: int16(kindArtist), ItemID: 8, Plays: p.plays}); err != nil {
			t.Fatal(err)
		}
	}
	if err := upsertItems(ctx, b.Store.Queries, []itemRow{{itemKey{kindArtist, 8}, "Gojira", ""}}); err != nil {
		t.Fatal(err)
	}
	a := asker{user: 1, guild: &guild}

	v, ok := b.serverTop(ctx, a, kindArtist, 1)
	if !ok {
		t.Fatal(rendered(t, v.update()))
	}
	checkLimits(t, "server", v)
	// cara is private and dan is elsewhere: only alice and bob count.
	contains(t, "server", v, "Server top artists", "from 2 members", "👑 **Architects** · 130 plays · 2 listeners",
		"🥈 **Gojira** · 60 plays · 2 listeners", `"/srvwk/artist"`, `"/srv/1/artist/0"`)
	if body := rendered(t, v.update()); strings.Contains(body, "99") || strings.Contains(body, "120") {
		t.Error("server chart counts a private or absent member")
	}

	bob, _ := b.crownsPage(ctx, a, 2, "BOB", 1)
	checkLimits(t, "crowns", bob)
	contains(t, "bob's crowns", bob, "BOB · 1 crown", "`1` **Architects** · 80 plays · ahead of alice by 30", "-# <@2> bob · artists", "👑 <@1> alice · 1", "🥈 <@2> **bob** · 1", "**Most crowns here**")
	alice, _ := b.crownsPage(ctx, a, 1, "", 1)
	contains(t, "alice's crowns", alice, "ALICE · 1 crown", "**Gojira** · 40 plays · unchallenged", "👑 <@1> **alice** · 1")
	cara, _ := b.crownsPage(ctx, a, 3, "", 1)
	contains(t, "cara's crowns", cara, "0 crowns", "Private profiles hold no crowns.")

	board := boardOf([]store.GuildCrownsRow{
		{ItemID: 1, Name: "A", DiscordUserID: "9", DisplayName: "x", Plays: 50, Place: 1},
		{ItemID: 2, Name: "B", DiscordUserID: "9", DisplayName: "x", Plays: 70, Place: 1},
		{ItemID: 2, Name: "B", DiscordUserID: "8", DisplayName: "y", Plays: 60, Place: 2},
		{ItemID: 3, Name: "C", DiscordUserID: "8", DisplayName: "y", Plays: 40, Place: 1},
	})
	if got := board.byUser["9"]; len(got) != 2 || got[0].Artist != "B" || got[0].Next != "y" || got[1].Next != "" {
		t.Fatalf("crowns of 9 = %+v", got)
	}
	if board.holders[0].UserID != "9" || board.holders[0].Crowns != 2 || board.holders[1].Crowns != 1 {
		t.Fatalf("holders = %+v", board.holders)
	}
}

func TestPlaysAndPace(t *testing.T) {
	ctx := context.Background()
	b := socialBot(t)
	guild := snowflake.ID(100)
	alice := linkOf(t, b, "1")
	v, ok := b.plays(ctx, asker{user: 1, guild: &guild}, alice, true, kindArtist, "id:7")
	if !ok {
		t.Fatal(rendered(t, v.update()))
	}
	checkLimits(t, "plays", v)
	// bob has more in the server; bob and dan have more on ahorn; cara is private either way.
	contains(t, "plays", v, "You have **50 plays** of it", "2nd in this server · 3rd on ahorn", `"/ov/artist/7"`, `"/wk/s/artist/7"`)
	none, _ := b.plays(ctx, asker{user: 1, guild: &guild}, linkOf(t, b, "2"), false, kindTrack, "id:10")
	contains(t, "no plays", none, "bob hasn't played this track yet.")

	for _, c := range []struct{ plays, want int64 }{{0, 1_000}, {999, 1_000}, {1_000, 5_000}, {47_377, 50_000}, {100_000, 200_000}, {950_000, 1_000_000}, {1_000_000, 1_250_000}} {
		if got := nextMilestone(c.plays); got != c.want {
			t.Errorf("nextMilestone(%d) = %d, want %d", c.plays, got, c.want)
		}
	}
	for _, c := range []struct {
		part, whole int64
		want        string
	}{{1, 2000, "<0.1%"}, {26, 1000, "2.6%"}, {50, 100, "50%"}} {
		if got := percent(c.part, c.whole); got != c.want {
			t.Errorf("percent(%d, %d) = %s", c.part, c.whole, got)
		}
	}

	fb, _ := featureBot(t)
	pv, ok := fb.pace(ctx, 1, 1, linkOf(t, fb, "1"), 0)
	if !ok {
		t.Fatal(rendered(t, pv.update()))
	}
	// 1,200 plays in the last 30 days (the fake answers every range alike): 40 a day.
	contains(t, "pace", pv, "## 5,000 plays", "At **40 plays a day** over the last 30 days", "1,200 now · 3,800 to go")
	past, _ := fb.pace(ctx, 1, 1, linkOf(t, fb, "1"), 1000)
	contains(t, "reached goal", past, "Already there", "200 past it")
}

func TestYearInReview(t *testing.T) {
	b, _ := featureBot(t)
	year := time.Now().UTC().Year()
	v, ok := b.yearInReview(context.Background(), 1, 1, linkOf(t, b, "1"), year)
	if !ok {
		t.Fatal(rendered(t, v.update()))
	}
	checkLimits(t, "year", v)
	contains(t, "year", v, fmt.Sprintf("## %d so far", year), "**1,200 plays**", "▲ 0% on", "3 artists · 3 albums · 1 track",
		"busiest month March, 400 plays", "**Top artists**", "👑 Architects · 300", "**Top albums**", "The Sky — Band The Sky", "🏷️ metalcore · djent")
	if got := rendered(t, renderYear(yearView{Username: "x", Year: 2010, Now: time.Now(), Summary: &fmtracker.Summary{}}).update()); !strings.Contains(got, "No plays in 2010") {
		t.Errorf("empty year: %s", got)
	}
}

func TestRecommendAndNeighbours(t *testing.T) {
	ctx := context.Background()
	b, fc := featureBot(t)
	v, ok := b.recommend(ctx, linkOf(t, b, "1"), fmtracker.RecommendArtists)
	if !ok {
		t.Fatal(rendered(t, v.update()))
	}
	checkLimits(t, "recommend", v)
	contains(t, "recommend", v, "Suggested artists · for alice", "`1` **Spiritbox**", "because you play metalcore · djent", `"/recov/artist"`, `"value":"30"`)
	none, _ := b.recommend(ctx, linkOf(t, b, "2"), fmtracker.RecommendTracks)
	contains(t, "not enough", none, "Not enough to go on yet")

	n, ok := b.neighbours(ctx, linkOf(t, b, "1"), false)
	if !ok {
		t.Fatal(rendered(t, n.update()))
	}
	checkLimits(t, "neighbours", n)
	// bob is on ahorn, carol is not; neither's Discord account shows.
	contains(t, "neighbours", n, "👑 **bob** · 72% · on ahorn", "both play Architects, Gojira", "🥈 **carol** · 40%", `"/nbtaste"`, `"value":"bob"`)
	if body := rendered(t, n.update()); strings.Contains(body, "<@2>") || strings.Contains(body, "carol · 40% · on ahorn") {
		t.Errorf("neighbours show too much: %s", body)
	}
	_ = fc
}

func TestTopKinds(t *testing.T) {
	for _, c := range []struct {
		k    kind
		it   fmtracker.TopItem
		want string
	}{
		{kindCountry, fmtracker.TopItem{Name: "FR"}, "🇫🇷 France"},
		{kindCountry, fmtracker.TopItem{Name: "zz-nonsense"}, "zz-nonsense"},
		{kindYear, fmtracker.TopItem{ID: 2019, Name: "2019"}, "2019"},
		{kindGenre, fmtracker.TopItem{Name: "post_rock"}, `post\_rock`},
	} {
		if got := topName(c.k, c.it); got != c.want {
			t.Errorf("topName(%s, %q) = %q, want %q", c.k, c.it.Name, got, c.want)
		}
	}
	for _, name := range []string{"genres", "countries", "years", "genre", "country", "year"} {
		if k := topKindOf(name); k < kindGenre {
			t.Errorf("topKindOf(%q) = %s", name, k)
		}
		if k := kindOf(name); k != kindArtist {
			t.Errorf("kindOf(%q) = %s; Who Knows must not take it", name, k)
		}
	}
	v := renderTop(topView{Owner: 1, Target: 1, Username: "alice", Kind: kindCountry, Period: periodOf("all"), Page: 1,
		Items: []fmtracker.TopItem{{Name: "GB", Totals: fmtracker.Totals{Plays: 9}}}})
	checkLimits(t, "top countries", v)
	contains(t, "top countries", v, "Top countries · all time", "👑 **🇬🇧 United Kingdom** · 9 plays", `"/topp/1/1/country"`)
}

func TestNewCommandsAreRegistered(t *testing.T) {
	names := map[string]bool{}
	for _, c := range Commands(true) {
		names[c.(discord.SlashCommandCreate).Name] = true
	}
	for _, want := range []string{"chart", "taste", "server", "crowns", "plays", "pace", "year", "recommend", "neighbours"} {
		if !names[want] {
			t.Errorf("/%s is not registered", want)
		}
	}
	if len(names) > 100 {
		t.Errorf("%d commands; Discord allows 100", len(names))
	}
}
