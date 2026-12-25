package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"golang.org/x/sys/windows"
)

// askFake is newFake with PID 100 owning n visible top-level windows of an ordinary class.
func askFake(n int) *fakeOps {
	f := newFake()
	for i := range n {
		f.procs[100].windows = append(f.procs[100].windows, topWin{h: uintptr(0x100 + i), class: "ExampleWnd"})
	}
	return f
}

// fastWait shortens the ask's wait for one test.
func fastWait(t *testing.T) {
	old := askWaitFor
	askWaitFor = 100 * time.Millisecond
	t.Cleanup(func() { askWaitFor = old })
}

// askOn opens End's dialog on row, answers Ask it to close and draws until the ask's run is done.
func askOn(t *testing.T, u *ui, row procRow) {
	t.Helper()
	open(u, row, "end")
	answer(t, u, row, askLabel)
	actSettle(t, u, row)
}

// dialogIn draws until the End dialog is open.
func dialogIn(t *testing.T, u *ui, row procRow) {
	t.Helper()
	for range 300 {
		drawAct(u, row)
		if u.sv.proc.act.dlg.open {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no dialog: %q", u.sv.proc.act.shown)
}

// waitOver draws until the ask's wait is over.
func waitOver(t *testing.T, u *ui, row procRow) {
	t.Helper()
	for range 300 {
		drawAct(u, row)
		if u.sv.proc.act.wait == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the ask's wait did not end")
}

func calledTerminate(f *fakeOps) bool { return f.called("terminate 100") }

// An ask with no window says so; 3 windows asked show the waiting toast; a process that exits within the wait ends it
// with a toast; one still running opens a second End dialog, Force end now only, Cancel focused.
func TestAskToCloseResults(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	fastWait(t)

	f := askFake(0)
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	open(u, row, "end")
	m := &s.proc.act.dlg
	if !m.open || !slices.Equal(m.labels, []string{"Cancel", askLabel, forceLabel}) || m.cancel != 0 {
		t.Fatalf("End dialog open %v buttons %q cancel %d", m.open, m.labels, m.cancel)
	}
	if !actHas(s, askLabel+": asks its windows to close") {
		t.Errorf("the dialog does not explain the ask: %q", s.proc.act.shown)
	}
	answer(t, u, row, askLabel)
	actSettle(t, u, row)
	if !actHas(s, "no window to ask") || s.proc.act.wait != nil || m.open || calledTerminate(f) {
		t.Fatalf("no window: wait %v, open %v, calls %v, %q", s.proc.act.wait != nil, m.open, f.calls, s.proc.act.shown)
	}

	f = askFake(3)
	f.procs[100].closes = true
	u, s = actUI(t, ServerView{}, f)
	actReady(t, u, row)
	askOn(t, u, row)
	if u.tst.text != "Asked 3 windows to close…" || s.proc.act.dlg.open {
		t.Fatalf("after the ask: toast %q, dialog open %v", u.tst.text, s.proc.act.dlg.open)
	}
	waitOver(t, u, row)
	drawAct(u, row)
	if !strings.HasSuffix(u.tst.text, "(PID 100) has closed.") || s.proc.act.dlg.open || calledTerminate(f) {
		t.Fatalf("exited: toast %q, dialog open %v, calls %v", u.tst.text, s.proc.act.dlg.open, f.calls)
	}

	f = askFake(3)
	u, s = actUI(t, ServerView{}, f)
	actReady(t, u, row)
	open(u, row, "end")
	first := s.proc.act.dlg.openedAt
	time.Sleep(2 * time.Millisecond) // frame clocks are time.Now: the second dialog's must be later
	answer(t, u, row, askLabel)
	actSettle(t, u, row)
	if u.tst.text != "Asked 3 windows to close…" || !f.called("post 0x102") {
		t.Fatalf("after the ask: toast %q, calls %v", u.tst.text, f.calls)
	}
	dialogIn(t, u, row)
	m = &s.proc.act.dlg
	if !slices.Equal(m.labels, []string{"Cancel", forceLabel}) || m.cancel != 0 || !actHas(s, "still running after it was asked to close") ||
		!actHas(s, "Target: ") || !actHas(s, "PID 100") || calledTerminate(f) {
		t.Fatalf("second dialog: buttons %q, calls %v, %q", m.labels, f.calls, s.proc.act.shown)
	}
	r := new(input.Router)
	drawActAt(u, r, row, time.Now())
	drawActAt(u, r, row, time.Now())
	if !r.Source().Focused(&m.btns[0]) || first.IsZero() || !m.openedAt.After(first) {
		t.Fatalf("second dialog: focus not on Cancel or no fresh guard (opened %v, then %v)", first, m.openedAt)
	}
}

// A snapshot that keeps failing while the process still runs is no exit: no "has closed", no Force
// dialog, but a toast that Usual Suspects could not check.
func TestAskWaitUncheckable(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	fastWait(t)
	f := askFake(1)
	f.ctErrAfterAsk = errors.New("NtQuerySystemInformation: example failure")
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	askOn(t, u, row)
	waitOver(t, u, row)
	for range 20 {
		drawAct(u, row)
	}
	if want := "couldn't check whether " + row.Group + " (PID 100) closed"; !strings.HasPrefix(u.tst.text, "couldn't check whether") ||
		!strings.Contains(u.tst.text, "(PID 100) closed") || s.proc.act.dlg.open || s.proc.act.conf != nil {
		t.Fatalf("toast %q (want like %q), dialog open %v", u.tst.text, want, s.proc.act.dlg.open)
	}
}

// The list no longer listing the process is not proof it exited (the collector cuts long lists): no
// "has closed" toast, and the wait ends with no second dialog.
func TestAskUnlistedNotClosed(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	fastWait(t)
	f := askFake(1)
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	askOn(t, u, row)
	drawAct(u, procRow{})
	time.Sleep(4 * askWaitFor / 2)
	for range 5 {
		drawAct(u, row)
	}
	if strings.Contains(u.tst.text, "has closed") || s.proc.act.wait != nil || s.proc.act.dlg.open {
		t.Fatalf("toast %q, waiting %v, dialog open %v", u.tst.text, s.proc.act.wait != nil, s.proc.act.dlg.open)
	}
}

// A wait's result that sat unread (the local tab hidden) opens no Force dialog later.
func TestAskStaleResultDropped(t *testing.T) {
	f := askFake(1)
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	ch := make(chan waitRes, 1)
	ch <- waitRes{end: askRunning, at: time.Now().Add(-time.Minute)}
	s.proc.act.wait = &askWait{id: idOf(row), label: "exampleapp (PID 100)", text: "Asked 1 window to close…", res: ch}
	for range 20 {
		drawAct(u, row)
	}
	if s.proc.act.wait != nil || s.proc.act.dlg.open || s.proc.act.conf != nil {
		t.Fatalf("stale result: waiting %v, dialog open %v", s.proc.act.wait != nil, s.proc.act.dlg.open)
	}
}

// A same-name process merging the row during the wait ends the wait with a toast; no Force dialog opens
// later, even once the row is single again.
func TestAskWaitEndsOnMerge(t *testing.T) {
	fastWait(t)
	f, a, _ := twoProcs()
	f.procs[100].windows = []topWin{{0x100, "ExampleWnd"}}
	u, s, r := rowsUI(t, f, []procRow{a})
	u.settings.Proc.Group = "name"
	drawRouted(u, r)
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	pickItem(t, u, r, "End process…")
	m := &s.proc.act.dlg
	for i := 0; i < 8 && !m.open; i++ {
		drawRouted(u, r)
	}
	i := slices.Index(m.labels, askLabel)
	if !m.open || i < 0 {
		t.Fatalf("dialog open %v, buttons %q", m.open, m.labels)
	}
	m.finish(i)
	for j := 0; j < 300 && s.proc.act.wait == nil; j++ {
		drawRouted(u, r)
		time.Sleep(5 * time.Millisecond)
	}
	if s.proc.act.wait == nil {
		t.Fatal("no wait after the ask")
	}
	f.locked(func() { f.procs[102] = &fakeProc{start: 1200, ppid: 1, name: "exampleapp.exe"} })
	setList(s, []procRow{a, fakeRow(f, 102)})
	for range 3 {
		drawRouted(u, r)
	}
	if s.proc.act.wait != nil || !strings.HasSuffix(u.tst.text, "(PID 100): the process list changed; not waiting") {
		t.Fatalf("merged: waiting %v, toast %q", s.proc.act.wait != nil, u.tst.text)
	}
	time.Sleep(2 * askWaitFor)
	u.settings.Proc.Group = ""
	setList(s, []procRow{a})
	for range 20 {
		drawRouted(u, r)
		time.Sleep(5 * time.Millisecond)
	}
	if m.open || s.proc.act.conf != nil || calledTerminate(f) {
		t.Fatalf("a Force dialog opened later: open %v, buttons %q", m.open, m.labels)
	}
}

// The ask never closes the shell's own windows, and counts only posts that succeeded.
func TestAskSkipsShellWindows(t *testing.T) {
	f := newFake()
	f.procs[100].windows = []topWin{{1, "Progman"}, {2, "WorkerW"}, {3, "Shell_TrayWnd"}, {4, "Shell_SecondaryTrayWnd"}, {5, "ExampleWnd"}, {6, "ExampleWnd"}}
	f.postErr = map[uintptr]error{6: fmt.Errorf("PostMessageW: %w", windows.ERROR_ACCESS_DENIED)}
	r := act(f, actRequest{Kind: "close", Target: target(f, 100)})
	if !r.OK || r.Text != "Asked 1 window to close…" || slices.ContainsFunc(f.calls, func(c string) bool { return c != "post 0x5" && strings.HasPrefix(c, "post") }) {
		t.Fatalf("result %+v, calls %v", r, f.calls)
	}
	f.procs[100].windows = f.procs[100].windows[:4]
	if r := act(f, actRequest{Kind: "close", Target: target(f, 100)}); r.OK || !strings.Contains(r.Text, "no window to ask") || r.Denied {
		t.Fatalf("only shell windows: %+v", r)
	}
	f.procs[100].windows = []topWin{{6, "ExampleWnd"}} // every post refused (UIPI): denied, so the elevated path is offered
	if r := act(f, actRequest{Kind: "close", Target: target(f, 100)}); r.OK || !r.Denied {
		t.Fatalf("all posts refused: %+v", r)
	}
	// A later plain failure never hides an earlier denial, so the UAC retry is still offered.
	f.procs[100].windows = []topWin{{6, "ExampleWnd"}, {7, "ExampleWnd"}}
	f.postErr[7] = errors.New("the window closed before it was asked")
	if r := act(f, actRequest{Kind: "close", Target: target(f, 100)}); r.OK || !r.Denied {
		t.Fatalf("denied then gone: %+v", r)
	}
}

// explorer.exe is never asked: no Ask button, and act and the helper refuse it.
func TestNoAskForExplorer(t *testing.T) {
	f := askFake(1)
	f.procs[100].name = "explorer.exe"
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	open(u, row, "end")
	if m := &s.proc.act.dlg; !m.open || !slices.Equal(m.labels, []string{"Cancel", forceLabel}) || actHas(s, askLabel) {
		t.Fatalf("explorer: buttons %q, %q", m.labels, s.proc.act.shown)
	}
	if r := act(f, actRequest{Kind: "close", Target: target(f, 100)}); r.OK || !strings.Contains(r.Text, "Explorer") {
		t.Errorf("act: %+v", r)
	}
	if r := helperAct(f, helperArgs{kind: "close", pid: 100, start: 1000}); r.OK || !strings.Contains(r.Text, "Explorer") {
		t.Errorf("helper: %+v", r)
	}
	if f.called("askClose 100") {
		t.Fatalf("asked: %v", f.calls)
	}
}

// End tree's dialog has no Ask.
func TestNoAskForTree(t *testing.T) {
	f := askFake(1)
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	s.proc.cur = []procRow{row, fakeRow(f, 101)}
	actReady(t, u, row)
	open(u, row, "tree")
	if m := &s.proc.act.dlg; !m.open || !slices.Equal(m.labels, []string{"Cancel", forceLabel}) {
		t.Fatalf("tree: buttons %q", m.labels)
	}
}

// Force after an ask is its own run: its own log line, and its own identity check (a PID reused meanwhile refuses).
func TestForceIsSeparateRun(t *testing.T) {
	fastWait(t)
	for _, reused := range []bool{false, true} {
		t.Setenv("LOCALAPPDATA", t.TempDir())
		f := askFake(2)
		u, _ := actUI(t, ServerView{}, f)
		row := fakeRow(f, 100)
		actReady(t, u, row)
		askOn(t, u, row)
		dialogIn(t, u, row)
		if reused {
			f.locked(func() { f.procs[100].start = 9999 })
		}
		answer(t, u, row, forceLabel)
		actSettle(t, u, row)
		es, _ := readLog(50)
		if len(es) != 2 || es[1].Action != "Ask to close" || es[1].Result != "Asked 2 windows to close…" || es[0].Action != "End" {
			t.Fatalf("reused %v: log %+v", reused, es)
		}
		if reused != !calledTerminate(f) || reused && !strings.Contains(es[0].Result, "PID was reused") {
			t.Fatalf("reused %v: calls %v, log %+v", reused, f.calls, es)
		}
	}
}

// The ask refuses what End refuses: a critical process, a Windows name; in act and in the helper.
func TestAskRefusesCritical(t *testing.T) {
	f := askFake(1)
	f.procs[100].critical = true
	for _, r := range []actResult{act(f, actRequest{Kind: "close", Target: target(f, 100)}), helperAct(f, helperArgs{kind: "close", pid: 100, start: 1000})} {
		if r.OK || !strings.Contains(r.Text, "critical") {
			t.Errorf("critical: %+v", r)
		}
	}
	f = askFake(1)
	f.procs[100].name = "csrss.exe"
	if r := act(f, actRequest{Kind: "close", Target: target(f, 100)}); r.OK || !strings.Contains(r.Text, "Windows needs csrss.exe") {
		t.Errorf("csrss: %+v", r)
	}
	if f.called("askClose 100") {
		t.Fatalf("asked: %v", f.calls)
	}
}

// A direct ask Windows refuses (UIPI) reopens the dialog offering the elevated path for the same ask.
func TestAskDeniedGoesElevated(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	fastWait(t)
	f := askFake(1)
	f.procs[100].closes = true
	f.postErr = map[uintptr]error{0x100: fmt.Errorf("PostMessageW: %w", windows.ERROR_ACCESS_DENIED)}
	u, s := actUI(t, ServerView{}, f)
	el := &fakeElevate{res: actResult{OK: true, Text: "Asked 1 window to close…"}}
	s.proc.act.elevate = el.run
	row := fakeRow(f, 100)
	actReady(t, u, row)
	askOn(t, u, row)
	m := &s.proc.act.dlg
	if !m.open || !slices.Equal(m.labels, []string{"Cancel", askLabel}) || !actHas(s, uacText) || len(el.sent()) != 0 || u.tst.text != "" {
		t.Fatalf("denied: open %v buttons %q sent %v toast %q %q", m.open, m.labels, el.sent(), u.tst.text, s.proc.act.shown)
	}
	answer(t, u, row, askLabel)
	actSettle(t, u, row)
	if sent := el.sent(); len(sent) != 1 || sent[0].Kind != "close" || sent[0].Target.PID != 100 || sent[0].Target.Start != 1000 {
		t.Fatalf("elevated %+v", sent)
	}
	if u.tst.text != "Asked 1 window to close…" || s.proc.act.wait == nil {
		t.Fatalf("toast %q, waiting %v", u.tst.text, s.proc.act.wait != nil)
	}
}

// The helper takes close with only -kind, -pid, -start and -result: -value, -service and -members refuse it.
func TestActMainCloseArgs(t *testing.T) {
	tmp := setTemp(t)
	res := filepath.Join(tmp, "usualsuspects-act-0123456789abcdef0123456789abcdef.json")
	base := []string{"-kind", "close", "-pid", strconv.Itoa(os.Getpid()), "-start", "1"} // a wrong start: nothing is ever asked
	for _, extra := range [][]string{{"-value", "0"}, {"-service", "ExampleSvc"}, {"-members", "1:2"}} {
		os.Remove(res)
		if got := actMain(append(append(slices.Clone(base), extra...), "-result", res)); got != 3 {
			t.Errorf("%s: exit %d, want 3", extra[0], got)
		}
		if _, err := os.Stat(res); err == nil {
			t.Errorf("%s: wrote a result", extra[0])
		}
	}
	os.Remove(res)
	if got := actMain(append(slices.Clone(base), "-result", res)); got != 0 {
		t.Fatalf("plain close: exit %d", got)
	}
	var r actResult
	if b, err := os.ReadFile(res); err != nil || json.Unmarshal(b, &r) != nil || r.OK || !strings.Contains(r.Text, "exited") {
		t.Fatalf("result %+v %v", r, err)
	}
	if p := actParams(actRequest{Kind: "close", Target: actTarget{PID: 100, Start: 1000}}, res); strings.Contains(p, "-value") {
		t.Errorf("the window sends -value with close: %s", p)
	}
}

// The real window: End from the row menu, Ask it to close, and a process still running after the wait gets the second
// dialog (Force end now only) on its row.
func TestAskThroughWindow(t *testing.T) {
	fastWait(t)
	f, a, b := twoProcs()
	f.procs[100].windows = []topWin{{0x100, "ExampleWnd"}}
	u, s, r := rowsUI(t, f, []procRow{a, b})
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	pickItem(t, u, r, "End process…")
	m := &s.proc.act.dlg
	for i := 0; i < 8 && !m.open; i++ {
		drawRouted(u, r)
	}
	i := slices.Index(m.labels, askLabel)
	if !m.open || i < 0 {
		t.Fatalf("dialog open %v, buttons %q", m.open, m.labels)
	}
	m.finish(i)
	for range 300 {
		drawRouted(u, r)
		if m.open && !slices.Equal(m.labels, []string{"Close"}) { // past the ask's own "running…"
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !m.open || !slices.Equal(m.labels, []string{"Cancel", forceLabel}) || !f.called("post 0x100") || calledTerminate(f) {
		t.Fatalf("second dialog open %v, buttons %q, calls %v", m.open, m.labels, f.calls)
	}
	if c := s.proc.act.conf; c == nil || c.req.Kind != "end" || c.req.Target.PID != 100 || !c.asked {
		t.Fatalf("second dialog's confirmation %+v", c)
	}
}

// A new same-name process merges the dialog's row (grouping by name); the dialog closes,
// nothing runs, and a toast names the target.
func TestEndDialogClosesOnMerge(t *testing.T) {
	f, a, _ := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a})
	u.settings.Proc.Group = "name"
	drawRouted(u, r)
	menuOn(t, u, s, r, idOf(a))
	ready(t, u, r)
	pickItem(t, u, r, "End process…")
	m := &s.proc.act.dlg
	for i := 0; i < 8 && !m.open; i++ {
		drawRouted(u, r)
	}
	if !m.open || u.tst.text != "" {
		t.Fatalf("dialog open %v, toast %q", m.open, u.tst.text)
	}
	f.locked(func() { f.procs[102] = &fakeProc{start: 1200, ppid: 1, name: "exampleapp.exe"} })
	setList(s, []procRow{a, fakeRow(f, 102)})
	for range 3 {
		drawRouted(u, r)
	}
	if m.open || s.proc.act.conf != nil || calledTerminate(f) {
		t.Fatalf("merged: open %v, confirmation %v, calls %v", m.open, s.proc.act.conf != nil, f.calls)
	}
	if !strings.HasSuffix(u.tst.text, "(PID 100): the process list changed; nothing done") {
		t.Fatalf("toast %q", u.tst.text)
	}
}

// A wait that ends with the process still running, while another dialog (Search the web) is open, opens
// no End dialog over it: the want is dropped with a toast and the open dialog stays as it was.
func TestAskWaitModalOpenDropsDialog(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	fastWait(t)
	f := askFake(1)
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	askOn(t, u, row)
	if s.proc.act.wait == nil {
		t.Fatal("no wait after the ask")
	}
	u.settings.Search, u.settings.SearchURL = "custom", "https://s.example/?q=%s"
	u.searchWeb("Foo", "")
	if u.mdl != &u.sh.mdl || !u.sh.mdl.open {
		t.Fatal("no search dialog")
	}
	const drop = "(PID 100): another dialog was open; nothing done"
	for i := 0; i < 300 && !strings.HasSuffix(u.tst.text, drop) && !s.proc.act.dlg.open; i++ {
		drawAct(u, row)
		time.Sleep(5 * time.Millisecond)
	}
	if s.proc.act.dlg.open || u.mdl != &u.sh.mdl || !u.sh.mdl.open || !strings.HasSuffix(u.tst.text, drop) || s.proc.act.conf != nil {
		t.Fatalf("End dialog %v, search dialog current %v open %v, toast %q", s.proc.act.dlg.open, u.mdl == &u.sh.mdl, u.sh.mdl.open, u.tst.text)
	}
}
