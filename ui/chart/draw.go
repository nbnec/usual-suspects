// Chart drawing leaves: rectangles, curves, fills, y ticks and the heat-strip colours, each a pure function of its
// arguments (moved verbatim from the window: float expressions unchanged, so every pixel stays the same).

package chart

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"slices"

	"gioui.org/f32"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

func FillRect(ops *op.Ops, r image.Rectangle, c color.NRGBA) {
	defer clip.Rect(r).Push(ops).Pop()
	paint.Fill(ops, c)
}

// BoxRect draws a 1-px frame in c just inside r: the pinned name's mark.
func BoxRect(ops *op.Ops, r image.Rectangle, c color.NRGBA) {
	for _, e := range []image.Rectangle{{r.Min, image.Pt(r.Max.X, r.Min.Y+1)}, {image.Pt(r.Min.X, r.Max.Y-1), r.Max},
		{r.Min, image.Pt(r.Min.X+1, r.Max.Y)}, {image.Pt(r.Max.X-1, r.Min.Y), r.Max}} {
		FillRect(ops, e, c)
	}
}

func NiceStep(span float64, n int) float64 {
	if span <= 0 {
		return 1
	}
	raw := span / float64(n)
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	for _, m := range []float64{1, 2, 2.5, 5, 10} {
		if raw <= m*mag {
			return m * mag
		}
	}
	return 10 * mag
}

func FmtNum(v float64) string {
	v = math.Abs(v)
	switch {
	case v == 0:
		return "0"
	case v < 0.1:
		return fmt.Sprintf("%.2f", v)
	case v < 10 && v != math.Floor(v):
		return fmt.Sprintf("%.1f", v)
	default:
		return fmt.Sprintf("%.0f", v)
	}
}

// GapTol keeps float32 rounding out of a gap decision that lands on maxGap: at 60 min a one-bin hole is exactly the gap.
const GapTol = 1e-3

// Bridged: two valid points dx pixels apart are joined.
func Bridged(dx, maxGap float32) bool { return dx <= maxGap+GapTol }

// validRuns drops NaN (and non-finite) slots and returns the remaining points with the bounds of each gap-free run (run i is
// cx[bounds[2i]:bounds[2i+1]]): a run breaks where two valid points are more than maxGap pixels apart.
func validRuns(xs, ys []float32, maxGap float32) (cx, cy []float32, bounds []int) {
	for i := range xs {
		if finite32(xs[i]) && finite32(ys[i]) { // NaN is a missing slot; an infinite value is treated as one
			cx, cy = append(cx, xs[i]), append(cy, ys[i])
		}
	}
	for start := 0; start < len(cx); {
		end := start + 1
		for end < len(cx) && Bridged(cx[end]-cx[end-1], maxGap) {
			end++
		}
		bounds = append(bounds, start, end)
		start = end
	}
	return
}

// monotoneSlopes are the Fritsch-Carlson tangents (dy/dx) at each point of a run: the mean of the two neighbouring
// secants, zero at a local extremum or beside a flat step, and shortened where the curve would overshoot (alpha^2+beta^2 <= 9).
func monotoneSlopes(xs, ys []float32) []float32 {
	n := len(xs)
	m := make([]float32, n)
	if n < 2 {
		return m
	}
	d := make([]float32, n-1)
	for k := range d {
		if h := xs[k+1] - xs[k]; h > 0 {
			d[k] = (ys[k+1] - ys[k]) / h
		}
	}
	m[0], m[n-1] = d[0], d[n-2]
	for k := 1; k < n-1; k++ {
		if d[k-1]*d[k] > 0 {
			m[k] = (d[k-1] + d[k]) / 2
		}
	}
	for k, dk := range d {
		if dk == 0 {
			m[k], m[k+1] = 0, 0
			continue
		}
		a, b := m[k]/dk, m[k+1]/dk
		if s := a*a + b*b; s > 9 {
			tau := 3 / float32(math.Sqrt(float64(s)))
			m[k], m[k+1] = tau*a*dk, tau*b*dk
		}
	}
	return m
}

// segCtl are the cubic control points of the segment (x0,y0)-(x1,y1) with end tangents m0 and m1.
func segCtl(x0, y0, x1, y1, m0, m1 float32) (c0, c1 f32.Point) {
	h := (x1 - x0) / 3
	return f32.Pt(x0+h, y0+m0*h), f32.Pt(x1-h, y1-m1*h)
}

// FlatTol is the most, in px, the flattened curve strays from the cubic (measured across the chord, as a stroke sees it).
const FlatTol = 0.5

