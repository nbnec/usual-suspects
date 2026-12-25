package main

import (
	"errors"
	"fmt"
	"image"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"golang.org/x/sys/windows"
)

const testUser = `HOST\user1` // synthetic: the window's token user in these tests

// actUI is the local tab over v with f as the action layer. No row is selected, so only drawAct draws the action line.
func actUI(t *testing.T, v ServerView, f *fakeOps) (*ui, *srvTab) {
	t.Helper()
	u, s := lapUI(t, v, lvOverview)
	s.proc.act.ops, s.proc.act.user = f, testUser
	drawFrames(u, 2)
	return u, s
}

// fakeRow is f's process pid as the procs reply lists it: the window's user, a synthetic path.
func fakeRow(f *fakeOps, pid int) procRow {
	p := f.procs[pid]
	return procRow{PID: pid, Start: p.start, Comm: p.name, User: testUser, Group: strings.TrimSuffix(p.name, ".exe"), Exe: `C:\Example\` + p.name}
}

// drawAct draws this computer's action line for row once, with the End dialog over it as ui.layout does.
func drawAct(u *ui, row procRow) { drawActAt(u, nil, row, time.Now()) }

// drawActAt is drawAct at now, through r when r is not nil (keys and pointer events reach the dialog).
func drawActAt(u *ui, r *input.Router, row procRow, now time.Time) {
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: now, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(1920, 600))}
	if r != nil {
		gtx.Source = r.Source()
	}
	u.sv.proc.act.shown = u.sv.proc.act.shown[:0]
	u.overlayKeys(gtx)
	u.actionLine(gtx, row)
	if u.mdl != nil {
		u.modalLayer(gtx, u.mdl)
	}
	u.endTake()
	if r != nil {
		r.Frame(&ops)
	}
}

// actReady draws until the checks for row are in.
func actReady(t *testing.T, u *ui, row procRow) {
	t.Helper()
	for range 300 {
		drawAct(u, row)
		if a := &u.sv.proc.act; a.prep != nil && a.prepFor == (procID{row.PID, row.Start}) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the checks did not finish")
}

// actSettle draws until no action is running.
func actSettle(t *testing.T, u *ui, row procRow) {
	t.Helper()
	for range 300 {
		drawAct(u, row)
		if !u.sv.proc.act.running() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the action did not end")
}

func actHas(s *srvTab, sub string) bool {
	return slices.ContainsFunc(s.proc.act.shown, func(x string) bool { return strings.Contains(x, sub) })
}

// open clicks the buttons in keys, one frame each, then draws the line.
func open(u *ui, row procRow, keys ...string) {
	for _, k := range keys {
		u.sv.proc.act.btn(k).Click()
		drawAct(u, row)
	}
	drawAct(u, row)
}

// pickPrio picks value v from kind k's priority dropdown, as a click on its list item does, then draws row's line.
func pickPrio(t *testing.T, u *ui, row procRow, k actKind, v int) {
	t.Helper()
	i := slices.IndexFunc(prioKinds, func(p struct {
		k     actKind
		label string
		vals  []int
	}) bool {
		return p.k == k
	})
	d := &u.sv.proc.act.prioDD[i]
	j := slices.Index(prioKinds[i].vals, v)
	if len(d.items) < len(prioKinds[i].vals) || j < 0 {
		t.Fatalf("no %s dropdown with value %d drawn: %q", k, v, u.sv.proc.act.shown)
	}
	d.items[len(d.items)-len(prioKinds[i].vals)+j].Click()
	drawAct(u, row)
	drawAct(u, row)
}

// fakeElevate records the requests sent to the elevated path and answers each with res.
type fakeElevate struct {
	mu   sync.Mutex
	reqs []actRequest
	res  actResult
}

func (e *fakeElevate) run(r actRequest) actResult {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.reqs = append(e.reqs, r)
	return e.res
}

func (e *fakeElevate) sent() []actRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.reqs)
}

func TestConfirmNamesTarget(t *testing.T) {
	f := newFake()
	f.procs[100].start = 133_900_000_000_000_000 // a FILETIME, so the start shows as a time
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	if !actHas(s, "[End]") || !actHas(s, "[End tree]") || !actHas(s, "CPU: "+ddLabel("Normal")) || !actHas(s, "I/O: "+ddLabel("normal")) ||
		!actHas(s, "Memory: "+ddLabel("normal")) {
		t.Fatalf("buttons %q", s.proc.act.shown)
	}
	open(u, row, "end")
	want := "Target: " + friendlyName(row, s.proc.svcNow) + " (exampleapp.exe) PID 100 started " + startText(row.Start, true, "15:04:05") + ` C:\Example\exampleapp.exe`
	for _, w := range []string{"This computer action: End process", want, "User: " + testUser, "Runs as you; no administrator prompt.", "[" + forceLabel + "]", "[Cancel]"} {
		if !actHas(s, w) {
			t.Errorf("dialog lacks %q: %q", w, s.proc.act.shown)
		}
	}
	if u.mdl != &s.proc.act.dlg || !s.proc.act.dlg.open {
		t.Fatal("End opened no dialog")
	}
	if actHas(s, "[End]") {
		t.Error("the action line is still drawn under the dialog")
	}
	answer(t, u, row, "Cancel")
	if s.proc.act.conf != nil || !actHas(s, "[End]") || f.called("terminate 100") {
		t.Fatalf("after Cancel: %q, calls %v", s.proc.act.shown, f.calls)
	}
}

func TestTreeConfirmListsMembers(t *testing.T) {
	f := newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
	f.procs[102] = &fakeProc{start: 1200, ppid: 101, name: "grandchild.exe"}
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	s.proc.cur = []procRow{row, fakeRow(f, 101), fakeRow(f, 102)}
	actReady(t, u, row)
	open(u, row, "tree")
	if !actHas(s, "Also ends the 2 processes it started: grandchild.exe (PID 102), child.exe (PID 101)") {
		t.Fatalf("dialog %q", s.proc.act.shown)
	}
	if want := "End process tree — " + friendlyName(row, s.proc.svcNow) + " (PID 100)"; s.proc.act.dlg.title != want {
		t.Fatalf("title %q, want %q", s.proc.act.dlg.title, want)
	}
	answer(t, u, row, forceLabel)
	actSettle(t, u, row)
	if !f.called("terminate 102") || !f.called("terminate 100") {
		t.Fatalf("calls %v", f.calls)
	}
}

// A member that hosts a never-stopped service refuses the whole tree, naming the member and the service.
func TestTreeMemberServiceRefuses(t *testing.T) {
	f := newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
	u, s := actUI(t, ServerView{}, f)
	row, kid := fakeRow(f, 100), fakeRow(f, 101)
	kid.Services = []string{"Schedule"}
	s.proc.cur = []procRow{row, kid}
	actReady(t, u, row)
	if actHas(s, "[End tree]") || !actHas(s, "End tree: child.exe (PID 101) is in this tree. Windows needs the service Schedule") {
		t.Fatalf("shown %q", s.proc.act.shown)
	}
	if !actHas(s, "[End]") {
		t.Fatal("End of the root alone is refused too")
	}
	f.reboot = map[string]bool{"ExampleSvc": true}
	kid.Services = []string{"ExampleSvc"}
	s.proc.cur = []procRow{row, kid}
	s.proc.act.prep = nil // the checks again, as a new list brings them
	actReady(t, u, row)
	if !actHas(s, "End tree: child.exe (PID 101) is in this tree. The service ExampleSvc restarts the computer") {
		t.Fatalf("reboot-on-failure member: %q", s.proc.act.shown)
	}
}

// A configured entry (any case, technical name) gets generic live activity in the End dialog, headed by the target's
// friendly name: constable's traffic and the open connections of its program; the adapter probe and the personal sentence
// are gone. Without the entry, none.
func TestConfirmLiveActivityTailscale(t *testing.T) {
	v := lapView(t, 30, func(f *serverFrame, _ int) { // slim-shaped: no adapter description, constable names lower case without .exe
		f.Win.Adapters = []serverAdapter{{Name: "Tailscale", Up: true, Rx: 2e5, Tx: 1e5}, {Name: "Wi-Fi", Up: true, Rx: 9e6}}
		f.Win.Net = []serverNetProg{{Name: "tailscaled", Up: 1e5, Down: 2e5}}
	})
	v.Latest = v.Frames[len(v.Frames)-1].Win
	f := newFake()
	f.procs[500] = &fakeProc{start: 6000, ppid: 1, name: "tailscaled.exe"}
	u, s := actUI(t, v, f)
	u.settings.Protected = []string{"TAILSCALED"}
	row := fakeRow(f, 500)
	row.Conns = 7
	s.proc.cur = []procRow{row}
	actReady(t, u, row)
	open(u, row, "end")
	for _, w := range []string{"Live activity: tailscaled", "Traffic now: tailscaled 2.40 Mbit/s", "Connections: 7"} {
		if !actHas(s, w) {
			t.Errorf("dialog lacks %q: %q", w, s.proc.act.shown)
		}
	}
	if actHas(s, "Adapter") {
		t.Errorf("a product probe is still there: %q", s.proc.act.shown)
	}
	if l := liveLines(rowTarget(row, ""), liveIn{rows: s.proc.cur, net: map[string]float64{"tailscaled": 1e6}}); l != nil {
		t.Fatalf("not configured, yet live activity: %q", l)
	}
}

// The friendly name matches too, in any case, and so does a hosted service's name (a service under another image);
// media sessions no longer bring live activity, and a blank entry matches nothing.
func TestLiveActivityOpenVPNAndJellyfin(t *testing.T) {
	ovpn := actTarget{Friendly: "OpenVPN Connect", Tech: "OpenVPNConnect.exe"}
	in := liveIn{protected: []string{"openvpn connect"}, net: map[string]float64{"openvpnconnect": 1e6}, rows: []procRow{{Comm: "OpenVPNConnect.exe", Conns: 3}}}
	l := liveLines(ovpn, in)
	if want := []string{"Live activity: OpenVPN Connect", "Traffic now: openvpnconnect 8.00 Mbit/s", "Connections: 3"}; !slices.Equal(l, want) {
		t.Errorf("OpenVPN: %q, want %q", l, want)
	}
	jf := actTarget{Friendly: "Jellyfin Server", Tech: "jellyfinhost.exe", Services: []string{"JellyfinServer"}}
	if l := liveLines(jf, liveIn{protected: []string{"Jellyfin"}}); l != nil {
		t.Fatalf("an unconfigured service: %q", l)
	}
	if l := liveLines(jf, liveIn{protected: []string{"jellyfinserver"}, rows: []procRow{{Comm: "JellyfinHost.exe", Conns: 4}}}); !slices.Equal(l, []string{"Live activity: Jellyfin Server", "Traffic now: none measured", "Connections: 4"}) {
		t.Fatalf("a configured service: %q", l)
	}
	if l := liveLines(actTarget{Tech: "jellyfin.exe"}, liveIn{protected: []string{"Jellyfin"}}); !slices.Equal(l, []string{"Live activity: jellyfin.exe", "Traffic now: none measured", "Connections: 0"}) {
		t.Fatalf("Jellyfin by name: %q", l)
	}
	if l := liveLines(actTarget{Tech: "exampleapp.exe"}, liveIn{protected: []string{"", " "}}); l != nil {
		t.Fatalf("a blank entry matched: %q", l)
	}
}

// A new settings file has no protected program; with none, a well-known program gets no live activity.
func TestProtectedEmptyByDefault(t *testing.T) {
	s, n := loadQuiet(t, `{"tab":"remote"}`)
	if n != 0 || s.Protected != nil {
		t.Fatalf("%d notes, protected %q", n, s.Protected)
	}
	for _, tech := range []string{"tailscaled.exe", "OpenVPNConnect.exe", "jellyfin.exe"} {
		if l := liveLines(actTarget{Friendly: tech, Tech: tech}, liveIn{protected: s.Protected}); l != nil {
			t.Errorf("%s: %q", tech, l)
		}
	}
}

// The End dialog of a configured program shows only the generic lines: its traffic and connections.
func TestProtectedShowsGenericActivity(t *testing.T) {
	v := lapView(t, 30, func(f *serverFrame, _ int) {
		f.Win.Net = []serverNetProg{{Name: "exampleapp", Up: 1e5, Down: 1e5}, {Name: "other", Down: 9e6}}
	})
	f := newFake()
	f.procs[700] = &fakeProc{start: 6000, ppid: 1, name: "exampleapp.exe"}
	u, s := actUI(t, v, f)
	s.lview = lvProcs // the real path to the End dialog: procTable sets svcNow
	u.settings.Protected = []string{"Other", "ExampleApp.exe"}
	row := fakeRow(f, 700)
	row.Conns = 2
	twin := row
	twin.PID, twin.Conns = 701, 3
	s.proc.cur = []procRow{row, twin}
	actReady(t, u, row)
	open(u, row, "end")
	i := slices.IndexFunc(s.proc.act.shown, func(x string) bool { return strings.HasPrefix(x, "Live activity:") })
	// this computer's friendly name (a chart view now holds this computer's service table): the group repeats the file name
	if i < 0 || !slices.Equal(s.proc.act.shown[i:i+3], []string{"Live activity: exampleapp.exe", "Traffic now: exampleapp 1.60 Mbit/s", "Connections: 5"}) {
		t.Fatalf("dialog: %q", s.proc.act.shown)
	}
}

// One wrong-typed element of protected is dropped with one note; the rest and the other keys stay.
func TestProtectedBadElement(t *testing.T) {
	s, n := loadQuiet(t, `{"tab":"remote","search_ok":["https://a.example/?q=%s",1],"protected":["Tailscale",{"x":1},"Jellyfin"]}`)
	if n != 2 || !slices.Equal(s.Protected, []string{"Tailscale", "Jellyfin"}) || s.Tab != tabRemote || len(s.SearchOK) != 1 {
		t.Fatalf("%d notes, protected %q, tab %q, search_ok %q", n, s.Protected, s.Tab, s.SearchOK)
	}
}

// actionview.go names no product: which programs get live activity is the user's setting.
func TestNoProductNamesInActionView(t *testing.T) {
	b, err := os.ReadFile("actionview.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"openvpn", "ovpn", "tailscale", "jellyfin"} {
		if strings.Contains(strings.ToLower(string(b)), w) {
			t.Errorf("actionview.go mentions %q", w)
		}
	}
}

func TestConstableNoteSaysBoot(t *testing.T) {
	f := newFake()
	f.procs[600] = &fakeProc{start: 7000, ppid: 1, name: "constable.exe"}
	f.procs[601] = &fakeProc{start: 7001, ppid: 1, name: "daybook.exe"}
	f.procs[602] = &fakeProc{start: 7002, ppid: 1, name: "daybook.exe"}
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 600)
	row.Exe = strings.ToLower(ProgramDir) + `\` + NetCollectorExe // Windows paths ignore case
	actReady(t, u, row)
	open(u, row, "end")
	if !actHas(s, "Nothing restarts it until the next boot. To start it again, in an elevated PowerShell 7: Start-ScheduledTask -TaskPath '\\usualsuspects\\' -TaskName 'constable'") {
		t.Fatalf("constable panel %q", s.proc.act.shown)
	}
	open(u, row, "cancel")
	row = fakeRow(f, 601)
	row.Exe = ProgramDir + `\` + HostCollectorExe
	actReady(t, u, row)
	open(u, row, "tree")
	if !actHas(s, "The scheduled task starts it again within about a minute.") {
		t.Fatalf("daybook panel %q", s.proc.act.shown)
	}
	open(u, row, "cancel")
	row = fakeRow(f, 602) // another program with the same file name, in another folder
	actReady(t, u, row)
	open(u, row, "tree")
	if actHas(s, "starts it again within") {
		t.Fatalf("the restart note shows for a program outside %s: %q", ProgramDir, s.proc.act.shown)
	}
}

func TestProtectedShowsReason(t *testing.T) {
	f := newFake()
	f.procs[300] = &fakeProc{start: 4000, ppid: 1, name: "csrss.exe", protErr: errors.New("OpenProcess: Access is denied.")}
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 300)
	actReady(t, u, row)
	// One refusal for both when they are the same.
	if actHas(s, "[End]") || actHas(s, "[End tree]") || !actHas(s, "End/End tree: Windows needs csrss.exe; Usual Suspects never ends it.") ||
		actHas(s, "End: Windows needs") {
		t.Fatalf("shown %q", s.proc.act.shown)
	}
	open(u, row, "end") // no button: a click does nothing
	if s.proc.act.conf != nil {
		t.Fatal("a refused End opened a confirmation")
	}
}

func TestVerifyShowsUAC(t *testing.T) {
	f := newFake()
	f.procs[200] = &fakeProc{start: 3000, ppid: 1, name: "examplesvc.exe", protErr: errors.New("OpenProcess: Access is denied.")}
	u, s := actUI(t, ServerView{}, f)
	el := &fakeElevate{res: actResult{OK: true, Text: "Ended examplesvc.exe (PID 200)."}}
	s.proc.act.elevate = el.run
	row := fakeRow(f, 200)
	actReady(t, u, row)
	if !actHas(s, "[End]") || !actHas(s, "Needs administrator: one UAC prompt") {
		t.Fatalf("shown %q", s.proc.act.shown)
	}
	open(u, row, "end")
	if !actHas(s, "Needs administrator: one UAC prompt") || actHas(s, "Runs as you") {
		t.Fatalf("dialog %q", s.proc.act.shown)
	}
	answer(t, u, row, forceLabel)
	actSettle(t, u, row)
	if r := el.sent(); len(r) != 1 || r[0].Kind != "end" || r[0].Target.PID != 200 || r[0].Target.Start != 3000 {
		t.Fatalf("elevated requests %+v", r)
	}
	if f.called("terminate 200") {
		t.Fatal("ended directly")
	}
	if !actHas(s, "Ended examplesvc.exe (PID 200).") {
		t.Fatalf("result not shown: %q", s.proc.act.shown)
	}
}

// [This range] acts as [Now] on the row's live process; a range row whose process is gone has none.
func TestRangeModeActions(t *testing.T) {
	f := newFake()
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	s.proc.ranged = true
	drawAct(u, procRow{})
	if !slices.Equal(s.proc.act.shown, []string{"Actions: none, not running now."}) {
		t.Fatalf("shown %q", s.proc.act.shown)
	}
	actReady(t, u, row)
	open(u, row, "end")
	if c := s.proc.act.conf; c == nil || c.req.Target.PID != 100 || !s.proc.act.dlg.open || f.called("terminate 100") {
		t.Fatalf("confirmation %+v dialog %v calls %v, want End's dialog and nothing run", c, s.proc.act.dlg.open, f.calls)
	}
}

// A row merged by grouping is many processes: no action line. A single row under grouping acts on its own comm.
func TestMergedRowNoActions(t *testing.T) {
	u, s, _ := localLive(t)
	s.proc.act.ops, s.proc.act.user = newFake(), testUser
	v := selectFirst(t, u, s)
	drawFrames(u, 1)
	if len(s.proc.act.shown) == 0 {
		t.Fatalf("no action line for the single row %s", v.Tech)
	}
	u.settings.Proc.Group = "name"
	drawFrames(u, 1)
	var id procID
	for _, v := range s.proc.views {
		if strings.HasPrefix(v.Tech, "svchost.exe ×") {
			id = v.ID
			break
		}
	}
	if id == (procID{}) {
		t.Fatal("no merged svchost row")
	}
	s.proc.sel = id
	drawFrames(u, 2)
	if len(s.proc.act.shown) != 0 {
		t.Fatalf("a merged row shows actions: %q", s.proc.act.shown)
	}
	if tg := rowTarget(procRow{Comm: "svchost.exe"}, "Example ×2"); tg.Tech != "svchost.exe" {
		t.Fatalf("Tech %q", tg.Tech)
	}
}

func TestConfirmOnce(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	f := newFake()
	f.block = make(chan struct{})
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	pickPrio(t, u, row, "cpu", 1)
	if !actHas(s, "CPU priority: Normal → Below normal") || !actHas(s, "This lasts until the program exits.") ||
		!actHas(s, prioEffect["cpu"][1]) || actHas(s, desktopText) {
		t.Fatalf("dialog %q", s.proc.act.shown)
	}
	answer(t, u, row, prioBtn)
	m := &s.proc.act.dlg
	if !m.open || !slices.Equal(m.labels, []string{"Close"}) || !actHas(s, runningText) || actHas(s, "["+prioBtn+"]") {
		t.Fatalf("while running: open %v buttons %q shown %q", m.open, m.labels, s.proc.act.shown)
	}
	m.finish(0) // Close while it runs: the dialog goes, the run goes on, nothing runs twice
	drawAct(u, row)
	pickPrio(t, u, row, "cpu", 0) // a pick while it runs opens nothing
	if m.open || !s.proc.act.running() {
		t.Fatalf("after Close: open %v, running %v", m.open, s.proc.act.running())
	}
	close(f.block)
	actSettle(t, u, row)
	n, cpu := 0, uint32(0)
	f.locked(func() {
		for _, c := range f.calls {
			if c == "setCPU" {
				n++
			}
		}
		cpu = f.procs[100].cpu
	})
	if n != 1 || cpu != cpuClasses[1].Class {
		t.Fatalf("setCPU ran %d times, calls %v", n, f.calls)
	}
	if es, _ := readLog(50); len(es) != 1 || es[0].Result != "Normal → Below normal" || es[0].Action != "CPU priority" {
		t.Fatalf("log %+v", es)
	}
	if !actHas(s, "Priority now Below normal.") || !strings.HasPrefix(u.tst.text, "Priority now Below normal.") {
		t.Fatalf("result not shown: %q, toast %q", s.proc.act.shown, u.tst.text)
	}
}

// A direct priority change denied by Windows offers the elevated path for the same confirmed request.
func TestDirectDeniedOffersElevated(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	f := newFake()
	f.setErr = fmt.Errorf("SetPriorityClass: %w", windows.ERROR_ACCESS_DENIED)
	u, s := actUI(t, ServerView{}, f)
	el := &fakeElevate{res: actResult{OK: true, Text: "Priority now Below normal.", Before: "Normal", After: "Below normal"}}
	s.proc.act.elevate = el.run
	row := fakeRow(f, 100)
	actReady(t, u, row)
	pickPrio(t, u, row, "cpu", 1)
	if !actHas(s, "Runs as you; no administrator prompt.") {
		t.Fatalf("not direct: %q", s.proc.act.shown)
	}
	answer(t, u, row, prioBtn)
	actSettle(t, u, row)
	drawAct(u, row)
	if len(el.sent()) != 0 {
		t.Fatal("elevated before the offer")
	}
	if s.proc.act.conf == nil || !s.proc.act.dlg.open || !actHas(s, "SetPriorityClass: Access is denied.") || !actHas(s, "Needs administrator: one UAC prompt") || !actHas(s, "["+prioBtn+"]") {
		t.Fatalf("no elevated offer: %q", s.proc.act.shown)
	}
	answer(t, u, row, prioBtn)
	actSettle(t, u, row)
	r := el.sent()
	if len(r) != 1 || r[0].Kind != "cpu" || r[0].Value != 1 || r[0].Target.PID != 100 || r[0].Target.Start != row.Start || r[0].Target.Tech != "exampleapp.exe" {
		t.Fatalf("elevated requests %+v", r)
	}
	if es, _ := readLog(50); len(es) != 2 || es[0].Result != "Normal → Below normal" || !strings.Contains(es[0].Action, "administrator") {
		t.Fatalf("log %+v", es)
	}
}

// Services always go elevated; after a stop, the result and the log carry the command that starts the service again.
func TestServiceStopNamesStartCommand(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	f := newFake()
	u, s := actUI(t, ServerView{}, f)
	el := &fakeElevate{res: actResult{OK: true, Text: "Stopped the service Example Svc (x64)." + startHint("Example Svc (x64)")}}
	s.proc.act.elevate = el.run
	row := fakeRow(f, 100)
	row.Services = []string{"Example Svc (x64)"}
	actReady(t, u, row)
	if !actHas(s, "Service Example Svc (x64):") || !actHas(s, "[Stop service]") || !actHas(s, "[Restart service]") {
		t.Fatalf("shown %q", s.proc.act.shown)
	}
	open(u, row, "svcstop/Example Svc (x64)")
	if !actHas(s, "Needs administrator: one UAC prompt") || !actHas(s, "[Stop service]") {
		t.Fatalf("a service action is not elevated: %q", s.proc.act.shown)
	}
	answer(t, u, row, "Stop service")
	actSettle(t, u, row)
	const start = "To start it again, in an elevated PowerShell 7: Start-Service -Name 'Example Svc (x64)'"
	if r := el.sent(); len(r) != 1 || r[0].Kind != "svcstop" || r[0].Target.Service != "Example Svc (x64)" || !actHas(s, start) {
		t.Fatalf("requests %+v, shown %q", r, s.proc.act.shown)
	}
	if es, _ := readLog(1); len(es) != 1 || !strings.Contains(es[0].Result, start) {
		t.Fatalf("log %+v", es)
	}
}

// A service name outside the shared pattern is refused at the button, before any prompt.
func TestServiceNameRefusedAtButton(t *testing.T) {
	f := newFake()
	u, s := actUI(t, ServerView{}, f)
	el := &fakeElevate{}
	s.proc.act.elevate = el.run
	row := fakeRow(f, 100)
	row.Services = []string{"Bad;Svc"}
	actReady(t, u, row)
	if actHas(s, "[Stop service]") || !actHas(s, "Service Bad;Svc: ") || !actHas(s, "nothing was done") {
		t.Fatalf("shown %q", s.proc.act.shown)
	}
	open(u, row, "svcstop/Bad;Svc")
	if s.proc.act.conf != nil || len(el.sent()) != 0 {
		t.Fatalf("a refused service opened or ran: %+v", el.sent())
	}
}

// A member with no row in the list has unchecked services, so the tree is not offered.
func TestTreeMemberNotListedRefuses(t *testing.T) {
	f := newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	s.proc.cur = []procRow{row} // the child started after the list
	actReady(t, u, row)
	const why = "End tree: child.exe (PID 101) is not in the process list yet, so its services can't be checked; try again in a few seconds."
	if actHas(s, "[End tree]") || !actHas(s, why) {
		t.Fatalf("shown %q", s.proc.act.shown)
	}
	open(u, row, "tree")
	if s.proc.act.conf != nil {
		t.Fatal("the tree opened a confirmation")
	}
}

func TestElevatedForTreeMembers(t *testing.T) {
	tg := actTarget{User: testUser}
	if elevatedFor("tree", tg, testUser, &actPrep{memberUsers: []string{testUser, testUser}}) {
		t.Fatal("own-user tree elevated")
	}
	if !elevatedFor("tree", tg, testUser, &actPrep{memberUsers: []string{testUser, `HOST\user2`}}) {
		t.Fatal("a tree with another user's member runs directly")
	}
	if !elevatedFor("tree", tg, testUser, &actPrep{memberUsers: []string{""}}) {
		t.Fatal("a tree with an unknown-user member runs directly")
	}
	if !elevatedFor("end", actTarget{User: `host\USER1`}, testUser, &actPrep{prot: "verify"}) || elevatedFor("end", actTarget{User: `host\USER1`}, testUser, &actPrep{}) {
		t.Fatal("end: verify must elevate, a same-user (any case) readable process must not")
	}
}

// A priority confirmation says in plain words what the new value may do, and warns for a process the desktop
// needs.
func TestPriorityConfirmExplains(t *testing.T) {
	f := newFake()
	f.procs[300] = &fakeProc{start: 4000, ppid: 1, name: "dwm.exe", cpu: 0x20, io: 2, mem: 5}
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	pickPrio(t, u, row, "cpu", 4)
	if !actHas(s, "CPU priority: Normal → High") || !actHas(s, "can take CPU from the window, audio and input") || actHas(s, desktopText) {
		t.Fatalf("panel %q", s.proc.act.shown)
	}
	answer(t, u, row, "Cancel")
	dwm := fakeRow(f, 300)
	actReady(t, u, dwm)
	pickPrio(t, u, dwm, "io", 0)
	if !actHas(s, "Disk priority: normal → very low") || !actHas(s, prioEffect["io"][0]) ||
		!actHas(s, "Windows needs this process; changing its priority may make the whole desktop slow or unresponsive.") {
		t.Fatalf("panel %q", s.proc.act.shown)
	}
	for _, pk := range prioKinds { // every offered value has its sentence
		for _, v := range pk.vals {
			if prioEffect[pk.k][v] == "" {
				t.Errorf("%s %d: no plain-words effect", pk.k, v)
			}
		}
	}
}

// A direct tree that ended something before a denial offers no elevated retry; one that ended nothing does.
func TestPartialTreeNoElevatedRetry(t *testing.T) {
	denied := fmt.Errorf("TerminateProcess: %w", windows.ERROR_ACCESS_DENIED)
	for _, c := range []struct {
		name  string
		deny  []int
		err   error
		offer bool
	}{
		{"partial", []int{101}, denied, false},
		{"nothing ended", []int{101, 100}, denied, true},
		{"denied only in the text", []int{101, 100}, errors.New("TerminateProcess: Access is denied."), false}, // no text coupling
	} {
		f := newFake()
		f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
		f.termErr = map[int]error{}
		for _, p := range c.deny {
			f.termErr[p] = c.err
		}
		t.Setenv("LOCALAPPDATA", t.TempDir())
		u, s := actUI(t, ServerView{}, f)
		row := fakeRow(f, 100)
		kid := fakeRow(f, 101)
		s.proc.cur = []procRow{row, kid}
		actReady(t, u, row)
		open(u, row, "tree")
		answer(t, u, row, forceLabel)
		actSettle(t, u, row)
		if got := s.proc.act.conf != nil && actHas(s, uacText); got != c.offer {
			t.Fatalf("%s: elevated offer %v, shown %q", c.name, got, s.proc.act.shown)
		}
	}
}

// A pick from a priority dropdown opens the action dialog over the window, naming the target (name,
// PID, start time) with the current and the new value, Cancel focused and Set priority the default; the actions line
// draws no confirmation of its own. Restart service opens the same kind of dialog.
func TestPriorityConfirmIsModal(t *testing.T) {
	stubKeys(t)
	f := newFake()
	f.procs[100].start = 133_900_000_000_000_000 // a FILETIME, so the start shows as a time
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	row.Services = []string{"Example Svc"}
	actReady(t, u, row)
	a, r := &s.proc.act, new(input.Router)
	drawActAt(u, r, row, time.Now())
	a.prioDD[0].items[len(a.prioDD[0].items)-len(prioKinds[0].vals)+1].Click() // CPU: Below normal
	drawActAt(u, r, row, time.Now())
	drawActAt(u, r, row, time.Now())
	m := &a.dlg
	if u.mdl != m || !m.open || !slices.Equal(m.labels, []string{"Cancel", prioBtn}) || m.cancel != 0 || m.primary != 1 {
		t.Fatalf("dialog open %v buttons %q cancel %d primary %d", m.open, m.labels, m.cancel, m.primary)
	}
	if !r.Source().Focused(&m.btns[0]) {
		t.Fatal("focus did not open on Cancel")
	}
	name := friendlyName(row, s.proc.svcNow)
	if want := "CPU priority — " + name + " (PID 100)"; m.title != want {
		t.Fatalf("title %q, want %q", m.title, want)
	}
	for _, w := range []string{"Target: " + name + " (exampleapp.exe) PID 100 started " + startText(row.Start, true, "15:04:05"),
		"CPU priority: Normal → Below normal", "[Cancel]", "[" + prioBtn + "]"} {
		if !actHas(s, w) {
			t.Errorf("dialog lacks %q: %q", w, a.shown)
		}
	}
	if actHas(s, "Actions: ") || actHas(s, "[Confirm]") || f.called("setCPU") {
		t.Fatalf("the line drew under the dialog or it acted: %q, calls %v", a.shown, f.calls)
	}
	answer(t, u, row, "Cancel")
	if a.conf != nil || m.open || f.called("setCPU") || !actHas(s, "CPU: "+ddLabel("Normal")) {
		t.Fatalf("after Cancel: open %v, %q, calls %v", m.open, a.shown, f.calls)
	}
	open(u, row, "svcrestart/Example Svc")
	if !m.open || !slices.Equal(m.labels, []string{"Cancel", restartBtn}) || m.primary != 1 || !actHas(s, "Restart service Example Svc") {
		t.Fatalf("restart: open %v buttons %q shown %q", m.open, m.labels, a.shown)
	}
}

// The dialog's guard holds for a priority: an Enter or Space within 300 ms of it, or an Enter held down since before
// it, answers nothing; Tab to Set priority and Enter after 300 ms sets it, once.
func TestPriorityModalGuard(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	f := newFake()
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	a, r := &s.proc.act, new(input.Router)
	stubKeys(t, key.NameReturn) // held from the pick
	t0 := time.Now()
	drawActAt(u, r, row, t0)
	a.prioDD[0].items[len(a.prioDD[0].items)-len(prioKinds[0].vals)+1].Click()
	drawActAt(u, r, row, t0)
	drawActAt(u, r, row, t0)
	m := &a.dlg
	if !m.open || !r.Source().Focused(&m.btns[0]) {
		t.Fatalf("dialog open %v, Cancel focused %v", m.open, r.Source().Focused(&m.btns[0]))
	}
	r.Source().Execute(key.FocusCmd{Tag: &m.btns[1]}) // even on Set priority
	drawActAt(u, r, row, t0)
	r.Queue(key.Event{Name: key.NameReturn, State: key.Press}) // the held key's auto-repeat, past the guard
	drawActAt(u, r, row, t0.Add(400*time.Millisecond))
	if !m.open || a.running() || f.called("setCPU") {
		t.Fatalf("a held Enter answered: open %v, calls %v", m.open, f.calls)
	}
	stubKeys(t)
	r.Queue(key.Event{Name: key.NameReturn, State: key.Release})
	drawActAt(u, r, row, t0.Add(410*time.Millisecond))
	m.openedAt = time.Now() // the dialog has just appeared: Enter and Space within 300 ms do nothing
	pressKey(r, key.NameReturn, 0)
	drawActAt(u, r, row, m.openedAt.Add(100*time.Millisecond))
	pressKey(r, key.NameSpace, 0)
	drawActAt(u, r, row, m.openedAt.Add(200*time.Millisecond))
	if !m.open || a.running() || f.called("setCPU") {
		t.Fatalf("Enter or Space within 300 ms answered: open %v, calls %v", m.open, f.calls)
	}
	if !r.Source().Focused(&m.btns[1]) {
		pressKey(r, key.NameTab, 0)
		drawActAt(u, r, row, m.openedAt.Add(250*time.Millisecond))
	}
	pressKey(r, key.NameReturn, 0)
	drawActAt(u, r, row, m.openedAt.Add(400*time.Millisecond))
	actSettle(t, u, row)
	n := 0
	f.locked(func() {
		for _, c := range f.calls {
			if c == "setCPU" {
				n++
			}
		}
	})
	if n != 1 || m.open {
		t.Fatalf("Enter on Set priority after 300 ms: setCPU %d times, open %v", n, m.open)
	}
}

// A priority dropdown in the real Processes view by keyboard: Space opens it, Down and Enter pick (the table under it
// keeps its selection), and the pick opens the dialog; Esc on an open list closes it and leaves the filter and the
// selection alone.
func TestPriorityDropdownKeys(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	s.proc.filter.SetText("app")
	s.proc.sel = idOf(a)
	act := &s.proc.act
	for i := 0; i < 300 && (act.prep == nil || len(act.prioDD[0].items) == 0); i++ {
		drawRouted(u, r)
		time.Sleep(5 * time.Millisecond)
	}
	d := &act.prioDD[0]
	key1 := func(n key.Name) { pressKey(r, n, 0); drawRouted(u, r); drawRouted(u, r) }
	r.Source().Execute(key.FocusCmd{Tag: &d.btn})
	drawRouted(u, r)
	key1(key.NameSpace)
	if !d.open {
		t.Fatal("Space did not open the CPU list")
	}
	key1(key.NameEscape)
	if d.open || s.proc.filter.Text() != "app" || s.proc.sel != idOf(a) {
		t.Fatalf("Esc: list open %v, filter %q, sel %v", d.open, s.proc.filter.Text(), s.proc.sel)
	}
	r.Source().Execute(key.FocusCmd{Tag: &d.btn})
	drawRouted(u, r)
	key1(key.NameSpace)
	key1(key.NameDownArrow) // Normal → Above normal
	if s.proc.sel != idOf(a) {
		t.Fatalf("Down reached the table: sel %v", s.proc.sel)
	}
	key1(key.NameReturn)
	m := &act.dlg
	if c := act.conf; !m.open || c == nil || c.req.Kind != "cpu" || c.req.Value != 3 || c.req.Target.PID != 100 || s.proc.sel != idOf(a) {
		t.Fatalf("dialog open %v, confirmation %+v, sel %v", m.open, c, s.proc.sel)
	}
	if f.called("setCPU") {
		t.Fatal("the pick acted before the dialog was answered")
	}
}

// An open priority list whose view goes away (it is no longer laid out) is closed and unregistered, so it stops
// taking the tab's Esc.
func TestDropdownClosedWhenViewChanges(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	s.proc.filter.SetText("app")
	s.proc.sel = idOf(a)
	act := &s.proc.act
	for i := 0; i < 300 && (act.prep == nil || len(act.prioDD[0].items) == 0); i++ {
		drawRouted(u, r)
		time.Sleep(5 * time.Millisecond)
	}
	d := &act.prioDD[0]
	r.Source().Execute(key.FocusCmd{Tag: &d.btn})
	drawRouted(u, r)
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if !d.open || u.dd != d {
		t.Fatalf("Space did not open the list: open %v, registered %v", d.open, u.dd == d)
	}
	s.lview = lvOverview
	for range 3 {
		drawRouted(u, r)
	}
	if d.open || u.dd != nil {
		t.Fatalf("a list no longer laid out stays open (%v) and registered (%v): it would keep taking Esc", d.open, u.dd != nil)
	}
}
