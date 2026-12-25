package main

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/layout"
	"usualsuspects/ui/chart"
)

// 5 min over 1,550 physical px: 1-s slots, 5.17 px each, 193.5 ms per pixel.
var scrollAxis5m = chart.Axis{T0: 0, T1: 300, X0: 0, X1: 1550, Bin: 1}

func at(sec float64) time.Time { return time.Unix(0, int64(sec*1e9)) }

func TestScrollOffsetWholePixels(t *testing.T) {
	a := scrollAxis5m
	for _, c := range []struct {
		phase float64
		want  int
	}{{0, 0}, {0.1, 0}, {0.2, 1}, {0.5, 2}, {0.9999, 5}} {
		if got := scrollOffset(at(1000+c.phase), a); got != c.want {
			t.Errorf("phase %.4f s: offset %d, want %d", c.phase, got, c.want)
		}
	}
	last := -1
	for ms := 0; ms < 3000; ms++ { // never negative, never a whole slot (6 px), and it only grows within a slot
		off := scrollOffset(at(1000+float64(ms)/1000), a)
		if off < 0 || off > 5 {
			t.Fatalf("%d ms: offset %d outside [0, 6)", ms, off)
		}
		if ms%1000 != 0 && off < last {
			t.Fatalf("%d ms: offset fell %d -> %d inside a slot", ms, last, off)
		}
		last = off
	}
	if scrollOffset(at(1000.5), chart.Axis{}) != 0 { // an empty axis (first frame) scrolls nothing
		t.Fatal("zero axis must give offset 0")
	}
}

// The offset only moves the finished picture: the slots and their averages are the axis's, whatever the sub-second phase.
func TestScrollSlotsUnchanged(t *testing.T) {
	s := &srvTab{rangeSec: 300, maxStep: 1}
	base := int64(1_800_000_000)
	ts := make([]int64, 300)
	pts := make([]float64, 300)
	for i := range ts {
		ts[i], pts[i] = base-299+int64(i), float64((i*7)%13)
	}
	a0 := s.timeAxis(base, 40, 1590)
	a3 := s.timeAxis(base, 40, 1590) // the same the server second, 0.6 s later
	if a0 != a3 {
		t.Fatalf("axis moved inside a second: %+v vs %+v", a0, a3)
	}
	o0, o3 := scrollOffset(at(float64(base)), a0), scrollOffset(at(float64(base)+0.6), a3)
	if o0 != 0 || o3 != 3 {
		t.Fatalf("offsets %d, %d, want 0, 3", o0, o3)
	}
	if c0, c3 := chart.Envelope(pts, ts, a0), chart.Envelope(pts, ts, a3); !reflect.DeepEqual(c0, c3) {
		t.Fatal("column values differ between offset 0 and 3")
	}
}

func TestScrollOffKeepsCadence(t *testing.T) {
	today := map[float64]time.Duration{300: 100, 900: 200, 1800: 400, 3600: 500, 0: 200, 7200: 200}
	g := &scrollGeom{slotSec: 1, pxSec: 300.0 / 1550}
	for w, ms := range today {
		want := ms * time.Millisecond
		if got := redrawDelay(w, tabNetwork, nil, at(1000), false); got != want {
			t.Errorf("Network %v s, setting off: %v, want %v", w, got, want)
		}
		if got := redrawDelay(w, tabRemote, nil, at(1000), false); got != 500*time.Millisecond {
			t.Errorf("host tab %v s, setting off: %v, want 500ms", w, got)
		}
		if got := redrawDelay(w, tabSettings, g, at(1000), false); got != 500*time.Millisecond {
			t.Errorf("Settings tab with smoothing on: %v, want today's 500ms (not a chart tab)", got)
		}
		if got := redrawDelay(w, tabNetwork, g, at(1000), true); got != want {
			t.Errorf("minimised, smoothing on: %v, want today's %v", got, want)
		}
	}
	if got := redrawDelay(300, tabRemote, g, at(1000), false); got < 190*time.Millisecond || got > 197*time.Millisecond {
		t.Errorf("smoothing on, host tab 5 min: %v, want the 194 ms pixel step, not today's 500ms", got)
	}
	if got := redrawDelay(300, tabNetwork, g, at(1000), false); got != 100*time.Millisecond {
		t.Errorf("smoothing on, Network 5 min: %v, want min(194 ms, today's 100ms)", got) // never slower than today's
	}
}

func TestNextScrollFrame(t *testing.T) {
	d := nextScrollFrame(at(1000), scrollAxis5m)
	if d < 190*time.Millisecond || d > 197*time.Millisecond {
		t.Errorf("5 min on 1550 px: %v, want about 194 ms", d)
	}
	// the wait ends exactly when the offset changes, and never lands inside the same pixel
	for _, ph := range []float64{0, 0.1, 0.19, 0.5, 0.9, 0.999} {
		now := at(1000 + ph)
		n := nextScrollFrame(now, scrollAxis5m)
		if n <= 0 || n > 200*time.Millisecond {
			t.Fatalf("phase %.3f: next frame in %v", ph, n)
		}
		if scrollOffset(now.Add(n+time.Millisecond), scrollAxis5m) == scrollOffset(now, scrollAxis5m) &&
			math.Mod(ph+n.Seconds()+0.001, 1) > 0.01 {
			t.Errorf("phase %.3f: offset unchanged after the wait of %v", ph, n)
		}
	}
	h := chart.Axis{T0: 0, T1: 3600, X0: 0, X1: 1550, Bin: 3}
	if d := nextScrollFrame(at(1000), h); d < time.Second {
		t.Errorf("1 h: %v, want at least 1 s", d)
	}
	g := &scrollGeom{slotSec: 3, pxSec: 3600.0 / 1550}
	if got := redrawDelay(3600, tabRemote, g, at(1000), false); got != 500*time.Millisecond {
		t.Errorf("1 h with smoothing on: %v, want today's 500ms", got)
	}
}

