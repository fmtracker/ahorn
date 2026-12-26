package chart

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"strconv"
	"testing"
)

func BenchmarkCollage(b *testing.B) {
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
	tiles := make([]Tile, 25)
	for i := range tiles {
		tiles[i] = Tile{Cover: cover.Bytes(), Title: "Album number " + strconv.Itoa(i+1), Subtitle: "Some artist", Note: "123 plays"}
	}
	tiles[7].Cover = nil // a placeholder too
	b.ReportAllocs()
	var n int
	for b.Loop() {
		out, err := Collage(tiles, 5)
		if err != nil {
			b.Fatal(err)
		}
		n = len(out)
	}
	b.ReportMetric(float64(n), "bytes")
}

func BenchmarkRender(b *testing.B) {
	a := sample()
	b.ReportAllocs()
	var n int
	for b.Loop() {
		out, err := Render(a)
		if err != nil {
			b.Fatal(err)
		}
		n = len(out)
	}
	b.ReportMetric(float64(n), "bytes")
}
