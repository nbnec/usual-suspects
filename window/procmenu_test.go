package main

import (
	"context"
	"fmt"
	"image"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
)

// blockPoll starts s's process poll on a fetch that never answers, so the view polls nothing and setList alone
// changes its list.
func blockPoll(t *testing.T, s *srvTab) {
	t.Helper()
	s.proc.startPoll(func(ctx context.Context) (procsReply, error) { <-ctx.Done(); return procsReply{}, ctx.Err() }, time.Hour)
	t.Cleanup(s.proc.stopPoll)
}

// setList hands s's view rows as a new poll reply.
func setList(s *srvTab, rows []procRow) {
	p := &s.proc
	p.mu.Lock()
	defer p.mu.Unlock()
	at := time.Now()
	if !at.After(p.at) {
		at = p.at.Add(time.Millisecond)
	}
	p.reply, p.have, p.at, p.ver = procsReply{T: at.Unix(), Rows: rows}, true, at, p.ver+1
}

// rowsUI is this computer's Processes view over rows, drawn through a router, with f as the action layer.
func rowsUI(t *testing.T, f *fakeOps, rows []procRow) (*ui, *srvTab, *input.Router) {
	t.Helper()
	return rowsUIWith(t, ServerView{}, f, rows)
}

// rowsUIWith is rowsUI over v's frames.
func rowsUIWith(t *testing.T, v ServerView, f *fakeOps, rows []procRow) (*ui, *srvTab, *input.Router) {
	t.Helper()
	stubKeys(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u, s := lapUI(t, v, lvProcs)
	s.proc.act.ops, s.proc.act.user = f, testUser
	blockPoll(t, s)
	setList(s, rows)
	r := new(input.Router)
	drawRouted(u, r)
	drawRouted(u, r)
	return u, s, r
}

// menuOn right-clicks down the left of the window until the row menu opens for id (any process when id is zero)
// and returns where; the menu stays open.
func menuOn(t *testing.T, u *ui, s *srvTab, r *input.Router, id procID) image.Point {
	t.Helper()
	for y := 0; y < 1048; y += 9 {
		at := image.Pt(30, y) // left of the plots: a right press in the temperature strip's plot would pin a moment
		rightClickAt(r, at)
		drawRouted(u, r)
		drawRouted(u, r)
		if u.mn.open && s.proc.pm.open != nil && (id == procID{} || s.proc.pm.id == id) {
			return at
		}
		u.mn.close()
		drawRouted(u, r)
	}
	t.Fatalf("no right-click opened the row menu for %v", id)
	return image.Point{}
}

// itemOf is the open menu's item at path (labels, from the root), drawn this frame.
func itemOf(t *testing.T, u *ui, path ...string) menuItem {
	t.Helper()
	if !u.mn.open {
		t.Fatalf("no menu open looking for %q", path)
	}
	items := u.mn.levels[0].items
	for i, l := range path {
		j := slices.IndexFunc(items, func(it menuItem) bool { return strings.HasPrefix(it.Label, l) })
		if j < 0 {
			t.Fatalf("no item %q in %q", l, labelsOf(items))
		}
		if i == len(path)-1 {
			return items[j]
		}
		items = items[j].Sub
	}
	return menuItem{}
}

func labelsOf(items []menuItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Label)
	}
	return out
}

// ready draws until the open row menu's End item is no longer "checking…".
func ready(t *testing.T, u *ui, r *input.Router) {
	t.Helper()
	for range 300 {
		drawRouted(u, r)
		if itemOf(t, u, "End process…").Disabled != "checking…" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the row menu's checks did not come in")
}

// pickItem clicks the root item label of the open menu, then draws a frame.
func pickItem(t *testing.T, u *ui, r *input.Router, label string) {
	t.Helper()
	lv := u.mn.levels[0]
	i := slices.IndexFunc(lv.items, func(it menuItem) bool { return it.Label == label })
	if i < 0 {
		t.Fatalf("no item %q in %q", label, labelsOf(lv.items))
	}
	clickAt(r, center(lv.rows[i].r))
	drawRouted(u, r)
}

// confirmIn draws up to n frames until a confirmation is open.
func confirmIn(u *ui, r *input.Router, n int) *actConfirm {
	for range n {
		if c := u.sv.proc.act.conf; c != nil {
			return c
		}
		drawRouted(u, r)
	}
	return u.sv.proc.act.conf
}

func twoProcs() (*fakeOps, procRow, procRow) {
	f := newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 1, name: "otherapp.exe"}
	a, b := fakeRow(f, 100), fakeRow(f, 101)
	a.CPU, b.CPU = 50, 10
	return f, a, b
}

func idOf(r procRow) procID { return procID{r.PID, r.Start} }

// The menu acts on the process it opened on: a re-sort that puts B under the pointer changes nothing, and once A has
// exited, its actions refuse with "process changed" and no confirmation opens.
func TestMenuBoundToIdentity(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	if h := u.mn.header; !strings.Contains(h, "PID 100") {
		t.Fatalf("header %q, want A's PID", h)
	}
	a.CPU, b.CPU = 10, 50 // B now sorts first: the row under the pointer is B's
	setList(s, []procRow{a, b})
	drawRouted(u, r)
	if s.proc.rows[0][len(s.proc.cols)].key != idOf(b) {
		t.Fatal("the re-sort did not put B first")
	}
	pickItem(t, u, r, "End process…")
	c := confirmIn(u, r, 5)
	if c == nil || c.req.Target.PID != 100 || c.req.Target.Start != a.Start || c.req.Kind != "end" ||
		!slices.ContainsFunc(c.lines, func(l string) bool { return strings.Contains(l, "PID 100") }) {
		t.Fatalf("confirmation %+v, want End naming A (PID 100)", c)
	}

	// A exits while its menu is open: the item refuses.
	s.proc.act.conf = nil
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	end := itemOf(t, u, "End process…") // enabled, kept to pick after A has gone
	if end.Disabled != "" {
		t.Fatalf("End %q, want enabled", end.Disabled)
	}
	setList(s, []procRow{b})
	drawRouted(u, r)
	drawRouted(u, r)
	if why := itemOf(t, u, "End process…").Disabled; why != "process changed" {
		t.Fatalf("End after A exited: %q, want process changed", why)
	}
	u.mn.close()
	drawRouted(u, r)

	// Picked just before the list without A arrives: the go gives up.
	s.proc.act.conf, u.tst.text = nil, ""
	b2 := a
	b2.PID, b2.Start = 102, 1200
	f.locked(func() { f.procs[102] = &fakeProc{start: 1200, ppid: 1, name: "exampleapp.exe"} })
	setList(s, []procRow{b2, b})
	drawRouted(u, r)
	menuOn(t, u, s, r, idOf(b2))
	ready(t, u, r)
	end = itemOf(t, u, "End process…")
	u.mn.close()
	setList(s, []procRow{b})
	end.Do()
	if c := confirmIn(u, r, 5); c != nil || u.tst.text != "process changed" {
		t.Fatalf("confirmation %+v, toast %q; want none and process changed", c, u.tst.text)
	}

	// And a go to a process already gone toasts at once.
	u.tst.text = ""
	ran := false
	u.goToProcess(u.hosts[1], idOf(a), func() { ran = true })
	drawRouted(u, r)
	drawRouted(u, r)
	if ran || u.tst.text != "process changed" {
		t.Fatalf("go to an exited process: then ran %v, toast %q", ran, u.tst.text)
	}
}

