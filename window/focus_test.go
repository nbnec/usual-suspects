package main

import (
	"math"
	"slices"
	"strings"
	"testing"

	"gioui.org/layout"

	"usualsuspects/ui/chart"
)

func TestFocusMatch(t *testing.T) {
	for _, c := range []struct {
		layer, focus string
		kind         seriesKind
		src          focusKind
		want         bool
	}{
		{"app/firefox", "firefox/firefox.exe", kindCg, focusProc, true},
		{"firefox/firefox.exe", "app/firefox", kindProc, focusCg, true},
		{"firefox", "firefox/firefox.exe", kindNet, focusProc, true},
		{"firefox.exe", "firefox/firefox.exe", kindNet, focusProc, true},
		{"firefox/firefox.exe", "firefox", kindProc, focusNet, true},
		{"app/firefox", "firefox", kindCg, focusNet, true},
		{"firefox/firefox.exe", "firefox", kindProc, focusProc, false}, // the bug: a bare program tagged as a process
		{"Firefox", "app/firefox", kindNet, focusCg, true},
		{"winsvc/x", "y/y.exe", kindCg, focusProc, false},
		{"x/y", "winsvc/x", kindProc, focusCg, true},
		{"unlisted/node", "app/node", kindProc, focusCg, true},
		{"unlisted/node", "app/x", kindProc, focusCg, false},
		{"app/node", "unlisted/node", kindCg, focusProc, true},
		{"node/node.exe", "unlisted/node", kindProc, focusProc, false},
		{"a/b", "c/d", kindProc, focusProc, false},
		{"nginx/worker", "nginx/nginx", kindProc, focusProc, false}, // process to process: no group rule
		{"nginx/nginx", "nginx/worker", kindProc, focusProc, false},
		{"app/nginx", "app/web", kindCg, focusCg, false}, // cgroup to cgroup: same name only
		{"cpu.core3.perf", "cpu.core3.", kindCore, focusCore, true},
		{"cpu.core30.perf", "cpu.core3.", kindCore, focusCore, false},
		{"win.run_queue", "win.run_queue", kindLine, focusSeries, true},
		{"app/firefox", "", kindCg, focusNone, false},
		{"", "", kindLine, focusNone, false},
	} {
		if got := focusMatch(c.layer, c.focus, c.kind, c.src); got != c.want {
			t.Errorf("focusMatch(%q, %q, %d, %d) = %v, want %v", c.layer, c.focus, c.kind, c.src, got, c.want)
		}
	}
}

func TestStackHit(t *testing.T) {
	ymap := func(v float64) float32 { return float32(100 - v) }
	layers := []Layer{{Name: "a"}, {Name: "b"}}
	tops := [][]float32{{10}, {30}}
	for _, c := range []struct {
		v    float64
		want string
	}{{5, "a"}, {20, "b"}, {50, ""}} {
		if got := stackHit([]int{0, 1}, layers, tops, ymap, 0, int(ymap(c.v))); got != c.want {
			t.Errorf("value %v: layer %q, want %q", c.v, got, c.want)
		}
	}
	if got := stackHit([]int{1, 0}, layers, [][]float32{{30}, {40}}, ymap, 0, int(ymap(35))); got != "a" {
		t.Errorf("draw order is the layer order, not the layers slice: %q", got)
	}
	if stackHit([]int{0}, layers, tops[:1], ymap, 1, 95) != "" {
		t.Error("a column outside the stack hit a layer")
	}
}

