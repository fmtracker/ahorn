package canvas

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"golang.org/x/image/math/fixed"

	"github.com/elisiei/ahorn/internal/fonts"
)

func testCover(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := range 48 {
		for x := range 64 {
			img.Set(x, y, color.RGBA{uint8(x * 4), 60, uint8(y * 5), 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFit(t *testing.T) {
	face := fonts.Face(fonts.SemiBold, 20)
	max := fixed.I(Width(face, "Short"))
	if got := Fit(face, "Short", max); got != "Short" {
		t.Errorf("fitting text changed to %q", got)
	}
	got := Fit(face, "Short  and then some more", max)
	if fixed.I(Width(face, got)) > max || !strings.HasSuffix(got, "…") {
		t.Errorf("Fit = %q", got)
	}
	if got := Fit(face, "Anything", 0); got != "…" {
		t.Errorf("Fit to nothing = %q", got)
	}
}

func TestBoard(t *testing.T) {
	long := strings.Repeat("Very long name ", 12)
	rows := []Row{
		{Rank: 1, Name: "alice", Value: "1,234", Share: 1, Highlight: true},
		{Rank: 2, Name: long, Sub: long, Note: long, Value: "999,999", Share: 0.5},
		{Rank: 3, Name: "Живая запись", Value: "12", Value2: "40", Share: 0.1, Share2: 0.4},
		{Rank: 1234, Name: "far below", Value: "1", Share: 0.001, Gap: true},
	}
	for name, b := range map[string]Board{
		"full":    {Cover: testCover(t), Accent: color.RGBA{200, 40, 40, 255}, Kicker: "Who knows · in a server", Title: long, Subtitle: "by someone", Stats: "4 listeners", Rows: rows, Footer: long, Legend: []Legend{{"alice", false}, {"bob", true}}},
		"plain":   {Title: "No cover", Rows: rows[:1]},
		"empty":   {Title: "Nobody", Empty: "Nobody has played this yet."},
		"bad art": {Cover: []byte("<svg/>"), Title: "Broken cover", Footer: "footer"},
	} {
		out, err := Render(b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		img, err := png.Decode(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if b := img.Bounds(); b.Dx() != boardW || b.Dy() < 150 || b.Dy() > 1400 {
			t.Errorf("%s: size %v", name, b)
		}
		if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
			t.Errorf("%s: corner not rounded", name)
		}
	}
	// More rows, a taller board.
	short, _ := Render(Board{Title: "x", Rows: rows[:1]})
	tall, _ := Render(Board{Title: "x", Rows: append(rows[:1:1], rows[1], rows[2])})
	hs, _ := png.DecodeConfig(bytes.NewReader(short))
	ht, _ := png.DecodeConfig(bytes.NewReader(tall))
	if ht.Height-hs.Height != 2*(rowH+rowGap) {
		t.Errorf("two more rows add %d pixels", ht.Height-hs.Height)
	}
}

func TestBoardLanguage(t *testing.T) {
	for _, c := range []struct {
		b    Board
		want fonts.Lang
	}{
		{Board{Title: "米津玄師", Subtitle: "ハチ"}, fonts.Japanese},
		{Board{Title: "米津玄師", Rows: []Row{{Name: "ハチ"}}}, fonts.Unknown}, // rows do not tell for the heading
		{Board{Title: "周杰倫", Stats: "我们的歌"}, fonts.Chinese},
		{Board{Title: "周杰倫", Lang: fonts.Chinese, Rows: []Row{{Name: "うっせぇわ"}}}, fonts.Chinese},
		{Board{Title: "Ado"}, fonts.Unknown},
	} {
		if got := c.b.lang(); got != c.want {
			t.Errorf("%q: lang %v, want %v", c.b.Title, got, c.want)
		}
	}
}

func TestRowLanguage(t *testing.T) {
	for _, c := range []struct {
		r    Row
		want fonts.Lang
	}{
		{Row{Name: "米津玄師", Sub: "ハチ"}, fonts.Japanese},
		{Row{Name: "周杰倫", Note: "我们的歌"}, fonts.Chinese},
		{Row{Name: "아이유", Sub: "直"}, fonts.Korean},
		{Row{Name: "米津玄師"}, fonts.Unknown},
	} {
		if got := c.r.lang(); got != c.want {
			t.Errorf("%q: %v, want %v", c.r.Name, got, c.want)
		}
	}
}
