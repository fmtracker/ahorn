package chart

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"golang.org/x/image/math/fixed"
)

func TestCollage(t *testing.T) {
	cover := image.NewRGBA(image.Rect(0, 0, 40, 60)) // not square: cropped to fill
	for y := range 60 {
		for x := range 40 {
			cover.Set(x, y, color.RGBA{200, 40, 40, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, cover); err != nil {
		t.Fatal(err)
	}
	tiles := []Tile{
		{Cover: buf.Bytes(), Title: "A title far too long to fit on a single tile of the chart", Subtitle: "Artist", Note: "12 plays"},
		{Title: "No cover"},
		{Cover: []byte("<svg/>"), Title: "Broken cover"},
		{Title: ""},
	}
	out, err := Collage(tiles, 3)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 3*TileSize || b.Dy() != 2*TileSize {
		t.Fatalf("4 tiles 3 wide = %v, want 2 rows", b)
	}
	// The cover fills its tile above the shade.
	if r, g, _, _ := img.At(TileSize/2, 20).RGBA(); r>>8 < 150 || g>>8 > 90 {
		t.Errorf("cover not drawn: %d %d", r>>8, g>>8)
	}
	faces := collageFaces()
	if s := Fit(faces.title, tiles[0].Title, fixed.I(TileSize-28)); len(s) >= len(tiles[0].Title) || s[len(s)-len("…"):] != "…" {
		t.Errorf("fit = %q", s)
	}
}
