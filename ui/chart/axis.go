// The remote tab's shared time axis: the server seconds onto pixel columns, and per-column min/max/mean envelopes so a
// day of 1-s points draws as 1500 columns without losing a one-second spike.

package chart

import "math"

// Axis maps the server seconds [T0, T1] onto pixel columns [X0, X1). Envelopes group samples in absolute-time bins of Bin
// seconds (0: 1), so a bin keeps its value while the axis slides; T0 and T1 sit on bin boundaries.
type Axis struct {
	T0, T1 int64
	X0, X1 int
	Bin    int64
}

// AxisBin is the smallest divisor of rangeSec that is a multiple of gcd(step, rangeSec) and at least ceil(rangeSec/w), so a
// column holds at most one bin start; w <= 0 gives the gcd. step may be stale (the last range's data) for one frame.
func AxisBin(rangeSec, w, step int64) int64 {
	g, b := max(step, 1), rangeSec
	for b != 0 {
		g, b = b, g%b
	}
	if w <= 0 {
		return g
	}
	v := max(1, (rangeSec+w-1)/w)
	for d := (v + g - 1) / g * g; d < rangeSec; d += g {
		if rangeSec%d == 0 {
			return d
		}
	}
	return rangeSec
}

// BinCol is the column (from X0) of the bin holding second t.
func (a Axis) BinCol(t int64) int {
	b := max(a.Bin, 1)
	return a.X(FloorDiv(t, b)*b) - a.X0
}

func FloorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// X is the column holding second t (integer maths: X(T(x)) == x on wide spans, T(X(t)) == t on narrow ones).
func (a Axis) X(t int64) int {
	s, w := a.T1-a.T0, int64(a.X1-a.X0)
	if s <= 0 || w <= 0 {
		return a.X0
	}
	return a.X0 + int(FloorDiv((t-a.T0)*w, s))
}

// T is the first second whose column is x.
func (a Axis) T(x int) int64 {
	s, w := a.T1-a.T0, int64(a.X1-a.X0)
	if s <= 0 || w <= 0 {
		return a.T0
	}
	return a.T0 - FloorDiv(-int64(x-a.X0)*s, w) // ceil
}

// BinX is where column c (from X0) is drawn: the exact x of its bin start, so a bin close shifts every bin by the same
// w*Bin/s px instead of re-spacing them by 1 or 2 px. A column without a bin start draws at its centre.
func (a Axis) BinX(c int) float32 {
	s, w, b := a.T1-a.T0, int64(a.X1-a.X0), max(a.Bin, 1)
	if s <= 0 || w <= 0 {
		return float32(a.X0+c) + 0.5
	}
	t := -FloorDiv(-a.T(a.X0+c), b) * b // the first bin start at or after the column's first second
	if a.X(t) != a.X0+c {
		return float32(a.X0+c) + 0.5
	}
	return float32(a.X0) + float32(float64(t-a.T0)*float64(w)/float64(s)) + 0.5
}

// Column is one pixel column of a series; N == 0 means no data there.
type Column struct {
	Min, Max, Mean float64
	N              int
}

// Envelope reduces points (NaN = missing) at times ts to one Column per pixel of axis: bin b in column X(b*Bin), every
// other column empty.
func Envelope(points []float64, ts []int64, axis Axis) []Column {
	return EnvelopeOf(ts, points, points, points, axis)
}

// EnvelopeOf is Envelope for points that are already aggregates (a bucket's min, max and mean).
func EnvelopeOf(ts []int64, lo, hi, mean []float64, a Axis) []Column {
	cols := make([]Column, max(a.X1-a.X0, 0))
	for i, t := range ts {
		x := a.BinCol(t)
		if x < 0 || x >= len(cols) || math.IsNaN(mean[i]) {
			continue
		}
		c := &cols[x]
		if c.N == 0 {
			c.Min, c.Max = lo[i], hi[i]
		} else {
			c.Min, c.Max = math.Min(c.Min, lo[i]), math.Max(c.Max, hi[i])
		}
		c.Mean += mean[i]
		c.N++
	}
	for i := range cols {
		if cols[i].N > 0 {
			cols[i].Mean /= float64(cols[i].N)
		}
	}
	return cols
}
