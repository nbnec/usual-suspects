package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"golang.org/x/sys/windows"
)

// answer answers the open End dialog with the button labelled label, as the modal does once its guards passed (they
// have their own tests here and in comp_overlay_test.go), then draws row's line.
func answer(t *testing.T, u *ui, row procRow, label string) {
	t.Helper()
	m := &u.sv.proc.act.dlg
	i := slices.Index(m.labels, label)
	if !m.open || i < 0 {
		t.Fatalf("no open End dialog with %q (open %v, buttons %q): %q", label, m.open, m.labels, u.sv.proc.act.shown)
	}
	m.finish(i)
	drawAct(u, row)
	drawAct(u, row)
}

// rowInView reports whether id's row is laid out wholly inside the process table's list.
func rowInView(s *srvTab, id procID) bool {
	p := &s.proc
	i := slices.IndexFunc(p.rows, func(c []cell) bool { return c[len(p.cols)].key == id })
	ps := p.tbl.list.Position
	last := ps.First + ps.Count - 1
	return i >= 0 && (i > ps.First || i == ps.First && ps.Offset <= 0) && (i < last || i == last && ps.OffsetLast >= 0)
}

// Focus opens on Cancel (no button drawn as the default); a held Enter from before the dialog, and Space before
// 300 ms, answer nothing; Tab twice then Space on Force end now ends the process.
func TestEndDialogFocusCancel(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	f := newFake()
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	stubKeys(t, key.NameReturn) // Enter is still down from whatever opened the dialog
	r := new(input.Router)
	a := &s.proc.act
	a.btn("end").Click()
	t0 := time.Now()
	drawActAt(u, r, row, t0)
	drawActAt(u, r, row, t0)
	m := &a.dlg
	if u.mdl != m || !m.open || !slices.Equal(m.labels, []string{"Cancel", askLabel, forceLabel}) || m.cancel != 0 || m.primary != -1 {
		t.Fatalf("dialog open %v buttons %q cancel %d primary %d", m.open, m.labels, m.cancel, m.primary)
	}
	if !r.Source().Focused(&m.btns[0]) {
		t.Fatal("focus did not open on Cancel")
	}
	if want := "End process — " + friendlyName(row, s.proc.svcNow) + " (PID 100)"; m.title != want {
		t.Fatalf("title %q, want %q", m.title, want)
	}
	r.Queue(key.Event{Name: key.NameSpace, State: key.Press})
	drawActAt(u, r, row, t0.Add(100*time.Millisecond))
	r.Queue(key.Event{Name: key.NameReturn, State: key.Press}) // the held key's auto-repeat
	drawActAt(u, r, row, t0.Add(400*time.Millisecond))
	if !m.open || a.conf == nil || f.called("terminate 100") {
		t.Fatalf("an early Space or a held Enter answered: open %v, calls %v", m.open, f.calls)
	}
	stubKeys(t)
	pressKey(r, key.NameTab, 0)
	drawActAt(u, r, row, t0.Add(440*time.Millisecond))
	pressKey(r, key.NameTab, 0)
	drawActAt(u, r, row, t0.Add(450*time.Millisecond))
	if !r.Source().Focused(&m.btns[2]) {
		t.Fatal("Tab did not move to Force end now")
	}
	r.Queue(key.Event{Name: key.NameSpace, State: key.Press})
	drawActAt(u, r, row, t0.Add(500*time.Millisecond))
	actSettle(t, u, row)
	if !f.called("terminate 100") || m.open {
		t.Fatalf("Space on Force end now: open %v, calls %v", m.open, f.calls)
	}
}

