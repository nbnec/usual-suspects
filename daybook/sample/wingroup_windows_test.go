package sample

import (
	"testing"
	"time"
)

func TestWinServicesLive(t *testing.T) {
	m, err := WinServices()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, names := range m {
		n += len(names)
	}
	if n < 20 || len(m) < 5 {
		t.Fatalf("%d services in %d processes", n, len(m))
	}
}

// Grouping one live full scan must stay cheap: the whole scan budget is 2 s of 0.8 % of a core.
func TestGroupLiveScanCost(t *testing.T) {
	buf, err := WinSnap(nil)
	if err != nil {
		t.Fatal(err)
	}
	raws, _, err := ParseProcSnapshot(buf)
	if err != nil {
		t.Fatal(err)
	}
	g := &Grouper{JobsFile: "testdata/jobs.psd1", Services: WinServices}
	byPID := map[int]RawProc{}
	for _, r := range raws {
		byPID[r.PID] = r
	}
	parent := func(pid int) (RawProc, bool) { r, ok := byPID[pid]; return r, ok }
	run := func() time.Duration {
		t0 := time.Now()
		for _, r := range raws {
			g.GroupOf(r, `C:Program FilesApp`+r.Image, `"C:Program FilesApp`+r.Image+`" --type=renderer --user-data-dir="C:SERSAPPDATAocalapp" --field-trial-handle=1234,5678 --lang=en-us`, parent)
		}
		return time.Since(t0)
	}
	cold, warm := run(), run()
	t.Logf("%d processes: cold %v, warm %v", len(raws), cold, warm)
	if warm > 20*time.Millisecond {
		t.Fatalf("warm scan took %v", warm)
	}
}
