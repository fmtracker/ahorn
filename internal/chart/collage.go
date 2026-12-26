package chart

import (
	"bytes"
	"hash/fnv"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png" // covers come as JPEG, PNG or WebP
	"strings"
	"unicode"
	"unicode/utf8"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
	_ "golang.org/x/image/webp"

	"github.com/elisiei/ahorn/internal/fonts"
)

// Tile is one album of a collage.
type Tile struct {
	Cover    []byte // JPEG, PNG or WebP; nil draws a placeholder
	Title    string
	Subtitle string // the artist
	Note     string // the play count
}

// TileSize is the side of a collage tile in pixels.
const TileSize = 300

// Collage draws tiles in a grid cols wide, each cover with its names over a shade at the bottom,
// as JPEG: covers compress far better that way than as PNG.
func Collage(tiles []Tile, cols int) ([]byte, error) {
	cols = max(1, cols)
	rows := (len(tiles) + cols - 1) / cols
	img := image.NewRGBA(image.Rect(0, 0, cols*TileSize, max(1, rows)*TileSize))
	draw.Draw(img, img.Bounds(), image.NewUniform(background), image.Point{}, draw.Src)

	faces := collageFaces()
	scalers := map[int]xdraw.Scaler{}
	for i, t := range tiles {
		x, y := i%cols*TileSize, i/cols*TileSize
		drawTile(img, image.Rect(x, y, x+TileSize, y+TileSize), t, faces, scalers)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 88}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type tileFaces struct{ title, sub, note, initial font.Face }

// collageFaces are made per collage: faces are not safe for concurrent use.
func collageFaces() tileFaces {
	face := fonts.Face
	return tileFaces{title: face(bold, 19), sub: face(medium, 15), note: face(semibold, 13), initial: face(bold, 96)}
}

// drawTile draws t into r. scalers has one for each side of cover seen so far: covers mostly
// share one, and a scaler works out its weights once and reuses its buffer.
func drawTile(dst *image.RGBA, r image.Rectangle, t Tile, f tileFaces, scalers map[int]xdraw.Scaler) {
	cover, _, err := image.Decode(bytes.NewReader(t.Cover))
	if t.Cover == nil || err != nil {
		placeholder(dst, r, t.Title, f.initial)
	} else {
		// Fill the square, cropping the longer side of covers that are not square.
		b := cover.Bounds()
		side := min(b.Dx(), b.Dy())
		src := image.Rect(b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2, 0, 0)
		src.Max = src.Min.Add(image.Pt(side, side))
		sc, ok := scalers[side]
		if !ok {
			sc = xdraw.CatmullRom.NewScaler(r.Dx(), r.Dy(), side, side)
			scalers[side] = sc
		}
		sc.Scale(dst, r, cover, src, xdraw.Src, nil)
	}

	// A shade under the text, from clear to 88% black, so names read on any cover.
	fade(dst, image.Rect(r.Min.X, r.Max.Y-TileSize*55/100, r.Max.X, r.Max.Y), 0xe0)

	const pad = 14
	width := fixed.I(TileSize - 2*pad)
	y := r.Max.Y - pad
	lang := fonts.Hint(t.Title, t.Subtitle)
	lines := []struct {
		face font.Face
		col  color.Color
		text string
	}{
		{f.note, color.NRGBA{0xff, 0xff, 0xff, 0xb8}, t.Note},
		{f.sub, color.NRGBA{0xff, 0xff, 0xff, 0xe0}, t.Subtitle},
		{f.title, color.White, t.Title},
	}
	for _, l := range lines { // bottom up
		if l.text == "" {
			continue
		}
		// A tile's names belong together, as a row's on a board: kana in the title tell a kanji
		// artist name is Japanese. Tiles are not one another's.
		face := fonts.For(fonts.In(l.face, lang), l.text)
		text := Fit(face, l.text, width)
		// A soft shadow first, for covers busy right under the text.
		shadow := font.Drawer{Dst: dst, Src: image.NewUniform(color.NRGBA{0, 0, 0, 0x90}), Face: face, Dot: fixed.P(r.Min.X+pad+1, y+1)}
		shadow.DrawString(text)
		d := font.Drawer{Dst: dst, Src: image.NewUniform(l.col), Face: face, Dot: fixed.P(r.Min.X+pad, y)}
		d.DrawString(text)
		y -= l.face.Metrics().Height.Ceil() + 2
	}
}

// placeholder stands in for a missing cover: a colour of its own and the title's initial.
func placeholder(dst *image.RGBA, r image.Rectangle, title string, face font.Face) {
	h := fnv.New32a()
	h.Write([]byte(title))
	hue := float64(h.Sum32() % 360)
	draw.Draw(dst, r, image.NewUniform(fromHSL(hue, 0.35, 0.28)), image.Point{}, draw.Src)
	initial := "?"
	for _, c := range title {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			initial = string(unicode.ToUpper(c))
			break
		}
	}
	face = fonts.For(face, title)
	w := font.MeasureString(face, initial)
	d := font.Drawer{Dst: dst, Src: image.NewUniform(color.NRGBA{0xff, 0xff, 0xff, 0x70}), Face: face,
		Dot: fixed.Point26_6{X: fixed.I(r.Min.X+TileSize/2) - w/2, Y: fixed.I(r.Min.Y + TileSize*52/100)}}
	d.DrawString(initial)
}

