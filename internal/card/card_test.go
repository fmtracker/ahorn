package card

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestRender(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			src.Set(x, y, color.RGBA{uint8(x * 4), 80, uint8(y * 4), 255})
		}
	}
	var cover bytes.Buffer
	if err := png.Encode(&cover, src); err != nil {
		t.Fatal(err)
	}
	f := FM{Cover: cover.Bytes(), Name: "Ça ira — Живая запись, a title far too long to fit on the card", Artist: "Björk", User: "alice"}
	a, err := Render(f)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(a))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != width || b.Dy() != height {
		t.Fatalf("size = %v", b)
	}
	if _, _, _, alpha := img.At(0, 0).RGBA(); alpha != 0 {
		t.Error("corner not rounded off")
	}
	if b, _ := Render(f); !bytes.Equal(a, b) {
		t.Error("same input rendered differently")
	}
	if _, err := Render(FM{Cover: []byte("<svg/>")}); err == nil {
		t.Error("undecodable cover accepted")
	}
}

func TestTruncate(t *testing.T) {
	f := newFaces(nameLine)
	max := f.width("Short")
	if got := f.truncate("Short", max); got != "Short" {
		t.Errorf("fitting text changed to %q", got)
	}
	got := f.truncate("Short and then some more", max)
	if f.width(got) > max || got[len(got)-len("…"):] != "…" {
		t.Errorf("truncate = %q", got)
	}
}
