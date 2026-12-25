// Package card draws the image card of /fm canvas:true: the cover blurred into the background,
// the cover itself, and the track, artist, album and user. It is a port of the canvas-constructor
// card, with the same layout and size.
package card

import (
	"bytes"
	_ "embed"
	"hash/fnv"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"math"
	"math/rand/v2"
	"strings"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
	_ "golang.org/x/image/webp"
)

// Layout in the original's units; the image is scale times larger.
const (
	scale     = 1 // as the original: 782×317 is already wider than Discord shows it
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

// The four lines: size and weight as in the original, y on the baseline except for the user
// line, which hangs from its top.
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

// Poppins with Noto Sans for what Poppins lacks, as the original's "Poppins", "NotoSans" stack.
var (
	//go:embed fonts/Poppins-Regular.ttf
	poppinsRegularTTF []byte
	//go:embed fonts/Poppins-SemiBold.ttf
	poppinsSemiBoldTTF []byte
	//go:embed fonts/NotoSans-Regular.ttf
	notoRegularTTF []byte
	//go:embed fonts/NotoSans-SemiBold.ttf
	notoSemiBoldTTF []byte

	poppinsRegular, poppinsSemiBold, notoRegular, notoSemiBold = parse(poppinsRegularTTF), parse(poppinsSemiBoldTTF), parse(notoRegularTTF), parse(notoSemiBoldTTF)
)

func parse(ttf []byte) *opentype.Font {
	f, err := opentype.Parse(ttf)
	if err != nil {
		panic(err) // embedded, so a broken font is a build mistake
	}
	return f
}

// FM is what the card shows.
type FM struct {
	Cover                     []byte // JPEG, PNG or WebP
	Name, Artist, Album, User string
}

// Render draws the card as PNG. The same input always gives the same image.
func Render(f FM) ([]byte, error) {
	cover, _, err := image.Decode(bytes.NewReader(f.Cover))
	if err != nil {
		return nil, err
	}
	W, H := width*scale, height*scale
	img := image.NewRGBA(image.Rect(0, 0, W, H))

	background(img, cover)
	grain(img, seed(f))
	shadeLeft(img)
	roundedImage(img, cover, coverX, coverY, coverSize, coverRadius)

	text(img, userLine, "@"+f.User)
	text(img, nameLine, f.Name)
	text(img, artistLine, f.Artist)
	if f.Album != "" {
		text(img, albumLine, f.Album)
	}

	// Everything is clipped to the card's rounded corners.
	out := image.NewRGBA(img.Bounds())
	draw.DrawMask(out, out.Bounds(), img, image.Point{}, roundedMask(W, H, radius*scale), image.Point{}, draw.Src)

	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// background squeezes the cover to a tenth of the card (overflow included), blurs it and
// stretches it back at 85% opacity: a wash of the cover's colours.
func background(dst *image.RGBA, cover image.Image) {
	ow, oh := width+2*overflow, height+2*overflow
	small := image.NewRGBA(image.Rect(0, 0, int(math.Round(float64(ow)*blurScale)), int(math.Round(float64(oh)*blurScale))))
	xdraw.BiLinear.Scale(small, small.Bounds(), cover, cover.Bounds(), xdraw.Src, nil)
	blurred := gaussian(small, blurSigma)
	target := image.Rect(-overflow*scale, -overflow*scale, (width+overflow)*scale, (height+overflow)*scale)
	xdraw.BiLinear.Scale(dst, target, blurred, blurred.Bounds(), xdraw.Over,
		&xdraw.Options{DstMask: image.NewUniform(color.Alpha{uint8(math.Round(bgAlpha * 255))})})
}

// gaussian blurs separably. Edges repeat outward, so the wash keeps its colour to the rim.
func gaussian(src *image.RGBA, sigma float64) *image.RGBA {
	r := int(math.Ceil(sigma * 3))
	kernel := make([]float64, 2*r+1)
	var sum float64
	for i := range kernel {
		x := float64(i - r)
		kernel[i] = math.Exp(-x * x / (2 * sigma * sigma))
		sum += kernel[i]
	}
	for i := range kernel {
		kernel[i] /= sum
	}
	b := src.Bounds()
	pass := func(in *image.RGBA, dx, dy int) *image.RGBA {
		out := image.NewRGBA(b)
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				var acc [4]float64
				for i, k := range kernel {
					sx := min(max(x+(i-r)*dx, b.Min.X), b.Max.X-1)
					sy := min(max(y+(i-r)*dy, b.Min.Y), b.Max.Y-1)
					p := in.RGBAAt(sx, sy)
					acc[0] += k * float64(p.R)
					acc[1] += k * float64(p.G)
					acc[2] += k * float64(p.B)
					acc[3] += k * float64(p.A)
				}
				out.SetRGBA(x, y, color.RGBA{uint8(math.Round(acc[0])), uint8(math.Round(acc[1])), uint8(math.Round(acc[2])), uint8(math.Round(acc[3]))})
			}
		}
		return out
	}
	return pass(pass(src, 1, 0), 0, 1)
}

