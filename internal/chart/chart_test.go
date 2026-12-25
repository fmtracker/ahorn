package chart

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
	"testing"
	"time"
)

func sample() Activity {
	today := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC) // a Friday
	weekStart := monday(today).AddDate(0, 0, -77)
	return Activity{
		Weeks:     []int{400, 0, 520, 610, 300, 450, 702, 655, 590, 810, 760, 240},
		WeekStart: weekStart,
		Days:      map[string]int{"2026-12-24": 260, "2026-12-23": 10, "2026-11-02": 40},
		Today:     today,
		Accent:    color.RGBA{0x8b, 0x5c, 0xf6, 0xff},
	}
}

func TestAxisSteps(t *testing.T) {
	for _, c := range []struct{ n, top, step int }{
		{0, 4, 1}, {3, 4, 1}, {7, 8, 2}, {90, 100, 25}, {230, 300, 100}, {810, 1000, 250}, {1234, 1500, 500}, {47363, 60000, 20000},
	} {
		top, step := axis(c.n)
		if top != c.top || step != c.step || top < c.n || top%step != 0 || top/step < 3 || top/step > 5 {
			t.Errorf("axis(%d) = %d, %d; want %d, %d", c.n, top, step, c.top, c.step)
		}
	}
}

func TestBarsAreProportional(t *testing.T) {
	weeks := sample().Weeks
	bars, top := Bars(weeks)
	base := bars[0].Y + bars[0].H
	for i, b := range bars {
		if math.Abs(b.Y+b.H-base) > 1e-9 {
			t.Errorf("bar %d does not stand on the axis", i)
		}
		if want := float64(weeks[i]) / float64(top) * plotH; math.Abs(b.H-want) > 1e-9 {
			t.Errorf("bar %d height = %g, want %g", i, b.H, want)
		}
	}
	if bars[1].H != 0 {
		t.Error("a week without plays has a bar")
	}
	if bars[9].H > plotH || bars[9].H < plotH*0.8 {
		t.Errorf("the busiest week uses %g of %d", bars[9].H, plotH)
	}
}

func TestHeatLevelsByQuartile(t *testing.T) {
	var days []int
	for i := 1; i <= 100; i++ {
		days = append(days, i)
	}
	days = append(days, 0, 0, 10000) // empty days and one outlier
	q := QuartilesOf(days)
	if q != (Quartiles{26, 51, 76}) {
		t.Fatalf("quartiles = %v", q)
	}
	for n, want := range map[int]int{0: 0, 1: 1, 26: 1, 27: 2, 51: 2, 52: 3, 77: 4, 10000: 4} {
		if got := HeatLevel(n, q); got != want {
			t.Errorf("HeatLevel(%d) = %d, want %d", n, got, want)
		}
	}
	if QuartilesOf([]int{0, 0}) != (Quartiles{}) {
		t.Error("no plays should have no quartiles")
	}
}

func TestVividKeepsHueAndReadability(t *testing.T) {
	for _, c := range []color.RGBA{{0x5a, 0x4a, 0x3c, 0xff}, {0x10, 0x10, 0x40, 0xff}, {0xff, 0xf0, 0xf0, 0xff}, {0x80, 0x80, 0x80, 0xff}} {
		h0, _, _ := toHSL(c)
		v := Vivid(c)
		h1, s, l := toHSL(v)
		if l < 0.57 || l > 0.71 {
			t.Errorf("Vivid(%v) lightness = %.2f", c, l)
		}
		if s0 := func() float64 { _, s, _ := toHSL(c); return s }(); s0 > 0 && (s < 0.49 || math.Abs(h1-h0) > 2) {
			t.Errorf("Vivid(%v) = %v: hue %.0f→%.0f, saturation %.2f", c, v, h0, h1, s)
		}
	}
}

func decode(t *testing.T, a Activity) *image.RGBA {
	t.Helper()
	data, err := Render(a)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != width*scale || img.Bounds().Dy() != height*scale {
		t.Fatalf("size = %v", img.Bounds())
	}
	rgba := image.NewRGBA(img.Bounds())
	for y := range img.Bounds().Dy() {
		for x := range img.Bounds().Dx() {
			rgba.Set(x, y, img.At(x, y))
		}
	}
	return rgba
}

func near(a, b color.RGBA, tol int) bool {
	d := func(x, y uint8) bool { return math.Abs(float64(x)-float64(y)) <= float64(tol) }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B)
}

func TestRenderedPixels(t *testing.T) {
	a := sample()
	img := decode(t, a)
	accent := Vivid(a.Accent)
	at := func(x, y float64) color.RGBA { return img.RGBAAt(int(x*scale), int(y*scale)) }

	bars, _ := Bars(a.Weeks)
	// The busiest week's bar is filled near its top with the accent, and nothing is drawn above
	// a week without plays.
	peak := bars[9]
	if got := at(peak.X+peak.W/2, peak.Y+2); !near(got, accent, 12) {
		t.Errorf("top of the busiest bar = %v, want about %v", got, accent)
	}
	empty := bars[1]
	if got := at(empty.X+empty.W/2, plotTop+plotH-10); got != background {
		t.Errorf("above an empty week = %v, want the background", got)
	}

	// The busiest day, Thursday Dec 24 in the last column, has the full accent; a day without
	// plays has the empty shade.
	cellAt := func(col, row int) color.RGBA {
		return at(heatL+float64(col*(cell+gap))+cell/2, heatTop+float64(row*(cell+gap))+cell/2)
	}
	if got := cellAt(HeatWeeks-1, 3); got != accent {
		t.Errorf("busiest day = %v, want %v", got, accent)
	}
	if got := cellAt(HeatWeeks-1, 0); got != emptyCell {
		t.Errorf("a day without plays = %v, want %v", got, emptyCell)
	}
	// Days after today are not drawn.
	if got := cellAt(HeatWeeks-1, 6); got != background {
		t.Errorf("a future day = %v, want the background", got)
	}
}

func TestRenderIsSafeConcurrently(t *testing.T) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := Render(sample()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	// Nothing to show still renders.
	if _, err := Render(Activity{Weeks: make([]int, 12), Today: time.Now(), WeekStart: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func TestLabels(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{compact(750), "750"}, {compact(1000), "1k"}, {compact(1500), "1.5k"}, {compact(12500), "12k"}, {thousands(47363), "47,363"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}
