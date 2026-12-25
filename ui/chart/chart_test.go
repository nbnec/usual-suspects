package chart

import (
	"context"
	"gioui.org/f32"
	"gioui.org/op"
	"image/color"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestNoWindowsOnlyImports keeps the module importable by a phone app: neither package may pull the window runtime
// (gioui.org/app) or Windows system calls.
func TestNoWindowsOnlyImports(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "list", "-deps", "usualsuspects/ui/chart", "usualsuspects/ui/theme")
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=mod", "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps: %v\n%s", err, out)
	}
	for _, bad := range []string{"gioui.org/app", "golang.org/x/sys/windows"} {
		if strings.Contains(string(out), bad) {
			t.Errorf("usualsuspects/ui depends on %s", bad)
		}
	}
}

func TestAxisRoundTrip(t *testing.T) {
	// Wide span (1 day on 1500 px): every pixel maps to a time that maps back to it.
	a := Axis{T0: 1_800_000_000, T1: 1_800_000_000 + 86400, X0: 56, X1: 1556}
	for x := a.X0; x < a.X1; x++ {
		if got := a.X(a.T(x)); got != x {
			t.Fatalf("day: X(T(%d)) = %d", x, got)
		}
	}
	// Narrow span (5 min on 1500 px): every second maps to a pixel that maps back to it.
	a = Axis{T0: 1_800_000_000, T1: 1_800_000_000 + 300, X0: 56, X1: 1556}
	for ts := a.T0; ts < a.T1; ts++ {
		if got := a.T(a.X(ts)); got != ts {
			t.Fatalf("5 min: T(X(%d)) = %d", ts, got)
		}
	}
	if a.X(a.T0) != a.X0 || a.X(a.T1) != a.X1 {
		t.Fatalf("ends: X(T0)=%d X(T1)=%d", a.X(a.T0), a.X(a.T1))
	}
	if a.X(a.T0-1) >= a.X0 {
		t.Fatalf("a time before T0 must fall left of X0, got %d", a.X(a.T0-1))
	}
}

func TestEnvelopeKeepsSpike(t *testing.T) {
	const day = 86400
	t0 := int64(1_800_000_000)
	ts := make([]int64, day)
	ps := make([]float64, day)
	for i := range ts {
		ts[i], ps[i] = t0+int64(i), 5
	}
	spike := 51_234
	ps[spike] = 100
	a := Axis{T0: t0, T1: t0 + day, X0: 0, X1: 1500}
	cols := Envelope(ps, ts, a)
	if len(cols) != 1500 {
		t.Fatalf("columns = %d", len(cols))
	}
	c := cols[a.X(ts[spike])]
	if c.Max != 100 || c.Min != 5 {
		t.Fatalf("spike column = %+v, want max 100 min 5", c)
	}
	if c.Mean <= 5 || c.Mean >= 100 {
		t.Fatalf("spike column mean = %v", c.Mean)
	}
	if o := cols[0]; o.Max != 5 || o.N == 0 {
		t.Fatalf("plain column = %+v", o)
	}
}

func TestAxisBin(t *testing.T) {
	for _, c := range []struct{ s, w, step, want int64 }{
		{300, 1500, 1, 1},
		{3600, 1500, 1, 3},
		{21600, 1500, 60, 60},
		{604800, 1500, 3600, 3600},
		{3600, 520, 1, 8}, // the formula gives 7, which does not divide 3600
		{3600, 0, 1, 1},   // w = 0: step
		{21600, 0, 60, 60},
	} {
		if got := AxisBin(c.s, c.w, c.step); got != c.want {
			t.Errorf("AxisBin(%d s, %d px, step %d) = %d, want %d", c.s, c.w, c.step, got, c.want)
		}
	}
}

func TestAxisBinStaleStep(t *testing.T) {
	// The first frame after a range click still holds 7-d buckets (step 3600) against a 900-s range.
	b := AxisBin(900, 1500, 3600)
	if b <= 0 || 900%b != 0 {
		t.Fatalf("AxisBin(900, 1500, 3600) = %d, want a divisor of 900", b)
	}
}

// bezierY is the curve's y at t for the segment k..k+1 as monotonePoints flattens it.
func bezierY(xs, ys, m []float32, k int, t float32) float32 {
	c0, c1 := segCtl(xs[k], ys[k], xs[k+1], ys[k+1], m[k], m[k+1])
	u := 1 - t
	return u*u*u*ys[k] + 3*u*u*t*c0.Y + 3*u*t*t*c1.Y + t*t*t*ys[k+1]
}