// monotonePoints continue a curve standing at (xs[0], ys[0]) along a monotone cubic through the points: it passes
// through every point and never leaves the band between two neighbours (Fritsch-Carlson), so a spike stays a spike and
// a flat run stays flat; two points are one straight segment. Each segment's cubic is split in halves until every piece
// is a straight chord within FlatTol, so split points lie on the curve and a steep jump needs few of them. Gio gets only
// straight segments: it split every CubeTo into many quads each frame (~65 % of a core at idle).
func monotonePoints(xs, ys []float32) []f32.Point {
	m := monotoneSlopes(xs, ys)
	var out []f32.Point
	for k := 0; k+1 < len(xs); k++ {
		end := f32.Pt(xs[k+1], ys[k+1])
		if len(xs) == 2 || xs[k+1] <= xs[k] {
			out = append(out, end)
			continue
		}
		c0, c1 := segCtl(xs[k], ys[k], xs[k+1], ys[k+1], m[k], m[k+1])
		out = flattenCubic(out, f32.Pt(xs[k], ys[k]), c0, c1, end, 0)
	}
	return out
}

// flattenCubic appends p3 after enough on-curve points that each chord is within FlatTol of the cubic p0..p3: a cubic
// stays within 3/4 of its control points' distance from the chord.
func flattenCubic(out []f32.Point, p0, p1, p2, p3 f32.Point, depth int) []f32.Point {
	d := p3.Sub(p0)
	l := float32(math.Hypot(float64(d.X), float64(d.Y)))
	dist := func(q f32.Point) float32 {
		v := q.Sub(p0)
		if l == 0 {
			return float32(math.Hypot(float64(v.X), float64(v.Y)))
		}
		return float32(math.Abs(float64(d.X*v.Y-d.Y*v.X))) / l
	}
	if depth >= 8 || !(0.75*max(dist(p1), dist(p2)) > FlatTol) { // not ">": a NaN distance (non-finite y) stops at once
		return append(out, p3)
	}
	mid := func(a, b f32.Point) f32.Point { return a.Add(b).Mul(0.5) }
	a, b, c := mid(p0, p1), mid(p1, p2), mid(p2, p3)
	e, f := mid(a, b), mid(b, c)
	g := mid(e, f)
	out = flattenCubic(out, p0, a, e, g, depth+1)
	return flattenCubic(out, g, f, c, p3, depth+1)
}

// Polyline draws a smooth monotone curve (and an optional fill to y0) through points, skipping NaN slots and breaking only
// where two valid points are more than maxGap pixels apart (history rows are 2 s apart, often wider than a slot).
func Polyline(ops *op.Ops, xs, ys []float32, y0 float32, line, fill color.NRGBA, width, maxGap float32) {
	polyline(ops, xs, ys, y0, line, fill, width, maxGap, true)
}

// PolylineStraight is Polyline with straight segments, for lines that are steps by meaning.
func PolylineStraight(ops *op.Ops, xs, ys []float32, y0 float32, line, fill color.NRGBA, width, maxGap float32) {
	polyline(ops, xs, ys, y0, line, fill, width, maxGap, false)
}

func polyline(ops *op.Ops, xs, ys []float32, y0 float32, line, fill color.NRGBA, width, maxGap float32, smooth bool) {
	xs, ys, bounds := validRuns(xs, ys, maxGap)
	for r := 0; r < len(bounds); r += 2 {
		x, y := xs[bounds[r]:bounds[r+1]], ys[bounds[r]:bounds[r+1]]
		pts := []f32.Point{f32.Pt(x[0], y[0])} // the run's points, the flattened curve's when smooth
		if smooth {
			pts = append(pts, monotonePoints(x, y)...)
		} else {
			for i := 1; i < len(x); i++ {
				pts = append(pts, f32.Pt(x[i], y[i]))
			}
		}
		if fill.A > 0 {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(x[0], y0))
			for _, q := range pts {
				p.LineTo(q)
			}
			p.LineTo(f32.Pt(x[len(x)-1], y0))
			p.Close()
			paint.FillShape(ops, fill, clip.Outline{Path: p.End()}.Op())
		}
		if len(x) >= 2 {
			paint.FillShape(ops, line, clip.Outline{Path: strokeOutline(ops, pts, width)}.Op())
		}
	}
}

func IsNaN32(v float32) bool { return v != v }

func finite32(v float32) bool { return !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0) }

