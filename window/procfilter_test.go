package main

import (
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/key"
)

// Synthetic rows only.
var pingRow = procRowView{ID: procID{4242, 1}, Count: 1, Friendly: "TCP/IP Ping Command", Tech: "PING.EXE", Group: "netprobe", User: "demo-user"}

func TestProcMatch(t *testing.T) {
	for _, f := range []string{"ping command", "ping.exe", "NETPROBE", "Demo-User", "424", "4242", "  PiNg  ", "", "   ", "\t"} {
		if !procMatch(pingRow, f, nil) {
			t.Errorf("%q: no match", f)
		}
	}
	for _, f := range []string{"pong", "4243"} {
		if procMatch(pingRow, f, nil) {
			t.Errorf("%q: matched", f)
		}
	}
	top := procRowView{Count: 0, Friendly: "a", Tech: "a.exe"} // merged by name from Top: no PID shows, so none matches
	if procMatch(top, "0", nil) {
		t.Error("a Top row matched its blank PID")
	}
}

func TestFilterRows(t *testing.T) {
	rows := []procRowView{pingRow, {ID: procID{7, 1}, Count: 1, Tech: "a.exe"}}
	if got := filterRows(rows, " ", nil); len(got) != 2 {
		t.Fatalf("blank filter: %d rows", len(got))
	}
	if got := filterRows(rows, "ping", nil); len(got) != 1 || got[0].ID != pingRow.ID {
		t.Fatalf("ping: %+v", got)
	}
}

// The filter runs before grouping: the merged count is the matching members only.
func TestFilterBeforeGroup(t *testing.T) {
	var rows []procRowView
	for i, u := range []string{"SYSTEM", "demo-user", "SYSTEM", "demo-user", "demo-user"} {
		rows = append(rows, procRowView{ID: procID{10 + i, 1}, Count: 1, Tech: "svchost.exe", Group: "svc", User: u})
	}
	got := groupRows(filterRows(rows, "demo-user", nil), groupName)
	if len(got) != 1 || got[0].Tech != "svchost.exe ×3" || got[0].User != "demo-user" {
		t.Fatalf("grouped %+v, want one svchost.exe ×3", got)
	}
}

func TestKeepSel(t *testing.T) {
	shown := []procRowView{pingRow}
	if got := keepSel(pingRow.ID, shown); got != pingRow.ID {
		t.Errorf("shown selection dropped: %v", got)
	}
	if got := keepSel(procID{7, 1}, shown); got != (procID{}) {
		t.Errorf("hidden selection kept: %v", got)
	}
}

func TestFilterNote(t *testing.T) {
	if got := filterNote(3, 120); got != "3 of 120 processes shown" {
		t.Error(got)
	}
}

// The box on this computer's demo list: it filters before grouping, says how many show, and drops a hidden selection.
func TestProcFilterInView(t *testing.T) {
	u, s := lapUI(t, ServerView{}, lvProcs)
	t.Cleanup(s.proc.stopPoll)
	for i := 0; i < 200 && len(s.proc.views) == 0; i++ {
		drawFrames(u, 1)
		time.Sleep(10 * time.Millisecond)
	}
	all := len(s.proc.views)
	if all == 0 {
		t.Fatal("no process list")
	}
	if strings.Contains(s.proc.status, "shown") {
		t.Fatalf("no filter, status %q", s.proc.status)
	}
	var keep, drop procRowView
	for _, v := range s.proc.views {
		if v.Group == "DemoSvc01" {
			keep = v
		}
		if v.Tech == "worker.exe" {
			drop = v
		}
	}
	s.proc.sel = drop.ID
	s.proc.filter.SetText("  demosvc0 ")
	drawFrames(u, 1)
	if len(s.proc.views) != 10 || s.proc.sel != (procID{}) {
		t.Fatalf("filtered: %d rows (want DemoSvc00 ... 09), sel %v", len(s.proc.views), s.proc.sel)
	}
	if want := filterNote(10, all); !strings.Contains(s.proc.status, " · "+want) {
		t.Fatalf("status %q, want %q", s.proc.status, want)
	}
	s.proc.sel = keep.ID
	u.settings.Proc.Group = "name"
	drawFrames(u, 1)
	if len(s.proc.views) != 1 || s.proc.views[0].Tech != "svchost.exe ×10" || s.proc.sel != keep.ID {
		t.Fatalf("grouped: %+v, sel %v", s.proc.views, s.proc.sel)
	}
	u.settings.Proc.Group = ""
	s.proc.filter.SetText("")
	drawFrames(u, 1)
	if len(s.proc.views) != all || strings.Contains(s.proc.status, "shown") {
		t.Fatalf("cleared: %d rows, status %q", len(s.proc.views), s.proc.status)
	}
}