func TestLineHit(t *testing.T) {
	ymap := func(v float64) float32 { return float32(v) }
	specs := []lineSpec{{name: "a", scale: 1}, {name: "b", scale: 1}, {name: "c", scale: 1, legendOnly: true}}
	nan := chart.Column{Mean: math.NaN(), N: 1}
	cols := [][]chart.Column{{{Mean: 40, N: 1}, nan}, {{Mean: 80, N: 1}, {Mean: 80}}, {{Mean: 44, N: 1}, {}}}
	for _, c := range []struct {
		col, y int
		want   string
	}{{0, 44, "a"}, {0, 60, ""}, {0, 78, "b"}, {1, 40, ""}, {1, 80, ""}, {5, 40, ""}} {
		if got := lineHit(specs, cols, ymap, c.col, c.y, 6); got != c.want {
			t.Errorf("col %d y %d: %q, want %q", c.col, c.y, got, c.want)
		}
	}
}

// cpuViewUI draws the local CPU view and returns the chart's drawn record.
func cpuViewUI(t *testing.T) (*ui, *srvTab) {
	u, s := lapUI(t, lapView(t, 300, func(f *serverFrame, i int) {
		f.Win.Cores = nil
		for k := range 8 {
			f.Win.Cores = append(f.Win.Cores, serverCore{Util: float64(k) * 10, PerfPct: 100})
		}
	}), lvCPU)
	drawFrames(u, 2)
	return u, s
}

func drawnOf(s *srvTab, idx int) drawnChart {
	for _, d := range s.drawn {
		if d.idx == idx {
			return d
		}
	}
	return drawnChart{idx: -1}
}

// pixelOf scans chart idx's last hit function for a pixel that returns name.
func pixelOf(t *testing.T, s *srvTab, idx int, name string) (x, y int) {
	t.Helper()
	for x = s.axis.X1 - 1; x >= s.axis.X0; x-- { // the 5 min of frames sit at the right edge of the hour
		for y := 0; y < 1048; y++ {
			if s.hit[idx](x, y) == name {
				return x, y
			}
		}
	}
	t.Fatalf("no pixel of chart %d hits %q", idx, name)
	return
}

func TestAreaHoverKeepsOrder(t *testing.T) {
	u, s := cpuViewUI(t)
	order := drawnOf(s, cpuGroups).order
	if len(order) < 2 {
		t.Fatalf("order %v: need two layers", order)
	}
	name := s.stack("cg.cpu", 6).layers[order[1]].Name
	x, y := pixelOf(t, s, cpuGroups, name)
	s.hoverX, s.hoverY, s.hoverChart = x, y, cpuGroups
	for range 2 {
		drawFrames(u, 1)
		if fn, _ := s.focusBoth(); s.area != name || fn != "" {
			t.Fatalf("area %q focus %q, want area %q and no focus", s.area, fn, name)
		}
		short := name[strings.IndexByte(name, '/')+1:]
		if !slices.ContainsFunc(drawnOf(s, cpuGroups).legend, func(l string) bool { return strings.HasPrefix(l, "▸ ") && strings.Contains(l, short) }) {
			t.Fatalf("no legend entry carries the area mark for %q: %v", name, drawnOf(s, cpuGroups).legend)
		}
		if got := drawnOf(s, cpuGroups).order; len(got) != len(order) || got[0] != order[0] || got[1] != order[1] {
			t.Fatalf("hover reordered the stack: %v, was %v", got, order)
		}
	}
}

func TestLineFocusDims(t *testing.T) {
	u, s := cpuViewUI(t)
	want := func(a0, a1 uint8) {
		t.Helper()
		drawFrames(u, 1)
		if got := drawnOf(s, cpuPerf).alpha; len(got) != 2 || got[0] != a0 || got[1] != a1 {
			t.Fatalf("sticky %q: alphas %v, want [%d %d]", s.sticky, got, a0, a1)
		}
	}
	s.sticky, s.stickyKind = "win.run_queue", focusSeries
	want(70, darkTok.Pin.A)
	s.sticky = "win.cpu.perf_pct"
	want(255, 70)
	s.sticky = "not/in/this/chart"
	want(255, darkTok.Pin.A)
}