// A row merged by grouping is no one process: its action items are disabled with the reason.
func TestMergedRowMenuNoActions(t *testing.T) {
	f, a, _ := twoProcs()
	f.procs[102] = &fakeProc{start: 1200, ppid: 1, name: "exampleapp.exe"}
	a2 := fakeRow(f, 102)
	u, s, r := rowsUI(t, f, []procRow{a, a2})
	u.settings.Proc.Group = "name"
	drawRouted(u, r)
	menuOn(t, u, s, r, procID{})
	if s.proc.pm.row.Count != 2 {
		t.Fatalf("menu on %+v, want the merged row", s.proc.pm.row)
	}
	for _, p := range [][]string{{"End process…"}, {"End process tree…"}, {"Priority"}, {"Priority", "CPU", "High"}} {
		if why := itemOf(t, u, p...).Disabled; why != mergedAct {
			t.Errorf("%q: %q, want %q", p, why, mergedAct)
		}
	}
	if strings.Contains(u.mn.header, "PID") {
		t.Errorf("header %q names one member's PID", u.mn.header)
	}
}

// A Windows-critical process: End is disabled with the reason the details row shows.
func TestMenuShowsCriticalRefusal(t *testing.T) {
	f := newFake()
	f.procs[100].name = "csrss.exe"
	u, s, r := rowsUI(t, f, []procRow{fakeRow(f, 100)})
	menuOn(t, u, s, r, procID{100, 1000})
	ready(t, u, r)
	why := s.proc.act.prep.end
	if why == "" || why == "verify" {
		t.Fatalf("prepare's End reason %q, want a refusal", why)
	}
	end := itemOf(t, u, "End process…")
	if end.Disabled != why || !actHas(s, why) {
		t.Fatalf("End %q, details row %q; want both %q", end.Disabled, s.proc.act.shown, why)
	}
	u.mn.levels[0].hi = slices.IndexFunc(u.mn.levels[0].items, func(it menuItem) bool { return it.Label == "End process…" })
	pressKey(r, key.NameReturn, 0)
	drawRouted(u, r)
	if u.mn.reason != why || s.proc.act.conf != nil {
		t.Fatalf("Enter on the disabled End: reason %q, confirmation %v", u.mn.reason, s.proc.act.conf)
	}
}

// The row is shown before anything is asked: from another view, with a filter hiding it and a pin set, End goes to
// the Processes view in [Now], clears the filter, selects the row and scrolls it into view; only then the
// confirmation opens.
func TestGoToProcessUnhidesRow(t *testing.T) {
	f := newFake()
	var rows []procRow
	for i := range 80 {
		pid := 100 + i
		if pid != 100 {
			f.procs[pid] = &fakeProc{start: uint64(1000 + i), ppid: 1, name: fmt.Sprintf("filler%02d.exe", i)}
		}
		row := fakeRow(f, pid)
		row.CPU = float64(80 - i) // A (100) sorts first now, last below
		rows = append(rows, row)
	}
	a := rows[0]
	u, s, r := rowsUI(t, f, rows)
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)

	// Behind the open menu: A sorts last, another view is shown, the filter hides A and a pin is set there.
	rows[0].CPU = 0
	setList(s, rows)
	drawRouted(u, r)
	s.lview = lvCPU
	s.proc.filter.SetText("filler")
	s.pinT = time.Now().Unix() - 30
	pin := s.pinT
	drawRouted(u, r)
	pickItem(t, u, r, "End process…")
	if s.lview != lvProcs || s.proc.ranged || s.proc.filter.Text() != "" || s.proc.sel != idOf(a) {
		t.Fatalf("after the pick: view %d ranged %v filter %q sel %v", s.lview, s.proc.ranged, s.proc.filter.Text(), s.proc.sel)
	}
	blockPoll(t, s) // the view's poll, restarted: its next list is the fresh one
	visible := func() bool { return rowInView(s, idOf(a)) }
	for range 6 { // the list held from before the view was shown is not trusted
		drawRouted(u, r)
	}
	if s.proc.act.conf != nil {
		t.Fatal("the confirmation opened before a list was in")
	}
	setList(s, rows)
	seen := false
	for range 8 {
		if s.proc.act.conf != nil {
			break
		}
		seen = seen || visible()
		drawRouted(u, r)
	}
	c := s.proc.act.conf
	if c == nil || c.req.Target.PID != 100 {
		t.Fatalf("confirmation %+v, want End on A", c)
	}
	if !seen || !visible() {
		t.Fatalf("A in view before the confirmation %v, with it %v", seen, visible())
	}
	if i := slices.IndexFunc(s.proc.rows, func(c []cell) bool { return c[len(s.proc.cols)].key == idOf(a) }); i < 40 {
		t.Fatalf("A at row %d: the test needs it out of view first", i)
	}
	if s.proc.ranged || s.pinT != pin || s.lview != lvProcs {
		t.Fatalf("ranged %v pin %d (want %d) view %d", s.proc.ranged, s.pinT, pin, s.lview)
	}
}

