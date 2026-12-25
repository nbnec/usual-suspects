package main

import (
	"math"
	"math/rand/v2"
	"sort"
	"testing"

	"usualsuspects/ui/chart"
)

// binCols maps each bin start on a to its column (one column per bin).
func binCols(cols []chart.Column, a chart.Axis) map[int64]chart.Column {
	m := map[int64]chart.Column{}
	for b := a.T0; b < a.T1; b += a.Bin {
		if c := cols[a.X(b)-a.X0]; c.N > 0 {
			m[b] = c
		}
	}
	return m
}

func TestEnvelopeStableAcrossTicks(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	now := int64(1_800_000_001)
	var ts []int64
	var ps []float64
	for x := now - 7200; x <= now+20; x++ {
		ts, ps = append(ts, x), append(ps, rng.Float64()*100)
	}
	upTo := func(t1 int64) ([]int64, []float64) { // the samples that have arrived by t1
		n := sort.Search(len(ts), func(i int) bool { return ts[i] > t1 })
		return ts[:n], ps[:n]
	}
	s := &srvTab{rangeSec: 3600, maxStep: 1}
	a0 := s.timeAxis(now, 0, 1500)
	if a0.Bin != 3 {
		t.Fatalf("Bin = %d, want 3", a0.Bin)
	}
	t0, p0 := upTo(now)
	ref := binCols(chart.Envelope(p0, t0, a0), a0)
	filling := chart.FloorDiv(now, a0.Bin) * a0.Bin
	for k := int64(1); k <= 2*a0.Bin; k++ {
		a := s.timeAxis(now+k, 0, 1500)
		tk, pk := upTo(now + k)
		got := binCols(chart.Envelope(pk, tk, a), a)
		for b, c := range ref {
			if g, ok := got[b]; ok && b != filling && g != c {
				t.Fatalf("k=%d: bin %d was %+v, now %+v", k, b, c, g)
			}
		}
	}
}

func TestNewestOnScreen(t *testing.T) {
	for _, r := range []int64{300, 3600, 21600, 86400, 604800, 2592000} {
		for _, now := range []int64{1_800_000_000, 1_800_000_001, 1_800_003_599, 1_800_003_600} {
			s := &srvTab{rangeSec: r}
			s.maxStep = s.step(1500)
			a := s.timeAxis(now, 56, 1556)
			if x := a.X(chart.FloorDiv(now, a.Bin) * a.Bin); x < a.X0 || x >= a.X1 {
				t.Errorf("range %d, now %d (Bin %d): the newest frame maps to %d, outside [%d, %d)", r, now, a.Bin, x, a.X0, a.X1)
			}
			if a.T1-a.T0 != r || a.T0%a.Bin != 0 {
				t.Errorf("range %d: axis %+v", r, a)
			}
		}
	}
}

func TestT1Monotonic(t *testing.T) {
	s := &srvTab{rangeSec: 3600, maxStep: 1}
	base := int64(1_800_000_000) // a bin boundary (Bin 3)
	prev := int64(0)
	for i := range 20 {
		now := base + 1 - 2*int64(i%2) // the offset alternates ±1 s around the boundary
		a := s.timeAxis(now, 0, 1500)
		if a.T1 < prev {
			t.Fatalf("frame %d: T1 fell from %d to %d", i, prev, a.T1)
		}
		prev = a.T1
	}
	if a := s.timeAxis(base-10, 0, 1500); a.T1 >= prev {
		t.Fatalf("a step back of more than 2 bins must reset T1: got %d, held %d", a.T1, prev)
	}
}

func TestOneColumnPerBin(t *testing.T) {
	s := &srvTab{rangeSec: 300, maxStep: 1}
	now := int64(1_800_000_000)
	a := s.timeAxis(now, 0, 1500)
	var ts []int64
	var ps []float64
	for x := a.T0 - 100; x <= now; x++ {
		ts, ps = append(ts, x), append(ps, 1)
	}
	n := 0
	for _, c := range chart.Envelope(ps, ts, a) {
		if c.N > 0 {
			n++
		}
	}
	if n != 300 {
		t.Fatalf("%d columns hold data, want 300 (the other 1200 empty)", n)
	}
}

