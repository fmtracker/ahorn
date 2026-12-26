package canvas

import (
	"image"
	"image/color"
	"image/draw"
	"strconv"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	"github.com/elisiei/ahorn/internal/fonts"
)

// Board is the image card of a social view: a heading beside the cover, then ranked rows with a
// bar for each one's share, then a footer.
type Board struct {
	Cover    []byte     // JPEG, PNG or WebP: blurred behind everything and shown at the top right
	Accent   color.RGBA // made vivid for the dark card
	Kicker   string     // a small line above the title, drawn in capitals
	Title    string
	Subtitle string
	Stats    string // a line in the accent colour
	Rows     []Row
	Empty    string // in place of rows when there are none
	Footer   string
	Legend   []Legend // what the two colours of rows with two figures stand for
	// Lang is the language of names whose own characters do not tell, such as an artist's
	// country gives; Unknown takes it from the board's other text. See fonts.Lang.
	Lang fonts.Lang
}

// Row is one entry of a board.
type Row struct {
	Rank      int    // 0 draws no badge
	Name      string // the main text
	Sub       string // dimmer, after the name
	Note      string // dimmer, before the figures
	Value     string // the figure, at the right
	Share     float64
	Value2    string // a second figure, in the second colour; with Share2, two bars instead of one
	Share2    float64
	Highlight bool // the viewer's own row
	Gap       bool // rows were left out before this one
}

// Legend names one of a board's two colours.
type Legend struct {
	Label  string
	Second bool
}

// Layout, in pixels.
const (
	boardW      = 800
	boardPad    = 36
	boardRadius = 26
	coverSize   = 140
	rowH        = 54
	rowGap      = 6
	gapH        = 24
	badge       = 30
)

var (
	base      = color.RGBA{0x17, 0x18, 0x1d, 0xff}
	second    = color.RGBA{0x8f, 0xd3, 0xff, 0xff}
	white     = color.RGBA{0xff, 0xff, 0xff, 0xff}
	gold      = color.RGBA{0xf5, 0xc5, 0x42, 0xff}
	silver    = color.RGBA{0xc9, 0xcf, 0xd8, 0xff}
	bronze    = color.RGBA{0xd9, 0x92, 0x55, 0xff}
	badgeText = color.RGBA{0x1b, 0x1c, 0x21, 0xff}
)

// faded is white at alpha a (0 to 1).
func faded(a float64) color.NRGBA { return color.NRGBA{0xff, 0xff, 0xff, uint8(a * 255)} }

func tint(c color.RGBA, a float64) color.NRGBA { return color.NRGBA{c.R, c.G, c.B, uint8(a * 255)} }

type boardFaces struct {
	kicker, title, subtitle, stats, name, sub, note, value, rank, footer font.Face
}

// newBoardFaces are the board's faces, the heading's with lang as the language of its names that
// do not tell their own; rows and the footer are independent of it.
func newBoardFaces(lang fonts.Lang) boardFaces {
	heading := func(f *opentype.Font, size float64) font.Face { return fonts.FaceIn(f, size, lang) }
	return boardFaces{
		kicker: heading(fonts.SemiBold, 14), title: heading(fonts.Bold, 40), subtitle: heading(fonts.Medium, 20),
		stats: heading(fonts.SemiBold, 17), name: fonts.Face(fonts.SemiBold, 19), sub: fonts.Face(fonts.Medium, 16),
		note: fonts.Face(fonts.Medium, 15), value: fonts.Face(fonts.Bold, 19), rank: fonts.Face(fonts.Bold, 15),
		footer: fonts.Face(fonts.Medium, 15),
	}
}

