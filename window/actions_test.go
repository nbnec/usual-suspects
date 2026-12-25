package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// fakeProc is one synthetic process for fakeOps.
type fakeProc struct {
	start         uint64
	ppid          int
	name          string
	critical, ppl bool
	protErr       error // OpenProcess denied
	cpu, io, mem  uint32
	services      []string // the running services it hosts, as the SCM lists them
	windows       []topWin // its visible top-level windows
	closes        bool     // it exits when asked to close
}

// fakeOps is procOps over synthetic processes and services; calls records every call that reads protection or acts.
type fakeOps struct {
	procs    map[int]*fakeProc
	self     int
	reboot   map[string]bool
	stopErr  error
	startErr error
	calls    []string
	// openStart is the start a PID has when a handle is opened, if its process changed after createTime (PID reuse)
	openStart map[int]uint64
	setErr    error             // every set* fails with it (an unelevated window denied)
	block     chan struct{}     // set* waits for it to close (an action still running)
	termErr   map[int]error     // terminate of that PID fails with it
	svcErr    error             // pidServices fails with it
	postErr   map[uintptr]error // posting WM_CLOSE to that window fails with it
	// ctErrAfterAsk: once an ask was made, createTime fails with it (a snapshot that fails) while the process runs on
	ctErrAfterAsk, ctErr error
	mu                   sync.Mutex // procs, calls and ctErr: the run, the checks and the ask's wait read them off the test goroutine
}