// A service's dialog: Cancel, Stop service (the default, drawn as primary) and Force end now, which ends the host
// process and says so; focus opens on Cancel; Esc stops nothing. A host End refuses has no Force.
func TestServiceDialogStopPrimaryFocusCancel(t *testing.T) {
	stubKeys(t)
	f := newFake()
	u, s := actUI(t, ServerView{}, f)
	el := &fakeElevate{}
	s.proc.act.elevate = el.run
	row := fakeRow(f, 100)
	row.Services = []string{"Example Svc", "Other Svc"} // a shared host: Force stops both
	actReady(t, u, row)
	r := new(input.Router)
	a := &s.proc.act
	a.btn("svcstop/Example Svc").Click()
	drawActAt(u, r, row, time.Now())
	drawActAt(u, r, row, time.Now())
	m := &a.dlg
	if !m.open || !slices.Equal(m.labels, []string{"Cancel", "Stop service", forceLabel}) || m.cancel != 0 || m.primary != 1 {
		t.Fatalf("dialog open %v buttons %q cancel %d primary %d", m.open, m.labels, m.cancel, m.primary)
	}
	if !r.Source().Focused(&m.btns[0]) {
		t.Fatal("focus did not open on Cancel")
	}
	for _, w := range []string{"This computer action: Stop service Example Svc", "Stops the service Example Svc", forceLabel + ": ends the process",
		forceLabel + ": also stops the other services in this process: Other Svc.", forceLabel + ": Runs as you; no administrator prompt."} {
		if !actHas(s, w) {
			t.Errorf("dialog lacks %q: %q", w, a.shown)
		}
	}
	if !strings.HasPrefix(m.title, "Stop service Example Svc — ") || !strings.HasSuffix(m.title, " (PID 100)") {
		t.Errorf("title %q does not name the target", m.title)
	}
	pressKey(r, key.NameEscape, 0)
	drawActAt(u, r, row, time.Now())
	if m.open || a.conf != nil || len(el.sent()) != 0 || f.called("terminate 100") || u.tst.text != "" { // Esc: no "list changed" toast
		t.Fatalf("Esc: open %v, confirmation %v, sent %+v, calls %v", m.open, a.conf != nil, el.sent(), f.calls)
	}

	f.locked(func() { f.procs[100].name = "csrss.exe" }) // End refused: the service still stops, nothing forces
	row.Comm = "csrss.exe"
	a.prep = nil
	actReady(t, u, row)
	a.btn("svcstop/Example Svc").Click()
	drawActAt(u, r, row, time.Now())
	if !m.open || !slices.Equal(m.labels, []string{"Cancel", "Stop service"}) || actHas(s, forceLabel) {
		t.Fatalf("End refused: buttons %q, shown %q", m.labels, a.shown)
	}
}

// Force end now in a service's dialog runs End on the host process, not the service stop.
func TestServiceDialogForceEndsHost(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	f := newFake()
	u, s := actUI(t, ServerView{}, f)
	el := &fakeElevate{}
	s.proc.act.elevate = el.run
	row := fakeRow(f, 100)
	row.Services = []string{"Example Svc"}
	actReady(t, u, row)
	open(u, row, "svcstop/Example Svc")
	if actHas(s, "also stops the other services") {
		t.Fatalf("a host of one service names others: %q", s.proc.act.shown)
	}
	answer(t, u, row, forceLabel)
	actSettle(t, u, row)
	if !f.called("terminate 100") || len(el.sent()) != 0 {
		t.Fatalf("calls %v, elevated %+v", f.calls, el.sent())
	}
	if es, _ := readLog(1); len(es) != 1 || es[0].Action != "End" {
		t.Fatalf("log %+v", es)
	}
}

