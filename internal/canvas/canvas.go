// Package canvas draws ahorn's image cards: the primitives they share (a blurred wash of a cover,
// rounded shapes, text fitted to a width) and Board, the card of the social views. All text is
// Manrope, from the fonts package.
package canvas

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg" // covers come as JPEG, PNG or WebP
	"image/png"
	"math"
	"sync"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
	_ "golang.org/x/image/webp"

	"github.com/elisiei/ahorn/internal/chart"
	"github.com/elisiei/ahorn/internal/fonts"
)

// Decode reads a cover.
func Decode(data []byte) (image.Image, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	return img, err
}

// Wash covers dst with cover, squeezed to a fraction of its size (overflow included), blurred and
// stretched back at alpha: a soft field of the cover's colours. The overflow pushes the blur's
// rim past the edges.
func Wash(dst *image.RGBA, cover image.Image, overflow int, fraction, sigma, alpha float64) {
	b := dst.Bounds()
	target := image.Rect(b.Min.X-overflow, b.Min.Y-overflow, b.Max.X+overflow, b.Max.Y+overflow)
	sw := max(1, int(math.Round(float64(target.Dx())*fraction)))
	sh := max(1, int(math.Round(float64(target.Dy())*fraction)))
	small := image.NewRGBA(image.Rect(0, 0, sw, sh))
	cb := cover.Bounds()
	scaler(xdraw.BiLinear, sw, sh, cb.Dx(), cb.Dy()).Scale(small, small.Bounds(), cover, cb, xdraw.Src, nil)
	blurred := Gaussian(small, sigma)
	a := uint8(math.Round(alpha * 255))
	up := scaler(xdraw.BiLinear, target.Dx(), target.Dy(), sw, sh)
	if !blurred.Opaque() {
		up.Scale(dst, target, blurred, blurred.Bounds(), xdraw.Over, &xdraw.Options{DstMask: image.NewUniform(color.Alpha{a})})
		return
	}
	washOpaque(dst, target, up, blurred, uint32(a)*0x101)
}

// washBand is how many rows of a wash are stretched at a time: each band stretches the whole
// blur across first, so fewer, taller bands are faster, and shorter ones take less memory.
const washBand = 256

// washOpaque is the stretch of Wash for an opaque blur, which is every blur of a JPEG cover.
// Through a mask, x/image takes a generic path that reads and writes each pixel through
// interfaces; this stretches a band of rows at 16 bits a channel instead and blends it into dst
// with the same arithmetic, so the result is the same to the bit.
func washOpaque(dst *image.RGBA, target image.Rectangle, up xdraw.Scaler, src *image.RGBA, ma uint32) {
	r := dst.Bounds().Intersect(target)
	if r.Empty() {
		return
	}
	// Bands of even height, so the last is not a sliver of a full one.
	n := (r.Dy() + washBand - 1) / washBand
	rows := (r.Dy() + n - 1) / n
	band := image.NewRGBA64(image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+rows))
	pix := band.Pix
	// What is left of each value under the wash.
	var under [256]uint32
	for v := range under {
		under[v] = uint32(v) * 0x101 * (0xffff - ma) / 0xffff
	}
	for y0 := r.Min.Y; y0 < r.Max.Y; y0 += rows {
		band.Rect = image.Rect(r.Min.X, y0, r.Max.X, min(r.Max.Y, y0+rows))
		band.Pix = pix[:band.Rect.Dy()*band.Stride]
		up.Scale(band, target, src, src.Bounds(), xdraw.Src, nil)
		for y := band.Rect.Min.Y; y < band.Rect.Max.Y; y++ {
			s := band.Pix[(y-y0)*band.Stride:][:8*r.Dx()]
			d := dst.Pix[dst.PixOffset(r.Min.X, y):][:4*r.Dx()]
			for i := range d {
				p := uint32(s[2*i])<<8 | uint32(s[2*i+1])
				d[i] = uint8((under[d[i]] + p*ma/0xffff) >> 8)
			}
		}
	}
}

// Gaussian blurs separably. Edges repeat outward, so a wash keeps its colour to the rim.
func Gaussian(src *image.RGBA, sigma float64) *image.RGBA {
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
	w, h := b.Dx(), b.Dy()
	// A pass blurs each row, or each column, as a line copied out with its edge pixels repeated
	// r times on either side, so the taps need no clamping. They are summed in the same order as
	// ever, so the result does not change.
	line := make([]float64, 4*(max(w, h)+2*r)) // red, green, blue and alpha of each pixel
	pass := func(in *image.RGBA, vertical bool) *image.RGBA {
		out := image.NewRGBA(b)
		lines, n := h, w
		at := func(m *image.RGBA, j, k int) int { return m.PixOffset(b.Min.X+k, b.Min.Y+j) }
		if vertical {
			lines, n = w, h
			at = func(m *image.RGBA, j, k int) int { return m.PixOffset(b.Min.X+j, b.Min.Y+k) }
		}
		for j := range lines {
			for k := -r; k < n+r; k++ {
				p := in.Pix[at(in, j, min(max(k, 0), n-1)):][:4]
				l := line[4*(k+r):][:4]
				l[0], l[1], l[2], l[3] = float64(p[0]), float64(p[1]), float64(p[2]), float64(p[3])
			}
			for x := range n {
				var sr, sg, sb, sa float64
				l := line[4*x:][:4*len(kernel)]
				for i, k := range kernel {
					p := l[4*i : 4*i+4 : 4*i+4]
					sr += k * p[0]
					sg += k * p[1]
					sb += k * p[2]
					sa += k * p[3]
				}
				q := out.Pix[at(out, j, x):][:4]
				q[0], q[1], q[2], q[3] = uint8(math.Round(sr)), uint8(math.Round(sg)), uint8(math.Round(sb)), uint8(math.Round(sa))
			}
		}
		return out
	}
	return pass(pass(src, false), true)
}