// "Copy command line" copies the masked line the details row fetched, only for that row's process, and never a
// revealed one.
func TestCopyCommandLineOnlyForOwnRow(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	menuOn(t, u, s, r, idOf(a))
	if why := itemOf(t, u, "Copy command line").Disabled; why == "" {
		t.Fatal("enabled with no line fetched")
	}
	d := &s.proc.det
	d.line, d.masked = maskedLine, true // as a fetch for A left it
	drawRouted(u, r)
	if why := itemOf(t, u, "Copy command line").Disabled; why != "" {
		t.Fatalf("A's own line: %q, want enabled", why)
	}
	takePrivate()
	pickItem(t, u, r, "Copy command line")
	drawRouted(u, r) // the pick came after the page: its copy is made in the next frame
	for i := 0; i < 200 && u.cp.res != nil; i++ {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if got, ok := takePrivate(); !ok || got != maskedLine {
		t.Fatalf("copied %q (%v), want the masked line", got, ok)
	}

	menuOn(t, u, s, r, idOf(a))
	cl := itemOf(t, u, "Copy command line") // enabled now; kept to pick after a reveal
	d.line, d.revealed = revealedLine, true
	drawRouted(u, r)
	if why := itemOf(t, u, "Copy command line").Disabled; why == "" {
		t.Fatal("enabled on a revealed line")
	}
	u.mn.close()
	cl.Do()
	drawRouted(u, r)
	for i := 0; i < 50 && u.cp.res != nil; i++ {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if got, ok := takePrivate(); ok {
		t.Fatalf("a pick made before the reveal copied %q", got)
	}

	menuOn(t, u, s, r, idOf(b)) // B's menu: A's line is not B's
	if why := itemOf(t, u, "Copy command line").Disabled; why == "" {
		t.Fatal("B's menu offers A's command line")
	}
}

// The real table by keyboard: a click focuses it, Down selects the next row, Shift+F10 opens that row's menu, whose
// keys then move the menu and not the selection; Enter on "Copy name" copies B's name.
func TestRowMenuKeyboard(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	at := menuOn(t, u, s, r, idOf(a))
	u.mn.close()
	drawRouted(u, r)
	clickAt(r, at)
	drawRouted(u, r)
	if s.proc.sel != idOf(a) || !r.Source().Focused(&s.proc.tbl.focus) {
		t.Fatalf("click: sel %v focused %v, want A and the table", s.proc.sel, r.Source().Focused(&s.proc.tbl.focus))
	}
	pressKey(r, key.NameDownArrow, 0)
	drawRouted(u, r)
	if s.proc.sel != idOf(b) {
		t.Fatalf("Down: sel %v, want B", s.proc.sel)
	}
	pressKey(r, key.NameF10, key.ModShift)
	drawRouted(u, r)
	drawRouted(u, r)
	bi := slices.IndexFunc(s.proc.views, func(v procRowView) bool { return v.ID == idOf(b) })
	if !u.mn.open || s.proc.pm.id != idOf(b) || bi < 0 || u.mn.header != rowMenuHeader(s.proc.views[bi]) {
		t.Fatalf("Shift+F10: open %v on %v header %q, want B's menu", u.mn.open, s.proc.pm.id, u.mn.header)
	}
	i := slices.IndexFunc(u.mn.levels[0].items, func(it menuItem) bool { return it.Label == "Copy name" })
	for range i + 1 {
		pressKey(r, key.NameDownArrow, 0)
		drawRouted(u, r)
	}
	if hi := u.mn.levels[0].hi; hi != i || s.proc.sel != idOf(b) {
		t.Fatalf("Down in the menu: highlight %d (want %d), sel %v (want B)", hi, i, s.proc.sel)
	}
	takePrivate()
	pressKey(r, key.NameReturn, 0)
	drawRouted(u, r)
	for j := 0; j < 200 && u.cp.res != nil; j++ {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if got, ok := takePrivate(); !ok || got != friendlyName(b, s.proc.svcNow) {
		t.Fatalf("Enter on Copy name: copied %q (%v), want B's name", got, ok)
	}
	drawRouted(u, r)
	if u.mn.open || !r.Source().Focused(&s.proc.tbl.focus) {
		t.Fatalf("after the pick: menu open %v, table focused %v", u.mn.open, r.Source().Focused(&s.proc.tbl.focus))
	}
}

// The AI copy's hover preview: nothing before 600 ms of highlight, then the text's start, built once.
func TestRowMenuAIPreview(t *testing.T) {
	f, a, _ := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a})
	menuOn(t, u, s, r, idOf(a))
	lv := u.mn.levels[0]
	lv.hi = slices.IndexFunc(lv.items, func(it menuItem) bool { return it.Label == "Copy details for your AI" })
	drawRouted(u, r)
	if u.mn.preview != "" {
		t.Fatal("a preview before 600 ms")
	}
	u.mn.hiAt = u.mn.hiAt.Add(-menuPreviewDelay)
	drawRouted(u, r)
	want := rowAIText(s.proc.pm.row, tabLocal)
	if len([]rune(want)) > menuPreviewRunes {
		want = string([]rune(want)[:menuPreviewRunes]) + "…"
	}
	if u.mn.preview != want {
		t.Fatalf("preview %q, want %q", u.mn.preview, want)
	}
}

// spanFrom is where the span tests' frames start.
const spanFrom = 1_000_020

// spanFrames is 600 one-second frames from spanFrom, each holding rows' processes.
func spanFrames(rows ...procRow) ServerView {
	var ps []serverProc
	for _, r := range rows {
		ps = append(ps, serverProc{PID: r.PID, Start: r.Start, Comm: r.Comm, Group: r.Group, CPU: 50})
	}
	var fs []serverFrame
	for i := range 600 {
		fs = append(fs, rowFrame(spanFrom+int64(i), ps...))
	}
	return ServerView{Frames: fs, FrameCount: len(fs), LastSeq: 1}
}

// rangedUI is this computer's Processes view with now as its [Now] list and the frames' 600 s selected, so the table
// shows span's processes in [This range].
func rangedUI(t *testing.T, f *fakeOps, now, span []procRow) (*ui, *srvTab, *input.Router) {
	t.Helper()
	u, s, r := rowsUIWith(t, spanFrames(span...), f, now)
	s.selA, s.selB = spanFrom, spanFrom+600
	drawRouted(u, r)
	drawRouted(u, r)
	if !s.proc.ranged || s.proc.rMerged || len(s.proc.views) == 0 {
		t.Fatalf("ranged %v merged %v views %+v, want the span's rows", s.proc.ranged, s.proc.rMerged, s.proc.views)
	}
	return u, s, r
}

// mergedRows puts s's Processes view in [This range] over 6 h, whose rows are the Top lists merged by name (Count 0):
// a.exe in g and b.exe in h.
func mergedRows(t *testing.T, u *ui, s *srvTab, r *input.Router) {
	t.Helper()
	s.selA, s.selB = spanFrom, spanFrom+6*3600
	drawRouted(u, r)
	p := &s.proc
	p.rRows, p.rMerged, _ = spanList(spanFallbackData(spanFrom), nil, nil, spanFrom, spanFrom+6*3600)
	p.listVer++
	drawRouted(u, r)
	drawRouted(u, r)
	if len(p.views) != 2 || p.views[0].Count != 0 || p.views[1].Count != 0 {
		t.Fatalf("views %+v, want two rows merged by name", p.views)
	}
}

// viewOf is s's shown row whose Tech is tech.
func viewOf(t *testing.T, s *srvTab, tech string) procRowView {
	t.Helper()
	i := slices.IndexFunc(s.proc.views, func(v procRowView) bool { return v.Tech == tech })
	if i < 0 {
		t.Fatalf("no row %q in %+v", tech, s.proc.views)
	}
	return s.proc.views[i]
}

// nameMenuOn right-clicks down the left of the window until a menu headed header opens, and returns where.
func nameMenuOn(t *testing.T, u *ui, r *input.Router, header string) image.Point {
	t.Helper()
	for y := 0; y < 1048; y += 9 {
		at := image.Pt(30, y)
		rightClickAt(r, at)
		drawRouted(u, r)
		drawRouted(u, r)
		if u.mn.open && u.mn.header == header {
			return at
		}
		u.mn.close()
		drawRouted(u, r)
	}
	t.Fatalf("no right-click opened a menu headed %q", header)
	return image.Point{}
}

// Rows merged by name from Top have no process identity, but each has its own key: a right-click, or Shift+F10 on the
// row the keyboard selected, opens that row's menu, headed by its name.
func TestCountZeroRowsDistinctMenus(t *testing.T) {
	f, a, _ := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a})
	mergedRows(t, u, s, r)
	p := &s.proc
	if n := len(p.cols); p.rows[0][n].key == p.rows[1][n].key {
		t.Fatalf("both rows keyed %v", p.rows[0][n].key)
	}
	bv, av := viewOf(t, s, "b.exe"), viewOf(t, s, "a.exe")
	at := nameMenuOn(t, u, r, rowMenuHeader(bv))
	if p.pm.open != nil {
		t.Fatal("a name menu registered as a row menu: the per-frame rebuild would make it a process's")
	}
	u.mn.close()
	drawRouted(u, r)
	clickAt(r, at)
	drawRouted(u, r)
	pressKey(r, key.NameF10, key.ModShift)
	drawRouted(u, r)
	drawRouted(u, r)
	if !u.mn.open || u.mn.header != rowMenuHeader(bv) {
		t.Fatalf("Shift+F10 on b.exe: open %v header %q", u.mn.open, u.mn.header)
	}
	u.mn.close()
	drawRouted(u, r)
	k := key.NameUpArrow // to a.exe, the other row
	if p.views[0].Tech == "b.exe" {
		k = key.NameDownArrow
	}
	pressKey(r, k, 0)
	drawRouted(u, r)
	pressKey(r, key.NameF10, key.ModShift)
	drawRouted(u, r)
	drawRouted(u, r)
	if !u.mn.open || u.mn.header != rowMenuHeader(av) {
		t.Fatalf("Shift+F10 after %s: open %v header %q, want a.exe's", k, u.mn.open, u.mn.header)
	}
}