// askClose runs the shared loop over the process's windows; a post is a recorded call, never a real message.
func (f *fakeOps) askClose(pid int, start uint64) (int, error) {
	p, err := f.open(pid, start)
	if err != nil {
		return 0, err
	}
	f.log("askClose " + strconv.Itoa(pid))
	n, err := askEach(p.windows, func(h uintptr) error {
		if err := f.postErr[h]; err != nil {
			return err
		}
		f.log(fmt.Sprintf("post %#x", h))
		return nil
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	if n > 0 && p.closes {
		delete(f.procs, pid)
	}
	f.ctErr = f.ctErrAfterAsk
	return n, err
}

// locked runs a test's change to f's processes under f.mu, for when a goroutine (the checks, the ask's wait) may read them.
func (f *fakeOps) locked(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// called reports whether s was logged, read under the lock: UI tests ask while checks and runs may still log.
func (f *fakeOps) called(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.calls, s)
}

func (f *fakeOps) log(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakeOps) createTime(pid int) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ctErr != nil {
		return 0, f.ctErr
	}
	if p := f.procs[pid]; p != nil {
		return p.start, nil
	}
	return 0, fmt.Errorf("process %d is %w", pid, errNotRunning)
}
func (f *fakeOps) selfPID() int { return f.self }
func (f *fakeOps) protection(pid int) (bool, bool, error) {
	f.log("protection " + strconv.Itoa(pid))
	f.mu.Lock()
	p := f.procs[pid]
	f.mu.Unlock()
	if p == nil {
		return false, false, errors.New("no such process")
	}
	return p.critical, p.ppl, p.protErr
}
func (f *fakeOps) snapshot() ([]procNode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []procNode
	for pid, p := range f.procs {
		out = append(out, procNode{PID: pid, PPID: p.ppid, Start: p.start, Name: p.name})
	}
	return out, nil
}

// open models the handle check: the start the process has when the handle is opened must be the expected one.
func (f *fakeOps) open(pid int, start uint64) (*fakeProc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.procs[pid]
	if p == nil {
		return nil, errors.New("OpenProcess: The parameter is incorrect.")
	}
	seen := p.start
	if s, ok := f.openStart[pid]; ok {
		seen = s
	}
	if seen != start {
		return nil, errChanged
	}
	return p, nil
}
func (f *fakeOps) terminate(pid int, start uint64) error {
	if _, err := f.open(pid, start); err != nil {
		return err
	}
	f.log("terminate " + strconv.Itoa(pid))
	if err := f.termErr[pid]; err != nil {
		return err
	}
	f.mu.Lock()
	delete(f.procs, pid)
	f.mu.Unlock()
	return nil
}
func (f *fakeOps) get(pid int, start uint64, v func(*fakeProc) uint32) (uint32, error) {
	p, err := f.open(pid, start)
	if err != nil {
		return 0, err
	}
	return v(p), nil
}
func (f *fakeOps) set(pid int, start uint64, name string, v func(*fakeProc)) error {
	p, err := f.open(pid, start)
	if err != nil {
		return err
	}
	if f.block != nil {
		<-f.block
	}
	f.log(name)
	if f.setErr != nil {
		return f.setErr
	}
	v(p)
	return nil
}
func (f *fakeOps) getCPU(pid int, st uint64) (uint32, error) {
	return f.get(pid, st, func(p *fakeProc) uint32 { return p.cpu })
}
func (f *fakeOps) setCPU(pid int, st uint64, c uint32) error {
	return f.set(pid, st, "setCPU", func(p *fakeProc) { p.cpu = c })
}
func (f *fakeOps) getIO(pid int, st uint64) (uint32, error) {
	return f.get(pid, st, func(p *fakeProc) uint32 { return p.io })
}
func (f *fakeOps) setIO(pid int, st uint64, l uint32) error {
	return f.set(pid, st, "setIO", func(p *fakeProc) { p.io = l })
}
func (f *fakeOps) getMem(pid int, st uint64) (uint32, error) {
	return f.get(pid, st, func(p *fakeProc) uint32 { return p.mem })
}
func (f *fakeOps) setMem(pid int, st uint64, l uint32) error {
	return f.set(pid, st, "setMem", func(p *fakeProc) { p.mem = l })
}
func (f *fakeOps) svcRebootsOnFailure(n string) (bool, error) {
	f.log("reboots " + n)
	return f.reboot[n], nil
}
func (f *fakeOps) svcStop(n string, wait time.Duration) error {
	f.log("stop " + n + " " + wait.String())
	return f.stopErr
}
func (f *fakeOps) svcStart(n string) error { f.log("start " + n); return f.startErr }
func (f *fakeOps) pidServices() (map[int][]string, error) {
	if f.svcErr != nil {
		return nil, f.svcErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	m := map[int][]string{}
	for pid, p := range f.procs {
		if len(p.services) > 0 {
			m[pid] = p.services
		}
	}
	return m, nil
}

// newFake has a synthetic app (PID 100) and the window (PID 900).
func newFake() *fakeOps {
	return &fakeOps{self: 900, procs: map[int]*fakeProc{
		100: {start: 1000, ppid: 1, name: "exampleapp.exe", cpu: 0x20, io: 2, mem: 5},
		900: {start: 500, ppid: 1, name: "usualsuspects.exe"},
	}}
}

func target(f *fakeOps, pid int) actTarget {
	p := f.procs[pid]
	return actTarget{PID: pid, Start: p.start, Tech: p.name}
}

func TestActRefusesChangedStart(t *testing.T) {
	f := newFake()
	tg := target(f, 100)
	tg.Start = 999 // the row's process exited and its PID was reused
	for _, k := range []actKind{"end", "tree", "cpu", "io", "mem", "svcstop", "svcrestart"} {
		r := act(f, actRequest{Kind: k, Target: tg, Value: 2})
		if r.OK || !strings.Contains(r.Text, "exited") {
			t.Errorf("%s: %+v, want a refusal naming the exited process", k, r)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("calls %v, want none", f.calls)
	}
}

func TestTreeSkipsOlderChildOfReusedPID(t *testing.T) {
	f := newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
	f.procs[102] = &fakeProc{start: 1200, ppid: 101, name: "grandchild.exe"}
	f.procs[103] = &fakeProc{start: 900, ppid: 100, name: "older.exe"}     // parent PID 100 was someone else's when it started
	f.procs[104] = &fakeProc{start: 1150, ppid: 103, name: "olderkid.exe"} // under the older one, so not ours either
	f.procs[105] = &fakeProc{start: 1050, ppid: 101, name: "early.exe"}    // started before 101: level two applies it too
	m, why := treeMembers(f, target(f, 100))
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	var got []int
	for _, n := range m {
		got = append(got, n.PID)
	}
	slices.Sort(got)
	if !slices.Equal(got, []int{101, 102}) {
		t.Errorf("members %v, want [101 102]", got)
	}
}

func TestTreeRefusesSelfDescendant(t *testing.T) {
	f := newFake()
	f.procs[900].ppid, f.procs[900].start = 100, 2000
	if _, why := treeMembers(f, target(f, 100)); !strings.Contains(why, "usualsuspects") {
		t.Errorf("reason %q, want the window named", why)
	}
	r := act(f, actRequest{Kind: "tree", Target: target(f, 100), Members: []procNode{{PID: 900, Start: 2000, Name: "usualsuspects.exe", Depth: 1}}})
	if r.OK || slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "terminate") }) {
		t.Errorf("act ended a tree holding the window: %+v %v", r, f.calls)
	}
}

