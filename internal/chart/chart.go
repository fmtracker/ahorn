// Package chart draws the activity image of /profile: plays per week and a heatmap of plays per
// day, in Manrope with an anti-aliased rasterizer, drawn at twice its layout
// size so it stays sharp on high-density screens.
package chart

import (
	"bytes"

	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"

	"github.com/elisiei/ahorn/internal/fonts"
)

// Activity is what the image shows. Times are UTC days.
type Activity struct {
	Weeks     []int     // plays per week, oldest first; the last is the current, unfinished week
	WeekStart time.Time // the Monday Weeks[0] begins on
	Days      map[string]int
	Today     time.Time
	Accent    color.RGBA
}

// HeatWeeks is how many weeks the heatmap covers, ending with the current one.
const HeatWeeks = 26

// Layout units; the image is scale times larger.
const (
	scale   = 2
	width   = 600
	height  = 404
	pad     = 22
	plotTop = 62
	plotH   = 112
	plotL   = 52 // room for the axis labels
	heatTop = 268
	cell    = 13
	gap     = 3
	heatL   = 52
)

var (
	background = color.RGBA{0x1d, 0x1e, 0x24, 0xff}
	gridLine   = color.RGBA{0x2c, 0x2e, 0x36, 0xff}
	emptyCell  = color.RGBA{0x2a, 0x2c, 0x34, 0xff}
	textMain   = color.RGBA{0xec, 0xed, 0xf2, 0xff}
	textDim    = color.RGBA{0x8f, 0x95, 0xa3, 0xff}

	// Manrope (see the fonts package): medium for labels, semibold for small capitals, bold for
	// titles and figures.
	medium, semibold, bold = fonts.Medium, fonts.SemiBold, fonts.Bold
)

// canvas draws in layout units.
type canvas struct {
	img   *image.RGBA
	faces map[string]font.Face
	z     vector.Rasterizer // reused from shape to shape, with its buffers
	cov   []uint16          // the same, for coverage
}

func (c *canvas) face(f *opentype.Font, size float64) font.Face {
	key := fmt.Sprintf("%p/%g", f, size)
	if face, ok := c.faces[key]; ok {
		return face
	}
	// Faces are not safe for concurrent use, so each image has its own.
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size * scale, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		panic(err) // the embedded fonts always parse
	}
	c.faces[key] = face
	return face
}

// rect fills a rectangle with rounded corners, anti-aliased. bottom rounds the lower corners too.
func (c *canvas) rect(x, y, w, h, r float64, src image.Image) { c.shape(x, y, w, h, r, r, src) }

// bar fills a rectangle whose top corners alone are rounded.
func (c *canvas) bar(x, y, w, h, r float64, src image.Image) { c.shape(x, y, w, h, r, 0, src) }

func (c *canvas) shape(x, y, w, h, rTop, rBottom float64, src image.Image) {
	r, ok := c.path(x, y, w, h, rTop, rBottom)
	if !ok {
		return
	}
	if g, ok := src.(gradient); ok {
		c.over(r, g)
		return
	}
	c.z.Draw(c.img, r, src, r.Min)
}

// path lays the outline of shape on c.z and returns the pixels it spans.
func (c *canvas) path(x, y, w, h, rTop, rBottom float64) (image.Rectangle, bool) {
	if w <= 0 || h <= 0 {
		return image.Rectangle{}, false
	}
	rTop = math.Min(rTop, math.Min(w/2, h))
	rBottom = math.Min(rBottom, math.Min(w/2, h-rTop))
	// A rasterizer just large enough for the shape, placed at its pixel bounds.
	x0, y0 := int(math.Floor(x*scale)), int(math.Floor(y*scale))
	x1, y1 := int(math.Ceil((x+w)*scale)), int(math.Ceil((y+h)*scale))
	z := &c.z
	z.Reset(x1-x0, y1-y0)
	px := func(v float64) float32 { return float32(v*scale) - float32(x0) }
	py := func(v float64) float32 { return float32(v*scale) - float32(y0) }
	const k = 0.5523 // quarter circles as cubic Béziers
	t, b := rTop*k, rBottom*k
	z.MoveTo(px(x+rTop), py(y))
	z.LineTo(px(x+w-rTop), py(y))
	z.CubeTo(px(x+w-rTop+t), py(y), px(x+w), py(y+rTop-t), px(x+w), py(y+rTop))
	z.LineTo(px(x+w), py(y+h-rBottom))
	z.CubeTo(px(x+w), py(y+h-rBottom+b), px(x+w-rBottom+b), py(y+h), px(x+w-rBottom), py(y+h))
	z.LineTo(px(x+rBottom), py(y+h))
	z.CubeTo(px(x+rBottom-b), py(y+h), px(x), py(y+h-rBottom+b), px(x), py(y+h-rBottom))
	z.LineTo(px(x), py(y+rTop))
	z.CubeTo(px(x), py(y+rTop-t), px(x+rTop-t), py(y), px(x+rTop), py(y))
	z.ClosePath()
	return image.Rect(x0, y0, x1, y1), true
}

