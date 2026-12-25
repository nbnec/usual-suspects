package stream

import (
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"daybook/store"
)

// capFactor turns CPU-seconds into wall time under the 5 %-of-one-core job cap: 20x from the cap, more because the
// ~0.01-core tick loop shares it.
const capFactor = 25

// cpuSeconds is this process's user + kernel time.
func cpuSeconds(t *testing.T) float64 {
	t.Helper()
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &c, &e, &k, &u); err != nil {
		t.Fatal(err)
	}
	ticks := func(f windows.Filetime) int64 { return int64(f.HighDateTime)<<32 | int64(f.LowDateTime) } // 100 ns
	return float64(ticks(k)+ticks(u)) / 1e7
}

// TestCPUSecondsBudget: the bursty store work, in CPU-seconds and as capped wall time.
func TestCPUSecondsBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("builds local history")
	}
	measure := func(name string, budget float64, fn func()) {
		t.Helper()
		runtime.GC()
		c0, w0 := cpuSeconds(t), time.Now()
		fn()
		cpu := cpuSeconds(t) - c0
		t.Logf("%s: %.3f CPU-s (wall %v), capped ~%.1f s; budget %.2f CPU-s (%.0f s capped)",
			name, cpu, time.Since(w0).Round(time.Millisecond), cpu*capFactor, budget, budget*capFactor)
		if cpu > budget {
			t.Errorf("%s: %.3f CPU-s over the %.2f budget", name, cpu, budget)
		}
	}

	// The day ends one second before the current hour, so the last hour is complete and still open on disk.
	now := time.Now().Unix()
	dir := t.TempDir()
	st, _ := localStore(t, dir, now-now%3600-1, 86400, 60)
	st.Close()
	measure("store Open with a full open hour", 0.25, func() {
		var err error
		if st, err = store.Open(dir, nil); err != nil {
			t.Fatal(err)
		}
	})
	defer st.Close()
	_, p := start(t, st)
	buckets := 0
	measure("24 h step-60 backfill", 1.2, func() {
		c := dial(t, p, `{"fromSeq":0,"range":86400,"step":60}`)
		buckets, _, _ = readBackfill(t, c)
		c.c.Close()
	})
	if buckets < 1440-60-1 { // the day ends up to an hour before now, so the window starts past its first hour
		t.Errorf("backfill %d buckets", buckets)
	}

	bandDir := t.TempDir()
	band, _ := localStore(t, bandDir, now, 30*86400, 900)
	band.Close() // and reopen: LastSeq is set before the writer finishes a frame, so it may still be busy
	band, err := store.Open(bandDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer band.Close()
	_, bp := start(t, band)
	measure("30 d step-3600 band fetch", 0.4, func() {
		c := dial(t, bp, `{"fromSeq":0,"range":2592000,"step":3600,"series":["host.cpu.busy_core","win.disk.queue","gpu.nvidia.util"]}`)
		buckets, _, _ = readBackfill(t, c)
		c.c.Close()
	})
	if buckets < 700 {
		t.Errorf("band fetch %d buckets, want ~720", buckets)
	}
}
