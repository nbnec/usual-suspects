package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
)

const (
	defName = "Microsoft Defender Antivirus Service" // the default rules make it "Defender Antivirus"
	defKey  = "msmpeng/MsMpEng.exe"
	defExe  = `C:\Example\MsMpEng.exe`
)

// defLapUI is this computer's Overview by process with MsMpEng.exe the busiest layer, named defName in the cache.
func defLapUI(t *testing.T) (*ui, *srvTab) {
	t.Helper()
	v := lapView(t, 300, func(f *serverFrame, _ int) {
		f.Procs = append(f.Procs, serverProc{PID: 81, Comm: "MsMpEng.exe", Group: "msmpeng", CPU: 400})
	})
	u, s := lapUI(t, v, lvOverview)
	s.proc.names = map[string]string{defKey: defName}
	s.byProc, s.pinT = true, v.Frames[150].T
	return u, s
}

// defRow is a local process row whose friendly name (its file description) is defName.
func defRow(pid int, start uint64) procRow {
	return procRow{PID: pid, Start: start, Comm: "MsMpEng.exe", Group: "msmpeng", User: testUser, Desc: defName}
}

func seedProg(t *testing.T, key, name string) {
	t.Helper()
	progMu.Lock()
	progCache[key] = name
	progMu.Unlock()
	t.Cleanup(func() { progMu.Lock(); delete(progCache, key); progMu.Unlock() })
}

func noRules() *shortener {
	sh, _ := newShortener(procSettings{Rules: &[]nameRule{}}, 1000) // a version no test UI reaches: the table redraws
	return sh
}

func friendlyCell(t *testing.T, s *srvTab) string {
	t.Helper()
	p := &s.proc
	i := slices.Index(p.cols, colFriendly)
	if i < 0 || len(p.rows) == 0 {
		t.Fatalf("cols %v rows %d", p.cols, len(p.rows))
	}
	return p.rows[0][i].text
}

// The shortened name is drawn in the legend, the side panel, the Processes cell (after a new row's "+ ") and the
// Network table; Technical draws exactly what it drew without the shortener.
func TestShortNamesEverywhere(t *testing.T) {
	for _, c := range []struct{ mode, leg, side, net string }{
		{"friendly", "Defender Antivirus", "Defender Antivirus", "Defender Antivirus"},
		{"both", "Defender Antivirus", "Defender Antivirus (MsMpEng.exe)", "Defender Antivirus (MsMpEng.exe)"},
	} {
		u, s := defLapUI(t)
		u.settings.Proc.Names = c.mode
		drawFrames(u, 2)
		e := entryOf(t, s, ovCPU, defKey)
		if !strings.HasPrefix(e.text, "■ "+c.leg+" ") || e.friendly != defName {
			t.Errorf("%s legend: text %q friendly %q", c.mode, e.text, e.friendly)
		}
		if !slices.ContainsFunc(s.sideLines, func(l string) bool { return strings.HasSuffix(l, "   "+c.side) }) {
			t.Errorf("%s side panel: no row ends in %q:\n%s", c.mode, c.side, strings.Join(s.sideLines, "\n"))
		}
		seedProg(t, defExe, defName)
		if rows := busiestRows([]map[string][4]float64{{defExe: {1, 0, 1, 0}}}, c.mode, u.short); rows[0][0].text != c.net {
			t.Errorf("%s network: %q, want %q", c.mode, rows[0][0].text, c.net)
		}
	}
	for _, mode := range []string{"friendly", "both"} {
		u, s, r := rowsUI(t, newFake(), []procRow{defRow(500, 1)})
		u.settings.Proc.Names = mode
		drawRouted(u, r)
		if got := friendlyCell(t, s); got != "Defender Antivirus" {
			t.Errorf("%s cell %q", mode, got)
		}
		setList(s, []procRow{defRow(500, 1), defRow(501, 2)}) // 501 is new: its row is marked
		drawRouted(u, r)
		drawRouted(u, r)
		i := slices.IndexFunc(s.proc.views, func(v procRowView) bool { return v.ID.PID == 501 })
		if j := slices.Index(s.proc.cols, colFriendly); i < 0 || s.proc.rows[i][j].text != "+ Defender Antivirus" {
			t.Errorf("%s new row: %+v", mode, s.proc.rows)
		}
	}

	// Technical: every surface as without the shortener.
	u, s := defLapUI(t)
	u.settings.Proc.Names = "technical"
	drawFrames(u, 2)
	leg, side := legendOf(s, ovCPU), slices.Clone(s.sideLines)
	u.short = noRules()
	drawFrames(u, 2)
	if legendOf(s, ovCPU) != leg || !slices.Equal(s.sideLines, side) || !strings.Contains(leg, defKey) {
		t.Errorf("technical legend %q / %q, side %q / %q", leg, legendOf(s, ovCPU), side, s.sideLines)
	}
	seedProg(t, defExe, defName)
	sh, _ := newShortener(procSettings{}, 1)
	if a, b := busiestRows([]map[string][4]float64{{defExe: {1, 0, 1, 0}}}, "technical", sh), busiestRows([]map[string][4]float64{{defExe: {1, 0, 1, 0}}}, "technical", nil); a[0][0] != b[0][0] {
		t.Errorf("technical network %q / %q", a[0][0].text, b[0][0].text)
	}
	u2, s2, r := rowsUI(t, newFake(), []procRow{defRow(500, 1)})
	u2.settings.Proc.Names = "technical"
	drawRouted(u2, r)
	rows := slices.Clone(s2.proc.rows)
	u2.short = noRules()
	drawRouted(u2, r)
	if slices.Contains(s2.proc.cols, colFriendly) || !slices.EqualFunc(rows, s2.proc.rows, slices.Equal) {
		t.Errorf("technical table cols %v rows %+v / %+v", s2.proc.cols, rows, s2.proc.rows)
	}
}

