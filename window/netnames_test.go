package main

import (
	"slices"
	"testing"
)

func TestNetworkProgramsFollowNames(t *testing.T) {
	const ff = `C:\Program Files\Mozilla Firefox\firefox.exe`
	const rs = `C:\ProgramData\chocolatey\lib\rsync\tools\bin\rsync.exe`
	const ssh = `C:\ProgramData\chocolatey\lib\rsync\tools\bin\ssh.exe`
	for _, c := range []struct{ mode, key, want string }{
		{"friendly", ssh, programName(ssh)},
		{"", ssh, programName(ssh) + " (ssh.exe)"}, // "" is Both
		{"technical", ssh, "ssh.exe"},
		{"both", ssh, "rsync upload (ssh) (ssh.exe)"},
		{"both", rs, "rsync (rsync.exe)"}, // "rsync" is not "rsync.exe": same rule as the chart resolver
		{"both", "system", "Windows kernel (System)"},
		{"technical", "system", "system"},
		{"both", "pid 123 (exited)", "exited process"},
		{"technical", "pid 123 (exited)", "pid 123 (exited)"},
		{"friendly", "pid 123 (exited)", "exited process"},
	} {
		if got := netName(c.mode, c.key, programName(c.key)); got != c.want {
			t.Errorf("%q %q: %q, want %q", c.mode, c.key, got, c.want)
		}
	}
	// A seeded name makes the Firefox-style case machine-free: "Firefox" vs "firefox.exe" keeps the file name, as in the charts.
	progMu.Lock()
	progCache[ff], progCache[`C:\x\Tool.exe`] = "Firefox", "My TOOL.EXE helper"
	progMu.Unlock()
	t.Cleanup(func() { progMu.Lock(); delete(progCache, ff); delete(progCache, `C:\x\Tool.exe`); progMu.Unlock() })
	if got := netName("both", `C:\x\Tool.exe`, programName(`C:\x\Tool.exe`)); got != "My TOOL.EXE helper" { // the friendly name already holds the file name, any case
		t.Errorf("both contains: %q", got)
	}
	if got := netName("both", ff, programName(ff)); got != "Firefox (firefox.exe)" {
		t.Errorf("both firefox: %q", got)
	}
	rows := busiestRows([]map[string][4]float64{{ssh: {1, 0, 1, 0}}}, "technical", nil)
	if len(rows) != 1 || rows[0][0].text != "ssh.exe" {
		t.Fatalf("rows %v", rows)
	}
}

func TestNamesCaption(t *testing.T) {
	const want = "Processes table, chart legends, the side panel and the Network tab's programs."
	if namesCaption != want {
		t.Fatalf("caption %q", namesCaption)
	}
	u, _, r := panelUI(t)
	drawRouted(u, r)
	if !slices.Contains(u.dp.drawn, namesCaption) {
		t.Errorf("Display panel: %q", u.dp.drawn)
	}
	u.tab = tabSettings
	drawRouted(u, r)
	if !drawnHas(u, namesCaption) {
		t.Errorf("Settings: %q", u.stg.drawn)
	}
}
