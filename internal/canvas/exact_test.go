package canvas

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"testing"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/vector"
)

// The fast paths must draw exactly what the generic ones they stand in for do.

func noisy(w, h int, opaque bool) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	s := uint32(7)
	for i := range img.Pix {
		s = s*1664525 + 1013904223
		img.Pix[i] = uint8(s >> 24)
	}
	for i := 3; i < len(img.Pix); i += 4 {
		if opaque {
			img.Pix[i] = 0xff
		}
		img.Pix[i-1], img.Pix[i-2], img.Pix[i-3] = min(img.Pix[i-1], img.Pix[i]), min(img.Pix[i-2], img.Pix[i]), min(img.Pix[i-3], img.Pix[i])
	}
	return img
}

func TestWashOpaqueExact(t *testing.T) {
	for _, size := range []image.Point{{782, 317}, {800, 700}, {37, 600}} {
		cover := noisy(60, 45, true)
		want := noisy(size.X, size.Y, false)
		got := image.NewRGBA(want.Bounds())
		copy(got.Pix, want.Pix)

		target := want.Bounds().Inset(-50)
		ma := uint8(200)
		xdraw.BiLinear.Scale(want, target, cover, cover.Bounds(), xdraw.Over, &xdraw.Options{DstMask: image.NewUniform(color.Alpha{ma})})
		washOpaque(got, target, xdraw.BiLinear.NewScaler(target.Dx(), target.Dy(), 60, 45), cover, uint32(ma)*0x101)
		if !bytes.Equal(got.Pix, want.Pix) {
			t.Errorf("%v: the wash differs", size)
		}
	}
}

func TestDrawRoundedExact(t *testing.T) {
	src := noisy(300, 260, false)
	want := noisy(400, 300, false)
	got := image.NewRGBA(want.Bounds())
	copy(got.Pix, want.Pix)
	rect := image.Rect(120, 30, 370, 280)

	// As DrawRounded drew before: the cover scaled, then drawn through the rasterizer.
	b := src.Bounds()
	crop := image.Rect(b.Min.X+(b.Dx()-260)/2, 0, 0, 0)
	crop.Max = crop.Min.Add(image.Pt(260, 260))
	scaled := image.NewRGBA(image.Rect(0, 0, 250, 250))
	xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), src, crop, xdraw.Src, nil)
	z := vector.NewRasterizer(250, 250)
	RoundedPath(z, 0, 0, 250, 250, 15)
	z.Draw(want, rect, scaled, image.Point{})

	DrawRounded(got, src, rect, 15)
	if !bytes.Equal(got.Pix, want.Pix) {
		t.Error("the rounded cover differs")
	}
}

func TestClipRoundedExact(t *testing.T) {
	for _, r := range []float64{20, 26} {
		img := noisy(800, 613, false)
		b := img.Bounds()
		mask := image.NewAlpha(b)
		z := vector.NewRasterizer(b.Dx(), b.Dy())
		RoundedPath(z, 0, 0, float32(b.Dx()), float32(b.Dy()), float32(r))
		z.Draw(mask, b, image.Opaque, image.Point{})
		want := image.NewRGBA(b)
		draw.DrawMask(want, b, img, b.Min, mask, b.Min, draw.Src)
		for range 2 { // once to make the outline, once from the memo
			got := image.NewRGBA(b)
			copy(got.Pix, img.Pix)
			if !bytes.Equal(ClipRounded(got, r).Pix, want.Pix) {
				t.Errorf("radius %g: the clip differs", r)
			}
		}
	}
}

// ramp is the mask shadeDown stands in for.
type ramp struct {
	height      int
	top, bottom float64
}

func (v ramp) ColorModel() color.Model { return color.AlphaModel }
func (v ramp) Bounds() image.Rectangle { return image.Rect(-1e9, 0, 1e9, v.height) }
func (v ramp) At(_, y int) color.Color {
	t := float64(y) / float64(max(1, v.height))
	return color.Alpha{uint8(255 * (v.top + (v.bottom-v.top)*t))}
}

func TestShadeDownExact(t *testing.T) {
	want := noisy(800, 900, false)
	got := image.NewRGBA(want.Bounds())
	copy(got.Pix, want.Pix)
	draw.DrawMask(want, want.Bounds(), image.NewUniform(color.Black), image.Point{}, ramp{900, 0.38, 0.82}, image.Point{}, draw.Over)
	shadeDown(got, 0.38, 0.82)
	if !bytes.Equal(got.Pix, want.Pix) {
		t.Error("the shade differs")
	}
}
