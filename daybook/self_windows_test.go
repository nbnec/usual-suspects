package main

import (
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// selfUsage is selfRead without low (the Linux deps' shape); production uses selfUsageNoting.
func selfUsage() (ticks, rss, commit uint64, ok bool) {
	ticks, rss, commit, ok, _ = selfRead()
	return
}

func TestSelfUsageAndIntervalsWindows(t *testing.T) {
	t0, rss, commit, ok := selfUsage()
	if !ok || rss < 1<<20 || commit < rss {
		t.Fatalf("selfUsage %d %d %d %v", t0, rss, commit, ok)
	}
	for end := time.Now().Add(60 * time.Millisecond); time.Now().Before(end); { // burn CPU
	}
	if t1, _, _, _ := selfUsage(); t1 <= t0 || t1-t0 > 100 {
		t.Fatalf("ticks %d -> %d after 60 ms of CPU", t0, t1)
	}
	iv := newIntervals()
	time.Sleep(30 * time.Millisecond)
	if b, u := iv(); b < 20*time.Millisecond || b > time.Second || u > b+10*time.Millisecond {
		t.Fatalf("intervals %v %v", b, u)
	}
}

// processSeconds is the process's CPU time as Windows counts it (kernel + user). Uncapped it is exact enough to judge
// selfRead by; under the Job Object cap it reads low, which is why production uses cycles.
func processSeconds(t *testing.T) float64 {
	var cr, ex, k, u windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &cr, &ex, &k, &u); err != nil {
		t.Fatal(err)
	}
	ft := func(f windows.Filetime) float64 { return float64(uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime)) }
	return (ft(k) + ft(u)) / 1e7
}

// Uncapped, 8 spinning goroutines for 1 s read as the CPU time Windows counts for the process over the same second,
// within 10 %, and never more than 8 core-seconds. Judging against Windows rather than an ideal 8.0 keeps other work on the
// machine out of it: threads that are not scheduled lower both readings alike.
func TestSelfUsageCountsSpinningThreads(t *testing.T) {
	t0, _, _, ok := selfUsage()
	if !ok {
		t.Fatal("selfUsage failed")
	}
	p0 := processSeconds(t)
	start := time.Now()
	end := start.Add(time.Second)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for time.Now().Before(end) {
			}
		})
	}
	wg.Wait()
	wall := time.Since(start).Seconds()
	t1, _, _, _ := selfUsage()
	got, want := float64(t1-t0)/100, processSeconds(t)-p0
	t.Logf("%.3f CPU-s for 8 threads x %.3f s; Windows counts %.3f", got, wall, want)
	if want < 1 {
		t.Fatalf("Windows counts %.3f CPU-s: the threads hardly ran, nothing to compare", want)
	}
	if got < 0.9*want || got > 1.1*want || got > 1.1*8*wall {
		t.Fatalf("%.3f CPU-s, want %.3f +- 10 %% (and at most %.3f)", got, want, 1.1*8*wall)
	}
}

// A failed cycle calibration falls back to GetProcessTimes (CPU, RSS and commit still read) and notes it once.
func TestSelfUsageFallsBackWhenCalibrationFails(t *testing.T) {
	old := cycleHz
	cycleHz = func() float64 { return 0 }
	defer func() { cycleHz = old }()
	var notes []string
	self := selfUsageNoting(func(s string) { notes = append(notes, s) })
	t0, rss, commit, ok := self()
	if !ok || rss < 1<<20 || commit < rss {
		t.Fatalf("fallback selfUsage %d %d %d %v", t0, rss, commit, ok)
	}
	for end := time.Now().Add(100 * time.Millisecond); time.Now().Before(end); { // burn CPU
	}
	t1, _, _, ok := self()
	if !ok || t1 <= t0 || t1-t0 > 100 {
		t.Fatalf("ticks %d -> %d after 100 ms of CPU", t0, t1)
	}
	want := "self cpu: cycle calibration failed, using GetProcessTimes (reads low)"
	if len(notes) != 1 || notes[0] != want {
		t.Fatalf("notes %q, want exactly [%q]", notes, want)
	}
	cycleHz = old
	notes = nil
	if _, _, _, ok := selfUsageNoting(func(s string) { notes = append(notes, s) })(); !ok || len(notes) != 0 {
		t.Fatalf("calibrated: ok %v, notes %q", ok, notes)
	}
}