// Typing goes to the box; Esc there clears it and drops focus, and does not clear the charts' selection or help.
func TestProcFilterKeys(t *testing.T) {
	u, s := lapUI(t, ServerView{}, lvProcs)
	t.Cleanup(s.proc.stopPoll)
	var r input.Router
	drawRouted(u, &r)
	r.Source().Execute(key.FocusCmd{Tag: &s.proc.filter})
	drawRouted(u, &r)
	if !r.Source().Focused(&s.proc.filter) {
		t.Fatal("the box took no focus")
	}
	r.Queue(key.EditEvent{Text: "svchost"})
	drawRouted(u, &r)
	if got := s.proc.filter.Text(); got != "svchost" {
		t.Fatalf("typed text %q", got)
	}
	for _, v := range s.proc.views { // the table follows in the same frame as the keystroke
		if !strings.Contains(strings.ToLower(v.Tech), "svchost") {
			t.Fatalf("a typed filter left %q in the table for a frame", v.Tech)
		}
	}
	s.helpKept = "kept"
	r.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	drawRouted(u, &r)
	if got := s.proc.filter.Text(); got != "" || r.Source().Focused(&s.proc.filter) {
		t.Fatalf("after Esc: text %q, focused %v", got, r.Source().Focused(&s.proc.filter))
	}
	if s.helpKept != "kept" {
		t.Fatal("Esc in the box also ran the window's Esc")
	}
	r.Queue(key.Event{Name: key.NameEscape, State: key.Press}) // the box unfocused: the window's Esc again
	drawRouted(u, &r)
	if s.helpKept != "" {
		t.Fatal("Esc outside the box did nothing")
	}
}

// A run whose row the filter hides is still applied: its panel goes, and the result is taken without the row drawn.
func TestHiddenRunIsTaken(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	f := newFake()
	f.block = make(chan struct{})
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	pickPrio(t, u, row, "cpu", 1)
	answer(t, u, row, prioBtn)
	if !s.proc.act.running() {
		t.Fatal("not running")
	}
	s.proc.filter.SetText("no-such-process")
	s.lview = lvProcs // the full table now: the run's row is not shown, so actionLine never draws
	t.Cleanup(s.proc.stopPoll)
	close(f.block)
	for i := 0; i < 300 && s.proc.act.running(); i++ {
		drawFrames(u, 1)
		time.Sleep(5 * time.Millisecond)
	}
	if s.proc.act.running() {
		t.Fatal("a hidden run was never taken")
	}
	var cpu uint32
	f.locked(func() { cpu = f.procs[100].cpu })
	if cpu != cpuClasses[1].Class {
		t.Fatalf("calls %v", f.calls)
	}
}

// Ctrl+Backspace deletes the word before the caret.
func TestFilterCtrlBackspace(t *testing.T) {
	u, s := lapUI(t, ServerView{}, lvProcs)
	t.Cleanup(s.proc.stopPoll)
	var r input.Router
	drawRouted(u, &r)
	r.Source().Execute(key.FocusCmd{Tag: &s.proc.filter})
	drawRouted(u, &r)
	s.proc.filter.SetText("tcp ping")
	s.proc.filter.SetCaret(8, 8) // as after typing
	drawRouted(u, &r)
	r.Queue(key.Event{Name: key.NameDeleteBackward, Modifiers: key.ModCtrl, State: key.Press})
	drawRouted(u, &r)
	if got := s.proc.filter.Text(); got != "tcp " {
		t.Fatalf("after Ctrl+Backspace: %q, want %q", got, "tcp ")
	}
}

