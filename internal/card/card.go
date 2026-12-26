// Package card draws the image card of /fm canvas:true: the cover blurred into the background,
// the cover itself, and the track, artist, album and user. It is a port of the canvas-constructor
// card, with the same layout and size, in Manrope.
package card

import (
	"hash/fnv"
	"image"
	"image/color"
	"math"
	"math/rand/v2"

	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"

	"github.com/elisiei/ahorn/internal/canvas"
	"github.com/elisiei/ahorn/internal/fonts"
)

// Layout, in pixels: 782×317 is already wider than Discord shows it.
const (
	width     = 782
	height    = 317
	radius    = 20
	blurScale = 0.1
	blurSigma = 15
	overflow  = 50 // the blurred background reaches this far past each edge, hiding its rim
	bgAlpha   = 0.85
	noise     = 0.05
	shade     = 0.82 // opacity of the gradient over the left side

	coverX, coverY, coverSize, coverRadius = 496, 34, 250, 15
	textX                                  = 34
	maxTextW                               = coverX - textX - 16
)

// The four lines: size and weight as in the original (its 400 is Manrope Medium, its 600
// SemiBold), y on the baseline except for the user line, which hangs from its top.
var (
	userLine   = line{y: 34, size: 16, semibold: false, col: color.NRGBA{255, 255, 255, 140}, top: true}
	nameLine   = line{y: 152, size: 48, semibold: true, col: color.NRGBA{255, 255, 255, 255}}
	artistLine = line{y: 224, size: 24, semibold: false, col: color.NRGBA{255, 255, 255, 217}}
	albumLine  = line{y: 260, size: 16, semibold: false, col: color.NRGBA{255, 255, 255, 140}}
	shadeColor = color.NRGBA{0x1e, 0x1e, 0x1e, 0xff}
)

type line struct {
	y, size  float64
	semibold bool
	col      color.NRGBA
	top      bool
}

// face is the line's font at its size; each render has its own, as faces are not safe for
// concurrent use.
func (l line) face(lang fonts.Lang) font.Face {
	if l.semibold {
		return fonts.FaceIn(fonts.SemiBold, l.size, lang)
	}
	return fonts.FaceIn(fonts.Medium, l.size, lang)
}

// FM is what the card shows.
type FM struct {
	Cover                     []byte // JPEG, PNG or WebP
	Name, Artist, Album, User string
	// Lang is the language of names whose own characters do not tell, such as the artist's
	// country gives; Unknown takes it from the other names. See fonts.Lang.
	Lang fonts.Lang
}

// Render draws the card as PNG. The same input always gives the same image.
func Render(f FM) ([]byte, error) {
	cover, err := canvas.Decode(f.Cover)
	if err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))

	canvas.Wash(img, cover, overflow, blurScale, blurSigma, bgAlpha)
	grain(img, seed(f))
	shadeLeft(img)
	canvas.DrawRounded(img, cover, image.Rect(coverX, coverY, coverX+coverSize, coverY+coverSize), coverRadius)

	lang := f.Lang
	if lang == fonts.Unknown {
		lang = fonts.Hint(f.Name, f.Artist, f.Album, f.User)
	}
	text(img, userLine, lang, "@"+f.User)
	text(img, nameLine, lang, f.Name)
	text(img, artistLine, lang, f.Artist)
	if f.Album != "" {
		text(img, albumLine, lang, f.Album)
	}
	return canvas.PNG(canvas.ClipRounded(img, radius))
}

// grain adds the same random shift to the red, green and blue of each pixel, up to ±noise/2 of
// the range, as the original does on unpremultiplied colour.
func grain(img *image.RGBA, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	p := img.Pix
	// The unpremultiplied values for the alpha last seen, worked out as they are needed: most
	// pixels of a card share one alpha.
	var un [256]float64
	var known [256]bool
	last := -1.0
	for i := 0; i < len(p); i += 4 {
		n := (rng.Float64() - 0.5) * 255 * noise
		a := float64(p[i+3])
		if a == 0 {
			continue
		}
		if a != last {
			known, last = [256]bool{}, a
		}
		for c := range 3 {
			v := p[i+c]
			if !known[v] {
				un[v], known[v] = float64(v)*255/a, true
			}
			u := min(255, max(0, un[v]+n))
			p[i+c] = uint8(math.Round(u * a / 255))
		}
	}
}

// seed makes the grain depend on the card's content only.
func seed(f FM) uint64 {
	h := fnv.New64a()
	for _, s := range []string{f.Name, f.Artist, f.Album, f.User} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	h.Write(f.Cover)
	return h.Sum64()
}

// shadeLeft lays the dark gradient that keeps the text readable: solid to 45% of the width, 60%
// at 65%, gone at the right edge, all at 82% opacity.
func shadeLeft(img *image.RGBA) {
	W := img.Bounds().Dx()
	// Each column's colour, premultiplied as drawing it would, and what is left of what is under.
	type column struct{ r, g, b, a, keep uint32 }
	cols := make([]column, W)
	for x := range W {
		t := (float64(x) + 0.5) / float64(W)
		var a float64
		switch {
		case t <= 0.45:
			a = 1
		case t <= 0.65:
			a = 1 - 0.4*(t-0.45)/0.2
		default:
			a = 0.6 * (1 - (t-0.65)/0.35)
		}
		c := shadeColor
		c.A = uint8(math.Round(a * shade * 255))
		r, g, b, ca := c.RGBA()
		cols[x] = column{r, g, b, ca, (0xffff - ca) * 0x101}
	}
	// Row by row, with the arithmetic of drawing each column's colour over the image.
	for y := range img.Bounds().Dy() {
		row := img.Pix[img.PixOffset(0, y):][:4*W]
		for x, c := range cols {
			p := row[4*x : 4*x+4 : 4*x+4]
			p[0] = uint8((uint32(p[0])*c.keep/0xffff + c.r) >> 8)
			p[1] = uint8((uint32(p[1])*c.keep/0xffff + c.g) >> 8)
			p[2] = uint8((uint32(p[2])*c.keep/0xffff + c.b) >> 8)
			p[3] = uint8((uint32(p[3])*c.keep/0xffff + c.a) >> 8)
		}
	}
}

func text(dst *image.RGBA, l line, lang fonts.Lang, s string) {
	face := l.face(lang)
	y := int(l.y)
	if l.top {
		y += face.Metrics().Ascent.Ceil()
	}
	canvas.Text(dst, face, textX, y, l.col, canvas.Fit(face, s, fixed.I(maxTextW)))
}