// A name-only menu never reaches an action: it offers no details, command line, file location, priority or end, and
// running every item it has sets no pick, opens no confirmation and no dialog but the search's own.
func TestNameMenuNoActions(t *testing.T) {
	var opened []string
	stubShell(t, &opened)
	f, a, _ := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a})
	mergedRows(t, u, s, r)
	p := &s.proc
	v := viewOf(t, s, "b.exe")
	nameMenuOn(t, u, r, rowMenuHeader(v))
	items := u.mn.levels[0].items
	if got, want := labelsOf(items), []string{"Highlight in charts", showProcs, "Copy name", "Search the web for this program", "Add to protected programs"}; !slices.Equal(got, want) {
		t.Fatalf("items %q, want %q", got, want)
	}
	u.mn.close()
	drawRouted(u, r)
	for _, it := range items {
		if it.Disabled != "" || len(it.Sub) > 0 {
			t.Errorf("%q: disabled %q, %d subitems", it.Label, it.Disabled, len(it.Sub))
		}
		takePrivate()
		it.Do()
		for range 3 {
			drawRouted(u, r)
		}
		for i := 0; i < 200 && u.cp.res != nil; i++ {
			time.Sleep(5 * time.Millisecond)
			drawRouted(u, r)
		}
		if p.act.want != (actWant{}) || p.act.conf != nil {
			t.Fatalf("%q: pick %+v, confirmation %v", it.Label, p.act.want, p.act.conf)
		}
		if m := u.mdl; m != nil && m.open && m != &u.sh.mdl {
			t.Fatalf("%q opened a dialog", it.Label)
		}
		switch it.Label {
		case "Highlight in charts":
			if s.sticky != "h/b.exe" || s.stickyKind != focusProc {
				t.Errorf("sticky %q kind %d", s.sticky, s.stickyKind)
			}
		case showProcs:
			if s.lview != lvProcs || p.ranged || p.filter.Text() != "b.exe" || p.sel != (procID{}) {
				t.Errorf("view %d ranged %v filter %q sel %v; want [Now] filtered by b.exe, nothing selected", s.lview, p.ranged, p.filter.Text(), p.sel)
			}
		case "Copy name":
			if got, ok := takePrivate(); !ok || got != v.Friendly {
				t.Errorf("copied %q (%v), want %q privately", got, ok, v.Friendly)
			}
		case "Search the web for this program":
			if u.mdl != &u.sh.mdl || !u.mdl.open || u.sh.url == "" {
				t.Errorf("search: its modal %v, url %q", u.mdl == &u.sh.mdl, u.sh.url)
			}
		}
	}
	if len(opened) != 0 {
		t.Errorf("opened %v without the search's approval", opened)
	}
}

// Rows merged by name that grouping merges again lose the field their members differ in: Highlight (its series needs
// both) and Search are greyed as for any merged row; Show its processes filters by the group, without " ×2".
func TestGroupedNameMenu(t *testing.T) {
	f, a, _ := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a})
	s.selA, s.selB = spanFrom, spanFrom+6*3600
	drawRouted(u, r)
	p := &s.proc
	p.rRows, p.rMerged = []procRow{{Comm: "a.exe", Group: "g", CPU: 2}, {Comm: "b.exe", Group: "g", CPU: 1}}, true
	p.listVer++
	u.settings.Proc.Group = "group"
	drawRouted(u, r)
	drawRouted(u, r)
	if len(p.views) != 1 || p.views[0].Count != 0 || p.views[0].Tech != "" || p.views[0].Group != "g ×2" {
		t.Fatalf("views %+v, want one row merged by group, its name blank", p.views)
	}
	nameMenuOn(t, u, r, rowMenuHeader(p.views[0]))
	for _, l := range []string{"Highlight in charts", "Search the web for this program"} {
		if why := itemOf(t, u, l).Disabled; why != mergedText {
			t.Errorf("%s: %q, want %q", l, why, mergedText)
		}
	}
	goTo, copyName, want := itemOf(t, u, showProcs), itemOf(t, u, "Copy name"), p.views[0].Friendly
	u.mn.close()
	takePrivate()
	copyName.Do() // the merged name still copies (Add is the item greyed for it)
	for range 3 {
		drawRouted(u, r)
	}
	for i := 0; i < 200 && u.cp.res != nil; i++ {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if got, ok := takePrivate(); !ok || got != want {
		t.Errorf("Copy name: %q (%v), want %q", got, ok, want)
	}
	goTo.Do()
	if p.filter.Text() != "g" || p.act.want != (actWant{}) {
		t.Errorf("Show its processes: filter %q want %+v", p.filter.Text(), p.act.want)
	}
}

// A [This range] row of one process whose process runs now offers what a [Now] row does: Show details,
// Copy command line and the actions, checked on the live process. End opens the same dialog, in place (the table stays
// ranged), naming the live process with the row's PID and start.
func TestRangedRowMenu(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rangedUI(t, f, []procRow{a, b}, []procRow{a})
	p := &s.proc
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	got := labelsOf(u.mn.levels[0].items)
	for _, l := range []string{"Show details", "Copy command line", "End process…"} {
		if !slices.Contains(got, l) {
			t.Errorf("ranged menu lacks %q: %q", l, got)
		}
	}
	if slices.Contains(got, "Go to process") || slices.Contains(got, showProcs) {
		t.Errorf("a one-process range row offers a jump: %q", got)
	}
	for _, path := range [][]string{{"Show details"}, {"End process…"}, {"End process tree…"}, {"Priority"}, {"Priority", "CPU", "High"}} {
		if why := itemOf(t, u, path...).Disabled; why != "" {
			t.Errorf("%q: %q, want enabled", path, why)
		}
	}
	if l := itemOf(t, u, "Priority", "CPU").Label; l == "CPU" {
		t.Errorf("Priority › %q: no current value from the live checks", l)
	}
	pickItem(t, u, r, "End process…")
	c := confirmIn(u, r, 300)
	if !p.ranged || p.sel != idOf(a) {
		t.Fatalf("after the pick: ranged %v sel %v; want the range view, its row selected", p.ranged, p.sel)
	}
	target := "Target: " + targetText(rowTarget(a, friendlyName(a, p.svcNow)), u.clock(true))
	if c == nil || c.req.Kind != "end" || c.req.Target.PID != a.PID || c.req.Target.Start != a.Start || !slices.Contains(c.lines, target) || !p.act.dlg.open {
		t.Fatalf("confirmation %+v dialog %v, want End on the live A (%q) in its dialog; toast %q", c, p.act.dlg.open, target, u.tst.text)
	}
	if f.called("terminate 100") {
		t.Fatalf("ended before Confirm: %v", f.calls)
	}
}