func TestLineFocusLeavesStacks(t *testing.T) {
	u, s := cpuViewUI(t)
	allAlpha := func(a uint8) {
		t.Helper()
		drawFrames(u, 1)
		got := drawnOf(s, cpuGroups).alpha
		for _, v := range got {
			if v != a {
				t.Fatalf("sticky %q (kind %d): stack alphas %v, want all %d", s.sticky, s.stickyKind, got, a)
			}
		}
		if len(got) == 0 {
			t.Fatal("no layers")
		}
	}
	s.sticky, s.stickyKind = "win.run_queue", focusSeries
	allAlpha(255)
	s.sticky, s.stickyKind = "cpu.core3.", focusCore
	allAlpha(255)
	s.sticky, s.stickyKind = "nobody/nothing.exe", focusProc
	allAlpha(60)
}

func TestClickStickyToggles(t *testing.T) {
	u, s := cpuViewUI(t)
	order := drawnOf(s, cpuGroups).order
	name := s.stack("cg.cpu", 6).layers[order[1]].Name
	x, y := pixelOf(t, s, cpuGroups, name)
	click := func() {
		s.pressX, s.pressY, s.pressChart = x, y, cpuGroups
		s.release(layout.Context{}, x, 0)
		drawFrames(u, 1)
	}
	click()
	if s.sticky != name || s.stickyKind != focusCg || s.pinT == 0 {
		t.Fatalf("first click: sticky %q kind %d pin %d, want %q cgroup pinned", s.sticky, s.stickyKind, s.pinT, name)
	}
	click() // the same pixel is now another layer: the click still clears
	if s.sticky != "" || s.pinT != 0 {
		t.Fatalf("second click: sticky %q pin %d, want both cleared", s.sticky, s.pinT)
	}
	click()
	if s.sticky != name || s.pinT == 0 {
		t.Fatalf("third click: sticky %q pin %d", s.sticky, s.pinT)
	}
	click()
	s.pressY = 0 // the legend row: no layer under it, so the click only pins
	s.pressX, s.pressChart = x, cpuGroups
	s.release(layout.Context{}, x, 0)
	if s.sticky != "" || s.pinT == 0 {
		t.Fatalf("empty spot: sticky %q pin %d, want a pin only", s.sticky, s.pinT)
	}
}

func TestHeatRowFocusAcrossStrips(t *testing.T) {
	u, s := cpuViewUI(t)
	x, y := pixelOf(t, s, cpuHeat, "cpu.core3.")
	s.hoverX, s.hoverY, s.hoverChart = x, y, cpuHeat
	drawFrames(u, 2)
	f, k := s.focusBoth()
	if f != "cpu.core3." || k != focusCore {
		t.Fatalf("focus %q kind %d", f, k)
	}
	if !focusMatch("cpu.core3.perf", f, kindCore, focusCore) || focusMatch("cpu.core2.perf", f, kindCore, focusCore) || focusMatch("cpu.core30.perf", f, kindCore, focusCore) {
		t.Fatal("the speed strip's core 3 is not the only match")
	}
	for _, a := range drawnOf(s, cpuGroups).alpha {
		if a != 255 {
			t.Fatal("a core focus dimmed the stack")
		}
	}
}