func TestBinXUniformShift(t *testing.T) {
	s := &srvTab{rangeSec: 3600, maxStep: 1}
	now := int64(1_800_000_001)
	a1 := s.timeAxis(now, 0, 1500)
	a2 := s.timeAxis(now+a1.Bin, 0, 1500)
	want := float64(1500*a1.Bin) / 3600
	n := 0
	for b := a2.T0; b < a1.T1; b += a1.Bin {
		d := float64(a1.BinX(a1.BinCol(b)) - a2.BinX(a2.BinCol(b)))
		if math.Abs(d-want) > 1e-3 {
			t.Fatalf("bin %d moved %v px, want %v", b, d, want)
		}
		n++
	}
	if n != 3600/int(a1.Bin)-1 {
		t.Fatalf("compared %d bins", n)
	}
}

func TestEnvelopeBarsCoverBins(t *testing.T) {
	s := &srvTab{rangeSec: 3600, maxStep: 1}
	for now := int64(1_800_000_000); now < 1_800_000_003; now++ { // every phase of the 1.25-px bin pitch
		a := s.timeAxis(now, 0, 1500)
		s.envAxis = a
		var ts []int64
		var ps []float64
		for x := a.T0; x <= now; x++ {
			ts, ps = append(ts, x), append(ps, 1)
		}
		cols := chart.Envelope(ps, ts, a)
		spans := chart.BinSpans(cols, a, s.gapPx())
		prev, n := -1, 0
		for k, c := range cols {
			if c.N == 0 {
				if spans[k] != [2]int{} {
					t.Fatalf("empty column %d painted %v", k, spans[k])
				}
				continue
			}
			if sp := spans[k]; sp[1] <= sp[0] || (prev >= 0 && sp[0] != spans[prev][1]) {
				t.Fatalf("now %d: column %d span %v after %v", now, k, sp, spans[max(prev, 0)])
			}
			prev, n = k, n+1
		}
		if n != 1200 {
			t.Fatalf("now %d: %d bins", now, n)
		}
	}
	// A hole wider than gap stays a hole.
	a := chart.Axis{T0: 0, T1: 3600, X0: 0, X1: 1500, Bin: 3}
	cols := make([]chart.Column, 1500)
	cols[a.BinCol(0)], cols[a.BinCol(300)] = chart.Column{N: 1}, chart.Column{N: 1}
	sp := chart.BinSpans(cols, a, 2.51)
	if got := sp[a.BinCol(0)]; got[1]-got[0] > 2 {
		t.Fatalf("a bin before a hole spans %v", got)
	}
}

// TestOneBinHoleBridgedAt60Min: at 60 min, w=1500, one missing 3-s bin is exactly the 2.5-px gap and is bridged at every
// bin and every phase of the 1.25-px pitch; a two-bin hole is not.
func TestOneBinHoleBridgedAt60Min(t *testing.T) {
	s := &srvTab{rangeSec: 3600, maxStep: 1}
	for now := int64(1_800_000_000); now < 1_800_000_003; now++ {
		a := s.timeAxis(now, 0, 1500)
		s.envAxis = a
		gap := s.gapPx()
		if gap != 2.5 {
			t.Fatalf("gap %v, want 2.5", gap)
		}
		for b := a.T0; b+3*a.Bin < a.T1; b += a.Bin {
			x := func(k int64) float32 { return a.BinX(a.BinCol(b + k*a.Bin)) }
			if !chart.Bridged(x(2)-x(0), gap) {
				t.Fatalf("now %d bin %d: one-bin hole %v px not bridged", now, b, x(2)-x(0))
			}
			if chart.Bridged(x(3)-x(0), gap) {
				t.Fatalf("now %d bin %d: two-bin hole %v px bridged", now, b, x(3)-x(0))
			}
		}
		cols := make([]chart.Column, 1500)
		b := a.T0 + 600*a.Bin
		cols[a.BinCol(b)], cols[a.BinCol(b+2*a.Bin)] = chart.Column{N: 1}, chart.Column{N: 1}
		if sp := chart.BinSpans(cols, a, gap); sp[a.BinCol(b)][1] != sp[a.BinCol(b+2*a.Bin)][0] {
			t.Fatalf("now %d: bar before a one-bin hole spans %v, next starts %v", now, sp[a.BinCol(b)], sp[a.BinCol(b+2*a.Bin)])
		}
	}
}
