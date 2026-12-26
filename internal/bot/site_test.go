package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"
)

const testSite = site("https://fm.example")

func TestSiteAddresses(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{testSite.userURL("alice"), "https://fm.example/user/alice"},
		{testSite.userURL("a b(c)"), "https://fm.example/user/a%20b%28c%29"},
		{testSite.itemURL(kindArtist, 7), "https://fm.example/artist/7"},
		{testSite.itemURL(kindAlbum, 11), "https://fm.example/album/11"},
		{testSite.itemURL(kindTrack, 9), "https://fm.example/track/9"},
		{testSite.itemURL(kindGenre, 3), "https://fm.example/genres/3"},
		{testSite.itemURL(kindCountry, 3), ""},
		{testSite.itemURL(kindYear, 2019), ""},
		{testSite.itemURL(kindArtist, 0), ""},
		{site("").userURL("alice"), ""},
		{testSite.user("we_ird", 32), `[we\_ird](<https://fm.example/user/we_ird>)`},
		{testSite.item(kindArtist, 0, "Unknown", 32), "Unknown"},
		{site("").user("alice", 32), "alice"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	for raw, want := range map[string]site{"": "", "https://fm.elisiei.cc/": "https://fm.elisiei.cc", " http://localhost:5173 ": "http://localhost:5173"} {
		if got, err := websiteOf(raw); err != nil || got != want {
			t.Errorf("websiteOf(%q) = %q, %v", raw, got, err)
		}
	}
	for _, bad := range []string{"fm.elisiei.cc", "ftp://fm.elisiei.cc", "https://", "https://fm.elisiei.cc/?x=1", "javascript:alert(1)"} {
		if _, err := websiteOf(bad); err == nil {
			t.Errorf("websiteOf(%q) accepted", bad)
		}
	}
}

func TestLinksInViews(t *testing.T) {
	ctx := context.Background()
	b := socialBot(t)
	b.site = testSite
	guild := snowflake.ID(100)

	// Who Knows in a server: the mention, then the FmTracker name linked to the profile.
	v := mustView(t)(b.whoKnows(ctx, asker{user: 1, guild: &guild}, kindArtist, "id:7", false))
	contains(t, "server who knows", v, "## [Architects](<https://fm.example/artist/7>)",
		"👑 <@2> [bob](<https://fm.example/user/bob>) · 80 plays", "🥈 <@1> **[alice](<https://fm.example/user/alice>)** · 50 plays")
	// Globally: no mentions.
	v = mustView(t)(b.whoKnows(ctx, asker{user: 1, guild: &guild}, kindArtist, "id:7", true))
	contains(t, "global who knows", v, "👑 [dan](<https://fm.example/user/dan>) · 120 plays")
	if body := rendered(t, v.update()); strings.Contains(body, "<@") {
		t.Errorf("global list mentions members: %s", body)
	}

	// Overviews link the item and its top tracks, and have a button to its page.
	v = mustView(t)(b.overview(ctx, asker{user: 1, guild: &guild}, kindArtist, "id:7"))
	contains(t, "overview", v, "[Seeing Red](<https://fm.example/track/9>)", `"url":"https://fm.example/artist/7"`, "👑 <@2> [bob](<https://fm.example/user/bob>) 80")

	// Top lists link the user and each entry; years have no page.
	top := renderTop(topView{Site: testSite, Owner: 1, Target: 1, Username: "alice", Kind: kindYear, Period: periodOf("all"), Page: 1,
		Items: []fmtracker.TopItem{{ID: 2019, Name: "2019", Totals: fmtracker.Totals{Plays: 3}}}})
	contains(t, "top years", top, "## [alice](<https://fm.example/user/alice>)", "**2019** · 3 plays")

	// /fm links the track, artist, album and user.
	fm := renderPlaying(playing{Site: testSite, Username: "alice", Target: 1, Live: true, Track: "Seeing Red", TrackID: 9, Artist: "Architects", ArtistID: 7,
		Album: &fmtracker.Titled{ID: 11, Title: "The Sky"}, At: time.Now().Unix()})
	contains(t, "fm", fm, "[alice](<https://fm.example/user/alice>) · now playing", "## [Seeing Red](<https://fm.example/track/9>)",
		"by **[Architects](<https://fm.example/artist/7>)**", "on *[The Sky](<https://fm.example/album/11>)*")
}

// Links that would push a view past Discord's text limit are left out rather than break it.
func TestLinksGiveWayToTheTextLimit(t *testing.T) {
	long := strings.Repeat("*_[]<>#", 40) // every character escaped
	var scrobbles []fmtracker.Scrobble
	for i := range recentPageSize {
		scrobbles = append(scrobbles, fmtracker.Scrobble{ListenedAt: fmtracker.Timestamp{Time: time.Unix(int64(1700000000-i), 0)},
			Artist: fmtracker.Named{ID: 7, Name: long}, Track: fmtracker.Titled{ID: 9, Title: long}, Album: &fmtracker.Titled{ID: 11, Title: long}})
	}
	r := recentView{Owner: 1, Target: 1, Username: "alice", Page: 1, Scrobbles: scrobbles}
	r.Site = testSite
	if linkedLen := textLength(renderRecent(r)); linkedLen <= maxText {
		t.Fatalf("the test page is %d long with links: not long enough to test the limit", linkedLen)
	}
	v := fitted(testSite, func(s site) view { r.Site = s; return renderRecent(r) })
	if n := textLength(v); n > maxText || strings.Contains(rendered(t, v.update()), "https://fm.example") {
		t.Fatalf("fitted page is %d long, links kept: %v", n, n > maxText)
	}
	checkLimits(t, "recent without links", v)

	// A page that fits keeps its links.
	r.Scrobbles = scrobbles[:1]
	if v := fitted(testSite, func(s site) view { r.Site = s; return renderRecent(r) }); !strings.Contains(rendered(t, v.update()), "https://fm.example/track/9") {
		t.Fatal("a short page lost its links")
	}
}