// A ranged row whose process [Now] refuses (Windows-critical) shows the refusal on End; End's pick toasts it and
// opens nothing.
func TestRangedPickRefused(t *testing.T) {
	f := newFake()
	f.procs[100].name = "csrss.exe"
	a := fakeRow(f, 100)
	u, s, r := rangedUI(t, f, []procRow{a}, []procRow{a})
	p := &s.proc
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	end := itemOf(t, u, "End process…")
	if p.act.prep == nil || p.act.prep.refusal("end") == "" || end.Disabled != p.act.prep.refusal("end") {
		t.Fatalf("End %q, want the critical refusal", end.Disabled)
	}
	u.mn.close()
	end.Do()
	for i := 0; i < 300 && u.tst.text == ""; i++ {
		time.Sleep(2 * time.Millisecond)
		drawRouted(u, r)
	}
	if u.tst.text != p.act.prep.refusal("end") || p.act.conf != nil || p.act.dlg.open {
		t.Fatalf("toast %q, confirmation %v; want the critical refusal and nothing opened", u.tst.text, p.act.conf)
	}
}

// A ranged row's process is refused unless the newest list has its PID with its start: a reused PID (same PID, another
// start) greys the items "process changed", a PID gone "not running now", and their picks, made anyway, toast that
// reason and set no pick, no confirmation and no dialog. Nothing ever targets the PID alone.
func TestRangedRecycledPID(t *testing.T) {
	for _, c := range []struct {
		name string
		now  func(a, b procRow) []procRow
		why  string
	}{
		{"reused", func(a, b procRow) []procRow { a.Start++; return []procRow{a, b} }, "process changed"},
		{"gone", func(_, b procRow) []procRow { return []procRow{b} }, "not running now"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, a, b := twoProcs()
			now := c.now(a, b)
			u, s, r := rangedUI(t, f, now, []procRow{a})
			p := &s.proc
			menuOn(t, u, s, r, idOf(a))
			for i := 0; i < 50; i++ {
				drawRouted(u, r)
			}
			items := map[string]menuItem{}
			for _, path := range [][]string{{"Show details"}, {"End process…"}, {"End process tree…"}, {"Priority"}, {"Priority", "CPU", "High"}} {
				it := itemOf(t, u, path...)
				if it.Disabled != c.why {
					t.Errorf("%q: %q, want %q", path, it.Disabled, c.why)
				}
				items[strings.Join(path, "/")] = it
			}
			u.mn.close()
			for k, it := range items {
				if it.Do == nil || k == "Priority" {
					continue
				}
				u.tst.text = ""
				it.Do()
				for range 4 {
					drawRouted(u, r)
				}
				if p.act.want != (actWant{}) || p.act.conf != nil || p.act.dlg.open || f.called("terminate 100") {
					t.Fatalf("%s: pick %+v confirmation %v dialog %v calls %v", k, p.act.want, p.act.conf, p.act.dlg.open, f.calls)
				}
				if k != "Show details" && !strings.HasSuffix(u.tst.text, c.why+"; nothing done") {
					t.Errorf("%s: toast %q, want the reason", k, u.tst.text)
				}
			}
			if want := "Actions: none, " + c.why + "."; !actHas(s, want) {
				t.Errorf("details row %q, want %q", p.act.shown, want)
			}
		})
	}
}

// A merged row (grouping) in [This range] is no one process: its actions are greyed with the reason.
func TestMergedRowActionsGreyed(t *testing.T) {
	f, a, _ := twoProcs()
	f.procs[102] = &fakeProc{start: 1200, ppid: 1, name: "exampleapp.exe"}
	a2 := fakeRow(f, 102)
	u, s, r := rangedUI(t, f, []procRow{a, a2}, []procRow{a, a2})
	u.settings.Proc.Group = "name"
	drawRouted(u, r)
	menuOn(t, u, s, r, procID{})
	if s.proc.pm.row.Count != 2 {
		t.Fatalf("menu on %+v, want the merged row", s.proc.pm.row)
	}
	for _, path := range [][]string{{"End process…"}, {"End process tree…"}, {"Priority"}, {"Priority", "CPU", "High"}} {
		if why := itemOf(t, u, path...).Disabled; why != mergedAct {
			t.Errorf("%q: %q, want %q", path, why, mergedAct)
		}
	}
	goTo := itemOf(t, u, showProcs) // no one process: [Now] filtered by the name, without " ×2"
	if slices.Contains(labelsOf(u.mn.levels[0].items), "Show details") {
		t.Errorf("merged range row offers Show details: %q", labelsOf(u.mn.levels[0].items))
	}
	u.mn.close()
	goTo.Do()
	if s.proc.ranged || s.proc.filter.Text() != a.Comm || s.proc.sel != (procID{}) {
		t.Errorf("Show its processes: ranged %v filter %q sel %v, want [Now], %q and nothing selected", s.proc.ranged, s.proc.filter.Text(), s.proc.sel, a.Comm)
	}
}

// The open menu keeps the items it opened with while the table flips between [Now] and [This range], an open
// submenu included; a menu opened in one view greys its details and actions once the table shows the other.
func TestMenuStableAcrossRangeFlip(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUIWith(t, spanFrames(a), f, []procRow{a, b})
	names := func(items []menuItem) []string { // the items, without a priority's current value ("CPU: Normal")
		var out []string
		for _, l := range labelsOf(items) {
			l, _, _ = strings.Cut(l, ":")
			out = append(out, l)
		}
		return out
	}
	open := func() (root, sub []string) {
		t.Helper()
		menuOn(t, u, s, r, idOf(a))
		ready(t, u, r)
		u.mn.activate(0, slices.IndexFunc(u.mn.levels[0].items, func(it menuItem) bool { return it.Label == "Priority" }), 0)
		drawRouted(u, r)
		if len(u.mn.levels) != 2 {
			t.Fatal("the Priority submenu did not open")
		}
		return names(u.mn.levels[0].items), names(u.mn.levels[1].items)
	}
	same := func(what string, root, sub []string) {
		t.Helper()
		if !u.mn.open || len(u.mn.levels) != 2 || !slices.Equal(names(u.mn.levels[0].items), root) || !slices.Equal(names(u.mn.levels[1].items), sub) {
			t.Fatalf("%s: open %v levels %d, items %q › %q, want %q › %q", what, u.mn.open, len(u.mn.levels),
				names(u.mn.levels[0].items), names(u.mn.levels[1].items), root, sub)
		}
	}

	root, sub := open() // [Now]
	s.selA, s.selB = spanFrom, spanFrom+600
	drawRouted(u, r)
	drawRouted(u, r)
	if !s.proc.ranged {
		t.Fatal("the selection did not switch to [This range]")
	}
	same("[Now] → [This range]", root, sub)
	for _, path := range [][]string{{"Show details"}, {"End process…"}, {"End process tree…"}, {"Priority", "CPU", "High"}} {
		if why := itemOf(t, u, path...).Disabled; why != viewChanged {
			t.Errorf("%q after the flip: %q, want %q", path, why, viewChanged)
		}
	}
	u.mn.close()
	drawRouted(u, r)

	root, sub = open() // [This range]
	if !slices.Contains(root, "Show details") {
		t.Fatalf("ranged menu %q lacks Show details", root)
	}
	s.selA, s.selB = 0, 0
	drawRouted(u, r)
	drawRouted(u, r)
	if s.proc.ranged {
		t.Fatal("clearing the selection did not return to [Now]")
	}
	same("[This range] → [Now]", root, sub)
	if why := itemOf(t, u, "End process…").Disabled; why != viewChanged {
		t.Errorf("End after the flip: %q, want %q", why, viewChanged)
	}
}

