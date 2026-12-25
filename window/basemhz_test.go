package main

import (
	"math"
	"strings"
	"testing"
)

// The CPU base clock is the collector's win.cpu.mhz reading, not a constant; without one the speed shows as % only.
func TestCPUBaseFromCollector(t *testing.T) {
	d := &serverData{Now: map[string]float64{"win.cpu.mhz": 2000}}
	if got := cpuSpeedTitle(d); !strings.Contains(got, "base 2000 MHz") {
		t.Errorf("title %q", got)
	}
	base, ok := baseMHz(d)
	if !ok || heatScale("cpu.core3.perf", base) != 20 || heatScale("cpu.core3.util", base) != 1 {
		t.Errorf("base %v %v: perf scale %v, util scale %v", base, ok, heatScale("cpu.core3.perf", base), heatScale("cpu.core3.util", base))
	}
	for _, d := range []*serverData{{}, {Now: map[string]float64{"win.cpu.mhz": 0}}} {
		if got := cpuSpeedTitle(d); !strings.Contains(got, "base clock") {
			t.Errorf("no reading: title %q", got)
		}
		if b, ok := baseMHz(d); ok || heatScale("cpu.core3.perf", b) != 1 {
			t.Errorf("no reading: base %v %v", b, ok)
		}
	}
	// A newest frame or point without the reading falls back to the newest one in the range.
	nan := math.NaN()
	for name, d := range map[string]*serverData{
		"rolling, newest frame lacks it": {Now: map[string]float64{"win.on_ac": 1}, Ts: []int64{1, 2}, Series: map[string]*seriesCol{"win.cpu.mhz": {Mean: []float64{2000, nan}}}},
		"range ends in a gap":            {Ts: []int64{1, 2, 3}, Series: map[string]*seriesCol{"win.cpu.mhz": {Mean: []float64{1900, 2000, nan}}}},
	} {
		if b, ok := baseMHz(d); !ok || b != 2000 {
			t.Errorf("%s: base %v %v, want 2000", name, b, ok)
		}
	}
}

// The per-core speed strip spans 35-200 % of base: in MHz with a base reading, in % without one.
func TestSpeedStripRange(t *testing.T) {
	for _, c := range []struct {
		mhz  float64
		want string
	}{{2000, "700 (dark) to 4000 (red) MHz"}, {0, "35 (dark) to 200 (red) %"}} {
		s := localAt(t, lvCPU, func(f *serverFrame, i int) { f.Win.CPUMHz = c.mhz })
		if got := legendOf(s, cpuSpeedHeat); !strings.Contains(got, c.want) {
			t.Errorf("mhz %v: legend %q lacks %q", c.mhz, got, c.want)
		}
	}
}

// The local demo's 16 GiB of RAM never wraps: a Used above it would turn Available into a huge uint64. At the goldens'
// clock: the last hour per second (the cuda and upload phases) and the 24 h before it per minute.
func TestLocalDemoMemFits(t *testing.T) {
	now := goldenNow.Unix()
	d := newLapDemo(now)
	var peak uint64
	for t0 := now - 25*3600; t0 <= now; t0++ {
		if t0 < now-3600 && t0%60 != 0 {
			continue
		}
		f, ok := d.frame(t0)
		if !ok {
			continue
		}
		if f.Host.Mem.Used >= 16<<30 || f.Host.Mem.Available >= 16<<30 {
			t.Fatalf("t %d: used %d, available %d", f.T, f.Host.Mem.Used, f.Host.Mem.Available)
		}
		peak = max(peak, f.Host.Mem.Used)
	}
	t.Logf("peak used %.2f GiB", float64(peak)/(1<<30))
}
