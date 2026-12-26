package canvas

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"strconv"
	"testing"
)

// benchCover is a 300×300 JPEG with smooth colour and some detail, like a real cover.
func benchCover(b *testing.B) []byte {
	b.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 300, 300))
	for y := range 300 {
		for x := range 300 {
			img.SetRGBA(x, y, color.RGBA{uint8(x * 255 / 300), uint8((x ^ y) & 0xff), uint8(y * 255 / 300), 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		b.Fatal(err)
	}
	return buf.Bytes()
}

// benchBoard is a full board: a cover, 15 rows of every kind and a legend.
func benchBoard(cover []byte) Board {
	rows := make([]Row, 15)
	for i := range rows {
		rows[i] = Row{Rank: i + 1, Name: "Listener number " + strconv.Itoa(i+1), Sub: "since 2019", Note: "12 crowns",
			Value: strconv.Itoa(1000 - i*50), Share: 1 - float64(i)/15}
	}
	rows[2].Highlight = true
	rows[4].Value2, rows[4].Share2 = "321", 0.4
	rows[14].Gap, rows[14].Rank = true, 120
	return Board{Cover: cover, Accent: color.RGBA{200, 40, 40, 255}, Kicker: "Who knows · in a server", Title: "Crystal Castles (II)",
		Subtitle: "by Crystal Castles", Stats: "15 listeners · 12,345 plays", Rows: rows, Footer: "Your rank: 3 of 15",
		Legend: []Legend{{"plays", false}, {"scrobbles", true}}}
}

func BenchmarkRender(b *testing.B) {
	bd := benchBoard(benchCover(b))
	b.ReportAllocs()
	var n int
	for b.Loop() {
		out, err := Render(bd)
		if err != nil {
			b.Fatal(err)
		}
		n = len(out)
	}
	b.ReportMetric(float64(n), "bytes")
}
