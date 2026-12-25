package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// mainEnv makes TestMain run the real main() in a re-exec of this test binary (main's -act dispatch exits).
const mainEnv = "USUALSUSPECTS_TEST_MAIN"

// setTemp points %TEMP% (and TMP, which os.TempDir reads first) at a fresh folder.
func setTemp(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("TMP", d)
	t.Setenv("TEMP", d)
	return d
}

func exitCode(t *testing.T, err error) int {
	t.Helper()
	var ee *exec.ExitError
	if err == nil {
		return 0
	}
	if !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return ee.ExitCode()
}

func TestActMainArgs(t *testing.T) {
	tmp := setTemp(t)
	_, tg := pingChild(t)
	res := filepath.Join(tmp, "usualsuspects-act-0123456789abcdef0123456789abcdef.json")
	pid, start := strconv.Itoa(tg.PID), strconv.FormatUint(tg.Start, 10)
	cpu := func(result string) []string {
		return []string{"-kind", "cpu", "-pid", pid, "-start", start, "-value", "1", "-result", result}
	}
	for _, c := range []struct {
		name     string
		args     []string
		existing bool
	}{
		{"bad kind", []string{"-kind", "kill", "-pid", pid, "-start", start, "-value", "1", "-result", res}, false},
		{"outside TEMP", cpu(filepath.Join(t.TempDir(), filepath.Base(res))), false},
		{"existing file", cpu(res), true},
		{"service with a disallowed character", []string{"-kind", "svcstop", "-pid", pid, "-start", start, "-service", "Example;Svc", "-result", res}, false},
		{"pid not digits", []string{"-kind", "cpu", "-pid", "0x10", "-start", start, "-value", "1", "-result", res}, false},
		{"bad result name", cpu(filepath.Join(tmp, "usualsuspects-act-x.json")), false},
		{"stray argument", append(cpu(res), "extra"), false},
	} {
		os.Remove(res)
		if c.existing {
			os.WriteFile(res, []byte("x"), 0o644)
		}
		if got := actMain(c.args); got != 3 {
			t.Errorf("%s: exit %d, want 3", c.name, got)
		}
		b, err := os.ReadFile(res)
		if c.existing && string(b) != "x" || !c.existing && err == nil {
			t.Errorf("%s: result file %q, %v", c.name, b, err)
		}
		if out := c.args[len(c.args)-1]; !c.existing && out != res {
			if _, err := os.Stat(out); err == nil {
				t.Errorf("%s: wrote %s", c.name, out)
			}
		}
	}
	if got, err := (winOps{}).getCPU(tg.PID, tg.Start); err != nil || got != 0x20 {
		t.Errorf("CPU class %#x %v: a refused call acted", got, err)
	}
}

func TestActMainRoundTrip(t *testing.T) {
	tmp := setTemp(t)
	_, tg := pingChild(t)
	res := filepath.Join(tmp, "usualsuspects-act-00000000000000000000000000000001.json")
	args := []string{"-kind", "cpu", "-pid", strconv.Itoa(tg.PID), "-start", strconv.FormatUint(tg.Start, 10), "-value", "1", "-result", res}
	if got := actMain(args); got != 0 {
		t.Fatalf("exit %d", got)
	}
	b, err := os.ReadFile(res)
	if err != nil {
		t.Fatal(err)
	}
	var r actResult
	if err := json.Unmarshal(b, &r); err != nil || !r.OK || r.After != "Below normal" || r.Denied {
		t.Fatalf("result %s %v", b, err)
	}
	if got, err := (winOps{}).getCPU(tg.PID, tg.Start); err != nil || got != cpuClasses[1].Class {
		t.Errorf("CPU class %#x %v", got, err)
	}
}

// seam points the helper at this test binary (so the hash check passes) and shellExecEx at f.
func seam(t *testing.T, f func(exe, params string, hwnd uintptr) (windows.Handle, error)) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h, s := actHelper, shellExecEx
	actHelper, shellExecEx = self, f
	t.Cleanup(func() { actHelper, shellExecEx = h, s })
}

