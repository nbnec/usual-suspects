package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// fakeInstance swaps the single-instance mutex and the bring-forward for fakes: held makes the name taken.
func fakeInstance(t *testing.T, err error) (calls, forward *int) {
	t.Helper()
	im, bf, ih := instanceMutex, bringForward, instanceHandle
	t.Cleanup(func() { instanceMutex, bringForward, instanceHandle = im, bf, ih })
	calls, forward = new(int), new(int)
	instanceMutex = func() (windows.Handle, error) {
		*calls++
		if err != nil {
			return 0, err // held: otherWindowRunning closes it, and a made-up value would close a real handle of this process
		}
		return 7, nil // free: only stored, never passed to Windows
	}
	bringForward = func() { *forward++ }
	return calls, forward
}

// A second live start finds the name taken: it brings the running window forward and exits. A free name is kept for
// the process; a failed call lets the window run (fail open); exempt modes never take the name.
func TestSingleInstance(t *testing.T) {
	for _, c := range []struct {
		name        string
		exempt      bool
		err         error
		exit        bool
		calls, fwd  int
		keepsHandle bool
	}{
		{"held", false, windows.ERROR_ALREADY_EXISTS, true, 1, 1, false},
		{"free", false, nil, false, 1, 0, true},
		{"call failed", false, errors.New("access denied"), false, 1, 0, false},
		{"exempt", true, windows.ERROR_ALREADY_EXISTS, false, 0, 0, false},
	} {
		calls, fwd := fakeInstance(t, c.err)
		instanceHandle = 0
		if got := otherWindowRunning(c.exempt); got != c.exit || *calls != c.calls || *fwd != c.fwd || (instanceHandle != 0) != c.keepsHandle {
			t.Errorf("%s: exit %v, mutex calls %d, bring-forward %d, handle %v", c.name, got, *calls, *fwd, instanceHandle)
		}
	}
}

// The real main() with the name taken exits 0 after the bring-forward and before anything else: no memory limit, no
// settings, history or alerts folder. The child's setMemoryLimit (main's first step after the guard) exits 97, so a
// guard that lets the start through stops there and never opens a window.
func TestSecondStartExitsFirst(t *testing.T) {
	la := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(exe, "-panel", "ABC1234", "-memlog")
	c.Env = append(os.Environ(), mainEnv+"=held", "LOCALAPPDATA="+la)
	out, err := c.CombinedOutput()
	if code := exitCode(t, err); code != 0 || strings.TrimSpace(string(out)) != "forward" {
		t.Fatalf("exit %d, output %q", code, out)
	}
	if ents, _ := os.ReadDir(la); len(ents) != 0 {
		t.Errorf("LOCALAPPDATA has %v", ents)
	}
}
