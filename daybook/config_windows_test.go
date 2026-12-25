//go:build windows

package main

import (
	"daybook/capctl"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestWindowsDefaults(t *testing.T) {
	want := Config{
		DataDir:        `C:\ProgramData\usualsuspects\daybook`,
		SocketPath:     `C:\ProgramData\usualsuspects\daybook-stream\stream.sock`,
		MaskExtraFile:  `C:\ProgramData\usualsuspects\daybook\mask-extra.conf`,
		ProcScanSec:    2,
		TopN:           20,
		DiskFloorBytes: 2 << 30,
		ConstableFile:  `C:\ProgramData\usualsuspects\constable\constable.json`,
		NVMLPath:       `C:\Windows\System32\nvml.dll`,
		MediaCredPath:  `C:\ProgramData\usualsuspects\daybook\media.conf`,
		CPUFloorPct:    15,
		CPUCeilingPct:  50,
		MemLimitMB:     300,
		WSMinMB:        200,
		MemLockMB:      384,
		T1Days:         7,
		T2Days:         7,
		PaceReads:      true,
	}
	if c := defaultConfig(); !reflect.DeepEqual(c, want) {
		t.Fatalf("defaults\n%+v\nwant\n%+v", c, want)
	}
	if configPath != `C:\ProgramData\usualsuspects\daybook\daybook.conf` {
		t.Fatalf("configPath %q", configPath)
	}
}

func TestWindowsMediaDefault(t *testing.T) {
	if got := defaultConfig().MediaCredPath; got != `C:\ProgramData\usualsuspects\daybook\media.conf` {
		t.Fatalf("got %q", got)
	}
}

// No compiled Windows default may name one person's machine: any other install may have no D:\.
func TestWindowsDefaultsNeutral(t *testing.T) {
	c := defaultConfig()
	if c.JobsFile != "" {
		t.Errorf("JobsFile %q, want empty (job groups off)", c.JobsFile)
	}
	all := fmt.Sprintf("%+v", c) + " " + configPath
	if strings.Contains(all, `D:\`) {
		t.Errorf("a default names drive D: %s", all)
	}
}

// daybook never creates DataRoot (SYSTEM would give it ProgramData's inherited ACL): the installer does.
func TestNoDataRootRefuses(t *testing.T) {
	cfg := defaultConfig()
	cfg.DataDir = filepath.Join(t.TempDir(), "missing-root", "daybook")
	if got := serve(t.Context(), cfg); got != 1 {
		t.Fatalf("serve = %d, want 1", got)
	}
	if _, err := os.Stat(filepath.Dir(cfg.DataDir)); !os.IsNotExist(err) {
		t.Fatalf("the missing root was created: %v", err)
	}
	err := checkDataRoot(cfg)
	want := "daybook: " + filepath.Dir(cfg.DataDir) + " is missing; install Usual Suspects with install.ps1"
	if err == nil || err.Error() != want {
		t.Fatalf("checkDataRoot = %v, want %q", err, want)
	}
}

// A missing media.conf is the normal case (no media server): the probe is off and nothing is reported.
func TestNoMediaConfIsOff(t *testing.T) {
	poll, err := loadMedia(filepath.Join(t.TempDir(), "media.conf"))
	if err != nil || poll != nil {
		t.Fatalf("missing media.conf: poll set %v, err %v; want off and silent", poll != nil, err)
	}
	// a present file that cannot be read is still a problem, and says how to fix it, without naming any media server
	_, err = loadMedia(t.TempDir()) // a directory: reading it fails, but it exists
	if err == nil || strings.Contains(err.Error(), "Jellyfin") || !strings.Contains(err.Error(), restartTask) {
		t.Fatalf("unreadable media.conf: %v", err)
	}
	if e := mediaConfHint(fs.ErrNotExist, `C:\x`); e == nil || strings.Contains(e.Error(), "Jellyfin") {
		t.Fatalf("hint %v", e)
	}
}

// A trailing separator on DataDir must not move the check to DataDir itself.
func TestCheckDataRootCleansDataDir(t *testing.T) {
	root := t.TempDir()
	if err := checkDataRoot(Config{DataDir: filepath.Join(root, "daybook") + `\`}); err != nil {
		t.Fatalf("existing root with trailing separator: %v", err)
	}
	if err := checkDataRoot(Config{DataDir: filepath.Join(root, "missing", "daybook") + `\`}); err == nil {
		t.Fatal("missing root with trailing separator passed")
	}
}

// load writes body to a temp daybook.conf and parses it.
func load(t *testing.T, body string) (Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "daybook.conf")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return LoadConfig(p)
}

// TestConfigWSMin: ws_min_mb defaults to 200 MiB; a set value is 0 (off) or 16..mem_limit_mb*3/4, checked after the whole
// file (the keys come in either order); a defaulted one never fails the config (pinWorkingSet shrinks it).
func TestConfigWSMin(t *testing.T) {
	if c := defaultConfig(); c.WSMinMB != 200 {
		t.Fatalf("default ws_min_mb %d, want 200", c.WSMinMB)
	}
	if c, err := load(t, "ws_min_mb = 0\n"); err != nil || c.WSMinMB != 0 {
		t.Fatalf("ws_min_mb=0: %d %v", c.WSMinMB, err)
	}
	for _, bad := range []string{"ws_min_mb = -1\n", "ws_min_mb = 8\n", "ws_min_mb = abc\n"} {
		if _, err := load(t, bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
	if _, err := load(t, "ws_min_mb = 240\n"); err == nil || !strings.Contains(err.Error(), "ws_min_mb") || !strings.Contains(err.Error(), "mem_limit_mb") {
		t.Errorf("ws_min_mb=240 with mem_limit_mb 300: %v, want an error naming both keys", err)
	}
	if c, err := load(t, "ws_min_mb = 200\nmem_limit_mb = 300\n"); err != nil || c.WSMinMB != 200 {
		t.Errorf("ws_min_mb=200, mem_limit_mb=300: %d %v", c.WSMinMB, err)
	}
	if _, err := load(t, "ws_min_mb = 200\nmem_limit_mb = 240\n"); err == nil {
		t.Error("ws_min_mb=200 before mem_limit_mb=240 (200 > 180): want error")
	}
	if c, err := load(t, "mem_limit_mb = 160\n"); err != nil || c.WSMinMB != 200 {
		t.Errorf("mem_limit_mb=160 with a defaulted floor: %d %v, want 200 and no error", c.WSMinMB, err)
	}
}

// TestConfigMemLock: mem_lock_mb defaults to 384 MiB; a set value is 0 (off) or 32..mem_limit_mb+256 (image pages are
// not charged as commit), checked after the whole file (the keys come in either order); a defaulted one never fails the
// config (the budget is shrunk where it is used).
func TestConfigMemLock(t *testing.T) {
	if c := defaultConfig(); c.MemLockMB != 384 {
		t.Fatalf("default mem_lock_mb %d, want 384", c.MemLockMB)
	}
	for body, want := range map[string]int{"mem_lock_mb = 0\n": 0, "mem_lock_mb = 32\n": 32, "mem_lock_mb = 556\n": 556} {
		if c, err := load(t, body); err != nil || c.MemLockMB != want {
			t.Errorf("%q: %d %v, want %d", body, c.MemLockMB, err, want)
		}
	}
	for _, bad := range []string{"mem_lock_mb = 31\n", "mem_lock_mb = -1\n", "mem_lock_mb = abc\n", "mem_lock_mb = 420\nmem_limit_mb = 160\n"} {
		if _, err := load(t, bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
	if _, err := load(t, "mem_lock_mb = 557\n"); err == nil || !strings.Contains(err.Error(), "mem_lock_mb") || !strings.Contains(err.Error(), "mem_limit_mb") {
		t.Errorf("mem_lock_mb=557 with mem_limit_mb 300: %v, want an error naming both keys", err)
	}
	if c, err := load(t, "mem_limit_mb = 160\n"); err != nil || c.MemLockMB != 384 {
		t.Errorf("mem_limit_mb=160 with a defaulted budget: %d %v, want 384 and no error", c.MemLockMB, err)
	}
}

// TestPaceRateWindows: the pacer reads the controller's current rate as CPU-s per s (94 on n CPUs is Pct(94, n)/100),
// unpaced at the adaptive ceiling, never "at the ceiling" with a fixed rate, and nil with no cap.
func TestPaceRateWindows(t *testing.T) {
	n := capctl.CPUCount()
	c := capctl.New(94, 313)
	rate := paceRate(Config{Cap: c})
	if r, at := rate(); r != capctl.Pct(94, n)/100 || at {
		t.Fatalf("at the floor: %v %v, want %v false", r, at, capctl.Pct(94, n)/100)
	}
	c.Accepted(313)
	if r, at := rate(); r != capctl.Pct(313, n)/100 || !at {
		t.Fatalf("at the ceiling: %v %v", r, at)
	}
	if _, at := paceRate(Config{Cap: capctl.New(62, 62)})(); at {
		t.Fatal("a fixed rate reads as at the ceiling")
	}
	if paceRate(Config{}) != nil {
		t.Fatal("no cap, yet a rate")
	}
}
