package card

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func BenchmarkRender(b *testing.B) {
	src := image.NewRGBA(image.Rect(0, 0, 300, 300))
	for y := range 300 {
		for x := range 300 {
			src.SetRGBA(x, y, color.RGBA{uint8(x * 255 / 300), uint8((x ^ y) & 0xff), uint8(y * 255 / 300), 255})
		}
	}
	var cover bytes.Buffer
	if err := jpeg.Encode(&cover, src, &jpeg.Options{Quality: 90}); err != nil {
		b.Fatal(err)
	}
	f := FM{Cover: cover.Bytes(), Name: "La Vida Era Más Corta", Artist: "Milo j", Album: "166", User: "alice"}
	b.ReportAllocs()
	var n int
	for b.Loop() {
		out, err := Render(f)
		if err != nil {
			b.Fatal(err)
		}
		n = len(out)
	}
	b.ReportMetric(float64(n), "bytes")
}