func TestSmoothScrollSetting(t *testing.T) {
	var s settings
	if s.SmoothScroll {
		t.Fatal("off by default")
	}
	b, _ := json.Marshal(&s)
	if strings.Contains(string(b), "smooth_scroll") {
		t.Fatalf("the default is written to the file: %s", b)
	}
}

// A drawn host chart publishes its geometry to the redraw loop only while the setting is on, and the panel row flips it.
func TestSmoothScrollFrame(t *testing.T) {
	u, _ := lapUI(t, lapView(t, 300, nil), lvOverview)
	drawFrames(u, 2)
	if u.scrollG.Load() != nil || u.frameScroll != 0 {
		t.Fatal("setting off: no geometry, no offset")
	}
	u.setDisplay(func(st *settings) { st.SmoothScroll = true })
	drawFrames(u, 2)
	g := u.scrollG.Load()
	if g == nil || g.slotSec < 1 || g.pxSec <= 0 {
		t.Fatalf("setting on: geometry %+v", g)
	}
	if u.scrollPx != 0 {
		t.Fatal("the plot offset leaked out of the draw")
	}
	u.setDisplay(func(st *settings) { st.SmoothScroll = false })
	drawFrames(u, 1)
	if u.scrollG.Load() != nil {
		t.Fatal("setting turned off: geometry stays published")
	}
}

// Views without a plot (Events; Processes keeps its event lane) publish no geometry, so smoothing on leaves their redraw delay at the setting-off table.
func TestSmoothScrollNoChartView(t *testing.T) {
	u, _ := lapUI(t, lapView(t, 300, nil), lvEvents)
	u.setDisplay(func(st *settings) { st.SmoothScroll = true })
	drawFrames(u, 3)
	if g := u.scrollG.Load(); g != nil {
		t.Fatalf("Events view with smoothing on published %+v", g)
	}
	for _, w := range []float64{300, 900, 3600} {
		if got, want := redrawDelay(w, u.tab, u.scrollG.Load(), at(1000), false), redrawDelay(w, u.tab, nil, at(1000), false); got != want {
			t.Errorf("%v s: delay %v, want the setting-off %v", w, got, want)
		}
	}
}

// A pin or selection released at the plot's right edge with a scroll offset never reaches past T1.
func TestSmoothScrollReleaseClampedToT1(t *testing.T) {
	u, s := lapUI(t, lapView(t, 300, nil), lvOverview)
	drawFrames(u, 2)
	a := s.axis
	s.scroll = 5
	s.pressX, s.pressY, s.pressChart, s.pressing = a.X1-2, 100, ovCPU, true
	s.release(layout.Context{}, a.X1-2, time.Second)
	if s.pinT > a.T1 {
		t.Fatalf("pin at %d, past T1 %d", s.pinT, a.T1)
	}
	s.pinT = 0
	s.pressX, s.pressY, s.pressChart, s.pressing = a.X1-30, 100, ovCPU, true
	s.release(layout.Context{}, a.X1-1, time.Second)
	if s.selB > a.T1 || s.selB == 0 {
		t.Fatalf("selection end %d, want within (0, T1=%d]", s.selB, a.T1)
	}
}

func TestSmoothScrollPanelRow(t *testing.T) {
	u, _ := lapUI(t, lapView(t, 300, nil), lvOverview)
	u.openDisplay()
	drawFrames(u, 2)
	want := "Smooth scrolling: more CPU at short ranges, about 4 % of one core at 5 min on a 4K screen"
	if smoothScrollText != want || !slices.Contains(u.dp.drawn, want) {
		t.Fatalf("the Display panel's Smooth scrolling row (tooltip %q) is missing", smoothScrollText)
	}
	u.settings.SmoothScroll = true
	u.openDisplay()
	if !u.dp.smooth.Value {
		t.Fatal("the switch is not seeded from smooth_scroll")
	}
}

// With the picture moved 3 px left, what is under the mouse at screen x is the slot drawn at x: the hit, the legend column
// and the pin/selection time all read x + offset.
func TestSmoothScrollHoverFollowsPicture(t *testing.T) {
	u, s := lapUI(t, lapView(t, 300, nil), lvOverview)
	drawFrames(u, 2)
	a := s.axis
	hits := 0
	for _, idx := range []int{ovCPU, ovMem} {
		h := s.hit[idx]
		if h == nil {
			t.Fatalf("chart %d has no hit function", idx)
		}
		r := s.plot[idx]
		for x := r.Min.X + 10; x < r.Max.X-20; x++ {
			for y := r.Min.Y; y < r.Max.Y; y += 3 {
				s.scroll = 0
				want := h(x+3, y)
				s.scroll = 3
				if got := h(x, y); got != want {
					t.Fatalf("chart %d hover at (%d,%d) with offset 3: %q, want the slot drawn there, %q", idx, x, y, got, want)
				}
				if want != "" {
					hits++
				}
			}
		}
	}
	if hits == 0 {
		t.Fatal("no hit in the whole plot: the test checks nothing")
	}
	s.scroll, s.hoverX = 3, a.X0+40
	if got := s.cursorX(); got != 43 {
		t.Fatalf("legend column %d at hover x0+40 with offset 3, want 43", got)
	}
	s.pressX, s.pressY, s.pressChart, s.pressing = a.X0+40, 100, ovCPU, true
	s.release(layout.Context{}, a.X0+40, time.Second)
	if want := a.T(a.X0 + 43); s.pinT != want {
		t.Fatalf("a click at x0+40 with offset 3 pinned %d, want the time drawn there, %d", s.pinT, want)
	}
}