func TestTreeRefusesCriticalMember(t *testing.T) {
	f := newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe", critical: true}
	if _, why := treeMembers(f, target(f, 100)); why == "" || why == "verify" {
		t.Errorf("reason %q, want a refusal", why)
	}
	r := act(f, actRequest{Kind: "tree", Target: target(f, 100), Members: []procNode{{PID: 101, Start: 1100, Name: "child.exe", Depth: 1}}})
	if r.OK || len(f.procs) != 3 {
		t.Errorf("act ended a tree with a critical member: %+v", r)
	}
}

func TestTreeOrder(t *testing.T) {
	f := newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
	f.procs[102] = &fakeProc{start: 1200, ppid: 101, name: "grandchild.exe"}
	f.procs[103] = &fakeProc{start: 1300, ppid: 100, name: "second.exe"}
	f.procs[104] = &fakeProc{start: 1400, ppid: 100, name: "gone.exe"}
	m, why := treeMembers(f, target(f, 100))
	if why != "" || len(m) != 4 {
		t.Fatalf("members %v, reason %q", m, why)
	}
	delete(f.procs, 104) // exits between the confirmation and the click
	f.calls = nil
	r := act(f, actRequest{Kind: "tree", Target: target(f, 100), Members: m})
	var ends []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "terminate") {
			ends = append(ends, c)
		}
	}
	if !r.OK || len(ends) != 4 || ends[0] != "terminate 102" || ends[3] != "terminate 100" {
		t.Errorf("result %+v, ends %v: want 102 first and the root last", r, ends)
	}
	if !strings.Contains(r.Text, "gone.exe") {
		t.Errorf("text %q does not name the skipped member", r.Text)
	}
}

func TestEndRefusesRebootOnFailureHost(t *testing.T) {
	f := newFake()
	f.reboot = map[string]bool{"ExampleSvc": true}
	tg := target(f, 100)
	tg.Services = []string{"OtherSvc", "ExampleSvc"}
	if why := endReason(f, tg); !strings.Contains(why, "ExampleSvc") {
		t.Errorf("reason %q, want ExampleSvc named", why)
	}
	tg.Service = "ExampleSvc"
	for _, k := range []actKind{"end", "svcstop", "svcrestart"} {
		if r := act(f, actRequest{Kind: k, Target: tg}); r.OK {
			t.Errorf("%s allowed: %+v", k, r)
		}
	}
	if slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "terminate") || strings.HasPrefix(c, "stop") }) {
		t.Errorf("calls %v", f.calls)
	}
}

func TestEndRefusesNeverStoppedHost(t *testing.T) {
	f := newFake()
	tg := target(f, 100)
	tg.Services = []string{"rpcss"} // case-insensitive
	tg.Service = "rpcss"
	if why := endReason(f, tg); why == "" || why == "verify" {
		t.Errorf("reason %q, want a refusal", why)
	}
	if r := act(f, actRequest{Kind: "svcstop", Target: tg}); r.OK {
		t.Errorf("svcstop allowed: %+v", r)
	}
	if slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "protection") || strings.HasPrefix(c, "stop") }) {
		t.Errorf("calls %v: the never-stopped set needs no access", f.calls)
	}
}