func randSeries(n int, seed int64) (xs, ys []float32) {
	r := rand.New(rand.NewSource(seed))
	xs, ys = make([]float32, n), make([]float32, n)
	y := float32(100)
	for i := range xs {
		xs[i] = float32(i) * 2
		switch r.Intn(6) {
		case 0: // spike
			y = float32(r.Intn(200))
		case 1, 2: // flat run
		default:
			y += float32(r.Intn(21) - 10)
		}
		ys[i] = y
	}
	return
}

func TestMonotoneNoOvershoot(t *testing.T) {
	for seed := int64(1); seed <= 5; seed++ {
		xs, ys := randSeries(600, seed)
		m := monotoneSlopes(xs, ys)
		for k := 0; k+1 < len(xs); k++ {
			lo, hi := min(ys[k], ys[k+1]), max(ys[k], ys[k+1])
			for s := 0; s <= 20; s++ {
				if y := bezierY(xs, ys, m, k, float32(s)/20); y < lo-0.01 || y > hi+0.01 {
					t.Fatalf("seed %d segment %d t=%d/20: y=%v outside [%v,%v]", seed, k, s, y, lo, hi)
				}
			}
		}
	}
}

// TestMonotonePointsFollowCurve: the flattened points lie on the cubic, the curve stays within FlatTol of every chord
// (measured across it), and no point leaves the band between its two data neighbours; on 2-px slots and on 20-px ones,
// where the curve is far from its chords.
func TestMonotonePointsFollowCurve(t *testing.T) {
	for seed := int64(1); seed <= 10; seed++ {
		xs, ys := randSeries(600, (seed+1)/2)
		if seed%2 == 0 {
			for i := range xs {
				xs[i] *= 10
			}
		}
		m := monotoneSlopes(xs, ys)
		pts := monotonePoints(xs, ys)
		prev, k := f32.Pt(xs[0], ys[0]), 0
		for _, q := range pts {
			for q.X > xs[k+1] {
				k++
			}
			tq := (q.X - xs[k]) / (xs[k+1] - xs[k])
			if d := q.Y - bezierY(xs, ys, m, k, tq); d < -0.01 || d > 0.01 {
				t.Fatalf("seed %d segment %d: point %v is %v off the curve", seed, k, q, d)
			}
			if lo, hi := min(ys[k], ys[k+1]), max(ys[k], ys[k+1]); q.Y < lo-0.01 || q.Y > hi+0.01 {
				t.Fatalf("seed %d segment %d: point %v outside [%v,%v]", seed, k, q, lo, hi)
			}
			c := q.Sub(prev) // prev..q is a chord inside segment k
			l := float32(math.Hypot(float64(c.X), float64(c.Y)))
			for s := 1; s < 8; s++ {
				x := prev.X + c.X*float32(s)/8
				v := f32.Pt(x, bezierY(xs, ys, m, k, (x-xs[k])/(xs[k+1]-xs[k]))).Sub(prev)
				if d := float32(math.Abs(float64(c.X*v.Y-c.Y*v.X))) / l; d > FlatTol+0.01 {
					t.Fatalf("seed %d segment %d: the curve strays %v px from chord %v-%v", seed, k, d, prev, q)
				}
			}
			if q.X == xs[k+1] && q.Y != ys[k+1] {
				t.Fatalf("seed %d: segment %d ends at %v, want the data point %v", seed, k, q, ys[k+1])
			}
			prev = q
		}
		if last := pts[len(pts)-1]; last != f32.Pt(xs[len(xs)-1], ys[len(ys)-1]) {
			t.Fatalf("seed %d: path ends at %v, not the last point", seed, last)
		}
	}
}

func TestMonotoneKeepsMonotone(t *testing.T) {
	xs := []float32{0, 5, 10, 20, 21, 40, 60}
	ys := []float32{0, 1, 1, 9, 30, 31, 90} // rising with a flat step and a steep jump
	m := monotoneSlopes(xs, ys)
	prev := ys[0]
	for k := 0; k+1 < len(xs); k++ {
		for s := 0; s <= 50; s++ {
			y := bezierY(xs, ys, m, k, float32(s)/50)
			if y < prev-0.001 {
				t.Fatalf("segment %d: y fell from %v to %v", k, prev, y)
			}
			prev = y
		}
	}
	if m[1] != 0 || m[2] != 0 {
		t.Fatalf("slopes beside a flat step = %v, %v, want 0", m[1], m[2])
	}
}

