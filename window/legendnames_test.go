package main

import (
	"fmt"
	"image/color"
	"slices"
	"strings"
	"testing"
)

// entryOf is the legend entry chart idx drew for layer key.
func entryOf(t *testing.T, s *srvTab, idx int, key string) *legendEntry {
	t.Helper()
	for _, l := range s.legend[idx] {
		if l.name == key && l.entry != nil {
			return l.entry
		}
	}
	t.Fatalf("no legend entry %q in chart %d", key, idx)
	return nil
}

// namedLapUI is this computer's Overview with firefox's friendly name in the cache and JellyfinServer's display name.
func namedLapUI(t *testing.T, v ServerView) (*ui, *srvTab) {
	t.Helper()
	u, s := lapUI(t, v, lvOverview)
	s.proc.names = map[string]string{"firefox/firefox.exe": "Firefox"}
	s.proc.svc = map[string]string{"JellyfinServer": "Jellyfin Server"} // chartNames copies it to svcNow
	return u, s
}

func TestLegendFollowsNamesMode(t *testing.T) {
	for _, c := range []struct {
		mode, procText, procName, cgText, cgName string
	}{
		{"technical", "firefox/firefox.exe", "firefox/firefox.exe", "JellyfinServer", "JellyfinServer"},
		{"friendly", "Firefox", "Firefox", "Jellyfin Server", "Jellyfin Server"},
		{"both", "Firefox", "Firefox (firefox.exe)", "Jellyfin Server", "Jellyfin Server (JellyfinServer)"},
		{"", "Firefox", "Firefox (firefox.exe)", "Jellyfin Server", "Jellyfin Server (JellyfinServer)"},
	} {
		u, s := namedLapUI(t, lapView(t, 300, nil))
		u.settings.Proc.Names = c.mode
		drawFrames(u, 2)
		e := entryOf(t, s, ovCPU, "winsvc/JellyfinServer")
		if !strings.HasPrefix(e.text, "■ "+c.cgText+" ") || e.name != c.cgName {
			t.Errorf("%q by group: text %q name %q, want %q / %q", c.mode, e.text, e.name, c.cgText, c.cgName)
		}
		s.byProc = true
		drawFrames(u, 1)
		e = entryOf(t, s, ovCPU, "firefox/firefox.exe")
		if !strings.HasPrefix(e.text, "■ "+c.procText+" ") || e.name != c.procName || e.focus != "firefox/firefox.exe" {
			t.Errorf("%q by process: text %q name %q focus %q, want %q / %q", c.mode, e.text, e.name, e.focus, c.procText, c.procName)
		}
	}
}

// The hover label carries the full name with the value and unit; a pinned name keeps its legend mark.
func TestHoverLabelFull(t *testing.T) {
	u, s := namedLapUI(t, lapView(t, 300, func(f *serverFrame, _ int) {
		cpu := 12.3 // firefox has two processes: the layer is their sum
		for i := range f.Procs {
			if f.Procs[i].Comm == "firefox.exe" {
				f.Procs[i].CPU, cpu = cpu, 0
			}
		}
	}))
	u.settings.Proc.Names = "both"
	s.byProc = true
	drawFrames(u, 2)
	key := "firefox/firefox.exe"
	s.hoverX, s.hoverY = pixelOf(t, s, ovCPU, key)
	s.hoverChart = ovCPU
	drawFrames(u, 2)
	if d := drawnOf(s, ovCPU); d.hl != key || d.label != "Firefox (firefox.exe) 12.3 % of one core" {
		t.Fatalf("hover: hl %q label %q", d.hl, d.label)
	}
	s.toggleSticky(key, focusProc)
	drawFrames(u, 2)
	d := drawnOf(s, ovCPU)
	if d.pinned != key || d.label != "Firefox (firefox.exe) 12.3 % of one core" || !entryOf(t, s, ovCPU, key).pinned {
		t.Fatalf("pinned: %q label %q entry pinned %v", d.pinned, d.label, entryOf(t, s, ovCPU, key).pinned)
	}
}

func TestSidePanelFollowsNamesMode(t *testing.T) {
	for mode, want := range map[string]string{"technical": "firefox/firefox.exe", "friendly": "Firefox", "both": "Firefox (firefox.exe)"} {
		v := lapView(t, 300, nil)
		u, s := namedLapUI(t, v)
		u.settings.Proc.Names = mode
		s.pinT = v.Frames[150].T
		drawFrames(u, 2)
		if !slices.ContainsFunc(s.sideLines, func(l string) bool { return strings.HasSuffix(l, "   "+want) }) {
			t.Errorf("%s: no side row ends in %q:\n%s", mode, want, strings.Join(s.sideLines, "\n"))
		}
		if !slices.Contains(s.rowName[:], "firefox/firefox.exe") {
			t.Errorf("%s: row keys %q", mode, s.rowName)
		}
	}
}