// The server's rows get no actions, no command line and no file location: they are not this computer's processes. A
// ranged row of one process offers Show details; a row merged by name offers Show its processes.
func TestServerRowMenu(t *testing.T) {
	stubKeys(t)
	u, s := remoteViewUI(t, spanFrames(procRow{PID: 9, Start: 1, Comm: "a.exe", Group: "g"}), lvProcs)
	t.Cleanup(s.proc.stopPoll)
	r := new(input.Router)
	for i := 0; i < 200 && len(s.proc.views) == 0; i++ {
		drawRouted(u, r)
		time.Sleep(10 * time.Millisecond)
	}
	none := func(what string) {
		t.Helper()
		got := labelsOf(u.mn.levels[0].items)
		for _, l := range []string{"Priority", "End process…", "End process tree…", "Copy command line", "Open file location"} {
			if slices.Contains(got, l) {
				t.Errorf("%s: the server menu offers %q: %q", what, l, got)
			}
		}
	}
	menuOn(t, u, s, r, procID{})
	none("[Now]")
	if got := labelsOf(u.mn.levels[0].items); !slices.Contains(got, "Copy details for your AI") {
		t.Errorf("server row menu %q lacks the AI copy", got)
	}
	u.mn.close()

	s.selA, s.selB = spanFrom, spanFrom+600
	drawRouted(u, r)
	drawRouted(u, r)
	menuOn(t, u, s, r, procID{9, 1})
	none("ranged")
	if got := labelsOf(u.mn.levels[0].items); slices.Contains(got, "Go to process") || !slices.Contains(got, "Show details") {
		t.Errorf("ranged the server menu %q, want Show details and no Go to process", got)
	}
	u.mn.close()

	mergedRows(t, u, s, r)
	nameMenuOn(t, u, r, rowMenuHeader(viewOf(t, s, "b.exe")))
	none("merged by name")
	if got := labelsOf(u.mn.levels[0].items); !slices.Contains(got, showProcs) {
		t.Errorf("merged the server menu %q lacks %s", got, showProcs)
	}
}

// An open row menu, a highlighted AI copy past its preview, and a go waiting for a list add no frames.
func TestRowMenuIdle(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	idle := func(what string) {
		t.Helper()
		drawRouted(u, r)
		drawRouted(u, r)
		r.WakeupTime() // the router keeps a wakeup until it is read: the settling frames' are not idle
		for range 3 {
			drawRouted(u, r)
			if at, ok := r.WakeupTime(); ok {
				t.Fatalf("%s: a wakeup at %v", what, at)
			}
		}
	}
	idle("closed")
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	idle("open")
	lv := u.mn.levels[0]
	lv.hi = slices.IndexFunc(lv.items, func(it menuItem) bool { return it.Label == "Copy details for your AI" })
	drawRouted(u, r)
	if at, ok := r.WakeupTime(); !ok || at.Sub(u.mn.hiAt) != menuPreviewDelay {
		t.Fatalf("waiting for the preview: wakeup %v (%v), want one at the delay's end", at, ok)
	}
	u.mn.hiAt = u.mn.hiAt.Add(-menuPreviewDelay)
	idle("preview shown")
	u.mn.close()
	s.lview = lvCPU // the poll stops: the go waits for a fresh list
	drawRouted(u, r)
	u.goToProcess(u.hosts[1], idOf(a), func() { t.Error("then ran on a list from before the view was shown") })
	blockPoll(t, s)
	idle("go waiting for a list")
}

// A priority pick opens today's confirmation for that kind and value on the menu's process; Highlight in charts
// makes the process the charts' sticky focus.
func TestPriorityPickAndHighlight(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	low := itemOf(t, u, "Priority", "CPU", "Below normal")
	if low.Disabled != "" {
		t.Fatalf("Below normal: %q, want enabled", low.Disabled)
	}
	u.mn.close()
	low.Do()
	c := confirmIn(u, r, 5)
	if c == nil || c.req.Kind != "cpu" || c.req.Value != 1 || c.req.Target.PID != 100 {
		t.Fatalf("confirmation %+v, want CPU priority Below normal on A", c)
	}
	s.proc.act.conf = nil
	menuOn(t, u, s, r, idOf(a))
	itemOf(t, u, "Highlight in charts").Do()
	if s.sticky != a.Group+"/"+a.Comm || s.stickyKind != focusProc {
		t.Fatalf("sticky %q kind %d, want %q as a process", s.sticky, s.stickyKind, a.Group+"/"+a.Comm)
	}
}

// A priority picked from the row menu confirms in the action dialog, whose guard ignores the second click of the
// double-click that picked it: a click on Set priority counts only when its press came 300 ms or more after the
// dialog appeared.
func TestMenuDoubleClickNoConfirm(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	low := itemOf(t, u, "Priority", "CPU", "Below normal")
	u.mn.close()
	low.Do()
	m := &s.proc.act.dlg
	for i := 0; i < 8 && !m.open; i++ {
		drawRouted(u, r)
	}
	if c := s.proc.act.conf; !m.open || c == nil || c.req.Target.PID != 100 || c.req.Kind != "cpu" {
		t.Fatalf("dialog open %v, confirmation %+v; want CPU priority on A", m.open, c)
	}
	at := dialogBtnAt(t, u, r, m, prioBtn)
	m.openedAt = time.Now() // the dialog has just appeared
	clickAt(r, at)
	drawRouted(u, r)
	if !m.open || s.proc.act.running() || f.called("setCPU") {
		t.Fatalf("an early click answered: open %v, calls %v", m.open, f.calls)
	}
	m.openedAt = time.Now().Add(-time.Second)
	clickAt(r, at)
	drawRouted(u, r)
	for i := 0; i < 300 && (!f.called("setCPU") || s.proc.act.running()); i++ {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if m.open || !f.called("setCPU") {
		t.Fatalf("a late click on Set priority: open %v, calls %v", m.open, f.calls)
	}
}

// dialogBtnAt finds where a press reaches the open dialog m's button label, in the real window.
func dialogBtnAt(t *testing.T, u *ui, r *input.Router, m *modal, label string) image.Point {
	t.Helper()
	fi := slices.Index(m.labels, label)
	for y := 1047; y >= 0 && fi >= 0; y -= 3 {
		for x := 1150; x >= 1050; x -= 25 { // the buttons sit at the right of the 420 dp panel centred on 1920
			n := len(m.btns[fi].History())
			p := f32.Pt(float32(x), float32(y))
			r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p})
			drawRouted(u, r)
			found := len(m.btns[fi].History()) > n
			r.Queue(pointer.Event{Kind: pointer.Cancel})
			drawRouted(u, r)
			if found {
				return image.Pt(x, y)
			}
		}
	}
	t.Fatalf("no press found %q in %q", label, m.labels)
	return image.Point{}
}