func TestMonotoneGapsAndSinglePoint(t *testing.T) {
	nan := float32(math.NaN())
	xs, ys := []float32{0, 2, 4, 6, 8, 10}, []float32{1, 5, nan, 3, 9, 2}
	if _, _, runs := validRuns(xs, ys, 2.5); !slices.Equal(runs, []int{0, 2, 2, 5}) {
		t.Fatalf("a NaN hole wider than the gap should split the line: bounds %v", runs)
	}
	if _, _, runs := validRuns(xs, ys, 5); !slices.Equal(runs, []int{0, 5}) {
		t.Fatalf("a NaN hole within the gap should keep one run: bounds %v", runs)
	}
	if _, _, runs := validRuns([]float32{10}, []float32{5}, 3); !slices.Equal(runs, []int{0, 1}) {
		t.Fatalf("a single point is a run of 1: %v", runs)
	}
	var ops op.Ops // a single point (fill only), two points (straight) and a split series must draw without panicking
	Polyline(&ops, []float32{10}, []float32{5}, 20, color.NRGBA{A: 255}, color.NRGBA{A: 60}, 1, 5)
	Polyline(&ops, []float32{10, 12}, []float32{5, 9}, 20, color.NRGBA{A: 255}, color.NRGBA{A: 60}, 1, 5)
	Polyline(&ops, xs, ys, 20, color.NRGBA{A: 255}, color.NRGBA{A: 60}, 1, 2.5)
	if m := monotoneSlopes([]float32{0, 2}, []float32{1, 5}); len(m) != 2 || m[0] != 2 || m[1] != 2 {
		t.Fatalf("two points should be one straight secant, got %v", m)
	}
}

func benchSeries() (xs []float32, ys [][]float32) {
	xs = make([]float32, 600)
	for i := range xs {
		xs[i] = float32(i) * 2
	}
	for s := int64(0); s < 12; s++ {
		_, y := randSeries(600, s+1)
		ys = append(ys, y)
	}
	return
}

func benchPolyline(b *testing.B, f func(*op.Ops, []float32, []float32, float32, color.NRGBA, color.NRGBA, float32, float32)) {
	xs, ys := benchSeries()
	b.ReportAllocs()
	for b.Loop() {
		var ops op.Ops
		for _, y := range ys {
			f(&ops, xs, y, 200, color.NRGBA{A: 255}, color.NRGBA{A: 60}, 1.5, 3)
		}
	}
}

func BenchmarkPolylineSmooth(b *testing.B)   { benchPolyline(b, Polyline) }
func BenchmarkPolylineStraight(b *testing.B) { benchPolyline(b, PolylineStraight) }

// TestStackedEdgesShared: a stacked layer's lower edge is the layer below's top, point for point (walked back), at 2-px
// slots and at 20-px ones where the curve is far from its chords; a sliver or overlap between layers would show.
func TestStackedEdgesShared(t *testing.T) {
	for _, slot := range []float32{2, 20} {
		xs, a := randSeries(300, 3)
		_, b := randSeries(300, 4)
		for i := range xs {
			xs[i] *= slot / 2
		}
		base := make([]float32, len(xs))
		hi1, hi2 := make([]float32, len(xs)), make([]float32, len(xs))
		for i := range xs {
			base[i] = 500
			hi1[i] = base[i] - a[i]
			hi2[i] = hi1[i] - b[i]
		}
		top1, _ := bandEdges(xs, hi1, base)
		_, bottom2 := bandEdges(xs, hi2, hi1)
		back := slices.Clone(bottom2)
		slices.Reverse(back)
		if !slices.Equal(top1, back) {
			t.Fatalf("slot %v: layer 2's bottom (%d points) is not layer 1's top (%d points) reversed", slot, len(back), len(top1))
		}
		if len(top1) <= len(xs) && slot == 20 {
			t.Fatalf("slot 20: %d top points for %d slots, the curve was not flattened", len(top1), len(xs))
		}
	}
}

// TestFlattenNonFinite: a non-finite y must not split its segments to the depth cap (256 points each).
func TestFlattenNonFinite(t *testing.T) {
	inf, nan := float32(math.Inf(1)), float32(math.NaN())
	for _, bad := range []float32{inf, -inf, nan} {
		xs := []float32{0, 20, 40, 60, 80}
		ys := []float32{10, 50, bad, 30, 70}
		if n := len(monotonePoints(xs, ys)); n > 4*8 {
			t.Fatalf("y %v: %d points for 4 segments", bad, n)
		}
	}
}