// Two layers that resolve to one legend name show the Both full form instead, then the technical one, in the legend,
// the menu header (name) and the hover label (full) alike.
func TestLegendLabelsUnique(t *testing.T) {
	check := func(t *testing.T, s *srvTab, idx int, mode string, keys, want [2]string) {
		t.Helper()
		for i, key := range keys {
			e := entryOf(t, s, idx, key)
			if !strings.HasPrefix(e.text, "■ "+want[i]+" ") || e.name != want[i] || !strings.HasPrefix(e.full, want[i]+" ") {
				t.Errorf("%s: %q text %q name %q full %q, want %q", mode, key, e.text, e.name, e.full, want[i])
			}
		}
	}
	jf := [2]string{"jellyfin/jellyfin", "jellyfin/ffmpeg"}
	for mode, want := range map[string][2]string{"friendly": {"jellyfin", "jellyfin (ffmpeg)"}, "both": {"jellyfin", "jellyfin (ffmpeg)"},
		"technical": jf} {
		u, s := remoteViewUI(t, remoteFrames(120, func(f *serverFrame) {
			f.Procs = []serverProc{{PID: 1, Comm: "jellyfin", Group: "jellyfin", CPU: 50}, {PID: 2, Comm: "ffmpeg", Group: "jellyfin", CPU: 30}}
		}), lvOverview)
		u.settings.Proc.Names = mode
		s.byProc = true
		drawFrames(u, 2)
		check(t, s, chCPU, mode, jf, want)
	}
	// One friendly name, one file name, two groups: the Both full forms collide too, so both fall to the keys.
	same := [2]string{"a/x.exe", "b/x.exe"}
	for _, mode := range []string{"friendly", "both"} {
		u, s := lapUI(t, lapView(t, 300, func(f *serverFrame, _ int) {
			f.Procs = append(f.Procs, serverProc{PID: 71, Comm: "x.exe", Group: "a", CPU: 400}, serverProc{PID: 72, Comm: "x.exe", Group: "b", CPU: 300})
		}), lvOverview)
		s.proc.names = map[string]string{"a/x.exe": "Same", "b/x.exe": "Same"}
		u.settings.Proc.Names = mode
		s.byProc = true
		drawFrames(u, 2)
		check(t, s, ovCPU, mode, same, same)
	}
}

// Switching the mode changes only text: the pin, the hidden and only lists, the pinned mark and the colours stay on
// the key, and an open legend menu's actions act on the key.
func TestModeSwitchKeepsKeys(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	s.proc.names = map[string]string{"firefox/firefox.exe": "Firefox"}
	key := "firefox/firefox.exe"
	colours := func() []string {
		var out []string
		for _, l := range s.stack("proc.io", u.layers()).layers {
			out = append(out, l.Name+fmtCol(l.Colour)+fmtCol(ColourFor(l.Name)))
		}
		return out
	}
	u.settings.Proc.Names = "technical"
	drawRouted(u, r)
	before := colours()
	for _, step := range []struct {
		open, pick, mode string
		done             func() bool
	}{
		{"technical", "Pin highlight", "both", func() bool { return s.sticky == key && s.stickyKind == focusProc }},
		{"both", "Hide from this chart", "friendly", func() bool { return slices.Equal(s.hidden[ovIO], []string{key}) }},
		{"friendly", "Show only this", "technical", func() bool { return s.only[ovIO] == key && len(s.hidden[ovIO]) == 0 }},
	} {
		u.settings.Proc.Names = step.open
		drawRouted(u, r)
		openLegend(t, u, s, r, ovIO, key)
		u.settings.Proc.Names = step.mode // the menu stays open across the switch
		drawRouted(u, r)
		pickItem(t, u, r, step.pick)
		drawRouted(u, r)
		if !step.done() {
			t.Fatalf("%s: sticky %q only %q hidden %q, want the key %q", step.pick, s.sticky, s.only[ovIO], s.hidden[ovIO], key)
		}
	}
	for _, mode := range []string{"technical", "friendly", "both"} {
		u.settings.Proc.Names = mode
		drawRouted(u, r)
		if d := drawnOf(s, ovIO); d.pinned != key || !entryOf(t, s, ovIO, key).pinned {
			t.Errorf("%s: pinned %q", mode, d.pinned)
		}
		if got := colours(); !slices.Equal(got, before) {
			t.Errorf("%s: colours %v, want %v", mode, got, before)
		}
	}
}

func fmtCol(c color.NRGBA) string { return fmt.Sprintf(" #%02x%02x%02x%02x", c.R, c.G, c.B, c.A) }