func TestAreaMarksLegendAndSideRow(t *testing.T) {
	u, s := cpuViewUI(t)
	u.settings.Proc.Names = "technical" // a side row's text ends in its key
	s.byProc = true
	s.pinT = s.data.Ts[len(s.data.Ts)-5]
	drawFrames(u, 2)
	var name string
	for _, r := range s.rowName {
		if r != "" && s.hit[cpuGroups] != nil {
			if _, _, ok := hitPixel(s, cpuGroups, r); ok {
				name = r
				break
			}
		}
	}
	if name == "" {
		t.Fatalf("no side row names a process layer: rows %v", s.rowName)
	}
	x, y, _ := hitPixel(s, cpuGroups, name)
	s.hoverX, s.hoverY, s.hoverChart = x, y, cpuGroups
	drawFrames(u, 2)
	if s.area != name {
		t.Fatalf("area %q, want %q", s.area, name)
	}
	marked := func(lines []string) (n int) {
		for _, l := range lines {
			if strings.HasPrefix(l, "▸ ") {
				n++
			}
		}
		return
	}
	if n := marked(drawnOf(s, cpuGroups).legend); n != 1 {
		t.Errorf("%d legend entries carry the area mark, want 1: %v", n, drawnOf(s, cpuGroups).legend)
	}
	// the process sits in every resource list that has it
	if n := marked(s.sideLines); n < 2 {
		t.Errorf("%d side rows carry the area mark, want one per list: %v", n, s.sideLines)
	}
	for _, l := range s.sideLines {
		if strings.HasPrefix(l, "▸ ") && !strings.HasSuffix(l, name) {
			t.Errorf("marked row %q is not %q", l, name)
		}
	}
}

// Hovering a layer labels it by the pointer with its name and value and outlines it; a line gets the label too.
func TestHoverLabel(t *testing.T) {
	u, s := cpuViewUI(t)
	name := s.stack("cg.cpu", 6).layers[drawnOf(s, cpuGroups).order[1]].Name
	short := name[strings.IndexByte(name, '/')+1:]
	s.hoverX, s.hoverY = pixelOf(t, s, cpuGroups, name)
	s.hoverChart = cpuGroups
	drawFrames(u, 2)
	d := drawnOf(s, cpuGroups)
	if d.hl != name || !strings.HasPrefix(d.label, short+" ") || strings.ContainsAny(d.label, "■▸") || d.pinned != "" {
		t.Fatalf("hover %q: outlined %q label %q, want %q and its value", name, d.hl, d.label, short)
	}
	s.hoverX, s.hoverY = pixelOf(t, s, cpuPerf, "win.cpu.perf_pct")
	s.hoverChart = cpuPerf
	drawFrames(u, 2)
	if d := drawnOf(s, cpuPerf); d.hl != "win.cpu.perf_pct" || d.label == "" || strings.HasPrefix(d.label, "■") {
		t.Fatalf("line hover: hl %q label %q", d.hl, d.label)
	}
	if d := drawnOf(s, cpuGroups); d.label != "" || d.hl != "" {
		t.Fatalf("another chart's hover labels the stack: %q %q", d.hl, d.label)
	}
	s.hoverX = -1
	drawFrames(u, 1)
	if d := drawnOf(s, cpuPerf); d.label != "" || d.hl != "" {
		t.Fatalf("label %q outline %q with the pointer gone", d.label, d.hl)
	}
}

// A click on a layer in the plot, or on its legend entry, pins the name: after the pointer leaves it keeps the label, the
// outline and a legend marker. A click on the pinned name, or Esc, unpins it.
func TestClickPinsName(t *testing.T) {
	u, s := cpuViewUI(t)
	name := s.stack("cg.cpu", 6).layers[drawnOf(s, cpuGroups).order[1]].Name
	short := name[strings.IndexByte(name, '/')+1:]
	click := func(x, y int) {
		t.Helper()
		s.hoverX, s.hoverY, s.hoverChart = x, y, cpuGroups
		s.pressX, s.pressY, s.pressChart = x, y, cpuGroups
		s.release(layout.Context{}, x, 0)
		s.hoverX = -1 // the pointer leaves
		drawFrames(u, 1)
	}
	pinned := func(want bool) {
		t.Helper()
		d := drawnOf(s, cpuGroups)
		marked := d.pinned == name && !slices.ContainsFunc(d.legend, func(l string) bool { return strings.Contains(l, "[pinned]") })
		if !want {
			if s.sticky != "" || d.hl != "" || d.label != "" || marked {
				t.Fatalf("unpinned: sticky %q hl %q label %q legend %v", s.sticky, d.hl, d.label, d.legend)
			}
			return
		}
		if s.sticky != name || d.hl != name || !strings.HasPrefix(d.label, short+" ") || strings.Contains(d.label, "[pinned]") || !marked {
			t.Fatalf("pinned %q: sticky %q hl %q label %q legend %v", name, s.sticky, d.hl, d.label, d.legend)
		}
	}
	click(pixelOf(t, s, cpuGroups, name))
	pinned(true)
	click(pixelOf(t, s, cpuGroups, name)) // the pinned layer, wherever it now lies
	pinned(false)
	legendAt := func() (int, int) {
		for _, l := range s.legend[cpuGroups] {
			if l.name == name {
				return (l.r.Min.X + l.r.Max.X) / 2, (l.r.Min.Y + l.r.Max.Y) / 2
			}
		}
		t.Fatalf("no legend entry for %q", name)
		return 0, 0
	}
	click(legendAt())
	pinned(true)
	click(legendAt())
	pinned(false)
	click(legendAt())
	s.escape() // what Esc runs
	drawFrames(u, 1)
	pinned(false)
}