// YTicks are the y-axis tick values from the top down for [ymin, ymax] over h px: about 3, fewer when labels gap px
// tall would overlap; a chart too short for two labels keeps the top one (a step of at most the span, so one is in range).
func YTicks(ymin, ymax float64, h, gap int) []float64 {
	span := ymax - ymin
	step := NiceStep(span, 2)
	for n := 3; n >= 2; n-- {
		if st := NiceStep(span, n); span <= 0 || float64(h)*st/span >= float64(gap) {
			step = st
			break
		}
	}
	var out []float64
	for k := math.Floor(ymax/step + 1e-9); k*step >= ymin-1e-9; k-- { // whole multiples: no drift, so 0 is exactly 0
		y := k * step
		if len(out) > 0 && float64(h)*step/span < float64(gap) {
			break
		}
		out = append(out, y)
	}
	return out
}

// GapPx: on axis a, wider gaps than this between points are drawn as gaps.
func GapPx(a Axis) float32 {
	// 1.6 bins breaks the line at a one-bin hole, except under the 2.5-px floor: at 60 min (1.25-px bins) a one-bin hole is
	// exactly 2.5 px and is bridged on purpose (Bridged's GapTol decides it, not float rounding).
	return float32(math.Max(2.5, 1.6*float64(max(a.Bin, 1))*float64(a.X1-a.X0)/float64(a.T1-a.T0)))
}

// BinSpans is each column's painted span [lo, hi) in px (zero for an empty column): from its bin start to the next present
// bin's start, or its own bin width when that is more than gap away, so bars tile their bins with no comb of empty columns.
func BinSpans(cols []Column, a Axis, gap float32) [][2]int {
	out := make([][2]int, len(cols))
	bw := math.Max(1, float64(max(a.Bin, 1))*float64(a.X1-a.X0)/float64(a.T1-a.T0))
	next := math.NaN()
	for k := len(cols) - 1; k >= 0; k-- {
		if cols[k].N == 0 {
			continue
		}
		x0 := float64(a.BinX(k)) - 0.5
		x1 := x0 + bw
		if Bridged(float32(next-x0), gap) {
			x1 = next
		}
		lo := int(math.Round(x0))
		out[k], next = [2]int{lo, max(int(math.Round(x1)), lo+1)}, x0
	}
	return out
}

// FillBetween fills the area between lo and hi (y pixels) over runs of valid hi, breaking where points are more than maxGap
// apart.
func FillBetween(ops *op.Ops, xs, lo, hi []float32, col color.NRGBA, maxGap float32) {
	var idx []int
	for i := range xs {
		if finite32(xs[i]) && finite32(hi[i]) && finite32(lo[i]) {
			idx = append(idx, i)
		}
	}
	for start := 0; start < len(idx); {
		end := start + 1
		for end < len(idx) && Bridged(xs[idx[end]]-xs[idx[end-1]], maxGap) {
			end++
		}
		run := idx[start:end]
		x, h, l := make([]float32, len(run)), make([]float32, len(run)), make([]float32, len(run))
		for k, i := range run {
			x[k], h[k], l[k] = xs[i], hi[i], lo[i]
		}
		top, bottom := bandEdges(x, h, l)
		last := len(run) - 1
		const half = float32(0.5)
		var p clip.Path
		p.Begin(ops)
		p.MoveTo(f32.Pt(x[0]-half, h[0]))
		for _, q := range top {
			p.LineTo(q)
		}
		p.LineTo(f32.Pt(x[last]+half, h[last]))
		p.LineTo(f32.Pt(x[last]+half, l[last]))
		for _, q := range bottom {
			p.LineTo(q)
		}
		p.LineTo(f32.Pt(x[0]-half, l[0]))
		p.Close()
		paint.FillShape(ops, col, clip.Outline{Path: p.End()}.Op())
		start = end
	}
}

// bandEdges are a band's outline points: its top from left to right, then its bottom from right to left. The bottom is
// the curve through l computed left to right (the layer below's top when l is its hi) and walked back, so stacked layers
// share their edge exactly.
func bandEdges(x, h, l []float32) (top, bottom []f32.Point) {
	top = append([]f32.Point{f32.Pt(x[0], h[0])}, monotonePoints(x, h)...)
	bottom = append([]f32.Point{f32.Pt(x[0], l[0])}, monotonePoints(x, l)...)
	slices.Reverse(bottom)
	return top, bottom
}

// HeatLevels is the number of colour levels of a heat strip (level 0 is blank).
const HeatLevels = 32

