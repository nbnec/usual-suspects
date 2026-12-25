package main

import (
	"image"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"usualsuspects/ui/chart"
)

func TestFixedStackNaNIsAGap(t *testing.T) {
	s := newSrvTab(300)
	s.envAxis = chart.Axis{T0: 100, T1: 110, X0: 0, X1: 10, Bin: 1}
	nan := math.NaN()
	s.data = &serverData{Ts: []int64{100, 101, 102}}
	s.stacks = map[string]*stackRes{}
	st := s.fixedStack("k", func() []band {
		return []band{
			{name: "a", label: "A", mean: []float64{1, nan, nan}},
			{name: "b", label: "B", mean: []float64{2, 2, nan}},
		}
	})
	if s.fixedStack("k", nil) != st {
		t.Error("fixedStack is not cached by key")
	}
	if !st.has[0] || !st.has[1] || st.has[2] {
		t.Errorf("has = %v, want true true false", st.has[:3])
	}
	if st.cols[0][1].N != 0 || st.cols[1][1].N != 1 {
		t.Errorf("band a at x=1 N=%d (want 0), band b N=%d (want 1)", st.cols[0][1].N, st.cols[1][1].N)
	}
}

func TestLinesModeDrawsEveryLayer(t *testing.T) {
	u, s := lapUI(t, lapView(t, 300, nil), lvOverview)
	drawFrames(u, 2)
	if drawnOf(s, ovIO).lines {
		t.Fatal("lines mode is on by default")
	}
	sum := drawnOf(s, ovIO).ymax
	u.settings.set(func(st *settings) { st.ChartLines = map[string]bool{"local:proc.io": true} })
	drawFrames(u, 2)
	d := drawnOf(s, ovIO)
	if !d.lines {
		t.Fatal("lines mode on: drawnChart.lines is false")
	}
	st := s.stack("proc.io", 6)
	want := 0.0
	for _, cs := range st.cols {
		for _, c := range cs {
			if c.N > 0 {
				want = math.Max(want, c.Mean/1e6)
			}
		}
	}
	if want == 0 || math.Abs(d.ymax-want) > 1e-9 || d.ymax >= sum {
		t.Errorf("ymax %v, want the largest layer %v (stacked: %v)", d.ymax, want, sum)
	}
	if held := s.yHold[ovIO].v; math.Abs(held-want*1.08) > 1e-9 { // the held top follows the mode at once
		t.Errorf("held top %v after the toggle, want %v", held, want*1.08)
	}
}

// modeRect is the mode legend entry's rectangle on chart idx.
func modeRect(t *testing.T, s *srvTab, idx int, action string) image.Rectangle {
	t.Helper()
	for _, l := range s.legend[idx] {
		if l.action == action {
			return l.r
		}
	}
	t.Fatalf("no legend entry with action %q: %v", action, s.legend[idx])
	return image.Rectangle{}
}

func click(s *srvTab, idx int, r image.Rectangle) {
	s.pressChart, s.pressX, s.pressY = idx, r.Min.X+1, r.Min.Y+1
	s.release(layout.Context{}, s.pressX, 0)
}

func TestModePersists(t *testing.T) {
	u, s := cpuViewUI(t)
	r := modeRect(t, s, cpuGroups, "mode:local:cg.cpu")
	click(s, cpuGroups, r)
	if !u.settings.ChartLines["local:cg.cpu"] || u.settings.ChartLines["remote:cg.cpu"] {
		t.Fatalf("first click: %v, want only local:cg.cpu", u.settings.ChartLines)
	}
	click(s, cpuGroups, r)
	if u.settings.ChartLines["local:cg.cpu"] {
		t.Fatal("second click: local:cg.cpu is still true")
	}
}

func TestActionEntryIsNotFocus(t *testing.T) {
	_, s := cpuViewUI(t)
	r := modeRect(t, s, cpuGroups, "mode:local:cg.cpu")
	s.hoverX, s.hoverY, s.hoverChart = r.Min.X+1, r.Min.Y+1, cpuGroups
	if f, _ := s.focusBoth(); f != "" {
		t.Errorf("focus over an action entry = %q", f)
	}
	click(s, cpuGroups, r)
	if s.sticky != "" {
		t.Errorf("clicking an action entry made %q sticky", s.sticky)
	}
}

// No chart carries an ⓘ entry yet (the charts that do come with Tasks 6 and 7), so the test plants one in the legend the
// next frame reads, as srvChart does for a legendEntry with an action.
func TestHelpHoverAndStick(t *testing.T) {
	u, s := cpuViewUI(t)
	r := image.Rect(900, 2, 920, 14)
	plant := func() { s.legend[cpuGroups] = append(s.legend[cpuGroups], rect{r: r, action: "help:psi"}) }
	first := helpText("psi")[0]
	has := func() bool { return strings.Contains(strings.Join(s.sideLines, " "), first) }
	s.hoverX, s.hoverY, s.hoverChart = r.Min.X+1, r.Min.Y+1, cpuGroups
	plant()
	drawFrames(u, 1)
	if !has() {
		t.Fatalf("hover: side panel lacks the psi text: %v", s.sideLines)
	}
	s.hoverX = -1
	drawFrames(u, 1)
	if has() {
		t.Fatal("after leaving: help is still shown")
	}
	plant()
	click(s, cpuGroups, r)
	drawFrames(u, 1)
	if !has() {
		t.Fatal("after click: help is not kept")
	}
	s.escape()
	drawFrames(u, 1)
	if has() {
		t.Fatal("after Esc: help is still shown")
	}
}