// layersOf is a layer per key and a local nameSrc whose cache holds names.
func layersOf(names map[string]string, keys ...string) ([]Layer, nameSrc) {
	var ls []Layer
	for _, k := range keys {
		ls = append(ls, Layer{Name: k})
	}
	return ls, nameSrc{names: names, svc: map[string]string{}}
}

// Shortened legend names stay distinct and as short as they can be: capped short, uncut short, long, technical,
// recounting the whole legend at each step.
func TestShortNamesStayUnique(t *testing.T) {
	def, _ := newShortener(procSettings{}, 1)
	own, _ := newShortener(procSettings{Short: []shortEntry{{"Microsoft Contoso Agent", "CA"}, {"Bar Tool", "Microsoft Foo"}}}, 1)
	for _, c := range []struct {
		name  string
		sh    *shortener
		names []string // the friendly names of layers a/a.exe, b/b.exe, …
		want  []string
	}{
		{"cut alike", def, []string{"Connected Devices Platform Service", "Connected Devices Platform User Service_1a2b3c"},
			[]string{"Connected Devices Platform", "Connected Devices Platform User"}},
		{"short alike", def, []string{"Microsoft Foo Agent", "Foo Agent Service"}, []string{"Microsoft Foo Agent", "Foo Agent Service"}},
		{"own short", own, []string{"CA", "CA Service", "Microsoft Contoso Agent"}, []string{"CA", "CA Service", "Microsoft Contoso Agent"}},
		// a's long form is c's own short name: the recount sends both to the keys.
		{"recount", own, []string{"Microsoft Foo", "Foo Service", "Bar Tool"}, []string{"a/a.exe", "Foo Service", "c/c.exe"}},
		{"capped", def, []string{"Connected Devices Platform Service", "Example"}, []string{"Connected Devices Platf…", "Example"}},
	} {
		names, keys := map[string]string{}, []string(nil)
		for i, n := range c.names {
			k := string(rune('a'+i)) + "/" + string(rune('a'+i)) + ".exe"
			names[k], keys = n, append(keys, k)
		}
		ls, src := layersOf(names, keys...)
		for _, mode := range []string{"friendly", "both"} {
			leg, long, full, _ := layerNames(mode, ls, nameProc, src, c.sh)
			_, long0, full0, _ := layerNames(mode, ls, nameProc, src, nil)
			if !slices.Equal(leg, c.want) || !slices.Equal(long, long0) || !slices.Equal(full, full0) {
				t.Errorf("%s %s: leg %q long %q full %q, want %q / %q / %q", c.name, mode, leg, long, full, c.want, long0, full0)
			}
		}
	}
}

