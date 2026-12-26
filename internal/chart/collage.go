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
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	_ "golang.org/x/image/webp"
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
	for i, t := range tiles {
		x, y := i%cols*TileSize, i/cols*TileSize
		drawTile(img, image.Rect(x, y, x+TileSize, y+TileSize), t, faces)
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
	face := func(f *opentype.Font, size float64) font.Face {
		face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
		if err != nil {
			panic(err) // the embedded fonts always parse
		}
		return face
	}
	return tileFaces{title: face(bold, 19), sub: face(medium, 15), note: face(semibold, 13), initial: face(bold, 96)}
}

func drawTile(dst *image.RGBA, r image.Rectangle, t Tile, f tileFaces) {
	cover, _, err := image.Decode(bytes.NewReader(t.Cover))
	if t.Cover == nil || err != nil {
		placeholder(dst, r, t.Title, f.initial)
	} else {
		// Fill the square, cropping the longer side of covers that are not square.
		b := cover.Bounds()
		side := min(b.Dx(), b.Dy())
		src := image.Rect(b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2, 0, 0)
		src.Max = src.Min.Add(image.Pt(side, side))
		xdraw.CatmullRom.Scale(dst, r, cover, src, xdraw.Src, nil)
	}

	// A shade under the text, from clear to 88% black, so names read on any cover.
	shadeTop := r.Max.Y - TileSize*55/100
	draw.DrawMask(dst, image.Rect(r.Min.X, shadeTop, r.Max.X, r.Max.Y), image.NewUniform(color.Black), image.Point{},
		verticalFade{y0: shadeTop, y1: r.Max.Y, max: 0xe0}, image.Point{r.Min.X, shadeTop}, draw.Over)

	const pad = 14
	width := fixed.I(TileSize - 2*pad)
	y := r.Max.Y - pad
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
		text := fit(l.face, l.text, width)
		// A soft shadow first, for covers busy right under the text.
		shadow := font.Drawer{Dst: dst, Src: image.NewUniform(color.NRGBA{0, 0, 0, 0x90}), Face: l.face, Dot: fixed.P(r.Min.X+pad+1, y+1)}
		shadow.DrawString(text)
		d := font.Drawer{Dst: dst, Src: image.NewUniform(l.col), Face: l.face, Dot: fixed.P(r.Min.X+pad, y)}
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
	w := font.MeasureString(face, initial)
	d := font.Drawer{Dst: dst, Src: image.NewUniform(color.NRGBA{0xff, 0xff, 0xff, 0x70}), Face: face,
		Dot: fixed.Point26_6{X: fixed.I(r.Min.X+TileSize/2) - w/2, Y: fixed.I(r.Min.Y + TileSize*52/100)}}
	d.DrawString(initial)
}

// fit shortens s with an ellipsis until it is at most width wide.
func fit(face font.Face, s string, width fixed.Int26_6) string {
	s = strings.Join(strings.Fields(s), " ")
	if font.MeasureString(face, s) <= width {
		return s
	}
	for s != "" {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
		if cut := strings.TrimRight(s, " ") + "…"; font.MeasureString(face, cut) <= width {
			return cut
		}
	}
	return "…"
}

// verticalFade is an alpha mask going from clear at y0 to max at y1.
type verticalFade struct {
	y0, y1 int
	max    uint8
}

func (v verticalFade) ColorModel() color.Model { return color.AlphaModel }
func (v verticalFade) Bounds() image.Rectangle { return image.Rect(-1e9, v.y0, 1e9, v.y1) }
func (v verticalFade) At(_, y int) color.Color {
	t := float64(y-v.y0) / float64(max(1, v.y1-v.y0))
	return color.Alpha{uint8(float64(v.max) * t * t)} // eased, so the shade starts softly
}