// started starts c and returns a handle to it, as ShellExecuteEx would; the child is killed at cleanup.
func started(t *testing.T, c *exec.Cmd) windows.Handle {
	t.Helper()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(c.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

var someReq = actRequest{Kind: "cpu", Target: actTarget{PID: 4242, Start: 1, Tech: "example.exe"}, Value: 1}

func TestRunElevatedCancelled(t *testing.T) {
	setTemp(t)
	seam(t, func(string, string, uintptr) (windows.Handle, error) { return 0, windows.ERROR_CANCELLED })
	if r := runElevated(someReq, 1, time.Second); r.OK || !strings.Contains(r.Text, "cancelled at the UAC prompt") {
		t.Fatalf("%+v", r)
	}
}

func TestRunElevatedExitedNoResult(t *testing.T) {
	setTemp(t)
	// Only 3 (the helper refused its arguments) says nothing was done; 1 (the result write failed), 2 (a Go panic or
	// fatal error) and 0 without a readable file may follow the action.
	const unknown = "and no readable result; result unknown: it may still have happened; check the process list."
	for _, c := range []struct{ code, want string }{
		{"3", "helper exited with code 3: it refused its arguments (for example, %TEMP% differs for the administrator account); nothing was done."},
		{"2", "helper exited with code 2 " + unknown},
		{"1", "helper exited with code 1 " + unknown},
		{"0", "helper exited with code 0 " + unknown},
	} {
		seam(t, func(string, string, uintptr) (windows.Handle, error) {
			return started(t, exec.Command(`C:\Windows\System32\cmd.exe`, "/c", "exit "+c.code)), nil
		})
		if r := runElevated(someReq, 1, 10*time.Second); r.OK || !strings.Contains(r.Text, c.want) || c.code != "3" && strings.Contains(r.Text, "nothing was done") {
			t.Fatalf("exit %s: %+v", c.code, r)
		}
	}
}

func TestRunElevatedNoResult(t *testing.T) {
	setTemp(t)
	seam(t, func(string, string, uintptr) (windows.Handle, error) {
		return started(t, exec.Command(`C:\Windows\System32\PING.EXE`, "-n", "30", "127.0.0.1")), nil
	})
	if r := runElevated(someReq, 1, 300*time.Millisecond); r.OK || !strings.Contains(r.Text, "result unknown: it may still have happened; check the process list") {
		t.Fatalf("%+v", r)
	}
}

// The whole path without UAC: the params go through a real command line to this binary's main, whose -act changes the
// test's own child, and the result file is read and removed.
func TestRunElevatedRoundTrip(t *testing.T) {
	tmp := setTemp(t)
	_, tg := pingChild(t)
	seamMain(t)
	r := runElevated(actRequest{Kind: "cpu", Target: tg, Value: 1}, 1, 30*time.Second)
	if !r.OK || r.After != "Below normal" {
		t.Fatalf("%+v", r)
	}
	if got, err := (winOps{}).getCPU(tg.PID, tg.Start); err != nil || got != cpuClasses[1].Class {
		t.Errorf("CPU class %#x %v", got, err)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "usualsuspects-act-*.json")); len(left) != 0 {
		t.Errorf("result file left: %v", left)
	}
}

// seamMain makes the seam start this test binary's real main with the params on a real command line, unelevated.
func seamMain(t *testing.T) {
	t.Helper()
	seam(t, func(exe, params string, hwnd uintptr) (windows.Handle, error) {
		c := exec.Command(exe)
		c.SysProcAttr = &syscall.SysProcAttr{CmdLine: windows.EscapeArg(exe) + " " + params}
		c.Env = append(os.Environ(), mainEnv+"=1")
		return started(t, c), nil
	})
}

// A real service name with spaces and parentheses passes the helper's arguments; the helper's own SCM read then
// finds that the test's child hosts no such service, and nothing is stopped.
func TestRunElevatedServiceNameRoundTrip(t *testing.T) {
	setTemp(t)
	_, tg := pingChild(t)
	seamMain(t)
	for _, name := range []string{"Steam Client Service", "Intel(R) Example QC"} {
		tg.Service = name
		r := runElevated(actRequest{Kind: "svcstop", Target: tg}, 1, 30*time.Second)
		if r.OK || r.Text != procLabel(tg.Tech, tg.PID)+" does not host the service "+name+"." {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// A service name outside the pattern never reaches the prompt.
func TestRunElevatedServiceNameRefused(t *testing.T) {
	seam(t, func(string, string, uintptr) (windows.Handle, error) {
		t.Fatal("prompted for a bad service name")
		return 0, nil
	})
	r := runElevated(actRequest{Kind: "svcstop", Target: actTarget{PID: 4242, Start: 1, Service: "Bad;Svc"}}, 1, time.Second)
	if r.OK || !strings.Contains(r.Text, "nothing was done") || !strings.Contains(r.Text, "Bad;Svc") {
		t.Fatalf("%+v", r)
	}
}

// The result folder is checked by its final path through a handle, so a %TEMP% that is a junction is refused.
func TestActMainTempJunctionRefused(t *testing.T) {
	_, tg := pingChild(t)
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if out, err := exec.Command(`C:\Windows\System32\cmd.exe`, "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v %s", err, out)
	}
	t.Setenv("TMP", link)
	t.Setenv("TEMP", link)
	res := filepath.Join(link, "usualsuspects-act-0123456789abcdef0123456789abcdef.json")
	args := []string{"-kind", "cpu", "-pid", strconv.Itoa(tg.PID), "-start", strconv.FormatUint(tg.Start, 10), "-value", "1", "-result", res}
	if got := actMain(args); got != 3 {
		t.Fatalf("exit %d, want 3", got)
	}
	if ents, _ := os.ReadDir(target); len(ents) != 0 {
		t.Errorf("wrote through the junction: %v", ents)
	}
	if got, err := (winOps{}).getCPU(tg.PID, tg.Start); err != nil || got != 0x20 {
		t.Errorf("CPU class %#x %v: acted", got, err)
	}
}

func TestPsQuote(t *testing.T) {
	if got := psQuote("Example's Svc"); got != "'Example''s Svc'" {
		t.Fatalf("%s", got)
	}
}

func TestRunElevatedNoWindow(t *testing.T) {
	seam(t, func(string, string, uintptr) (windows.Handle, error) {
		t.Fatal("prompted without a window")
		return 0, nil
	})
	if r := runElevated(someReq, 0, time.Second); r.OK || !strings.Contains(r.Text, "no window") {
		t.Fatalf("%+v", r)
	}
}

func TestStaleHelperRefused(t *testing.T) {
	seam(t, func(string, string, uintptr) (windows.Handle, error) {
		t.Fatal("prompted with a stale helper")
		return 0, nil
	})
	old := filepath.Join(t.TempDir(), "usualsuspects.exe")
	os.WriteFile(old, []byte("an older build"), 0o644)
	for _, p := range []string{old, filepath.Join(t.TempDir(), "missing.exe")} {
		actHelper = p
		if r := runElevated(someReq, 1, time.Second); r.OK || r.Text != staleText {
			t.Errorf("%s: %+v", p, r)
		}
	}
	const want = `Administrator actions need the installed build. Reinstall in an elevated PowerShell 7: & '<the folder you installed from>\install.ps1'`
	if staleText != want {
		t.Errorf("staleText %q", staleText)
	}
}

// -act is main's first statement: bad arguments exit 3 before anything creates %LOCALAPPDATA%\usualsuspects.
func TestActDispatchFirst(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	la := t.TempDir()
	c := exec.Command(self, "-act", "-kind", "bogus")
	c.Env = append(os.Environ(), mainEnv+"=1", "LOCALAPPDATA="+la)
	if got := exitCode(t, c.Run()); got != 3 {
		t.Fatalf("exit %d, want 3", got)
	}
	if _, err := os.Stat(filepath.Join(la, "usualsuspects")); !os.IsNotExist(err) {
		t.Fatalf("%%LOCALAPPDATA%%\\usualsuspects: %v", err)
	}
}

// The helper trusts the request for nothing but the PID, start, kind, value, service name and member set: the name and
// services are its own reads, every rule runs again, and members are only the requested ones still in the fresh tree.
func TestHelperRechecks(t *testing.T) {
	tree := func() *fakeOps {
		f := newFake()
		f.procs[101] = &fakeProc{start: 1100, ppid: 100, name: "child.exe"}
		f.procs[102] = &fakeProc{start: 1200, ppid: 100, name: "child2.exe"}
		return f
	}
	asked := map[procID]bool{{101, 1100}: true, {555, 1}: true} // 555: not in the tree, never added
	f := tree()
	r := helperAct(f, helperArgs{kind: "tree", pid: 100, start: 1000, members: asked})
	if !r.OK || r.Ended != 2 || f.procs[102] == nil || f.procs[101] != nil || f.procs[100] != nil {
		t.Fatalf("tree: %+v, calls %v", r, f.calls)
	}
	if !strings.Contains(r.Text, "exampleapp.exe") {
		t.Errorf("name not from the snapshot: %q", r.Text)
	}

	f = tree()
	f.procs[102].services = []string{"RpcSs"} // a member's own service, read by the helper itself
	if r := helperAct(f, helperArgs{kind: "tree", pid: 100, start: 1000, members: asked}); r.OK || !strings.Contains(r.Text, "child2.exe (PID 102) is in this tree") {
		t.Fatalf("member service: %+v", r)
	}

	f = tree()
	f.svcErr = errors.New("OpenSCManager: example failure")
	for _, k := range []actKind{"tree", "end", "svcstop"} {
		if r := helperAct(f, helperArgs{kind: k, pid: 100, start: 1000, service: "ExampleSvc"}); r.OK || !strings.Contains(r.Text, "example failure") {
			t.Errorf("%s with services unreadable: %+v", k, r)
		}
	}

	f = tree()
	f.procs[100].services = []string{"EventLog"}
	if r := helperAct(f, helperArgs{kind: "end", pid: 100, start: 1000}); r.OK || !strings.Contains(r.Text, "EventLog") {
		t.Errorf("own service: %+v", r)
	}
	if r := helperAct(f, helperArgs{kind: "svcstop", pid: 100, start: 1000, service: "ExampleSvc"}); r.OK || !strings.Contains(r.Text, "does not host") {
		t.Errorf("service not hosted: %+v", r)
	}
	if r := helperAct(f, helperArgs{kind: "end", pid: 100, start: 999}); r.OK || !strings.Contains(r.Text, "exited") {
		t.Errorf("changed start: %+v", r)
	}
	if f.procs[100] == nil || len(f.calls) > 0 && strings.Contains(strings.Join(f.calls, ","), "terminate") {
		t.Fatalf("acted: %v", f.calls)
	}
}
