package chart

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"

	"github.com/elisiei/ahorn/internal/fonts"
)

// The fast paths must draw exactly what the generic ones they stand in for do.

func noisy(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	s := uint32(7)
	for i := range img.Pix {
		s = s*1664525 + 1013904223
		img.Pix[i] = uint8(s >> 24)
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i-1], img.Pix[i-2], img.Pix[i-3] = min(img.Pix[i-1], img.Pix[i]), min(img.Pix[i-2], img.Pix[i]), min(img.Pix[i-3], img.Pix[i])
	}
	return img
}

// eased is the mask fade stands in for.
type eased struct {
	y0, y1 int
	max    uint8
}

func (v eased) ColorModel() color.Model { return color.AlphaModel }
func (v eased) Bounds() image.Rectangle { return image.Rect(-1e9, v.y0, 1e9, v.y1) }
func (v eased) At(_, y int) color.Color {
	t := float64(y-v.y0) / float64(max(1, v.y1-v.y0))
	return color.Alpha{uint8(float64(v.max) * t * t)}
}

func TestFadeExact(t *testing.T) {
	want := noisy(2*TileSize, TileSize)
	got := image.NewRGBA(want.Bounds())
	copy(got.Pix, want.Pix)
	r := image.Rect(TileSize, TileSize*45/100, 2*TileSize, TileSize)
	draw.DrawMask(want, r, image.NewUniform(color.Black), image.Point{}, eased{r.Min.Y, r.Max.Y, 0xe0}, r.Min, draw.Over)
	fade(got, r, 0xe0)
	if !bytes.Equal(got.Pix, want.Pix) {
		t.Error("the fade differs")
	}
}

func TestShapesExact(t *testing.T) {
	g := gradient{top: color.RGBA{0xc0, 0x80, 0xff, 0xff}, bottom: color.RGBA{0x50, 0x40, 0x70, 0xff}, y0: 90, y1: 348}
	for _, s := range []struct{ x, y, w, h, rTop, rBottom float64 }{
		{60.3, 45.7, 26.1, 128.9, 4, 0}, {300, 10, 34, 164, 4, 0}, {10, 10, 300, 3, 4, 0}, {500, 100, 13, 13, 3, 3},
	} {
		want := &canvas{img: noisy(width*scale, height*scale)}
		got := &canvas{img: image.NewRGBA(want.img.Bounds())}
		copy(got.img.Pix, want.img.Pix)
		// As shape drew before: the gradient through the rasterizer.
		r, _ := want.path(s.x, s.y, s.w, s.h, s.rTop, s.rBottom)
		want.z.Draw(want.img, r, g, r.Min)
		got.shape(s.x, s.y, s.w, s.h, s.rTop, s.rBottom, g)
		if !bytes.Equal(got.img.Pix, want.img.Pix) {
			t.Errorf("%v: the gradient bar differs", s)
		}
	}

	want := &canvas{img: image.NewRGBA(image.Rect(0, 0, width*scale, height*scale))}
	want.rect(0, 0, width, height, 16, image.NewUniform(background))
	got := &canvas{img: image.NewRGBA(want.img.Bounds())}
	got.background()
	if !bytes.Equal(got.img.Pix, want.img.Pix) {
		t.Error("the background differs")
	}
}

func TestFitMatchesSlowly(t *testing.T) {
	face := fonts.Face(fonts.SemiBold, 19)
	texts := []string{"", " ", "a", "Short  and then some more", "AVAWAVAWAVAWTy.To.", "Ça ira — Живая запись, a title far too long",
		strings.Repeat("Very long name ", 8), "emoji 🎵🎶 and 漢字テキスト mixed", "word…"}
	for _, s := range texts {
		for w := -2; w <= 320; w++ {
			want := strings.Join(strings.Fields(s), " ")
			if font.MeasureString(face, want) > fixed.I(w) {
				want = fitSlowly(face, want, fixed.I(w))
			}
			if got := Fit(face, s, fixed.I(w)); got != want {
				t.Fatalf("Fit(%q, %d) = %q, want %q", s, w, got, want)
			}
		}
	}
}