// grain adds the same random shift to the red, green and blue of each pixel, up to ±noise/2 of
// the range, as the original does on unpremultiplied colour.
func grain(img *image.RGBA, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	p := img.Pix
	for i := 0; i < len(p); i += 4 {
		n := (rng.Float64() - 0.5) * 255 * noise
		a := float64(p[i+3])
		if a == 0 {
			continue
		}
		for c := range 3 {
			un := float64(p[i+c]) * 255 / a
			un = math.Min(255, math.Max(0, un+n))
			p[i+c] = uint8(math.Round(un * a / 255))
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
		draw.Draw(img, image.Rect(x, 0, x+1, img.Bounds().Dy()), image.NewUniform(c), image.Point{}, draw.Over)
	}
}

// roundedImage draws src scaled into a square with rounded corners.
func roundedImage(dst *image.RGBA, src image.Image, x, y, size, r float64) {
	px, py, ps := int(x*scale), int(y*scale), int(size*scale)
	scaled := image.NewRGBA(image.Rect(0, 0, ps, ps))
	xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), src, src.Bounds(), xdraw.Src, nil)
	z := vector.NewRasterizer(ps, ps)
	roundedPath(z, 0, 0, float32(ps), float32(ps), float32(r*scale))
	z.Draw(dst, image.Rect(px, py, px+ps, py+ps), scaled, image.Point{})
}

func roundedMask(w, h int, r float64) *image.Alpha {
	mask := image.NewAlpha(image.Rect(0, 0, w, h))
	z := vector.NewRasterizer(w, h)
	roundedPath(z, 0, 0, float32(w), float32(h), float32(r))
	z.Draw(mask, mask.Bounds(), image.Opaque, image.Point{})
	return mask
}

func roundedPath(z *vector.Rasterizer, x, y, w, h, r float32) {
	const k = 0.5523 // quarter circles as cubic Béziers
	z.MoveTo(x+r, y)
	z.LineTo(x+w-r, y)
	z.CubeTo(x+w-r+r*k, y, x+w, y+r-r*k, x+w, y+r)
	z.LineTo(x+w, y+h-r)
	z.CubeTo(x+w, y+h-r+r*k, x+w-r+r*k, y+h, x+w-r, y+h)
	z.LineTo(x+r, y+h)
	z.CubeTo(x+r-r*k, y+h, x, y+h-r+r*k, x, y+h-r)
	z.LineTo(x, y+r)
	z.CubeTo(x, y+r-r*k, x+r-r*k, y, x+r, y)
	z.ClosePath()
}

// faces is one size of the font stack: each character comes from Poppins, or from Noto Sans when
// Poppins has no glyph for it. Faces are not safe for concurrent use, so each render has its own.
type faces struct{ primary, fallback font.Face }

func newFaces(l line) faces {
	p, n := poppinsRegular, notoRegular
	if l.semibold {
		p, n = poppinsSemiBold, notoSemiBold
	}
	opts := &opentype.FaceOptions{Size: l.size * scale, DPI: 72, Hinting: font.HintingNone}
	pf, err1 := opentype.NewFace(p, opts)
	nf, err2 := opentype.NewFace(n, opts)
	if err1 != nil || err2 != nil {
		panic("card: font faces") // embedded fonts always make faces
	}
	return faces{pf, nf}
}

func (f faces) of(r rune) font.Face {
	if _, ok := f.primary.GlyphAdvance(r); ok {
		return f.primary
	}
	if _, ok := f.fallback.GlyphAdvance(r); ok {
		return f.fallback
	}
	return f.primary
}

// width measures s as drawn, kerning pairs within one font.
func (f faces) width(s string) fixed.Int26_6 {
	var w fixed.Int26_6
	var prev rune
	var prevFace font.Face
	for _, r := range s {
		face := f.of(r)
		if face == prevFace {
			w += face.Kern(prev, r)
		}
		adv, _ := face.GlyphAdvance(r)
		w += adv
		prev, prevFace = r, face
	}
	return w
}

// truncate shortens s with an ellipsis until it fits max pixels.
func (f faces) truncate(s string, max fixed.Int26_6) string {
	if f.width(s) <= max {
		return s
	}
	r := []rune(s)
	for len(r) > 0 {
		r = r[:len(r)-1]
		cut := strings.TrimRight(string(r), " ") + "…"
		if f.width(cut) <= max {
			return cut
		}
	}
	return "…"
}

func text(dst *image.RGBA, l line, s string) {
	f := newFaces(l)
	s = f.truncate(strings.Join(strings.Fields(s), " "), fixed.I(maxTextW*scale))
	y := fixed.I(int(l.y * scale))
	if l.top {
		y += f.primary.Metrics().Ascent
	}
	d := font.Drawer{Dst: dst, Src: image.NewUniform(l.col), Dot: fixed.Point26_6{X: fixed.I(textX * scale), Y: y}}
	var prev rune
	var prevFace font.Face
	for _, r := range s {
		face := f.of(r)
		if face == prevFace {
			d.Dot.X += face.Kern(prev, r)
		}
		d.Face = face
		d.DrawString(string(r))
		prev, prevFace = r, face
	}
}