// A process pinned from a side row lights its group's cgroup layer: the legend marker, the label and the outline follow
// the same match as the dimming.
func TestSideRowPinMarksCgroupLegend(t *testing.T) {
	u, s := cpuViewUI(t)
	s.toggleSticky("firefox/firefox.exe", focusProc) // what a process row's click does
	drawFrames(u, 1)
	d := drawnOf(s, cpuGroups)
	if d.pinned != "app/firefox" || d.hl != "app/firefox" || !strings.HasPrefix(d.label, "firefox ") {
		t.Fatalf("boxed %q, hl %q label %q legend %v", d.pinned, d.hl, d.label, d.legend)
	}
}

// hitPixel is pixelOf without the fatal.
func hitPixel(s *srvTab, idx int, name string) (x, y int, ok bool) {
	for x = s.axis.X1 - 1; x >= s.axis.X0; x-- {
		for y := 0; y < 1048; y++ {
			if s.hit[idx](x, y) == name {
				return x, y, true
			}
		}
	}
	return 0, 0, false
}

// A net side row is a bare program name: as a hovered or sticky focus it lights the stack's program and dims the rest, it
// does not dim every layer (it did when side rows were all tagged as processes).
func TestNetSideRowFocusesAsProgram(t *testing.T) {
	u, s := cpuViewUI(t)
	s.pinT = s.data.Ts[len(s.data.Ts)-5]
	drawFrames(u, 2)
	row := -1
	for i, n := range s.rowName {
		if n == "firefox.exe" {
			row = i
		}
	}
	if row < 0 {
		t.Fatalf("no net row for firefox.exe: %v", s.rowName)
	}
	s.toggleSticky(s.rowName[row], s.rowKind[row]) // what the row click does; hover reads the same name and kind
	drawFrames(u, 1)
	d := drawnOf(s, cpuGroups)
	layers := s.stack("cg.cpu", 6).layers
	if len(d.alpha) == 0 || layers[d.order[0]].Name != "app/firefox" || d.alpha[0] != 255 || d.alpha[1] != 60 {
		t.Fatalf("net row firefox.exe: first layer %q, alphas %v, want app/firefox lit and the rest at 60", layers[d.order[0]].Name, d.alpha)
	}
}

// TestUserKindKey pins the series-key rules a user cgroup name with spaces and parentheses relies on.
func TestUserKindKey(t *testing.T) {
	if k, n := cutKind("user/first.last (user)"); k != "user" || n != "first.last (user)" {
		t.Errorf("cutKind = %q, %q", k, n)
	}
	pre, suf := familyParts("cg.cpu")
	s := "cg.user/first.last (user).cpu"
	if got := strings.TrimSuffix(strings.TrimPrefix(s, pre), suf); got != "user/first.last (user)" {
		t.Errorf("trimmed %q", got)
	}
}