// TestPathsHaveNoCurveOps: Gio splits curve ops into quads every frame (~65 % of a core at idle), so the chart paths
// stay straight segments.
func TestPathsHaveNoCurveOps(t *testing.T) {
	src, err := os.ReadFile("draw.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"CubeTo(", "QuadTo(", "ArcTo(", "Cube(", "Quad(", "Arc("} {
		if strings.Contains(string(src), op) {
			t.Errorf("draw.go uses %s", op)
		}
	}
}

// TestFlatPointBudget: on the bench's 600-point series at 2-px slots the curve costs at most 1.2 points per segment
// (each point is a vertex of the line's outline; while lines were Gio strokes, each also cost an offset and a join).
func TestFlatPointBudget(t *testing.T) {
	xs, ys := benchSeries()
	for i, y := range ys {
		if n, segs := len(monotonePoints(xs, y)), len(xs)-1; float64(n) > 1.2*float64(segs) {
			t.Fatalf("series %d: %d points for %d segments", i, n, segs)
		}
	}
}

// TestStrokeQuads: each segment is one rectangle width px across, running strokeExt half-widths past both ends along
// the segment, all wound the same way (opposite windings would cancel in Gio's fill); zero-length segments are dropped.
func TestStrokeQuads(t *testing.T) {
	xs, ys := randSeries(200, 7)
	pts := []f32.Point{f32.Pt(xs[0], ys[0])}
	pts = append(pts, monotonePoints(xs, ys)...)
	pts = append(pts, pts[len(pts)-1]) // a zero-length segment
	const w = 1.5
	qs := strokeQuads(pts, w)
	if len(qs) != len(pts)-2 {
		t.Fatalf("%d quads for %d segments (one of zero length)", len(qs), len(pts)-2)
	}
	near := func(a, b f32.Point) bool { d := a.Sub(b); return math.Hypot(float64(d.X), float64(d.Y)) < 1e-3 }
	for i, q := range qs {
		a, b := pts[i], pts[i+1]
		d := b.Sub(a)
		l := float32(math.Hypot(float64(d.X), float64(d.Y)))
		u := d.Mul(1 / l)
		e := u.Mul(strokeExt * w / 2)
		if mid := q[0].Add(q[3]).Mul(0.5); !near(mid, a.Sub(e)) {
			t.Fatalf("segment %d: starts at %v, want %v", i, mid, a.Sub(e))
		}
		if mid := q[1].Add(q[2]).Mul(0.5); !near(mid, b.Add(e)) {
			t.Fatalf("segment %d: ends at %v, want %v", i, mid, b.Add(e))
		}
		if s := q[0].Sub(q[3]); math.Abs(math.Hypot(float64(s.X), float64(s.Y))-w) > 1e-3 || math.Abs(float64(s.X*u.X+s.Y*u.Y)) > 1e-3 {
			t.Fatalf("segment %d: cross side %v is not %v px across the segment", i, s, w)
		}
		var area float32
		for k := range q {
			area += q[k].X*q[(k+1)%4].Y - q[(k+1)%4].X*q[k].Y
		}
		if area >= 0 {
			t.Fatalf("segment %d: wound the other way (area %v)", i, area)
		}
	}
}

// TestInfCoordinate: an infinite y is a missing slot (the line breaks there, the rest draws), and a segment of
// infinite length gets no rectangle while its neighbours keep theirs.
func TestInfCoordinate(t *testing.T) {
	inf := float32(math.Inf(1))
	xs, ys := []float32{0, 2, 4, 6, 8, 10}, []float32{1, 5, inf, 3, 9, 2}
	if _, _, runs := validRuns(xs, ys, 2.5); !slices.Equal(runs, []int{0, 2, 2, 5}) {
		t.Fatalf("an infinite y should break the line like a NaN: bounds %v", runs)
	}
	pts := []f32.Point{{X: 0, Y: 1}, {X: 2, Y: 5}, {X: 4, Y: inf}, {X: 6, Y: 3}, {X: 8, Y: 9}}
	qs := strokeQuads(pts, 1.5)
	if len(qs) != 2 {
		t.Fatalf("%d rectangles, want the 2 finite segments", len(qs))
	}
	for _, q := range qs {
		for _, p := range q {
			if !finite32(p.X) || !finite32(p.Y) {
				t.Fatalf("a rectangle has a non-finite corner: %v", q)
			}
		}
	}
	var ops op.Ops // the whole series draws without panicking
	Polyline(&ops, xs, ys, 20, color.NRGBA{A: 255}, color.NRGBA{A: 60}, 1, 2.5)
	FillBetween(&ops, xs, []float32{20, 20, 20, 20, 20, 20}, ys, color.NRGBA{A: 60}, 2.5)
}