func TestDeleteWordBack(t *testing.T) {
	for _, c := range []struct {
		s          string
		start, end int
		want       string
		caret      int
	}{
		{"tcp ping", 8, 8, "tcp ", 4},
		{"tcp ping  ", 10, 10, "tcp ", 4}, // trailing spaces go with the word
		{"tcp ping", 3, 3, " ping", 0},
		{"tcp ping", 0, 0, "tcp ping", 0},
		{"tcp ping", 4, 8, "tcp ", 4}, // a selection goes, nothing more
		{"пинг тест", 9, 9, "пинг ", 5},
	} {
		got, caret := deleteWordBack(c.s, c.start, c.end)
		if got != c.want || caret != c.caret {
			t.Errorf("deleteWordBack(%q, %d, %d) = %q, %d; want %q, %d", c.s, c.start, c.end, got, caret, c.want, c.caret)
		}
	}
}

// A filter finds a name the table shows even when the spaces differ: "OpenVPN Connect" is OpenVPNConnect.exe.
func TestProcMatchIgnoresSpaces(t *testing.T) {
	ov := procRowView{Count: 1, ID: procID{9, 1}, Friendly: "VPN client", Tech: "OpenVPNConnect.exe"}
	if !procMatch(ov, "openvpn connect", nil) {
		t.Error("openvpn connect: no match")
	}
	if !procMatch(procRowView{Tech: "ovpnhelper_service"}, "ov", nil) {
		t.Error("ov: no match")
	}
	if !procMatch(pingRow, "ping  command", nil) || procMatch(pingRow, "pong command", nil) {
		t.Error("spaces inside the filter")
	}
}

// In [This range] a filter says the list is the busiest processes only; [Now] lists every process, so no note.
func TestRangedFilterNote(t *testing.T) {
	u, s := lapUI(t, ServerView{}, lvProcs)
	t.Cleanup(s.proc.stopPoll)
	s.proc.filter.SetText("svc")
	s.pinT = time.Now().Unix()
	drawFrames(u, 1)
	if st := s.proc.status; !strings.Contains(st, "Ranges list only the busiest processes; [Now] lists every process. · ") || strings.Index(st, "Ranges list") > strings.Index(st, "processes shown") {
		t.Errorf("ranged status %q", st)
	}
	s.pinT = 0
	drawFrames(u, 1)
	if strings.Contains(s.proc.status, "Ranges list") {
		t.Errorf("[Now] status %q", s.proc.status)
	}
}

// In [This range] a filter that misses running processes says how many run now, under the filter box, with a Show
// button that switches to [Now] keeping the filter: N is the live list's matches no row shown is.
func TestRangedFilterReachesNow(t *testing.T) {
	f, a, b := twoProcs()
	f.procs[102] = &fakeProc{start: 1200, ppid: 1, name: "otherapp.exe"}
	c := fakeRow(f, 102)
	u, s, r := rangedUI(t, f, []procRow{a, b, c}, []procRow{a})
	p := &s.proc
	for _, k := range []struct {
		filter      string
		shown, more int
		text        string
	}{
		{"otherapp", 0, 2, "No match among this range's top processes · 2 running now"},
		{"app", 1, 2, "Some matches are not among this range's top processes · 2 more running now"},
		{"exampleapp", 1, 0, ""},
	} {
		p.filter.SetText(k.filter)
		drawRouted(u, r)
		if p.nShown != k.shown || p.nMore != k.more {
			t.Errorf("%q: shown %d more %d, want %d and %d", k.filter, p.nShown, p.nMore, k.shown, k.more)
		}
		if k.more > 0 && rangeMoreText(p.nShown, p.nMore) != k.text {
			t.Errorf("%q: line %q, want %q", k.filter, rangeMoreText(p.nShown, p.nMore), k.text)
		}
	}
	p.filter.SetText("otherapp")
	drawRouted(u, r)
	p.moreBtn.Click()
	drawRouted(u, r)
	drawRouted(u, r)
	if p.ranged || p.filter.Text() != "otherapp" || len(p.views) != 2 {
		t.Fatalf("Show: ranged %v filter %q rows %d, want [Now] with the filter and its 2 rows", p.ranged, p.filter.Text(), len(p.views))
	}
}