func TestSystemRowOffersElevated(t *testing.T) {
	f := newFake()
	f.procs[200] = &fakeProc{start: 3000, ppid: 1, name: "examplesvc.exe", protErr: errors.New("OpenProcess: Access is denied."), cpu: 0x20}
	if why := endReason(f, target(f, 200)); why != "verify" {
		t.Errorf("reason %q, want verify", why)
	}
	if r := act(f, actRequest{Kind: "end", Target: target(f, 200)}); r.OK || r.Text != "verify" {
		t.Errorf("end: %+v, want the verify refusal", r)
	}
	r := act(f, actRequest{Kind: "cpu", Target: target(f, 200), Value: 1})
	if !r.OK || f.procs[200].cpu != cpuClasses[1].Class {
		t.Errorf("cpu: %+v, want priority allowed", r)
	}
}

func TestPPLRefusedBeforeUACWhenOpenable(t *testing.T) {
	f := newFake()
	f.procs[200] = &fakeProc{start: 3000, ppid: 1, name: "exampleppl.exe", ppl: true, io: 2}
	if why := endReason(f, target(f, 200)); !strings.Contains(why, "Windows protects this process") {
		t.Errorf("end reason %q", why)
	}
	for _, k := range []actKind{"cpu", "io", "mem"} {
		r := act(f, actRequest{Kind: k, Target: target(f, 200), Value: 1})
		if r.OK || !strings.Contains(r.Text, "Windows protects this process") {
			t.Errorf("%s: %+v", k, r)
		}
	}
	if slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "set") }) {
		t.Errorf("calls %v", f.calls)
	}
}

func TestNamesBeforeProtection(t *testing.T) {
	f := newFake()
	for i, n := range []string{"csrss.exe", "CSRSS.EXE", "Memory Compression", "dwm.exe", "lsass"} {
		pid := 300 + i
		f.procs[pid] = &fakeProc{start: 4000, ppid: 1, name: n, protErr: errors.New("OpenProcess: Access is denied.")}
		why := endReason(f, target(f, pid))
		if why == "" || why == "verify" {
			t.Errorf("%s: reason %q, want a refusal", n, why)
		}
	}
	for _, pid := range []int{0, 4} {
		f.procs[pid] = &fakeProc{start: 1, name: "x.exe", protErr: errors.New("denied")}
		if why := endReason(f, target(f, pid)); why == "" || why == "verify" {
			t.Errorf("pid %d: reason %q", pid, why)
		}
	}
	if why := endReason(f, target(f, 900)); why == "" || why == "verify" {
		t.Errorf("self: reason %q", why)
	}
	if len(f.calls) != 0 {
		t.Errorf("calls %v, want none: names, PIDs and self need no access", f.calls)
	}
}

func TestValueRangeChecked(t *testing.T) {
	bad := map[actKind][]int{"cpu": {-1, 5}, "io": {-1, 3}, "mem": {0, 6}}
	for k, vs := range bad {
		for _, v := range vs {
			f := newFake()
			if r := act(f, actRequest{Kind: k, Target: target(f, 100), Value: v}); r.OK || len(f.calls) != 0 {
				t.Errorf("%s %d: %+v, calls %v", k, v, r, f.calls)
			}
		}
	}
	good := map[actKind][2]int{"cpu": {0, 4}, "io": {0, 2}, "mem": {1, 5}}
	for k, vs := range good {
		for _, v := range vs {
			f := newFake()
			if r := act(f, actRequest{Kind: k, Target: target(f, 100), Value: v}); !r.OK || r.Before == "" || r.After == "" {
				t.Errorf("%s %d: %+v", k, v, r)
			}
		}
	}
	if len(cpuClasses) != 5 || slices.ContainsFunc(cpuClasses, func(c struct {
		Name  string
		Class uint32
	}) bool {
		return c.Class == 0x100 // REALTIME_PRIORITY_CLASS
	}) {
		t.Errorf("cpuClasses %v", cpuClasses)
	}
}

