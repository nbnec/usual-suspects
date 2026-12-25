package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"image/color"

	"gioui.org/layout"
	"gioui.org/op"

	"usualsuspects/ui/theme"
)

// loadQuiet writes b as the settings file, loads it with stderr captured, and returns the settings and the note lines.
func loadQuiet(t *testing.T, b string) (*settings, int) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	os.MkdirAll(filepath.Dir(settingsPath()), 0o755)
	os.WriteFile(settingsPath(), []byte(b), 0o644)
	errf, _ := os.CreateTemp(t.TempDir(), "stderr")
	old := os.Stderr
	os.Stderr = errf
	s := loadSettings()
	os.Stderr = old
	out, _ := os.ReadFile(errf.Name())
	errf.Close()
	return s, strings.Count(string(out), "\n")
}

func TestDisplaySettingsValidated(t *testing.T) {
	bad := `{"font":"Comic","named_layers":99,"lines":"bold","units":"KB","clock":"9h","weight":"x","stacks":"y"}`
	s, n := loadQuiet(t, bad)
	if b, _ := os.ReadFile(settingsPath()); string(b) != bad || s.dirty { // validation never writes the file
		t.Fatalf("validation changed the file (%s) or marked it dirty (%v)", b, s.dirty)
	}
	u := &ui{settings: s, tok: theme.Dark()}
	if f, w := s.face(); f != theme.PlexSans || w != theme.Regular || u.layers() != 6 || u.lineWidth() != 1 ||
		u.chartLines("k") || s.Units != "" || s.Clock != "" || n != 7 {
		t.Fatalf("font %q weight %q layers %d width %v lines %v units %q clock %q, %d notes", f, w, u.layers(), u.lineWidth(),
			u.chartLines("k"), s.Units, s.Clock, n)
	}
	if _, n := loadQuiet(t, `{"window_sec":600}`); n != 0 {
		t.Fatalf("no display keys: %d notes", n)
	}
	s, n = loadQuiet(t, `{"layers":3}`)
	if u := (&ui{settings: s}); u.layers() != 6 || n != 0 {
		t.Fatalf("old layers key: layers %d, %d notes", u.layers(), n)
	}
	s, n = loadQuiet(t, `{"font":"Roboto","weight":"light","named_layers":8,"lines":"normal","stacks":"lines","crosshair":false,"units":"GB","clock":"12h"}`)
	u = &ui{settings: s, tok: theme.Dark()}
	if f, w := s.face(); f != theme.Roboto || w != theme.Light || u.layers() != 8 || u.lineWidth() != 1.5 || !u.chartLines("k") ||
		u.crosshair() || s.Units != "GB" || s.Clock != "12h" || n != 0 {
		t.Fatalf("valid values not kept: %+v, %d notes", s, n)
	}
	// the defaults written out, as the Display panel will
	if _, n := loadQuiet(t, `{"font":"IBM Plex Sans","weight":"regular","named_layers":1,"lines":"thin","stacks":"stack","crosshair":true,"units":"GiB","clock":"24h"}`); n != 0 {
		t.Fatalf("explicit defaults: %d notes", n)
	}
	for _, l := range []string{"0", "9", "-1"} {
		if s, n := loadQuiet(t, `{"named_layers":`+l+`}`); n != 1 || s.NamedLayers != nil {
			t.Fatalf("named_layers %s: %d notes, kept %v", l, n, s.NamedLayers)
		}
	}
}

func TestLayersSetting(t *testing.T) {
	u, s := lapUI(t, lapView(t, 300, func(f *serverFrame, _ int) {
		for i := range 10 { // ten busy processes on top of the golden frame's few
			f.Procs = append(f.Procs, serverProc{PID: 9000 + i, Comm: fmt.Sprintf("busy%d.exe", i), Group: fmt.Sprintf("busy%d", i), CPU: float64(50 + i)})
		}
	}), lvOverview)
	s.byProc = true
	eight := 8
	u.setDisplay(func(st *settings) { st.NamedLayers = &eight })
	drawFrames(u, 2)
	if n := len(drawnOf(s, ovCPU).order); n != 9 {
		t.Fatalf("8 named layers: %d layers drawn, want 8 plus other", n)
	}
	three := 3
	u.setDisplay(func(st *settings) { st.NamedLayers = &three })
	drawFrames(u, 1)
	if n := len(drawnOf(s, ovCPU).order); n != 4 {
		t.Fatalf("3 named layers: %d layers drawn, want 3 plus other", n)
	}
}

// recordWidths records the width of every polyline drawn while f runs.
func recordWidths(f func()) []float32 {
	var ws []float32
	old := polyline
	polyline = func(ops *op.Ops, xs, ys []float32, y0 float32, line, fill color.NRGBA, width, maxGap float32) {
		ws = append(ws, width)
		old(ops, xs, ys, y0, line, fill, width, maxGap)
	}
	defer func() { polyline = old }()
	f()
	return ws
}