var heatStops = []struct {
	f float64
	c color.NRGBA
}{{0, color.NRGBA{0x1e, 0x10, 0x30, 255}}, {0.4, color.NRGBA{0x6a, 0x2a, 0x9a, 255}}, {0.7, color.NRGBA{0xc8, 0x32, 0x5a, 255}}, {1, color.NRGBA{0xe8, 0x9c, 0xff, 255}}}

// HeatColour is level's colour (1..HeatLevels), interpolated between the heat stops.
func HeatColour(level uint8) color.NRGBA {
	f := float64(level-1) / (HeatLevels - 1)
	for i := 1; i < len(heatStops); i++ {
		if a, b := heatStops[i-1], heatStops[i]; f <= b.f {
			t := (f - a.f) / (b.f - a.f)
			mix := func(x, y uint8) uint8 { return uint8(float64(x) + t*(float64(y)-float64(x)) + 0.5) }
			return color.NRGBA{mix(a.c.R, b.c.R), mix(a.c.G, b.c.G), mix(a.c.B, b.c.B), 255}
		}
	}
	return heatStops[len(heatStops)-1].c
}

// InnerStroke draws a width px rounded edge just inside r. The parent clips to r, and an odd width centred on a
// whole-pixel path half-covers its pixels, so the path sits half a width inside r: the edge fills whole pixels.
func InnerStroke(ops *op.Ops, r image.Rectangle, rr, width int, col color.NRGBA) {
	h := float32(width) / 2
	defer op.Affine(f32.AffineId().Offset(f32.Pt(float32(r.Min.X)+h, float32(r.Min.Y)+h))).Push(ops).Pop()
	path := clip.UniformRRect(image.Rectangle{Max: r.Size().Sub(image.Pt(width, width))}, rr).Path(ops)
	paint.FillShape(ops, col, clip.Stroke{Path: path, Width: float32(width)}.Op())
}

// strokeExt is how far, in half-widths, each segment's rectangle runs past its ends to cover the joint with its
// neighbour. 0.25 keeps the ink of Gio's round-joined stroke (mean signed change within about 1 level of 255).
const strokeExt = 0.25

// strokeQuads are a polyline's segments as rectangles width px wide, each run strokeExt half-widths past its ends, all
// wound the same way: as one fill (Gio takes min(|winding|,1)) the overlaps stay solid. Zero-length segments are dropped.
func strokeQuads(pts []f32.Point, width float32) [][4]f32.Point {
	hw := width / 2
	var out [][4]f32.Point
	for i := 1; i < len(pts); i++ {
		a, b := pts[i-1], pts[i]
		d := b.Sub(a)
		l := float32(math.Hypot(float64(d.X), float64(d.Y)))
		if !(l > 0) || math.IsInf(float64(l), 0) { // a zero, NaN or infinite length: no rectangle
			continue
		}
		u := d.Mul(hw / l)
		n := f32.Pt(-u.Y, u.X)
		e := u.Mul(strokeExt)
		a, b = a.Sub(e), b.Add(e)
		out = append(out, [4]f32.Point{a.Add(n), b.Add(n), b.Sub(n), a.Sub(n)})
	}
	return out
}

// strokeOutline is the polyline through pts, width px wide, as an outline for clip.Outline: Gio's own stroker offsets
// every vertex and adds a round join each frame, which doubled the local tab's frame (the stack top lines).
func strokeOutline(ops *op.Ops, pts []f32.Point, width float32) clip.PathSpec {
	var p clip.Path
	p.Begin(ops)
	for _, q := range strokeQuads(pts, width) {
		p.MoveTo(q[0])
		p.LineTo(q[1])
		p.LineTo(q[2])
		p.LineTo(q[3])
		p.Close()
	}
	return p.End()
}

// Hatch fills r with 1-px diagonal lines, one every gap px along x, rising to the right: the mark of provisional values.
func Hatch(ops *op.Ops, r image.Rectangle, gap int, c color.NRGBA) {
	if r.Empty() || gap < 2 {
		return
	}
	defer clip.Rect(r).Push(ops).Pop()
	h, x0, y0, y1 := r.Dy(), float32(r.Min.X), float32(r.Max.Y), float32(r.Min.Y)
	var p clip.Path
	p.Begin(ops)
	for x := -h; x < r.Dx(); x += gap {
		fx := x0 + float32(x)
		p.MoveTo(f32.Pt(fx, y0))
		p.LineTo(f32.Pt(fx+float32(h), y1))
		p.LineTo(f32.Pt(fx+float32(h)+1, y1))
		p.LineTo(f32.Pt(fx+1, y0))
		p.Close()
	}
	paint.FillShape(ops, c, clip.Outline{Path: p.End()}.Op())
}
