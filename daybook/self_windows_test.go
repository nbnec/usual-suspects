package main

import (
	"sync"
	"testing"
	"time"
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

// Uncapped, 8 spinning goroutines for 1 s read as 8 core-seconds, within 10 %.
func TestSelfUsageCountsSpinningThreads(t *testing.T) {
	t0, _, _, ok := selfUsage()
	if !ok {
		t.Fatal("selfUsage failed")
	}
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
	got, want := float64(t1-t0)/100, 8*wall
	t.Logf("%.3f CPU-s for 8 threads x %.3f s", got, wall)
	if got < 0.9*want || got > 1.1*want {
		t.Fatalf("%.3f CPU-s, want %.3f +- 10 %%", got, want)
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