// coverage takes down how much c.z covers each pixel of r, 0 to 0xffff: drawn opaque over
// transparency, a pixel comes out with its coverage as its alpha.
func (c *canvas) coverage(r image.Rectangle) []uint16 {
	cov := &coverage{w: r.Dx(), a: slices.Grow(c.cov[:0], r.Dx()*r.Dy())[:r.Dx()*r.Dy()]}
	c.z.Draw(cov, cov.Bounds(), image.Opaque, image.Point{})
	c.cov = cov.a
	return cov.a
}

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

// over blends g into r through c.z's shape. A rasterizer draws anything but a single colour
// through interfaces, pixel by pixel; this does it with the same arithmetic directly, a row of
// the gradient's single colour at a time, so the result is the same to the bit.
func (c *canvas) over(r image.Rectangle, g gradient) {
	cov := c.coverage(r)
	vis := r.Intersect(c.img.Bounds())
	for y := vis.Min.Y; y < vis.Max.Y; y++ {
		sr, sg, sb, sa := g.At(0, y).RGBA()
		row := cov[(y-r.Min.Y)*r.Dx():]
		pix := c.img.Pix[c.img.PixOffset(vis.Min.X, y):][:4*vis.Dx()]
		for i := 0; i < len(pix); i += 4 {
			ma := uint32(row[vis.Min.X-r.Min.X+i/4])
			a := 0xffff - sa*ma/0xffff
			p := pix[i : i+4 : i+4]
			p[0] = uint8((uint32(p[0])*0x101*a + sr*ma) / 0xffff >> 8)
			p[1] = uint8((uint32(p[1])*0x101*a + sg*ma) / 0xffff >> 8)
			p[2] = uint8((uint32(p[2])*0x101*a + sb*ma) / 0xffff >> 8)
			p[3] = uint8((uint32(p[3])*0x101*a + sa*ma) / 0xffff >> 8)
		}
	}
}

// frameEdge is where the image's rounded background falls short of covering a pixel fully, and
// by how much, 0 to 0xffff; it is the same for every image.
var frameEdge = sync.OnceValue(func() []edgePixel {
	var c canvas
	r, _ := c.path(0, 0, width, height, 16, 16)
	var edge []edgePixel
	for i, a := range c.coverage(r) {
		if a != 0xffff {
			edge = append(edge, edgePixel{int32(i), a})
		}
	}
	return edge
})

type edgePixel struct {
	i int32 // y × the image's width + x
	a uint16
}

// background fills the blank image with the background colour, its corners rounded, as c.rect
// would: opaque inside, and at its edge, the colour by its coverage.
func (c *canvas) background() {
	draw.Draw(c.img, c.img.Bounds(), image.NewUniform(background), image.Point{}, draw.Src)
	sr, sg, sb, sa := background.RGBA()
	for _, e := range frameEdge() {
		ma := uint32(e.a)
		p := c.img.Pix[4*e.i:][:4]
		p[0] = uint8(sr * ma / 0xffff >> 8)
		p[1] = uint8(sg * ma / 0xffff >> 8)
		p[2] = uint8(sb * ma / 0xffff >> 8)
		p[3] = uint8(sa * ma / 0xffff >> 8)
	}
}

type align int