func TestServiceRestartStopTimeout(t *testing.T) {
	f := newFake()
	f.stopErr = errors.New("service ExampleSvc did not stop within 30s")
	tg := target(f, 100)
	tg.Services, tg.Service = []string{"ExampleSvc"}, "ExampleSvc"
	r := act(f, actRequest{Kind: "svcrestart", Target: tg})
	if r.OK || f.called("start ExampleSvc") || !f.called("stop ExampleSvc 30s") {
		t.Errorf("result %+v, calls %v", r, f.calls)
	}
	f.stopErr, f.calls = nil, nil
	if r := act(f, actRequest{Kind: "svcrestart", Target: tg}); !r.OK || !slices.Equal(f.calls[len(f.calls)-2:], []string{"stop ExampleSvc 30s", "start ExampleSvc"}) {
		t.Errorf("restart: %+v, calls %v", r, f.calls)
	}
	tg.Service = "NotThisRowsSvc"
	if r := act(f, actRequest{Kind: "svcstop", Target: tg}); r.OK {
		t.Errorf("stopped a service the row does not host: %+v", r)
	}
}

// A stop, or a restart whose start failed, leaves the service stopped: act's result carries the command that starts
// it again, single-quoted for PowerShell, for the window and the helper alike.
func TestServiceStartHint(t *testing.T) {
	f := newFake()
	tg := target(f, 100)
	tg.Services, tg.Service = []string{"Example Svc (x64)"}, "Example Svc (x64)"
	const hint = " To start it again, in an elevated PowerShell 7: Start-Service -Name 'Example Svc (x64)'"
	if r := act(f, actRequest{Kind: "svcstop", Target: tg}); !r.OK || r.Text != "Stopped the service Example Svc (x64)."+hint {
		t.Errorf("stop: %+v", r)
	}
	if r := act(f, actRequest{Kind: "svcrestart", Target: tg}); !r.OK || strings.Contains(r.Text, "Start-Service") {
		t.Errorf("restart: %+v", r)
	}
	f.startErr = errors.New("StartService: The service did not respond.")
	if r := act(f, actRequest{Kind: "svcrestart", Target: tg}); r.OK || !strings.HasSuffix(r.Text, hint) {
		t.Errorf("restart, start failed: %+v", r)
	}
	f.startErr, f.stopErr = nil, errors.New("service did not stop within 30s")
	if r := act(f, actRequest{Kind: "svcrestart", Target: tg}); r.OK || strings.Contains(r.Text, "Start-Service") {
		t.Errorf("restart, stop failed (still running): %+v", r)
	}
}

func TestOpenVPNAllowed(t *testing.T) {
	f := newFake()
	for i, n := range []string{"OpenVPNConnect.exe", "agent_ovpnconnect.exe", "ovpnhelper_service.exe"} {
		pid := 400 + i
		f.procs[pid] = &fakeProc{start: 5000, ppid: 1, name: n}
		tg := target(f, pid)
		if i > 0 {
			tg.Services = []string{strings.TrimSuffix(n, ".exe")}
		}
		if why := endReason(f, tg); why != "" {
			t.Errorf("%s: reason %q, want End offered", n, why)
		}
	}
}

func TestActRefusesStartChangedAtOpen(t *testing.T) {
	for _, k := range []actKind{"end", "tree", "cpu", "io", "mem"} {
		f := newFake()
		tg := target(f, 100)
		f.openStart = map[int]uint64{100: 7777} // reused between the identity check and the handle
		r := act(f, actRequest{Kind: k, Target: tg, Value: 1})
		if r.OK || !strings.Contains(r.Text, "the process changed since you confirmed") {
			t.Errorf("%s: %+v", k, r)
		}
		if slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "terminate") || strings.HasPrefix(c, "set") }) {
			t.Errorf("%s: calls %v, want no action", k, f.calls)
		}
	}
	f := newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
	f.openStart = map[int]uint64{101: 7777}
	r := act(f, actRequest{Kind: "tree", Target: target(f, 100), Members: []procNode{{PID: 101, Start: 1100, Name: "child.exe", Depth: 1}}})
	if r.OK || f.called("terminate 101") || !strings.Contains(r.Text, "changed since you confirmed") {
		t.Errorf("tree member: %+v, calls %v", r, f.calls)
	}
}

