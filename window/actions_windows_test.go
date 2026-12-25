package main

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// pingChild starts the only process these tests act on: a PING.EXE of their own, killed at cleanup.
func pingChild(t *testing.T) (*exec.Cmd, actTarget) {
	t.Helper()
	c := exec.Command(`C:\Windows\System32\PING.EXE`, "-n", "30", "127.0.0.1")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	st, err := winOps{}.createTime(c.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	return c, actTarget{PID: c.Process.Pid, Start: st, Tech: "PING.EXE"}
}

func TestRealEnd(t *testing.T) {
	c, tg := pingChild(t)
	if r := act(winOps{}, actRequest{Kind: "end", Target: tg}); !r.OK {
		t.Fatalf("end: %+v", r)
	}
	if err := c.Wait(); err == nil || c.ProcessState.ExitCode() != 1 {
		t.Errorf("child exit %v, want TerminateProcess's code 1", c.ProcessState)
	}
}

func TestRealCPUClass(t *testing.T) {
	_, tg := pingChild(t)
	for i, c := range cpuClasses {
		if r := act(winOps{}, actRequest{Kind: "cpu", Target: tg, Value: i}); !r.OK || r.After != c.Name {
			t.Errorf("%s: %+v", c.Name, r)
		}
		if got, err := (winOps{}).getCPU(tg.PID, tg.Start); err != nil || got != c.Class {
			t.Errorf("%s: read back %#x %v", c.Name, got, err)
		}
	}
}

func TestRealIOPriority(t *testing.T) {
	_, tg := pingChild(t)
	o := winOps{}
	for lvl := uint32(0); lvl <= 2; lvl++ {
		if err := o.setIO(tg.PID, tg.Start, lvl); err != nil {
			t.Fatalf("set %d: %v", lvl, err)
		}
		if got, err := o.getIO(tg.PID, tg.Start); err != nil || got != lvl {
			t.Errorf("level %d: read back %d %v", lvl, got, err)
		}
	}
	if err := o.setIO(tg.PID, tg.Start, 3); err == nil || !strings.Contains(err.Error(), "A required privilege is not held") {
		t.Errorf("level 3: %v, want the privilege refusal", err)
	}
}

func TestRealMemPriority(t *testing.T) {
	_, tg := pingChild(t)
	o := winOps{}
	for lvl := uint32(1); lvl <= 5; lvl++ {
		if err := o.setMem(tg.PID, tg.Start, lvl); err != nil {
			t.Fatalf("set %d: %v", lvl, err)
		}
		if got, err := o.getMem(tg.PID, tg.Start); err != nil || got != lvl {
			t.Errorf("level %d: read back %d %v", lvl, got, err)
		}
	}
}

// TestRealCreateTimeMatchesSnapshot reads the child's CreateTime with the collector's own offsets
// (daybook/sample/winproc.go: offNext 0, offCreate 32, offPID 80) and with GetProcessTimes.
func TestRealCreateTimeMatchesSnapshot(t *testing.T) {
	c, tg := pingChild(t)
	buf := make([]byte, 4<<20)
	var need uint32
	if err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &need); err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	var snap uint64
	for off := 0; ; {
		e := buf[off:]
		if int(le.Uint64(e[80:])) == c.Process.Pid {
			snap = le.Uint64(e[32:])
		}
		next := int(le.Uint32(e))
		if next == 0 {
			break
		}
		off += next
	}
	if snap == 0 || snap != tg.Start {
		t.Errorf("createTime %d, snapshot %d", tg.Start, snap)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(c.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	var cr, ex, k, u windows.Filetime
	if err := windows.GetProcessTimes(h, &cr, &ex, &k, &u); err != nil || uint64(cr.HighDateTime)<<32|uint64(cr.LowDateTime) != tg.Start {
		t.Errorf("GetProcessTimes %v %v, createTime %d", cr, err, tg.Start)
	}
}

func TestRealProtectionReadsOwnChild(t *testing.T) {
	_, tg := pingChild(t)
	crit, ppl, err := winOps{}.protection(tg.PID)
	if err != nil || crit || ppl {
		t.Errorf("critical %v, ppl %v, err %v", crit, ppl, err)
	}
	if why := endReason(winOps{}, tg); why != "" {
		t.Errorf("endReason %q", why)
	}
}

// TestRealWrongStartAtOpen passes a wrong start straight to the acting calls: the handle check refuses, and the child lives.
func TestRealWrongStartAtOpen(t *testing.T) {
	c, tg := pingChild(t)
	o := winOps{}
	if err := o.terminate(tg.PID, tg.Start+1); !errors.Is(err, errChanged) {
		t.Errorf("terminate: %v, want errChanged", err)
	}
	if err := o.setCPU(tg.PID, tg.Start+1, cpuClasses[0].Class); !errors.Is(err, errChanged) {
		t.Errorf("setCPU: %v", err)
	}
	if _, err := o.getIO(tg.PID, tg.Start+1); !errors.Is(err, errChanged) {
		t.Errorf("getIO: %v", err)
	}
	if got, err := o.getCPU(tg.PID, tg.Start); err != nil || got != 0x20 {
		t.Errorf("CPU class %#x %v, want Normal: setCPU must not have acted", got, err)
	}
	// the child is still alive: the right start still opens and ends it
	if err := o.terminate(tg.PID, tg.Start); err != nil {
		t.Errorf("terminate with the right start: %v", err)
	}
	if c.Wait(); c.ProcessState.ExitCode() != 1 {
		t.Errorf("child exit %v, want TerminateProcess's code 1", c.ProcessState)
	}
}

// The ask's Win32 path, posting nothing: EnumWindows runs over every top-level window, and a wrong start stops the ask
// at the handle check, before any window is listed or asked.
func TestRealAskWithoutPosting(t *testing.T) {
	if _, err := pidWindows(uint32(os.Getpid())); err != nil {
		t.Fatal(err)
	}
	_, tg := pingChild(t)
	if n, err := (winOps{}).askClose(tg.PID, tg.Start+1); n != 0 || !errors.Is(err, errChanged) {
		t.Fatalf("wrong start: asked %d, %v", n, err)
	}
}