func TestHelpTextsExist(t *testing.T) {
	for _, id := range []string{"ram", "commit", "waiting", "disk", "temp", "psi", "storage"} {
		ls := helpText(id)
		if len(ls) == 0 || strings.TrimSpace(strings.Join(ls, "")) == "" {
			t.Errorf("helpText(%q) is empty", id)
		}
		if strings.Contains(strings.ToLower(strings.Join(ls, " ")), "plan") {
			t.Errorf("helpText(%q) mentions a plan", id)
		}
	}
	if helpText("nope") != nil {
		t.Error("an unknown id returned text")
	}
}

func TestOldSettingsLoad(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", dir)
	os.MkdirAll(filepath.Join(dir, "usualsuspects"), 0o755)
	os.WriteFile(settingsPath(), []byte(`{"window_sec":600,"tab":"remote","remote_range":300,"local_range":900,"tables":{},"layers":9}`), 0o644)
	st := loadSettings() // "layers" is a dropped key: ignored, not a reason to call the file unreadable
	if len(st.ChartLines) != 0 || st.RemoteRange != 300 || st.WindowSec != 600 {
		t.Errorf("old file: ChartLines %v RemoteRange %d WindowSec %v", st.ChartLines, st.RemoteRange, st.WindowSec)
	}
	if _, err := os.Stat(settingsPath() + ".bad"); err == nil {
		t.Error("an old file was moved to .bad")
	}
}

func TestLinesModeDrawsWithNoData(t *testing.T) {
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newLocalClientAt(filepath.Join(t.TempDir(), "x.sock")))
	u.settings.ChartLines = map[string]bool{"remote:cg.cpu": true, "remote:cg.mem_anon": true}
	u.tab = tabRemote
	u.hosts[0].tab = newSrvTab(300)
	drawFrames(u, 2)
}

// A fixed stack drawn through stackChartRes with a real help id: the ⓘ entry registers, a click on it keeps the text, and a
// fixed key does not collide with a family key.
func TestFixedStackChartHelpEntry(t *testing.T) {
	u, s := cpuViewUI(t)
	n := len(s.data.Ts)
	a, b := make([]float64, n), make([]float64, n)
	for i := range n {
		a[i], b[i] = 1, 2
	}
	st := s.fixedStack("cg.cpu", func() []band {
		return []band{{name: "a", label: "A", col: darkTok.Text1, mean: a}, {name: "b", label: "B", col: darkTok.Text2, mean: b}}
	})
	if st == s.stack("cg.cpu", 6) {
		t.Fatal("a fixed stack shares its cache slot with the family stack")
	}
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(1500, 200))}
	u.stackChartRes(gtx, chRAM, "Fixed", st, 1, "GB", nil, stackOpt{help: "ram", modeKey: "local:fixed"})
	r := modeRect(t, s, chRAM, "help:ram")
	leg := strings.Join(s.drawn[len(s.drawn)-1].legend, " | ")
	if !strings.Contains(leg, "ⓘ") || !strings.Contains(leg, "A 1") {
		t.Errorf("legend %q lacks the ⓘ entry or the band label", leg)
	}
	click(s, chRAM, r)
	if s.helpKept != "ram" || s.sticky != "" {
		t.Errorf("helpKept %q sticky %q after clicking ⓘ", s.helpKept, s.sticky)
	}
}

// A legend too narrow for its entries still ends with the whole unit, and the entries before it are cut instead; one
// that just fits lays out as in a wide chart.
func TestLegendKeepsUnit(t *testing.T) {
	u, s := cpuViewUI(t)
	n := len(s.data.Ts)
	st := s.fixedStack("cg.cpu", func() []band {
		return []band{{name: "a", label: "a long first band name", col: darkTok.Text1, mean: make([]float64, n)},
			{name: "b", label: "a long second band name", col: darkTok.Text2, mean: make([]float64, n)},
			{name: "c", label: "C", col: darkTok.Text2, mean: make([]float64, n)}}
	})
	draw := func(width int) (image.Rectangle, []image.Rectangle) {
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(width, 200))}
		u.stackChartRes(gtx, chRAM, "Fixed", st, 1, "MB/s", nil, stackOpt{help: "ram", modeKey: "local:fixed"})
		var hit []image.Rectangle
		for _, l := range s.legend[chRAM] {
			hit = append(hit, l.r)
		}
		return s.drawn[len(s.drawn)-1].unitAt, hit
	}
	wide, wideHit := draw(1500)
	if fit, fitHit := draw(wide.Max.X); fit != wide || !slices.Equal(fitHit, wideHit) {
		t.Errorf("a row that just fits moved: unit %v, want %v; hit areas %v, want %v", fit, wide, fitHit, wideHit)
	}
	for width := wide.Max.X - 1; width > s.axis.X0+wide.Dx(); width -= 7 {
		at, hit := draw(width)
		if at.Dx() != wide.Dx() || at.Max.X > width {
			t.Fatalf("width %d: the unit is at %v, want all %d px of it inside", width, at, wide.Dx())
		}
		for _, r := range hit {
			if r.Max.X > at.Min.X {
				t.Fatalf("width %d: hit area %v runs into the unit at %v", width, r, at)
			}
		}
	}
}