// A pick waits for the checks made on the newest list: a list newer than the checks opens nothing until they are in.
func TestMenuPickWaitsForFreshChecks(t *testing.T) {
	f := newFake()
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	s.proc.cur = []procRow{row}
	actReady(t, u, row)
	p := &s.proc
	p.listAt = p.listAt.Add(time.Second) // a new list: the checks are for the last one
	p.act.want = actWant{id: idOf(row), k: "end"}
	drawAct(u, row)
	if p.act.conf != nil {
		t.Fatal("the pick opened on checks from the previous list")
	}
	for i := 0; i < 300 && p.act.conf == nil; i++ {
		time.Sleep(5 * time.Millisecond)
		drawAct(u, row)
	}
	if p.act.conf == nil || p.act.prepAt != p.listAt || p.act.prepRes != nil {
		t.Fatalf("confirmation %v, checks for %v (list %v), in flight %v", p.act.conf, p.act.prepAt, p.listAt, p.act.prepRes != nil)
	}
}

// A pending go's own checks: it lapses after goLapse with a toast, a row merged meanwhile is refused, a lost scroll is
// asked again, and a process that left the list runs nothing though its exiting row is still drawn.
func TestGoToProcessPendingBranches(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	h := u.hosts[1]
	ran := 0
	then := func() { ran++ }

	s.lview = lvCPU // not polling: the go waits for a fresh list
	drawRouted(u, r)
	u.goToProcess(h, idOf(a), then)
	blockPoll(t, s)
	drawRouted(u, r)
	s.proc.pm.goAt = s.proc.pm.goAt.Add(-goLapse - time.Second)
	drawRouted(u, r)
	if ran != 0 || s.proc.pm.goThen != nil || u.tst.text != "The process could not be shown; nothing done" {
		t.Fatalf("lapse: ran %d, pending %v, toast %q", ran, s.proc.pm.goThen != nil, u.tst.text)
	}

	f.locked(func() { f.procs[102] = &fakeProc{start: 1200, ppid: 1, name: "exampleapp.exe"} })
	a2 := fakeRow(f, 102)
	setList(s, []procRow{a, b, a2})
	drawRouted(u, r)
	u.goToProcess(h, idOf(a), then)
	u.settings.Proc.Group = "name"
	drawRouted(u, r)
	drawRouted(u, r)
	if ran != 0 || u.tst.text != mergedAct {
		t.Fatalf("merged meanwhile: ran %d, toast %q", ran, u.tst.text)
	}
	u.settings.Proc.Group = ""
	drawRouted(u, r)

	u.goToProcess(h, idOf(a), then)
	s.proc.tbl.want = nil // the table's scroll request lost: procMenuFrame asks again
	for range 4 {
		drawRouted(u, r)
	}
	if ran != 1 {
		t.Fatalf("re-asked scroll: then ran %d times, want 1", ran)
	}

	u.tst.text = ""
	u.goToProcess(h, idOf(a), then)
	setList(s, []procRow{b, a2}) // A exits; its row stays on screen as exiting for a few seconds
	for range 4 {
		drawRouted(u, r)
	}
	if !slices.ContainsFunc(s.proc.views, func(v procRowView) bool { return v.ID == idOf(a) }) {
		t.Fatal("the exiting row is not drawn: the test needs it")
	}
	if ran != 1 || u.tst.text != "process changed" {
		t.Fatalf("A left the list: then ran %d times (want 1 from before), toast %q", ran, u.tst.text)
	}
}

// pickOf is items' item whose label starts with label.
func pickOf(t *testing.T, items []menuItem, label string) menuItem {
	t.Helper()
	i := slices.IndexFunc(items, func(it menuItem) bool { return strings.HasPrefix(it.Label, label) })
	if i < 0 {
		t.Fatalf("no item %q in %q", label, labelsOf(items))
	}
	return items[i]
}

// This computer's menus add a process to the Protected programs by its friendly name without " +N", a merged row by its
// name without " ×N", a name-only row by its name; a process an entry matches offers to remove each such entry
// instead. A merged name that is no one program greys Add; the server's menus have neither.
func TestMenuAddRemoveProtected(t *testing.T) {
	f, a, _ := twoProcs()
	svcRow := procRow{PID: 300, Start: 3, Comm: "svchost.exe", User: testUser, Services: []string{"ExampleSvc", "OtherSvc"}}
	dupA := procRow{PID: 301, Start: 3, Comm: "dup.exe", User: testUser, Group: "dup"}
	dupB := procRow{PID: 302, Start: 3, Comm: "dup.exe", User: testUser, Group: "dup"}
	rows := []procRow{a, svcRow, dupA, dupB}
	u, s, r := rowsUI(t, f, rows)
	p, h := &s.proc, u.hosts[1]
	p.mu.Lock()
	p.svc = map[string]string{"ExampleSvc": "Example Service"}
	p.mu.Unlock()
	setList(s, rows)
	drawRouted(u, r)
	drawRouted(u, r)
	v := viewOf(t, s, "svchost.exe")
	if v.Friendly != "Example Service +1" {
		t.Fatalf("friendly %q", v.Friendly)
	}
	pickOf(t, u.rowMenu(h, v.ID, v, false), "Add to protected programs").Do()
	if !slices.Equal(u.settings.Protected, []string{"Example Service"}) || u.tst.text != "Added 'Example Service' to protected programs" {
		t.Fatalf("Add: protected %q, toast %q", u.settings.Protected, u.tst.text)
	}
	got := labelsOf(u.rowMenu(h, v.ID, v, false))
	if slices.Contains(got, "Add to protected programs") || !slices.Contains(got, "Remove 'Example Service' from protected programs") {
		t.Fatalf("after Add: %q", got)
	}
	u.settings.Protected = append(u.settings.Protected, "othersvc") // a service by its name: one Remove per entry
	items := u.rowMenu(h, v.ID, v, false)
	if !slices.Contains(labelsOf(items), "Remove 'othersvc' from protected programs") {
		t.Fatalf("two entries: %q", labelsOf(items))
	}
	pickOf(t, items, "Remove 'Example Service'").Do()
	if !slices.Equal(u.settings.Protected, []string{"othersvc"}) || u.tst.text != "Removed 'Example Service' from protected programs" {
		t.Fatalf("Remove: protected %q, toast %q", u.settings.Protected, u.tst.text)
	}

	u.settings.Protected = nil
	u.settings.Proc.Group = "name"
	drawRouted(u, r)
	drawRouted(u, r)
	m := viewOf(t, s, "dup.exe ×2")
	pickOf(t, u.rowMenu(h, m.ID, m, false), "Add to protected programs").Do()
	if !slices.Equal(u.settings.Protected, []string{"dup.exe"}) {
		t.Fatalf("merged Add: protected %q", u.settings.Protected)
	}
	if got := labelsOf(u.rowMenu(h, m.ID, m, false)); !slices.Contains(got, "Remove 'dup.exe' from protected programs") {
		t.Fatalf("merged after Add: %q", got)
	}

	u.settings.Protected = nil
	pickOf(t, u.nameMenu(h, procName{"", "b.exe", ""}), "Add to protected programs").Do()
	pickOf(t, u.nameMenu(h, procName{"g", "c.exe", "Cee App +2"}), "Add to protected programs").Do()
	if !slices.Equal(u.settings.Protected, []string{"b.exe", "Cee App"}) {
		t.Fatalf("name Add: protected %q", u.settings.Protected)
	}
	if why := pickOf(t, u.nameMenu(h, procName{"g ×2", "", "g ×2"}), "Add to protected programs").Disabled; why != mergedText {
		t.Errorf("merged name Add: %q, want %q", why, mergedText)
	}
	u.settings.Protected = nil
	pickOf(t, u.nameMenu(h, procName{"", "a.exe ×2", "a.exe ×2"}), "Add to protected programs").Do() // merged by name: one program
	if !slices.Equal(u.settings.Protected, []string{"a.exe"}) {
		t.Errorf("merged-by-name Add: protected %q", u.settings.Protected)
	}
	for _, it := range u.nameMenu(u.hosts[0], procName{"", "b.exe", ""}) {
		if strings.Contains(it.Label, "protected") {
			t.Errorf("server name menu: %q", it.Label)
		}
	}
}