// RoundedPath adds a rectangle with rounded corners to z.
func RoundedPath(z *vector.Rasterizer, x, y, w, h, r float32) {
	r = min(r, w/2, h/2)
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

// ClipRounded rounds img's corners off to transparency, in place, and returns it.
func ClipRounded(img *image.RGBA, r float64) *image.RGBA {
	b := img.Bounds()
	var edge []texel
	if b.Min == (image.Point{}) {
		edge = clipEdges.get(shapeKey{b.Dx(), b.Dy(), r}, func() []texel { return clipEdge(b, r) })
	} else {
		edge = clipEdge(b, r)
	}
	// Only the pixels the mask does not fully cover change, as drawing img through it would
	// change them.
	for _, t := range edge {
		p := img.Pix[img.PixOffset(b.Min.X+int(t.x), b.Min.Y+int(t.y)):][:4]
		for c := range p {
			p[c] = uint8(uint32(p[c]) * 0x101 * uint32(t.a) / 0xffff >> 8)
		}
	}
	return img
}

// A texel is a pixel a mask covers only partly, or not at all: a is its coverage, 0 to 0xffff.
type texel struct {
	x, y int32
	a    uint16
}

// clipEdge is the mask of a rectangle of b's size with its corners rounded by r, as ClipRounded
// has always drawn it, but only where it falls short of full.
func clipEdge(b image.Rectangle, r float64) []texel {
	mask := image.NewAlpha(b)
	z := vector.NewRasterizer(b.Dx(), b.Dy())
	RoundedPath(z, 0, 0, float32(b.Dx()), float32(b.Dy()), float32(r))
	z.Draw(mask, b, image.Opaque, image.Point{})
	var edge []texel
	for y := range b.Dy() {
		for x, a := range mask.Pix[y*mask.Stride:][:b.Dx()] {
			if a != 0xff {
				edge = append(edge, texel{int32(x), int32(y), uint16(a) * 0x101})
			}
		}
	}
	return edge
}

// rasterizers are kept for reuse: each holds buffers the size of the largest shape it has drawn.
var rasterizers = sync.Pool{New: func() any { return new(vector.Rasterizer) }}

// FillRounded fills rect with c, its corners rounded by r.
func FillRounded(dst *image.RGBA, rect image.Rectangle, r float64, c color.Color) {
	if rect.Empty() {
		return
	}
	z := rasterizers.Get().(*vector.Rasterizer)
	defer rasterizers.Put(z)
	z.Reset(rect.Dx(), rect.Dy())
	RoundedPath(z, 0, 0, float32(rect.Dx()), float32(rect.Dy()), float32(r))
	z.Draw(dst, rect, image.NewUniform(c), image.Point{})
}

// DrawRounded draws src into rect with rounded corners, cropped to rect's shape and scaled to
// fill it.
func DrawRounded(dst *image.RGBA, src image.Image, rect image.Rectangle, r float64) {
	if rect.Empty() {
		return
	}
	b := src.Bounds()
	// The largest part of src with rect's proportions, centred.
	cw, ch := b.Dx(), b.Dy()
	if cw*rect.Dy() > ch*rect.Dx() {
		cw = ch * rect.Dx() / max(1, rect.Dy())
	} else {
		ch = cw * rect.Dy() / max(1, rect.Dx())
	}
	crop := image.Rect(b.Min.X+(b.Dx()-cw)/2, b.Min.Y+(b.Dy()-ch)/2, 0, 0)
	crop.Max = crop.Min.Add(image.Pt(cw, ch))
	w, h := rect.Dx(), rect.Dy()
	scaled := image.NewRGBA(image.Rect(0, 0, w, h))
	scaler(xdraw.CatmullRom, w, h, cw, ch).Scale(scaled, scaled.Bounds(), src, crop, xdraw.Src, nil)

	// A rasterizer draws an image through a shape with a generic path that reads and writes each
	// pixel through interfaces; this blends with its arithmetic directly, through the shape's
	// coverage, so the result is the same to the bit.
	cov := coverages.get(shapeKey{w, h, r}, func() []uint16 { return roundedCoverage(w, h, r) })
	vis := rect.Intersect(dst.Bounds())
	for y := vis.Min.Y; y < vis.Max.Y; y++ {
		sy := y - rect.Min.Y
		for x := vis.Min.X; x < vis.Max.X; x++ {
			sx := x - rect.Min.X
			ma := uint32(cov[sy*w+sx])
			s := scaled.Pix[scaled.PixOffset(sx, sy):][:4]
			d := dst.Pix[dst.PixOffset(x, y):][:4]
			a := 0xffff - uint32(s[3])*0x101*ma/0xffff
			for c := range d {
				d[c] = uint8((uint32(d[c])*0x101*a + uint32(s[c])*0x101*ma) / 0xffff >> 8)
			}
		}
	}
}

// roundedCoverage is how much a rasterizer covers each pixel of a w×h rectangle with its corners
// rounded by r, 0 to 0xffff, as it draws them.
func roundedCoverage(w, h int, r float64) []uint16 {
	c := &coverage{w: w, a: make([]uint16, w*h)}
	z := vector.NewRasterizer(w, h)
	RoundedPath(z, 0, 0, float32(w), float32(h), float32(r))
	z.Draw(c, c.Bounds(), image.Opaque, image.Point{})
	return c.a
}

// coverage takes down a rasterizer's coverage: drawn opaque over transparency, a pixel comes out
// with its coverage as its alpha.
type coverage struct {
	w int
	a []uint16
}

func (c *coverage) ColorModel() color.Model { return color.Alpha16Model }
func (c *coverage) Bounds() image.Rectangle { return image.Rect(0, 0, c.w, len(c.a)/c.w) }
func (c *coverage) At(_, _ int) color.Color { return color.Transparent }
func (c *coverage) Set(x, y int, col color.Color) {
	_, _, _, a := col.RGBA()
	c.a[y*c.w+x] = uint16(a)
}

// shapeKey is the size and corner radius of a rounded rectangle.
type shapeKey struct {
	w, h int
	r    float64
}

type scalerKey struct {
	k              *xdraw.Kernel
	dw, dh, sw, sh int
}

// What the cards draw again and again: the corners of their clips and covers, which come in a
// few sizes, and scalers, which work out their weights once and reuse their buffers.
var (
	clipEdges memo[shapeKey, []texel]
	coverages memo[shapeKey, []uint16]
	scalers   memo[scalerKey, xdraw.Scaler]
)

// scaler is k from sw×sh to dw×dh; it is safe for concurrent use.
func scaler(k *xdraw.Kernel, dw, dh, sw, sh int) xdraw.Scaler {
	return scalers.get(scalerKey{k, dw, dh, sw, sh}, func() xdraw.Scaler { return k.NewScaler(dw, dh, sw, sh) })
}

// memoSize bounds each memo, should the sizes it sees vary more than the cards' do.
const memoSize = 64

// memo keeps what make returns for each key, up to memoSize keys. Its values are never changed,
// so renders can share them.
type memo[K comparable, V any] struct {
	mu sync.Mutex
	m  map[K]V
}

func (c *memo[K, V]) get(k K, make func() V) V {
	c.mu.Lock()
	v, ok := c.m[k]
	c.mu.Unlock()
	if ok {
		return v
	}
	v = make()
	c.mu.Lock()
	if c.m == nil {
		c.m = map[K]V{}
	}
	if len(c.m) < memoSize {
		c.m[k] = v
	}
	c.mu.Unlock()
	return v
}

// Fit shortens s with an ellipsis until it is at most width wide. Runs of spaces become one.
func Fit(face font.Face, s string, width fixed.Int26_6) string { return chart.Fit(face, s, width) }

// Text draws s with its baseline at (x, y) and returns where it ends.
func Text(dst draw.Image, face font.Face, x, y int, c color.Color, s string) int {
	face = fonts.For(face, s) // Japanese Han forms for Japanese text
	d := font.Drawer{Dst: dst, Src: image.NewUniform(c), Face: face, Dot: fixed.P(x, y)}
	d.DrawString(s)
	return d.Dot.X.Ceil()
}

// TextRight draws s ending at right, baseline at y, and returns where it starts.
func TextRight(dst draw.Image, face font.Face, right, y int, c color.Color, s string) int {
	x := right - Width(face, s)
	Text(dst, face, x, y, c, s)
	return x
}

// Width is how wide s is drawn, in whole pixels.
func Width(face font.Face, s string) int { return font.MeasureString(fonts.For(face, s), s).Ceil() }

// pngBuffers lets encoders reuse their compressor and rows.
var pngBuffers pngPool

type pngPool struct{ p sync.Pool }

func (p *pngPool) Get() *png.EncoderBuffer {
	b, _ := p.p.Get().(*png.EncoderBuffer)
	return b
}

func (p *pngPool) Put(b *png.EncoderBuffer) { p.p.Put(b) }

// PNG encodes img, favouring speed: the cards are made on demand.
func PNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed, BufferPool: &pngBuffers}).Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Vivid keeps the hue of c but makes it light and saturated enough to read on a dark card.
func Vivid(c color.RGBA) color.RGBA { return chart.Vivid(c) }

// RGB is a 0xRRGGBB colour.
func RGB(c int) color.RGBA { return color.RGBA{uint8(c >> 16), uint8(c >> 8), uint8(c), 0xff} }