func TestLineWidthSetting(t *testing.T) {
	for _, c := range []struct {
		lines     string
		want, not float32 // not: the other setting's width (1 stays legal under normal: peak outline, P-state step)
	}{{"", 1, 1.5}, {"normal", 1.5, 0}} {
		u, s := cpuViewUI(t)
		u.settings.Lines = c.lines
		name := s.stack("cg.cpu", 6).layers[drawnOf(s, cpuGroups).order[1]].Name
		s.hoverX, s.hoverY = pixelOf(t, s, cpuGroups, name) // a highlighted layer: its outline is 2
		s.hoverChart = cpuGroups
		dropParts(s) // recorded afresh, so every line goes through polyline
		ws := recordWidths(func() { drawFrames(u, 2) })
		if !slices.Contains(ws, c.want) || !slices.Contains(ws, 2) || slices.Contains(ws, 1.3) || slices.Contains(ws, 1.2) ||
			slices.Contains(ws, c.not) {
			t.Fatalf("lines %q: widths %v, want %v and the highlight 2, no %v, 1.2 or 1.3", c.lines, ws, c.want, c.not)
		}
		u.settings.Stacks, s.hoverX = "lines", -1 // stacks drawn as lines
		u.tab = tabNetwork                        // and the Network charts
		dropParts(s)
		ws = recordWidths(func() { drawFrames(u, 1); u.tab = tabLocal; drawFrames(u, 1) })
		if !slices.Contains(ws, c.want) || slices.ContainsFunc(ws, func(w float32) bool { return w != c.want && w != 1 && w != 1.8 }) {
			t.Fatalf("lines %q, stacks as lines and Network: widths %v, want %v (1 and 1.8 are fixed)", c.lines, ws, c.want)
		}
	}
}

func TestStacksDefaultToggle(t *testing.T) {
	u, s := lapUI(t, lapView(t, 300, nil), lvOverview)
	u.settings.Stacks = "lines"
	drawFrames(u, 2)
	if !drawnOf(s, ovCPU).lines {
		t.Fatal(`Stacks "lines": a chart with no own choice draws as a stack`)
	}
	i := slices.IndexFunc(s.legend[ovCPU], func(r rect) bool { return strings.HasPrefix(r.action, "mode:") })
	if i < 0 {
		t.Fatal("no mode entry in the CPU legend")
	}
	s.doAction(layout.Context{}, s.legend[ovCPU][i].action)
	drawFrames(u, 1)
	if drawnOf(s, ovCPU).lines {
		t.Fatal("one toggle left the chart as lines")
	}
}

func TestCrosshairSetting(t *testing.T) {
	for _, on := range []bool{true, false} {
		u, s := lapUI(t, lapView(t, 300, nil), lvOverview)
		u.settings.Crosshair = &on
		drawFrames(u, 1)
		s.hoverX, s.hoverY, s.hoverChart = (s.axis.X0+s.axis.X1)/2, 25, ovMem
		drawFrames(u, 1)
		var with, all []int
		for _, d := range s.drawn {
			all = append(all, d.idx)
			if d.cursor {
				with = append(with, d.idx)
			}
		}
		all = slices.DeleteFunc(all, func(i int) bool { return i == chTemp }) // a legend row, no plot
		if on && !slices.Equal(with, all) || !on && !slices.Equal(with, []int{ovMem}) {
			t.Fatalf("crosshair %v: cursor line on charts %v of %v", on, with, all)
		}
	}
}

func TestFontSwitchLive(t *testing.T) {
	u, _ := lapUI(t, lapView(t, 60, nil), lvOverview)
	drawFrames(u, 1)
	sh, redraws := u.th.Shaper, 0
	u.invalidate = func() { redraws++ }
	u.setDisplay(func(st *settings) { st.Units = "GB" })
	u.setDisplay(func(st *settings) { st.Font, st.Weight = string(theme.PlexSans), "regular" }) // the default, spelt out
	if u.th.Shaper != sh || redraws != 2 || !u.settings.dirty {
		t.Fatalf("no font change: shaper rebuilt %v, %d redraws, dirty %v", u.th.Shaper != sh, redraws, u.settings.dirty)
	}
	u.setDisplay(func(st *settings) { st.Font = string(theme.Roboto) })
	if _, face := theme.Shaper(theme.Roboto, theme.Regular); u.th.Face != face || u.th.Shaper == sh {
		t.Fatalf("face %q after the switch, shaper rebuilt %v", u.th.Face, u.th.Shaper != sh)
	}
	drawFrames(u, 1) // the next frame shapes with the new shaper: no panic
}

// A wrong-typed value falls back alone, with one note; the rest of the file loads and the file stays where it is.
func TestMistypedSettingDropped(t *testing.T) {
	for _, c := range []struct {
		in    string
		notes int
		check func(s *settings) bool
	}{
		{`{"named_layers":"8","clock":"12h"}`, 1, func(s *settings) bool { return s.NamedLayers == nil && s.Clock == "12h" }},
		{`{"crosshair":"no","font":1,"named_layers":6.0,"window_sec":600,"flags":{"quiet":5,"off":["disk"]}}`, 4, func(s *settings) bool {
			return s.Crosshair == nil && s.Font == "" && s.NamedLayers == nil && s.WindowSec == 600 && len(s.Flags.Off) == 1
		}},
	} {
		s, n := loadQuiet(t, c.in)
		b, _ := os.ReadFile(settingsPath())
		if _, err := os.Stat(settingsPath() + ".bad"); err == nil || string(b) != c.in || n != c.notes || !c.check(s) || s.noSave {
			t.Errorf("%s: %d notes (want %d), file %q, .bad %v, noSave %v, %+v", c.in, n, c.notes, b, err == nil, s.noSave, s)
		}
	}
	for _, in := range []string{`[1]`, `{"window_sec":600,"no`} { // not an object, or torn: still kept as .bad
		if s, _ := loadQuiet(t, in); s.WindowSec != 900 {
			t.Errorf("%s: WindowSec %v", in, s.WindowSec)
		} else if b, _ := os.ReadFile(settingsPath() + ".bad"); string(b) != in {
			t.Errorf("%s: .bad holds %q", in, b)
		}
	}
}