// TestConfirmOnce through the dialog: Force end now runs once; while it runs the details row shows "running…" and no
// answer runs it again; the result shows when it is done.
func TestEndDialogConfirmOnce(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	f := newFake()
	f.procs[200] = &fakeProc{start: 3000, ppid: 1, name: "examplesvc.exe", protErr: fmt.Errorf("OpenProcess: Access is denied.")}
	u, s := actUI(t, ServerView{}, f)
	el := &fakeElevate{res: actResult{OK: true, Text: "Ended examplesvc.exe (PID 200).", Ended: 1}}
	block := make(chan struct{})
	s.proc.act.elevate = func(r actRequest) actResult { <-block; return el.run(r) }
	row := fakeRow(f, 200)
	actReady(t, u, row)
	open(u, row, "end")
	answer(t, u, row, forceLabel)
	m := &s.proc.act.dlg
	if !actHas(s, runningText) || actHas(s, "["+forceLabel+"]") || !m.open || !slices.Equal(m.labels, []string{"Close"}) {
		t.Fatalf("while running: open %v buttons %q shown %q", m.open, m.labels, s.proc.act.shown)
	}
	m.finish(0) // a stray answer while it runs: Close, nothing runs again
	drawAct(u, row)
	close(block)
	actSettle(t, u, row)
	if r := el.sent(); len(r) != 1 {
		t.Fatalf("ran %d times: %+v", len(r), r)
	}
	if es, _ := readLog(50); len(es) != 1 || es[0].Action != "End (as administrator)" || es[0].Result != "Ended examplesvc.exe (PID 200)." {
		t.Fatalf("log %+v", es)
	}
	if !actHas(s, "Ended examplesvc.exe (PID 200).") || u.tst.text != "Ended examplesvc.exe (PID 200)." || m.open {
		t.Fatalf("result not shown: %q, toast %q, dialog open %v", s.proc.act.shown, u.tst.text, m.open)
	}
}

// TestDirectDeniedOffersElevated through the dialog: a direct End that Windows denies reopens the dialog, Cancel
// focused, offering the elevated path for the same request.
func TestEndDialogDeniedOffersElevated(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	f := newFake()
	f.termErr = map[int]error{100: fmt.Errorf("TerminateProcess: %w", windows.ERROR_ACCESS_DENIED)}
	u, s := actUI(t, ServerView{}, f)
	el := &fakeElevate{res: actResult{OK: true, Text: "Ended exampleapp.exe (PID 100).", Ended: 1}}
	s.proc.act.elevate = el.run
	row := fakeRow(f, 100)
	actReady(t, u, row)
	open(u, row, "end")
	if !actHas(s, "Runs as you; no administrator prompt.") {
		t.Fatalf("not direct: %q", s.proc.act.shown)
	}
	m := &s.proc.act.dlg
	first := m.openedAt
	time.Sleep(2 * time.Millisecond) // frame clocks are time.Now: the reopened dialog's must be later
	answer(t, u, row, forceLabel)
	actSettle(t, u, row)
	if len(el.sent()) != 0 {
		t.Fatal("elevated before the offer")
	}
	if s.proc.act.conf == nil || !m.open || !actHas(s, "TerminateProcess: Access is denied.") || !actHas(s, "Needs administrator: one UAC prompt") ||
		!actHas(s, "["+forceLabel+"]") || first.IsZero() || !m.openedAt.After(first) || u.tst.text != "" {
		t.Fatalf("no elevated offer with its guard restarted: open %v, opened %v then %v, %q", m.open, first, m.openedAt, s.proc.act.shown)
	}
	r := new(input.Router) // the reopened dialog's focus, through a router
	drawActAt(u, r, row, time.Now())
	drawActAt(u, r, row, time.Now())
	if !r.Source().Focused(&m.btns[0]) || m.labels[0] != "Cancel" {
		t.Fatalf("reopened dialog: focus not on Cancel (%q)", m.labels)
	}
	answer(t, u, row, forceLabel)
	actSettle(t, u, row)
	sent := el.sent()
	if len(sent) != 1 || sent[0].Kind != "end" || sent[0].Target.PID != 100 || sent[0].Target.Start != row.Start || sent[0].Target.Tech != "exampleapp.exe" {
		t.Fatalf("elevated requests %+v", sent)
	}
	if es, _ := readLog(50); len(es) != 2 || es[0].Result != "Ended exampleapp.exe (PID 100)." || !strings.Contains(es[0].Action, "administrator") ||
		!strings.Contains(es[1].Result, "Access is denied.") || strings.Contains(es[1].Action, "administrator") {
		t.Fatalf("log %+v", es)
	}
}