// A root that is not in the snapshot with its start is refused, at the confirmation and at the click.
func TestTreeRefusesChangedRoot(t *testing.T) {
	f := newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
	tg := target(f, 100)
	tg.Start = 999
	if m, why := treeMembers(f, tg); m != nil || !strings.Contains(why, "is no longer the same process; nothing was done.") || strings.Contains(why, "confirmed") {
		t.Fatalf("members %v, reason %q", m, why)
	}
	delete(f.procs, 100) // the root exits after the click's identity check
	if m, why := treeMembers(f, actTarget{PID: 100, Start: 1000, Tech: "exampleapp.exe"}); m != nil || !strings.Contains(why, "is no longer the same process") {
		t.Fatalf("root gone: members %v, reason %q", m, why)
	}
}

// The click derives membership again. A confirmed member that left the tree (its parent PID now another process's)
// is skipped and named; a process that joined after the confirmation is not ended.
func TestTreeRederivedAtClick(t *testing.T) {
	f := newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
	f.procs[102] = &fakeProc{start: 1200, ppid: 100, name: "moved.exe"}
	m, why := treeMembers(f, target(f, 100))
	if why != "" || len(m) != 2 {
		t.Fatalf("members %v, reason %q", m, why)
	}
	f.procs[102].ppid = 1                                                  // reparented: no longer in the tree
	f.procs[103] = &fakeProc{start: 1300, ppid: 100, name: "newcomer.exe"} // started after the confirmation
	f.calls = nil
	r := act(f, actRequest{Kind: "tree", Target: target(f, 100), Members: m})
	if f.called("terminate 102") || f.called("terminate 103") || !f.called("terminate 101") {
		t.Fatalf("calls %v", f.calls)
	}
	if !strings.Contains(r.Text, "moved.exe (PID 102)") || strings.Contains(r.Text, "newcomer") {
		t.Fatalf("text %q", r.Text)
	}
}

// A tree whose protection can't be read unelevated keeps its members for the confirmation.
func TestTreeVerifyKeepsMembers(t *testing.T) {
	f := newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe", protErr: errors.New("OpenProcess: Access is denied.")}
	if m, why := treeMembers(f, target(f, 100)); why != "verify" || len(m) != 1 {
		t.Fatalf("members %v, reason %q", m, why)
	}
}

// Denied comes from the error value (ERROR_ACCESS_DENIED or STATUS_ACCESS_DENIED), never its text; Ended counts the
// processes actually ended.
func TestActDeniedEnded(t *testing.T) {
	denied := fmt.Errorf("TerminateProcess: %w", windows.ERROR_ACCESS_DENIED)
	f := newFake()
	if r := act(f, actRequest{Kind: "end", Target: target(f, 100)}); !r.OK || r.Ended != 1 || r.Denied {
		t.Errorf("end: %+v", r)
	}
	for _, c := range []struct {
		err    error
		denied bool
	}{{denied, true}, {errors.New("TerminateProcess: Access is denied."), false}, {fmt.Errorf("x: %w", windows.STATUS_ACCESS_DENIED), true}} {
		f = newFake()
		f.termErr = map[int]error{100: c.err}
		if r := act(f, actRequest{Kind: "end", Target: target(f, 100)}); r.OK || r.Ended != 0 || r.Denied != c.denied {
			t.Errorf("end %v: %+v", c.err, r)
		}
	}
	f = newFake()
	f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
	f.termErr = map[int]error{100: denied}
	r := act(f, actRequest{Kind: "tree", Target: target(f, 100), Members: []procNode{{PID: 101, PPID: 100, Start: 1100, Name: "child.exe", Depth: 1}}})
	if r.OK || r.Ended != 1 || !r.Denied {
		t.Errorf("partial tree: %+v", r)
	}
	f = newFake()
	f.setErr = fmt.Errorf("SetPriorityClass: %w", windows.ERROR_ACCESS_DENIED)
	if r := act(f, actRequest{Kind: "cpu", Target: target(f, 100), Value: 1}); r.OK || !r.Denied {
		t.Errorf("cpu: %+v", r)
	}
}