const (
	left align = iota
	center
	right
)

// text draws s with its baseline at y.
func (c *canvas) text(f *opentype.Font, size, x, y float64, col color.Color, a align, s string) {
	face := c.face(f, size)
	w := float64(font.MeasureString(face, s)) / 64 / scale
	switch a {
	case center:
		x -= w / 2
	case right:
		x -= w
	}
	d := font.Drawer{Dst: c.img, Src: image.NewUniform(col), Face: face, Dot: fixed.P(int(x*scale), int(y*scale))}
	d.DrawString(s)
}

// caps draws small capitals spaced out by tracking, as they read cramped at their natural width.
func (c *canvas) caps(f *opentype.Font, size, tracking, x, y float64, col color.Color, s string) {
	face := c.face(f, size)
	d := font.Drawer{Dst: c.img, Src: image.NewUniform(col), Face: face, Dot: fixed.P(int(x*scale), int(y*scale))}
	for _, r := range s {
		d.DrawString(string(r))
		d.Dot.X += fixed.I(int(tracking * scale))
	}
}

// Render draws the image as PNG.
func Render(a Activity) ([]byte, error) {
	c := &canvas{img: image.NewRGBA(image.Rect(0, 0, width*scale, height*scale)), faces: map[string]font.Face{}}
	c.background()
	accent := Vivid(a.Accent)

	drawWeeks(c, a, accent)
	drawHeatmap(c, a, accent)

	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, c.img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Bar is one week's bar in layout units.
type Bar struct{ X, Y, W, H float64 }

// Bars lays out the weekly bars on an axis that goes up to top.
func Bars(weeks []int) (bars []Bar, top int) {
	top, _ = axis(maxOf(weeks))
	slot := float64(width-pad-plotL) / float64(max(1, len(weeks)))
	w := math.Min(slot*0.62, 34)
	for i, n := range weeks {
		h := float64(n) / float64(top) * plotH
		x := plotL + slot*float64(i) + (slot-w)/2
		bars = append(bars, Bar{X: x, Y: plotTop + plotH - h, W: w, H: h})
	}
	return bars, top
}

func drawWeeks(c *canvas, a Activity, accent color.RGBA) {
	total := 0
	for _, n := range a.Weeks {
		total += n
	}
	c.text(bold, 15, pad, pad+14, textMain, left, "Plays per week")
	c.text(medium, 11.5, width-pad, pad+14, textDim, right, fmt.Sprintf("%s in %d weeks · UTC", thousands(total), len(a.Weeks)))

	bars, top := Bars(a.Weeks)
	_, step := axis(maxOf(a.Weeks))
	for tick := 0; tick <= top; tick += step {
		y := plotTop + plotH - float64(tick)/float64(top)*plotH
		c.rect(plotL, y-0.5, width-pad-plotL, 1, 0, image.NewUniform(gridLine))
		c.text(medium, 10, plotL-8, y+3.5, textDim, right, compact(tick))
	}

	peak := 0
	for i, n := range a.Weeks {
		if n > a.Weeks[peak] {
			peak = i
		}
	}
	for i, b := range bars {
		current := i == len(bars)-1
		fill := gradient{top: accent, bottom: mix(accent, background, 0.45), y0: b.Y * scale, y1: (plotTop + plotH) * scale}
		if current {
			// The week is not over: drawn lighter, so it does not read as a drop.
			fill = gradient{top: mix(accent, background, 0.5), bottom: mix(accent, background, 0.75), y0: b.Y * scale, y1: (plotTop + plotH) * scale}
		}
		if b.H > 0 {
			c.bar(b.X, b.Y, b.W, b.H, 4, fill)
		}
		if i == peak && a.Weeks[i] > 0 {
			c.text(bold, 10.5, b.X+b.W/2, b.Y-6, textMain, center, thousands(a.Weeks[i]))
		}
		label := a.WeekStart.AddDate(0, 0, 7*i).Format("Jan 2")
		if current {
			label = "now"
		}
		if (len(bars)-1-i)%2 == 0 {
			c.text(medium, 10, b.X+b.W/2, plotTop+plotH+16, textDim, center, label)
		}
	}
}

// Quartiles are the plays at the 25th, 50th and 75th percentile of the days with any.
type Quartiles [3]int

// QuartilesOf splits the active days into four equal groups, so one exceptional day does not
// wash out the others.
func QuartilesOf(days []int) Quartiles {
	var active []int
	for _, n := range days {
		if n > 0 {
			active = append(active, n)
		}
	}
	if len(active) == 0 {
		return Quartiles{}
	}
	slices.Sort(active)
	at := func(p float64) int { return active[int(p*float64(len(active)-1))] }
	return Quartiles{at(0.25), at(0.5), at(0.75)}
}

// HeatLevel is the shade of a day: 0 for none, then 1 to 4 by quartile.
func HeatLevel(n int, q Quartiles) int {
	if n <= 0 {
		return 0
	}
	level := 1
	for _, t := range q {
		if n > t {
			level++
		}
	}
	return level
}

var heatMix = [...]float64{0, 0.32, 0.55, 0.78, 1}

func drawHeatmap(c *canvas, a Activity, accent color.RGBA) {
	today := day(a.Today)
	start := monday(today).AddDate(0, 0, -7*(HeatWeeks-1))
	busiest, active, days := 0, 0, 0
	var best time.Time
	var counts []int
	for d := start; !d.After(today); d = d.AddDate(0, 0, 1) {
		days++
		n := a.Days[d.Format(time.DateOnly)]
		counts = append(counts, n)
		if n > 0 {
			active++
		}
		if n > busiest {
			busiest, best = n, d
		}
	}
	quartiles := QuartilesOf(counts)

	c.text(bold, 15, pad, heatTop-34, textMain, left, "Plays per day")
	c.text(medium, 11.5, width-pad, heatTop-34, textDim, right, fmt.Sprintf("last %d weeks · UTC", HeatWeeks))

	for _, row := range []struct {
		i    int
		name string
	}{{0, "Mon"}, {2, "Wed"}, {4, "Fri"}} {
		c.text(medium, 9.5, heatL-8, heatTop+float64(row.i*(cell+gap))+10, textDim, right, row.name)
	}
	lastMonth, lastLabel := -1, -10
	for col := range HeatWeeks {
		weekStart := start.AddDate(0, 0, 7*col)
		x := heatL + float64(col*(cell+gap))
		// A month is labelled at its first full week, and labels keep apart.
		if m := int(weekStart.AddDate(0, 0, 6).Month()); m != lastMonth {
			if col-lastLabel >= 3 {
				c.text(medium, 9.5, x, heatTop-8, textDim, left, weekStart.AddDate(0, 0, 6).Format("Jan"))
				lastLabel = col
			}
			lastMonth = m
		}
		for row := range 7 {
			d := weekStart.AddDate(0, 0, row)
			if d.After(today) {
				continue
			}
			level := HeatLevel(a.Days[d.Format(time.DateOnly)], quartiles)
			col := emptyCell
			if level > 0 {
				col = mix(accent, emptyCell, 1-heatMix[level])
			}
			c.rect(x, heatTop+float64(row*(cell+gap)), cell, cell, 3, image.NewUniform(col))
		}
	}

	// Legend under the grid.
	ly := float64(heatTop + 7*(cell+gap) + 8)
	lx := float64(heatL + HeatWeeks*(cell+gap) - gap - 5*(cell+gap))
	c.text(medium, 9.5, lx-6, ly+10, textDim, right, "less")
	for i := range 5 {
		col := emptyCell
		if i > 0 {
			col = mix(accent, emptyCell, 1-heatMix[i])
		}
		c.rect(lx+float64(i*(cell+gap)), ly, cell, cell, 3, image.NewUniform(col))
	}
	c.text(medium, 9.5, lx+5*(cell+gap)+3, ly+10, textDim, left, "more")

	// Two figures beside the grid.
	sx := float64(heatL + HeatWeeks*(cell+gap) + 16)
	stat := func(y float64, label, value, detail string) {
		c.caps(semibold, 8.5, 0.9, sx, y, textDim, label)
		c.text(bold, 17, sx, y+21, textMain, left, value)
		c.text(medium, 10, sx, y+36, textDim, left, detail)
	}
	if busiest > 0 {
		stat(heatTop+6, "BEST DAY", best.Format("Jan 2"), thousands(busiest)+" plays")
	} else {
		stat(heatTop+6, "BEST DAY", "—", "no plays yet")
	}
	stat(heatTop+62, "ACTIVE DAYS", strconv.Itoa(active), fmt.Sprintf("of %d", days))
}

// Helpers.

type gradient struct {
	top, bottom color.RGBA
	y0, y1      float64
}

func (g gradient) ColorModel() color.Model { return color.RGBAModel }
func (g gradient) Bounds() image.Rectangle {
	return image.Rect(-1e9, -1e9, 1e9, 1e9)
}
func (g gradient) At(_, y int) color.Color {
	t := 0.0
	if g.y1 > g.y0 {
		t = math.Max(0, math.Min(1, (float64(y)-g.y0)/(g.y1-g.y0)))
	}
	return mix(g.bottom, g.top, 1-t)
}

// mix is a weighted average: t = 0 is a, t = 1 is b.
func mix(a, b color.RGBA, t float64) color.RGBA {
	l := func(x, y uint8) uint8 { return uint8(math.Round(float64(x)*(1-t) + float64(y)*t)) }
	return color.RGBA{l(a.R, b.R), l(a.G, b.G), l(a.B, b.B), 0xff}
}

// Vivid keeps the hue of c but makes it light and saturated enough to read on the dark
// background; a muddy cover colour would vanish otherwise.
func Vivid(c color.RGBA) color.RGBA {
	h, s, l := toHSL(c)
	s = math.Max(s, 0.5)
	l = math.Min(math.Max(l, 0.58), 0.7)
	return fromHSL(h, s, l)
}

func toHSL(c color.RGBA) (h, s, l float64) {
	r, g, b := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	hi, lo := math.Max(r, math.Max(g, b)), math.Min(r, math.Min(g, b))
	l = (hi + lo) / 2
	if hi == lo {
		return 0, 0, l
	}
	d := hi - lo
	s = d / (1 - math.Abs(2*l-1))
	switch hi {
	case r:
		h = math.Mod((g-b)/d, 6)
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	return math.Mod(h*60+360, 360), s, l
}

func fromHSL(h, s, l float64) color.RGBA {
	ch := (1 - math.Abs(2*l-1)) * s
	x := ch * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := l - ch/2
	var r, g, b float64
	switch {
	case h < 60:
		r, g = ch, x
	case h < 120:
		r, g = x, ch
	case h < 180:
		g, b = ch, x
	case h < 240:
		g, b = x, ch
	case h < 300:
		r, b = x, ch
	default:
		r, b = ch, x
	}
	u := func(v float64) uint8 { return uint8(math.Round((v + m) * 255)) }
	return color.RGBA{u(r), u(g), u(b), 0xff}
}

// axis picks a round step (1, 2, 2.5 or 5 times a power of ten, whole numbers only) and the
// fewest steps, three to five, that reach n.
func axis(n int) (top, step int) {
	if n <= 4 {
		return 4, 1
	}
	raw := float64(n) / 4
	exp := math.Pow(10, math.Floor(math.Log10(raw)))
	for _, f := range []float64{1, 2, 2.5, 5, 10} {
		s := f * exp
		if s >= raw && s == math.Trunc(s) {
			step = int(s)
			break
		}
	}
	return step * int(math.Ceil(float64(n)/float64(step))), step
}

func maxOf(v []int) int {
	m := 0
	for _, n := range v {
		m = max(m, n)
	}
	return m
}

func thousands(n int) string {
	s := strconv.Itoa(n)
	var b bytes.Buffer
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// compact writes axis labels: 950, 1.2k, 15k.
func compact(n int) string {
	switch {
	case n >= 10000:
		return strconv.Itoa(n/1000) + "k"
	case n >= 1000:
		return strconv.FormatFloat(float64(n)/1000, 'f', -1, 64) + "k"
	default:
		return strconv.Itoa(n)
	}
}

func day(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func monday(t time.Time) time.Time {
	return t.AddDate(0, 0, -((int(t.Weekday()) + 6) % 7))
}
