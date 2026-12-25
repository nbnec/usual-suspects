package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The real main() runs the beforeLoad functions in a live window only: once, after the single-instance check, and before the
// memory limit (the first step after it), so before any setting or history is read. The child (TestMain, mainEnv=hook) prints
// what it reaches: "hook" with the number of entries in LOCALAPPDATA, then "limit" and stops there.
func TestBeforeLoadInLiveWindowOnly(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args string
		want string
		code int
	}{
		{"", "hook 0\nlimit", 97},
		{"-panel ABC1234 -memlog", "hook 0\nlimit", 97},
		{"-demo", "limit", 97},
		{"-notify-test", "limit", 97},
		{"-shot none.png -frames 0", "", 1}, // no memory limit in a shot; -frames 0 ends it before a frame
	} {
		cmd := exec.Command(exe, strings.Fields(c.args)...)
		cmd.Env = append(os.Environ(), mainEnv+"=hook", "LOCALAPPDATA="+t.TempDir())
		out, err := cmd.Output()
		if code := exitCode(t, err); code != c.code || strings.TrimSpace(string(out)) != c.want {
			t.Errorf("%q: exit %d, output %q; want %d, %q", c.args, code, out, c.code, c.want)
		}
	}
}