// Fit shortens s with an ellipsis until it is at most width wide. Runs of spaces become one.
func Fit(face font.Face, s string, width fixed.Int26_6) string {
	s = strings.Join(strings.Fields(s), " ")
	face = fonts.For(face, s) // Japanese Han forms for Japanese text
	if font.MeasureString(face, s) <= width {
		return s
	}
	if !utf8.ValidString(s) {
		return fitSlowly(face, s, width)
	}
	// The width of s up to each rune, added up as font.MeasureString does: so every cut is
	// measured in one pass, instead of measuring the whole cut again for each rune taken off.
	type stop struct {
		end   int // where the rune ends in s
		width fixed.Int26_6
		last  rune
	}
	var stops []stop
	var w fixed.Int26_6
	prev := rune(-1)
	for i, c := range s {
		if prev >= 0 {
			w += face.Kern(prev, c)
		}
		a, _ := face.GlyphAdvance(c)
		w += a
		prev = c
		stops = append(stops, stop{i + utf8.RuneLen(c), w, c})
	}
	ellipsis, _ := face.GlyphAdvance('…')
	for k := len(stops) - 2; k >= 0; k-- {
		j := k
		for j >= 0 && stops[j].last == ' ' { // spaces before the ellipsis are dropped
			j--
		}
		if j < 0 {
			break
		}
		if stops[j].width+face.Kern(stops[j].last, '…')+ellipsis <= width {
			return s[:stops[j].end] + "…"
		}
	}
	return "…"
}

// fitSlowly is Fit measuring each cut in full, for text that is not valid UTF-8, where runes
// taken off the end need not be the ones read from the start.
func fitSlowly(face font.Face, s string, width fixed.Int26_6) string {
	for s != "" {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
		if cut := strings.TrimRight(s, " ") + "…"; font.MeasureString(face, cut) <= width {
			return cut
		}
	}
	return "…"
}

// fade lays black over r, from clear at its top to alpha most at its bottom. It blends as
// drawing black through a mask of that ramp would, a row at a time, as each row has a single
// alpha.
func fade(dst *image.RGBA, r image.Rectangle, most uint8) {
	y0, y1 := r.Min.Y, r.Max.Y
	r = r.Intersect(dst.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		t := float64(y-y0) / float64(max(1, y1-y0))
		ma := uint32(uint8(float64(most)*t*t)) * 0x101 // eased, so the shade starts softly
		a := (0xffff - ma) * 0x101
		row := dst.Pix[dst.PixOffset(r.Min.X, y):][:4*r.Dx()]
		for i := 0; i < len(row); i += 4 {
			p := row[i : i+4 : i+4]
			p[0] = uint8(uint32(p[0]) * a / 0xffff >> 8)
			p[1] = uint8(uint32(p[1]) * a / 0xffff >> 8)
			p[2] = uint8(uint32(p[2]) * a / 0xffff >> 8)
			p[3] = uint8((uint32(p[3])*a + 0xffff*ma) / 0xffff >> 8)
		}
	}
}
