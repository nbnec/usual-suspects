package main

import (
	"testing"
	"time"
)

func newAgg(published int64) *agg {
	return &agg{buckets: map[int64]map[uint32]*counts{}, seen: map[uint16]uint64{}, published: published}
}

func readyAt(t time.Time) int64 { return t.Add(-delay).UnixNano() / int64(bucket) }

var t0 = time.Unix(1_800_000_000, 0)

// A 5-h sleep must not replay every missed 250-ms bucket on wake (about 72,000 packets to the window).
func TestPublishAfterSleepSkipsTheGap(t *testing.T) {
	a := newAgg(readyAt(t0))
	a.buckets[readyAt(t0)+1] = map[uint32]*counts{4: {1000}} // pending at sleep, 5 h stale on wake
	wake := t0.Add(5 * time.Hour)
	a.buckets[readyAt(wake)] = map[uint32]*counts{4: {500}} // the bucket ready at wake: the reset must not skip it
	var got []packet
	a.publish(wake, func(p packet) { got = append(got, p) })
	if len(got) > 8 {
		t.Fatalf("emitted %d packets after a 5-h sleep, want at most a few", len(got))
	}
	var up int64
	for _, p := range got {
		up += p.P["system"][0]
	}
	if up != 2000 {
		t.Errorf("after the reset got %v, want the ready bucket only (system up 2000 B/s)", got)
	}
	if len(a.buckets) != 0 {
		t.Errorf("stale buckets kept: %v", a.buckets)
	}
}

// After the clock steps back, publishing resumes at once, and the bucket that held events lumped in as "late"
// (onEvent puts them at published+1) is never sent as one 250-ms rate.
func TestPublishAfterBackwardStepDoesNotInflate(t *testing.T) {
	a := newAgg(readyAt(t0))
	a.buckets[readyAt(t0)+1] = map[uint32]*counts{4: {1_000_000}}
	tb := t0.Add(-10 * time.Minute)
	var got []packet
	for now := tb; now.Before(t0.Add(3 * time.Second)); now = now.Add(bucket / 2) {
		a.publish(now, func(p packet) { got = append(got, p) })
	}
	if len(got) == 0 || got[0].T > float64(tb.UnixNano())/1e9 {
		t.Fatalf("first packet %v, want one ending before the step time %v", got[:min(len(got), 1)], tb)
	}
	for _, p := range got {
		if len(p.P) != 0 {
			t.Fatalf("stale bucket published at t=%v: %v", p.T, p.P)
		}
	}
}

// A PID is reused within seconds on a busy machine, so a cached path must not outlive a few seconds.
func TestExeOfCacheExpiresWithinSeconds(t *testing.T) {
	paths[4] = pathHit{"stale.exe", time.Now().Add(-6 * time.Second)}
	defer delete(paths, 4)
	if got := exeOf(4); got != "system" {
		t.Errorf("exeOf(4) = %q, want system (a 6-s-old entry is expired)", got)
	}
}

// A process that has exited keeps its cached path, so its last seconds of traffic stay under its program.
func TestExeOfKeepsPathOfExitedProcess(t *testing.T) {
	const gone = 4_000_000_000 // no such PID: OpenProcess fails
	paths[gone] = pathHit{`c:/apps/app.exe`, time.Now().Add(-6 * time.Second)}
	defer delete(paths, gone)
	if got := exeOf(gone); got != `c:/apps/app.exe` {
		t.Errorf("exeOf(exited) = %q, want the cached path", got)
	}
	delete(paths, gone)
	if got := exeOf(gone); got != "pid 4000000000 (exited)" {
		t.Errorf("exeOf(never seen) = %q", got)
	}
}

// The trace's event times are anchored to the wall clock when it opens, so a wall-clock step (an NTP correction after
// wake moved it +4 s) made every event "late" until a restart. A step over 1 s, either way, is one.
func TestClockStep(t *testing.T) {
	for _, c := range []struct {
		wall, mono time.Duration
		want       bool
	}{
		{125 * time.Millisecond, 125 * time.Millisecond, false},
		{125*time.Millisecond + 900*time.Millisecond, 125 * time.Millisecond, false}, // under 1 s: slewing, not a step
		{4*time.Second + 125*time.Millisecond, 125 * time.Millisecond, true},
		{-4 * time.Second, 125 * time.Millisecond, true},
	} {
		if got := clockStep(c.wall, c.mono); got != c.want {
			t.Errorf("clockStep(wall %v, mono %v) = %v, want %v", c.wall, c.mono, got, c.want)
		}
	}
}
