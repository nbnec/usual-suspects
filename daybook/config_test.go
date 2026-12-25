package main

import (
	"daybook/capctl"
	"daybook/mask"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The Windows collector is killed hard, so it flushes tier 0 every 10 s; the Linux service stops cleanly and keeps 60 s (its disk budget).
func TestTier0FlushPerOS(t *testing.T) {
	want := int64(60)
	if runtime.GOOS == "windows" {
		want = 10
	}
	if tier0FlushSec != want {
		t.Fatalf("tier0FlushSec = %d on %s, want %d", tier0FlushSec, runtime.GOOS, want)
	}
}

func TestLinuxRetentionDefaults(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux defaults")
	}
	if c := defaultConfig(); c.T1Days != 30 || c.T2Days != 0 || c.MountPort != 0 || c.DataDir != "/var/lib/daybook" {
		t.Fatalf("%+v", c)
	}
}

func TestConfigWindowsKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daybook.conf")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("jobs_file = j.psd1\nconstable_file = n.json\nnvml_path = x.dll\njob_wrapper = w.ps1\ncpu_rate = 100\nmem_limit_mb = 300\nt1_days = 7\nt2_days = 0\n")
	c, err := LoadConfig(p)
	if err != nil || c.JobsFile != "j.psd1" || c.ConstableFile != "n.json" || c.NVMLPath != "x.dll" || c.JobWrapper != "w.ps1" ||
		c.CPURate != 100 || c.MemLimitMB != 300 || c.T1Days != 7 || c.T2Days != 0 {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []string{"t1_days=0\n", "t2_days=-1\n", "t2_days=x\n", "cpu_rate=0\n", "cpu_rate=10001\n", "mem_limit_mb=0\n", "nvml_path=\n"} {
		write(bad)
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

// TestConfigWSMinIgnoredWithoutMemLimit: with no memory limit (the Linux default) ws_min_mb parses and has nothing to check against.
func TestConfigWSMinIgnoredWithoutMemLimit(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daybook.conf")
	if err := os.WriteFile(p, []byte("ws_min_mb = 64\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(p)
	if err != nil || c.WSMinMB != 64 {
		t.Fatalf("%d %v", c.WSMinMB, err)
	}
}

// TestConfigMemLockIgnoredWithoutMemLimit: with no memory limit (the Linux default) mem_lock_mb parses and has nothing to check against.
func TestConfigMemLockIgnoredWithoutMemLimit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux: no mem_limit_mb")
	}
	p := filepath.Join(t.TempDir(), "daybook.conf")
	if err := os.WriteFile(p, []byte("mem_lock_mb = 512\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(p)
	if err != nil || c.MemLockMB != 512 {
		t.Fatalf("%d %v", c.MemLockMB, err)
	}
}

// TestRetentionConfigValidated: t1_days below 1 and t2_days below 0 are config errors; t2_days 0 (2 calendar
// years) and 7 are accepted.
func TestRetentionConfigValidated(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daybook.conf")
	for body, ok := range map[string]bool{"t1_days = 0\n": false, "t1_days = -3\n": false, "t2_days = -1\n": false,
		"t1_days = 7\nt2_days = 7\n": true, "t2_days = 0\n": true} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(p); (err == nil) != ok {
			t.Errorf("%q: err %v, want ok=%v", body, err, ok)
		}
	}
}

func TestConfigMaskExtraDefault(t *testing.T) {
	want := "/etc/daybook/mask-extra.conf"
	if runtime.GOOS == "windows" {
		want = `C:\ProgramData\usualsuspects\daybook\mask-extra.conf`
	}
	if c := defaultConfig(); c.MaskExtraFile != want {
		t.Fatalf("default %q, want %q", c.MaskExtraFile, want)
	}
	p := filepath.Join(t.TempDir(), "daybook.conf")
	if err := os.WriteFile(p, []byte("mask_extra_file = x.conf\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := LoadConfig(p); err != nil || c.MaskExtraFile != "x.conf" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestMaskNotes(t *testing.T) {
	got := maskNotes(errors.New("/e/m.conf:3: bad\n/e/m.conf:5: worse"))
	if len(got) != 2 || !strings.Contains(got[0], "/e/m.conf:3:") || !strings.Contains(got[1], "/e/m.conf:5:") ||
		!strings.Contains(got[0], "fix the line, then restart the collector") {
		t.Fatalf("%q", got)
	}
	for _, n := range got {
		if !slices.Contains(strings.Split(n, "\n"), restartCmd()) {
			t.Fatalf("the restart command is not on its own line: %q", n)
		}
	}
}

func restartCmd() string {
	if runtime.GOOS == "windows" {
		return restartTask
	}
	return "systemctl restart daybook"
}

func TestMaskNotesReadFailure(t *testing.T) {
	_, err := mask.LoadExtra(t.TempDir()) // a directory: ReadFile fails, no line number
	notes := maskNotes(err)
	if len(notes) != 1 { // one event, though the text has several lines
		t.Fatalf("%q", notes)
	}
	got := notes[0]
	if strings.Contains(got, "fix the line") || !strings.Contains(got, "cannot be read") || !strings.Contains(got, "restart the collector") {
		t.Fatalf("%q", got)
	}
	var pe *fs.PathError
	if !errors.As(err, &pe) {
		t.Fatalf("%v", err)
	}
	shell, fix := "on this host, in bash, as root:", "chown root:daybook '"+pe.Path+"' && chmod 0640 '"+pe.Path+"'"
	if runtime.GOOS == "windows" {
		shell, fix = "in an elevated PowerShell 7:", `& 'C:\Windows\System32\icacls.exe' '`+pe.Path+`' /grant '*S-1-5-18:R'`
	}
	lines := strings.Split(got, "\n")
	i := slices.Index(lines, fix)
	if i < 1 || !strings.HasSuffix(lines[i-1], shell) {
		t.Fatalf("command %q not alone on a line after %q: %q", fix, shell, got)
	}
	if lines[len(lines)-1] != restartCmd() || !strings.HasSuffix(lines[len(lines)-2], shell) {
		t.Fatalf("restart step: %q", got)
	}
	if runtime.GOOS != "windows" && (!strings.Contains(got, "bash") || !strings.Contains(got, "root")) {
		t.Fatalf("linux text must name the shell and root: %q", got)
	}
	if runtime.GOOS != "windows" {
		if n := maskNotes(errors.New("/e/m.conf:3: bad"))[0]; !strings.Contains(n, "bash") || !strings.Contains(n, "root") {
			t.Fatalf("%q", n)
		}
	}
}

func TestMaskExtraPathAbsolute(t *testing.T) {
	if p := absPath("rel/mask-extra.conf"); !filepath.IsAbs(p) {
		t.Fatalf("%q", p)
	}
}

// TestConfigCapKeys: cpu_rate N is a fixed cap (floor = ceiling = N); unset, the cap adapts between cpu_floor_pct and
// cpu_ceiling_pct (Windows defaults 15 / 50, TestWindowsDefaults). cpu_rate 0 stays an error; cpu_rate with either
// percentage key is an error naming both; 1 <= floor <= ceiling <= cpuCount x 100.
func TestConfigCapKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daybook.conf")
	load := func(body string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadConfig(p)
	}
	n := capctl.CPUCount()
	if c, err := load("cpu_rate = 62\n"); err != nil || c.CPURate != 62 {
		t.Fatalf("cpu_rate=62: %+v %v", c, err)
	} else if f, c2 := capRates(c); f != 62 || c2 != 62 {
		t.Fatalf("cpu_rate=62: rates %d..%d, want fixed 62", f, c2)
	}
	c, err := load("cpu_floor_pct = 20\ncpu_ceiling_pct = 40\n")
	if err != nil || c.CPUFloorPct != 20 || c.CPUCeilingPct != 40 || c.CPURate != 0 {
		t.Fatalf("floor 20, ceiling 40: %+v %v", c, err)
	}
	if f, c2 := capRates(c); f != capctl.Rate(20, n) || c2 != capctl.Rate(40, n) {
		t.Fatalf("rates %d..%d", f, c2)
	}
	if c, err := load("cpu_floor_pct = 30\ncpu_ceiling_pct = 30\n"); err != nil || c.CPUFloorPct != 30 {
		t.Fatalf("floor == ceiling: %v", err)
	}
	for _, both := range []string{"cpu_rate = 62\ncpu_floor_pct = 15\n", "cpu_ceiling_pct = 50\ncpu_rate = 62\n"} {
		if _, err := load(both); err == nil || !strings.Contains(err.Error(), "cpu_rate") || !strings.Contains(err.Error(), "_pct") {
			t.Errorf("%q: %v, want an error naming both keys", both, err)
		}
	}
	for _, bad := range []string{"cpu_rate = 0\n", "cpu_floor_pct = 0\n", "cpu_ceiling_pct = x\n",
		"cpu_floor_pct = 60\ncpu_ceiling_pct = 50\n", fmt.Sprintf("cpu_ceiling_pct = %d\n", n*100+1)} {
		if _, err := load(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
	if _, err := load(fmt.Sprintf("cpu_floor_pct = 1\ncpu_ceiling_pct = %d\n", n*100)); err != nil {
		t.Errorf("ceiling cpuCount x 100: %v", err)
	}
}

// TestPaceReadsOff: pace_reads is on by default; off gives a nil pacer (reads unpaced, the baseline); any other
// value is an error. On, the pacer exists while a cap is known.
func TestPaceReadsOff(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daybook.conf")
	load := func(body string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadConfig(p)
	}
	if !defaultConfig().PaceReads {
		t.Fatal("pace_reads defaults off")
	}
	c, err := load("pace_reads = off\n")
	if err != nil || c.PaceReads {
		t.Fatalf("pace_reads = off: %v %v", c.PaceReads, err)
	}
	rate := func() (float64, bool) { return 0.15, false } // a known cap, whatever this host's cgroup or job
	if pacerFor(c.PaceReads, rate) != nil {
		t.Fatal("pace_reads off, yet a pacer")
	}
	if c, err = load("pace_reads = on\n"); err != nil || !c.PaceReads {
		t.Fatalf("pace_reads = on: %v %v", c.PaceReads, err)
	}
	if pacerFor(c.PaceReads, rate) == nil {
		t.Fatal("pace_reads on with a cap, yet no pacer")
	}
	if pacerFor(c.PaceReads, nil) != nil {
		t.Fatal("pace_reads on with no cap, yet a pacer")
	}
	if _, err := load("pace_reads = yes\n"); err == nil {
		t.Fatal("pace_reads = yes: want an error")
	}
}

func TestConfigSpaceRemote(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daybook.conf")
	if err := os.WriteFile(p, []byte("space_remote = r:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := LoadConfig(p); err != nil || c.SpaceRemote != "r:" {
		t.Fatalf("%+v %v", c, err)
	}
}