// capName counts runes, not bytes: 24 stay, 25 become 23 and an ellipsis.
func TestCapName(t *testing.T) {
	for _, r := range []string{"a", "é", "进"} {
		if got := capName(strings.Repeat(r, 24)); got != strings.Repeat(r, 24) {
			t.Errorf("24 × %q cut: %q", r, got)
		}
		if got := capName(strings.Repeat(r, 25)); got != strings.Repeat(r, 23)+"…" {
			t.Errorf("25 × %q: %q", r, got)
		}
	}
}

// A rule that would cut ".exe" leaves the names that are only the file name (a fallback) as they are.
func TestShortNameFallbackSurfaces(t *testing.T) {
	sh, _ := newShortener(procSettings{Rules: &[]nameRule{{`\.exe$`, ""}}}, 1)
	ls, src := layersOf(map[string]string{"my/my.exe": "My Tool.exe", "s/svchost.exe": "Host.exe +2"}, "tool/tool.exe", "my/my.exe", "x.exe/y.exe", "s/svchost.exe", "other")
	leg, _, _, own := layerNames("friendly", ls, nameProc, src, sh)
	if !slices.Equal(leg, []string{"tool.exe", "My Tool", "x.exe", "Host +2", "other"}) {
		t.Errorf("legend %q", leg)
	}
	if !slices.Equal(own, []string{"", "My Tool.exe", "", "Host.exe", ""}) { // what a short name is set for: none for a fallback
		t.Errorf("own friendly names %q", own)
	}
	if _, _, _, own = layerNames("technical", ls, nameProc, src, sh); slices.ContainsFunc(own, func(s string) bool { return s != "" }) {
		t.Errorf("technical own %q", own)
	}
	merged := groupRows([]procRowView{{ID: procID{1, 1}, Count: 1, Friendly: "tool.exe", Tech: "tool.exe", Group: "g"},
		{ID: procID{2, 1}, Count: 1, Friendly: "tool.exe", Tech: "tool.exe", Group: "h"}}, groupName)
	if len(merged) != 1 || merged[0].Tech != "tool.exe ×2" {
		t.Fatalf("merged %+v", merged)
	}
	for _, v := range []procRowView{{Friendly: "tool.exe", Tech: "tool.exe", Group: "tool"}, {Friendly: "x.exe", Tech: "y.exe", Group: "x.exe"}, merged[0]} {
		if c := v.cells([]procCol{colFriendly}, true, false, sh); c[0].text != v.Friendly {
			t.Errorf("cell %q, want %q", c[0].text, v.Friendly)
		}
	}
	if c := (procRowView{Friendly: "My Tool.exe", Tech: "my.exe"}).cells([]procCol{colFriendly}, true, false, sh); c[0].text != "My Tool" {
		t.Errorf("named cell %q", c[0].text)
	}
	const tool = `C:\x\tool.exe`
	seedProg(t, tool, "tool.exe")
	if rows := busiestRows([]map[string][4]float64{{tool: {1, 0, 1, 0}}}, "friendly", sh); rows[0][0].text != "tool.exe" {
		t.Errorf("network %q", rows[0][0].text)
	}
}

