package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBudgetFromCPUMax: cpu.max "quota period" is the cgroup's CPU-s per s (a CPUQuota=5 % is 0.05), capped. No
// cap ("max"), a missing file or garbage is uncapped, with 0.1 kept for the shed budget.
func TestBudgetFromCPUMax(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cpu.max")
	for _, c := range []struct {
		body   string
		want   float64
		capped bool
	}{{"5000 100000\n", 0.05, true}, {"50000 100000", 0.5, true}, {"max 100000\n", 0.1, false}, {"garbage", 0.1, false}, {"0 100000", 0.1, false}} {
		if err := os.WriteFile(p, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, capped := budgetFromCPUMax(p); got != c.want || capped != c.capped {
			t.Errorf("%q: %v %v, want %v %v", c.body, got, capped, c.want, c.capped)
		}
	}
	if got, capped := budgetFromCPUMax(filepath.Join(dir, "missing")); got != 0.1 || capped {
		t.Errorf("missing file: %v %v, want 0.1 false", got, capped)
	}
}

// TestOwnCPUMaxPath: the cgroup v2 line of /proc/self/cgroup names the file; the root cgroup "0::/" is root's own
// cpu.max; cgroup v1 (no "0::" line) has none.
func TestOwnCPUMaxPath(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cgroup")
	for body, want := range map[string]string{
		"0::/system.slice/daybook.service\n": "/sys/fs/cgroup/system.slice/daybook.service/cpu.max",
		"0::/\n":                             "/sys/fs/cgroup/cpu.max",
		"12:cpu,cpuacct:/system.slice/daybook.service\n1:name=systemd:/system.slice/daybook.service\n": "",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := cpuMaxPath(p, "/sys/fs/cgroup"); got != want {
			t.Errorf("%q: %q, want %q", body, got, want)
		}
	}
}

// TestPaceRateLinux: a capped unit paces against its cpu.max, never at a ceiling; a cgroup without a cap (cpu.max
// "max", or cgroup v1) gives no rate, so reads run unpaced.
func TestPaceRateLinux(t *testing.T) {
	root := t.TempDir()
	cg := filepath.Join(root, "cgroup")
	unit := filepath.Join(root, "system.slice", "daybook.service")
	if err := os.MkdirAll(unit, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(p, body string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(cg, "0::/system.slice/daybook.service\n")
	write(filepath.Join(unit, "cpu.max"), "5000 100000\n")
	if r := paceRateFrom(cg, root); r == nil {
		t.Fatal("capped unit: no rate")
	} else if b, at := r(); b != 0.05 || at {
		t.Fatalf("capped unit: %v %v, want 0.05 false", b, at)
	}
	write(filepath.Join(unit, "cpu.max"), "max 100000\n")
	if paceRateFrom(cg, root) != nil {
		t.Fatal("cpu.max max: a rate, want unpaced")
	}
	write(cg, "12:cpu,cpuacct:/system.slice/daybook.service\n")
	if paceRateFrom(cg, root) != nil {
		t.Fatal("cgroup v1: a rate, want unpaced")
	}
}