// Nothing acts off a hidden row: the dialog closes and drops its confirmation when its process leaves the list, when
// the view goes to [This range], and when its row is not drawn in the frame an answer comes.
func TestEndDialogClosesOffRow(t *testing.T) {
	f := newFake()
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	a := &s.proc.act
	for _, c := range []struct {
		name string
		gone func()
	}{
		{"exited", func() { drawAct(u, procRow{}) }},
		{"ranged, gone", func() { s.proc.ranged = true; drawAct(u, procRow{}); s.proc.ranged = false }},
		{"not drawn", func() { a.dlg.finish(1); u.endTake() }},
	} {
		actReady(t, u, row)
		open(u, row, "end")
		if !a.dlg.open {
			t.Fatalf("%s: no dialog", c.name)
		}
		u.tst = toastState{}
		c.gone()
		if a.dlg.open || a.conf != nil || f.called("terminate 100") {
			t.Fatalf("%s: open %v, confirmation %v, calls %v", c.name, a.dlg.open, a.conf != nil, f.calls)
		}
		if !strings.HasSuffix(u.tst.text, "(PID 100): the process list changed; nothing done") {
			t.Fatalf("%s: toast %q", c.name, u.tst.text)
		}
	}
}

// From the row menu, End's dialog opens only once the row is selected and in view.
func TestEndDialogOnlyAfterGoTo(t *testing.T) {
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
	rows[0].CPU = 0 // A sorts last, out of view
	setList(s, rows)
	drawRouted(u, r)
	pickItem(t, u, r, "End process…")
	if rowInView(s, idOf(a)) || s.proc.act.dlg.open {
		t.Fatalf("at the pick: A in view %v, dialog open %v; the test needs A out of view", rowInView(s, idOf(a)), s.proc.act.dlg.open)
	}
	setList(s, rows)
	for range 10 {
		if s.proc.act.dlg.open {
			break
		}
		drawRouted(u, r)
	}
	m := &s.proc.act.dlg
	if !m.open || u.mdl != m || s.proc.act.conf == nil || s.proc.act.conf.req.Target.PID != 100 {
		t.Fatalf("dialog open %v, confirmation %+v; want End on A", m.open, s.proc.act.conf)
	}
	if s.proc.sel != idOf(a) || !rowInView(s, idOf(a)) || !actHas(s, "PID 100") {
		t.Fatalf("with the dialog: sel %v, A in view %v, shown %q", s.proc.sel, rowInView(s, idOf(a)), s.proc.act.shown)
	}
}

// The real window, by pointer: End from the row menu opens the dialog; a click on Force end now whose press came
// under 300 ms after the dialog appeared (the double-click's second click) does nothing; a later one ends A.
func TestEndDialogPointerGuard(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	pickItem(t, u, r, "End process…")
	m := &s.proc.act.dlg
	for i := 0; i < 8 && !m.open; i++ {
		drawRouted(u, r)
	}
	if !m.open || s.proc.act.conf == nil || s.proc.act.conf.req.Target.PID != 100 {
		t.Fatalf("dialog open %v, confirmation %+v; want End on A", m.open, s.proc.act.conf)
	}
	at := dialogBtnAt(t, u, r, m, forceLabel)
	m.openedAt = time.Now() // the dialog has just appeared
	clickAt(r, at)
	drawRouted(u, r)
	if !m.open || s.proc.act.running() || f.called("terminate 100") {
		t.Fatalf("an early click answered: open %v, calls %v", m.open, f.calls)
	}
	m.openedAt = time.Now().Add(-time.Second)
	clickAt(r, at)
	drawRouted(u, r)
	for i := 0; i < 300 && (!f.called("terminate 100") || s.proc.act.running()); i++ {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if m.open || !f.called("terminate 100") || f.called("terminate 101") {
		t.Fatalf("a late click on Force end now: open %v, calls %v", m.open, f.calls)
	}
}

// A pick from the row menu drops an idle confirmation at once, not when it lands.
func TestPickClosesOpenPanel(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	low := itemOf(t, u, "Priority", "CPU", "Below normal")
	end := itemOf(t, u, "End process…") // kept: no menu opens over the dialog the first pick opens
	u.mn.close()
	low.Do()
	if c := confirmIn(u, r, 5); c == nil || c.req.Kind != "cpu" {
		t.Fatalf("confirmation %+v, want CPU priority", c)
	}
	end.Do()
	if s.proc.act.conf != nil {
		t.Fatal("the open confirmation stayed after the pick")
	}
}