// Menus, copies, protection, End dialogs and the hover label name the full program after shortening.
func TestShortNameNeverReachesActions(t *testing.T) {
	u, s := defLapUI(t)
	u.settings.Proc.Names = "both"
	drawFrames(u, 2)
	full := defName + " (MsMpEng.exe)"
	e := entryOf(t, s, ovCPU, defKey)
	if e.name != full || !strings.HasPrefix(e.full, full+" ") || !strings.HasPrefix(e.text, "■ Defender Antivirus ") {
		t.Fatalf("legend text %q name %q full %q", e.text, e.name, e.full)
	}
	s.hoverX, s.hoverY = pixelOf(t, s, ovCPU, defKey)
	s.hoverChart = ovCPU
	drawFrames(u, 2)
	if d := drawnOf(s, ovCPU); !strings.HasPrefix(d.label, full+" ") {
		t.Fatalf("hover label %q", d.label)
	}

	f := newFake()
	row := fakeRow(f, 100)
	row.Desc = defName
	u, s, r := rowsUI(t, f, []procRow{row})
	if got := friendlyCell(t, s); got != "Defender Antivirus" {
		t.Fatalf("cell %q", got)
	}
	v := s.proc.views[0]
	if v.Friendly != defName || !protMatches(defName, v.Friendly, v.Tech, nil) || protMatches("Defender Antivirus", v.Friendly, v.Tech, nil) {
		t.Fatalf("view friendly %q", v.Friendly)
	}
	menuOn(t, u, s, r, idOf(row))
	if h := u.mn.header; h != rowMenuHeader(v) || !strings.HasPrefix(h, defName+" (") {
		t.Fatalf("row menu header %q", h)
	}
	takePrivate()
	pickItem(t, u, r, "Copy name")
	if got := waitPrivate(t, u, r); got != defName {
		t.Fatalf("Copy name copied %q", got)
	}

	f = newFake()
	u, s = actUI(t, ServerView{}, f)
	row = fakeRow(f, 100)
	row.Desc = defName
	actReady(t, u, row)
	stubKeys(t)
	ar := new(input.Router)
	s.proc.act.btn("end").Click()
	drawActAt(u, ar, row, time.Now())
	drawActAt(u, ar, row, time.Now())
	if m := &s.proc.act.dlg; !m.open || !strings.Contains(m.title, defName) {
		t.Fatalf("End dialog open %v title %q", m.open, m.title)
	}
}

// A rule change redraws the [This range] table: the shortener's version is in the rows' key.
func TestRuleChangeRedrawsRange(t *testing.T) {
	a := defRow(500, 1)
	u, s, r := rangedUI(t, newFake(), []procRow{a}, []procRow{a})
	s.proc.names[defKey] = defName
	s.proc.listVer++
	drawRouted(u, r)
	if got := friendlyCell(t, s); got != "Defender Antivirus" {
		t.Fatalf("before: %q", got)
	}
	u.setNames(func(st *settings) { st.Proc.Rules = &[]nameRule{} })
	drawRouted(u, r)
	if got := friendlyCell(t, s); got != defName {
		t.Fatalf("after the rules emptied: %q", got)
	}
}

// The filter finds a row by its shown short name as well as its full one.
func TestFilterFindsShortName(t *testing.T) {
	sh, _ := newShortener(procSettings{Short: []shortEntry{{"Windows Update", "Updates"}}}, 1)
	wu := procRowView{ID: procID{9, 1}, Count: 1, Friendly: "Windows Update", Tech: "svchost.exe"}
	intel := procRowView{ID: procID{8, 1}, Count: 1, Friendly: "Intel(R) Graphics Command Center", Tech: "igcc.exe"}
	for _, c := range []struct {
		v procRowView
		f string
	}{{wu, "updates"}, {wu, "windows update"}, {intel, "intel graphics"}, {intel, "intel(r)"}} {
		if !procMatch(c.v, c.f, sh) {
			t.Errorf("%q: no match for %q", c.v.Friendly, c.f)
		}
	}
	if procMatch(wu, "updates", nil) || procMatch(intel, "intel graphics", nil) {
		t.Error("matched a short name without the shortener")
	}
	if got := filterRows([]procRowView{wu, intel}, "updates", sh); len(got) != 1 || got[0].ID != wu.ID {
		t.Errorf("filterRows %+v", got)
	}

	// The table's filter finds the shown short name, and in Technical, which shows none, does not.
	for mode, want := range map[string]int{"friendly": 1, "technical": 0} {
		u, s, r := rowsUI(t, newFake(), []procRow{defRow(500, 1)})
		u.settings.Proc.Names = mode
		u.setNames(func(st *settings) { st.Proc.Short = []shortEntry{{defName, "Guard"}} })
		s.proc.filter.SetText("guard")
		drawRouted(u, r)
		if len(s.proc.rows) != want {
			t.Errorf("%s: filter %q shows %d rows, want %d", mode, "guard", len(s.proc.rows), want)
		}
	}
}
