package bot

import (
	"context"
	"image/png"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// checkBoard checks an image answer: one PNG attached and shown, the controls kept, within
// Discord's limits.
func checkBoard(t *testing.T, name string, v view, ok bool, controls ...string) {
	t.Helper()
	if !ok {
		t.Fatalf("%s failed: %s", name, rendered(t, v.update()))
	}
	checkLimits(t, name, v)
	if len(v.Files) != 1 || v.Files[0].Name != boardFile {
		t.Fatalf("%s: files %v", name, v.Files)
	}
	if _, err := png.Decode(v.Files[0].Reader); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	body := rendered(t, v.update())
	for _, want := range append([]string{"attachment://board.png"}, controls...) {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing %q in %s", name, want, body)
		}
	}
	if strings.Contains(body, "\"type\":10") {
		t.Errorf("%s repeats the image as text", name)
	}
}

func TestSocialCanvas(t *testing.T) {
	ctx := context.Background()
	b := socialBot(t)
	guild := snowflake.ID(100)
	a := asker{user: 1, guild: &guild, canvas: true}

	v, ok := b.whoKnows(ctx, a, kindArtist, "id:7", false)
	checkBoard(t, "who knows", v, ok, `"/wk/g/artist/7"`, `"/ov/artist/7"`)
	if alt := rendered(t, v.update()); !strings.Contains(alt, "artist · who knows in this server: Architects") || !strings.Contains(alt, "BOB 80") {
		t.Errorf("alt text: %s", alt)
	}
	v, ok = b.whoKnows(ctx, a, kindArtist, "id:7", true)
	checkBoard(t, "global who knows", v, ok, `"/wk/s/artist/7"`)

	v, ok = b.serverTop(ctx, a, kindArtist, 1)
	checkBoard(t, "server", v, ok, `"/srvwk/artist"`, `"/srvc/1/artist/0"`)

	v, ok = b.crownsPage(ctx, a, 2, "BOB", 1)
	checkBoard(t, "crowns", v, ok)

	fb, _ := featureBot(t)
	v, ok = fb.taste(ctx, 1, linkOf(t, fb, "1"), linkOf(t, fb, "2"), periodOf("all"), true)
	checkBoard(t, "taste", v, ok)
	v, ok = fb.neighbours(ctx, linkOf(t, fb, "1"), true)
	checkBoard(t, "neighbours", v, ok, `"/nbtaste"`)
}

func TestBoardsFromViews(t *testing.T) {
	w := whoKnowsView{Item: item{Kind: kindAlbum, Name: "The Sky", Artist: "Architects"}, Scope: "Server", Viewer: "1",
		Rows: []wkRow{{UserID: "2", Name: "bob", Plays: 80}, {UserID: "3", Name: "cara", Plays: 40}}, ViewerName: "alice", ViewerPlays: 5, ViewerRank: 9,
		Listeners: 3, Plays: 125}
	bd := whoKnowsBoard(w)
	if bd.Subtitle != "by Architects" || bd.Kicker != "album · who knows in Server" || len(bd.Rows) != 3 {
		t.Fatalf("board = %+v", bd)
	}
	if last := bd.Rows[2]; !last.Gap || !last.Highlight || last.Rank != 9 || last.Share != 5.0/80 {
		t.Fatalf("viewer row = %+v", last)
	}
	if bd.Rows[0].Share != 1 || bd.Rows[1].Share != 0.5 {
		t.Fatalf("shares = %v, %v", bd.Rows[0].Share, bd.Rows[1].Share)
	}
	tb := tasteBoard(tasteView{Me: "a", Them: "b", Period: periodOf("all"), Shared: []sharedArtist{{Name: "x", Mine: 10, Their: 40}}})
	if r := tb.Rows[0]; r.Share != 0.25 || r.Share2 != 1 || tb.Title != "No taste score yet" || len(tb.Legend) != 2 {
		t.Fatalf("taste board = %+v", tb)
	}
}

func TestCanvasOptions(t *testing.T) {
	has := func(opts []discord.ApplicationCommandOption) bool {
		for _, o := range opts {
			if b, ok := o.(discord.ApplicationCommandOptionBool); ok && b.Name == "canvas" {
				return true
			}
		}
		return false
	}
	for _, c := range Commands(false) {
		cmd := c.(discord.SlashCommandCreate)
		switch cmd.Name {
		case "whoknows", "globalwhoknows", "server":
			for _, o := range cmd.Options {
				if sub := o.(discord.ApplicationCommandOptionSubCommand); !has(sub.Options) {
					t.Errorf("/%s %s has no canvas option", cmd.Name, sub.Name)
				}
			}
		case "crowns", "taste", "neighbours", "fm":
			if !has(cmd.Options) {
				t.Errorf("/%s has no canvas option", cmd.Name)
			}
		}
	}
}