// A Top entry with no group is one program: its name menu greys nothing. Grouping's " ×N" is what marks a merge.
func TestNameMenuTopEntryNoGroup(t *testing.T) {
	f, a, _ := twoProcs()
	u, _, _ := rowsUI(t, f, []procRow{a})
	for _, it := range u.nameMenu(u.hosts[1], procName{"", "a.exe", "A"}) {
		if it.Disabled != "" {
			t.Errorf("%q: %q", it.Label, it.Disabled)
		}
	}
	if why := pickOf(t, u.nameMenu(u.hosts[1], procName{"", "a.exe ×2", "a.exe ×2"}), "Highlight in charts").Disabled; why != mergedText {
		t.Errorf("merged by name: %q", why)
	}
	s := u.hosts[1].tab
	for range 2 { // Highlight sets, as the row menu's does: a second pick keeps it
		pickOf(t, u.nameMenu(u.hosts[1], procName{"", "a.exe", "A"}), "Highlight in charts").Do()
		if s.sticky != "/a.exe" || s.stickyKind != focusProc {
			t.Fatalf("Highlight: sticky %q kind %d", s.sticky, s.stickyKind)
		}
	}
}

// A filter that hides the selected row merged by name drops that selection, as it does a process's.
func TestFilterClearsHiddenNameRow(t *testing.T) {
	f, a, _ := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a})
	mergedRows(t, u, s, r)
	p := &s.proc
	v := viewOf(t, s, "b.exe")
	p.selName = procName{v.Group, v.Tech, v.Friendly}
	p.filter.SetText("a.exe")
	drawRouted(u, r)
	drawRouted(u, r)
	if p.selName != (procName{}) {
		t.Fatalf("hidden name row still selected: %+v", p.selName)
	}
}

// A merged row whose members differ in name shows a label ("unattributed ×2"), no program's name: an entry named like
// the label without " ×2" matches no process (the state says so), so the menu offers no Remove for it either.
func TestMergedLabelMatchesNoEntry(t *testing.T) {
	f, a, _ := twoProcs()
	ua := procRow{PID: 401, Start: 4, Comm: "one.exe", User: testUser, Group: "unattributed"}
	ub := procRow{PID: 402, Start: 4, Comm: "two.exe", User: testUser, Group: "unattributed"}
	rows := []procRow{a, ua, ub}
	u, s, r := rowsUI(t, f, rows)
	u.settings.Protected = []string{"unattributed"}
	u.settings.Proc.Group = "group"
	drawRouted(u, r)
	drawRouted(u, r)
	i := slices.IndexFunc(s.proc.views, func(v procRowView) bool { return v.Group == "unattributed ×2" })
	if i < 0 {
		t.Fatalf("views %+v", s.proc.views)
	}
	m := s.proc.views[i]
	if m.Friendly != "unattributed ×2" {
		t.Fatalf("merged friendly %q", m.Friendly)
	}
	if st := protStates(u.settings.Protected, rows, map[string]string{}); st[0].text != "no running process matches" {
		t.Fatalf("state %+v", st)
	}
	if got := labelsOf(u.rowMenu(u.hosts[1], m.ID, m, false)); slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, "Remove") }) {
		t.Errorf("merged label matched an entry: %q", got)
	}
	if got := labelsOf(u.nameMenu(u.hosts[1], procName{m.Group, m.Tech, m.Friendly})); slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, "Remove") }) {
		t.Errorf("merged name label matched an entry: %q", got)
	}
}

// Priority › CPU › Above normal from the row menu closes the menu and opens the action dialog on that
// process, as a dropdown pick does.
func TestPriorityFromMenuIsModal(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	above := itemOf(t, u, "Priority", "CPU", "Above normal")
	u.mn.close()
	above.Do()
	m := &s.proc.act.dlg
	for i := 0; i < 8 && !m.open; i++ {
		drawRouted(u, r)
	}
	c := s.proc.act.conf
	if u.mn.open || !m.open || u.mdl != m || c == nil || c.req.Kind != "cpu" || c.req.Value != 3 || c.req.Target.PID != 100 {
		t.Fatalf("menu open %v, dialog open %v, confirmation %+v; want CPU Above normal on A", u.mn.open, m.open, c)
	}
	if !slices.Equal(m.labels, []string{"Cancel", prioBtn}) || !r.Source().Focused(&m.btns[0]) || !actHas(s, "CPU priority: Normal → Above normal") {
		t.Fatalf("buttons %q, Cancel focused %v, shown %q", m.labels, r.Source().Focused(&m.btns[0]), s.proc.act.shown)
	}
	if f.called("setCPU") {
		t.Fatal("the pick acted before the dialog was answered")
	}
}

// A priority picked on a row the filter then hides: Go to process clears the filter and selects and scrolls to the
// row first; the dialog opens only once that row is laid out in view.
func TestPriorityFromMenuOnHiddenRowRevealsFirst(t *testing.T) {
	f := newFake()
	var rows []procRow
	for i := range 80 {
		pid := 100 + i
		if pid != 100 {
			f.procs[pid] = &fakeProc{start: uint64(1000 + i), ppid: 1, name: fmt.Sprintf("filler%02d.exe", i)}
		}
		row := fakeRow(f, pid)
		row.CPU = float64(80 - i)
		rows = append(rows, row)
	}
	a := rows[0]
	u, s, r := rowsUI(t, f, rows)
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	above := itemOf(t, u, "Priority", "CPU", "Above normal")
	rows[0].CPU = 0 // A sorts last, and the filter hides it
	setList(s, rows)
	s.proc.filter.SetText("filler")
	drawRouted(u, r)
	if slices.ContainsFunc(s.proc.views, func(v procRowView) bool { return v.ID == idOf(a) }) {
		t.Fatal("the test needs A filtered out at the pick")
	}
	u.mn.close()
	above.Do()
	m := &s.proc.act.dlg
	if s.proc.filter.Text() != "" || s.proc.sel != idOf(a) || s.lview != lvProcs || m.open || s.proc.act.conf != nil {
		t.Fatalf("after the pick: filter %q sel %v view %d dialog open %v", s.proc.filter.Text(), s.proc.sel, s.lview, m.open)
	}
	seen := false
	for range 10 {
		if m.open {
			break
		}
		seen = seen || rowInView(s, idOf(a))
		drawRouted(u, r)
	}
	c := s.proc.act.conf
	if !m.open || c == nil || c.req.Kind != "cpu" || c.req.Target.PID != 100 {
		t.Fatalf("dialog open %v, confirmation %+v; want CPU on A", m.open, c)
	}
	if !seen || !rowInView(s, idOf(a)) || s.proc.sel != idOf(a) {
		t.Fatalf("A in view before the dialog %v, with it %v, sel %v", seen, rowInView(s, idOf(a)), s.proc.sel)
	}
}