// Render draws the board as PNG.
func Render(b Board) ([]byte, error) {
	var cover image.Image
	if len(b.Cover) > 0 {
		cover, _ = Decode(b.Cover) // a cover that cannot be read is left out
	}
	accent := Vivid(b.Accent)
	f := newBoardFaces(b.lang())

	// Heights first: the heading, the rows, the footer.
	textRight := boardW - boardPad
	if cover != nil {
		textRight -= coverSize + 28
	}
	y := boardPad + 16 // the kicker's baseline
	lines := []int{y}
	y += 46
	lines = append(lines, y) // title
	if b.Subtitle != "" {
		y += 32
		lines = append(lines, y)
	}
	if b.Stats != "" {
		y += 30
		lines = append(lines, y)
	}
	headEnd := y + 28
	if cover != nil {
		headEnd = max(headEnd, boardPad+coverSize+28)
	}
	rowsH := 0
	for _, r := range b.Rows {
		if r.Gap {
			rowsH += gapH
		}
		rowsH += rowH + rowGap
	}
	if len(b.Rows) == 0 {
		rowsH = 64
	}
	footerY := headEnd + rowsH + 22
	height := footerY + boardPad - 4
	if b.Footer == "" && len(b.Legend) == 0 {
		height = headEnd + rowsH + boardPad - rowGap - 12
	}

	img := image.NewRGBA(image.Rect(0, 0, boardW, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(base), image.Point{}, draw.Src)
	if cover != nil {
		Wash(img, cover, 60, 0.08, 10, 0.62)
		// Darker towards the bottom, where the rows are, so they read on any cover.
		shadeDown(img, 0.38, 0.82)
		DrawRounded(img, cover, image.Rect(boardW-boardPad-coverSize, boardPad, boardW-boardPad, boardPad+coverSize), 18)
	}

	// The heading.
	width := fixed.I(textRight - boardPad)
	kicker := strings.ToUpper(b.Kicker)
	spaced(img, f.kicker, boardPad, lines[0], faded(0.6), fitSpaced(f.kicker, kicker, textRight-boardPad, 1.4), 1.4)
	Text(img, f.title, boardPad, lines[1], white, Fit(f.title, b.Title, width))
	i := 2
	if b.Subtitle != "" {
		Text(img, f.subtitle, boardPad, lines[i], faded(0.82), Fit(f.subtitle, b.Subtitle, width))
		i++
	}
	if b.Stats != "" {
		Text(img, f.stats, boardPad, lines[i], accent, Fit(f.stats, b.Stats, width))
	}

	// The rows.
	y = headEnd
	if len(b.Rows) == 0 && b.Empty != "" {
		Text(img, f.subtitle, boardPad, y+38, faded(0.6), Fit(f.subtitle, b.Empty, fixed.I(boardW-2*boardPad)))
	}
	for _, r := range b.Rows {
		if r.Gap {
			for d := range 3 { // three dots: rows left out
				FillRounded(img, image.Rect(boardW/2-14+d*12, y+gapH/2-6, boardW/2-10+d*12, y+gapH/2-2), 2, faded(0.35))
			}
			y += gapH
		}
		drawRow(img, f, r, image.Rect(boardPad, y, boardW-boardPad, y+rowH), accent)
		y += rowH + rowGap
	}

	// The footer: text at the left, the legend or the name of the bot at the right.
	if b.Footer != "" || len(b.Legend) > 0 {
		right := boardW - boardPad
		for k := len(b.Legend) - 1; k >= 0; k-- {
			l := b.Legend[k]
			c := accent
			if l.Second {
				c = second
			}
			x := TextRight(img, f.footer, right, footerY, faded(0.75), l.Label)
			FillRounded(img, image.Rect(x-16, footerY-11, x-6, footerY-1), 3, c)
			right = x - 30
		}
		if len(b.Legend) == 0 {
			right = TextRight(img, f.footer, right, footerY, faded(0.35), "ahorn") - 24
		}
		Text(img, f.footer, boardPad, footerY, faded(0.55), Fit(f.footer, b.Footer, fixed.I(right-boardPad)))
	}
	return PNG(ClipRounded(img, boardRadius))
}

func drawRow(img *image.RGBA, f boardFaces, r Row, box image.Rectangle, accent color.RGBA) {
	// A row's names belong together: one that tells its language tells it for the others, such
	// as kana in the subtitle for a name in kanji alone. Rows are not one another's.
	if lang := r.lang(); lang != fonts.Unknown {
		f.name, f.sub, f.note = fonts.In(f.name, lang), fonts.In(f.sub, lang), fonts.In(f.note, lang)
	}
	fill := faded(0.05)
	if r.Highlight {
		fill = tint(accent, 0.2)
	}
	FillRounded(img, box, 14, fill)
	if r.Highlight {
		FillRounded(img, image.Rect(box.Min.X, box.Min.Y+10, box.Min.X+4, box.Max.Y-10), 2, accent)
	}
	baseline := box.Min.Y + 31
	x := box.Min.X + 14
	if r.Rank > 0 {
		c, text := color.Color(faded(0.12)), color.Color(white)
		switch r.Rank {
		case 1:
			c, text = gold, badgeText
		case 2:
			c, text = silver, badgeText
		case 3:
			c, text = bronze, badgeText
		}
		top := box.Min.Y + (rowH-badge)/2 - 3
		FillRounded(img, image.Rect(x, top, x+badge, top+badge), badge/2, c)
		label := strconv.Itoa(r.Rank)
		if r.Rank > 999 {
			label = "…"
		}
		Text(img, f.rank, x+(badge-Width(f.rank, label))/2, top+badge/2+5, text, label)
		x += badge + 12
	}

	// The figures at the right, then the note before them.
	right := box.Max.X - 14
	if r.Value2 != "" {
		right = TextRight(img, f.value, right, baseline, second, r.Value2) - 12
		right = TextRight(img, f.value, right, baseline, accent, r.Value) - 16
	} else if r.Value != "" {
		right = TextRight(img, f.value, right, baseline, white, r.Value) - 16
	}
	if r.Note != "" {
		note := Fit(f.note, r.Note, fixed.I(min(240, max(0, right-x-120))))
		if note != "…" {
			right = TextRight(img, f.note, right, baseline, faded(0.55), note) - 16
		}
	}
	name := Fit(f.name, r.Name, fixed.I(max(0, right-x)))
	end := Text(img, f.name, x, baseline, white, name)
	if r.Sub != "" && right-end > 60 {
		Text(img, f.sub, end+10, baseline, faded(0.55), Fit(f.sub, r.Sub, fixed.I(right-end-10)))
	}

	// The bars.
	barL, barR := x, box.Max.X-14
	bar := func(y, h int, share float64, c color.RGBA) {
		FillRounded(img, image.Rect(barL, y, barR, y+h), float64(h)/2, faded(0.08))
		if w := int(float64(barR-barL) * min(1, max(0, share))); w >= h {
			FillRounded(img, image.Rect(barL, y, barL+w, y+h), float64(h)/2, c)
		}
	}
	switch {
	case r.Value2 != "":
		bar(box.Min.Y+38, 3, r.Share, accent)
		bar(box.Min.Y+44, 3, r.Share2, second)
	case r.Share > 0:
		bar(box.Min.Y+40, 4, r.Share, accent)
	}
}

// spaced draws s with tracking pixels between letters, as small capitals read cramped otherwise.
func spaced(dst draw.Image, face font.Face, x, y int, c color.Color, s string, tracking float64) {
	face = fonts.For(face, s)
	d := font.Drawer{Dst: dst, Src: image.NewUniform(c), Face: face, Dot: fixed.P(x, y)}
	for _, r := range s {
		d.DrawString(string(r))
		d.Dot.X += fixed.Int26_6(tracking * 64)
	}
}

// fitSpaced is Fit for text drawn with spaced.
func fitSpaced(face font.Face, s string, width int, tracking float64) string {
	measure := func(s string) int {
		return Width(face, s) + int(tracking*float64(len([]rune(s))))
	}
	if measure(s) <= width {
		return s
	}
	r := []rune(s)
	for len(r) > 0 {
		r = r[:len(r)-1]
		if cut := strings.TrimRight(string(r), " ") + "…"; measure(cut) <= width {
			return cut
		}
	}
	return "…"
}

// shadeDown lays black over img, from top alpha at its top to bottom alpha at its bottom. It
// blends as drawing black through a mask of that ramp would, a row at a time, as each row has a
// single alpha.
func shadeDown(img *image.RGBA, top, bottom float64) {
	b := img.Bounds()
	height := b.Max.Y
	for y := max(b.Min.Y, 0); y < b.Max.Y; y++ {
		t := float64(y) / float64(max(1, height))
		ma := uint32(uint8(255*(top+(bottom-top)*t))) * 0x101
		a := (0xffff - ma) * 0x101
		row := img.Pix[img.PixOffset(b.Min.X, y):][:4*b.Dx()]
		for i := 0; i < len(row); i += 4 {
			p := row[i : i+4 : i+4]
			p[0] = uint8(uint32(p[0]) * a / 0xffff >> 8)
			p[1] = uint8(uint32(p[1]) * a / 0xffff >> 8)
			p[2] = uint8(uint32(p[2]) * a / 0xffff >> 8)
			p[3] = uint8((uint32(p[3])*a + 0xffff*ma) / 0xffff >> 8)
		}
	}
}

// lang is the language of the heading's names that do not tell their own: Lang, else the first
// the heading's other text tells. Rows are each their own: see drawRow.
func (b Board) lang() fonts.Lang {
	if b.Lang != fonts.Unknown {
		return b.Lang
	}
	return fonts.Hint(b.Title, b.Subtitle, b.Kicker, b.Stats)
}

// lang is the language the row's names tell together, Unknown when none does.
func (r Row) lang() fonts.Lang { return fonts.Hint(r.Name, r.Sub, r.Note) }
