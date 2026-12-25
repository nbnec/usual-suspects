package capctl

import (
	"testing"
	"time"
)

const floor, ceil = 94, 313

var t0 = time.Unix(1_800_000_000, 0)

// feed steps c once per second from *sec for n seconds with fixed inputs; self is % of one core over each second.
func feed(c *Ctl, sec *int64, n int, busy, rq float64, fresh bool, self float64) (rate uint32, change bool) {
	for range n {
		rate, change = c.Step(t0.Add(time.Duration(*sec)*time.Second), busy, rq, fresh, time.Duration(self*float64(time.Second)/100))
		if change {
			c.Accepted(rate)
		}
		*sec++
	}
	return rate, change
}

// warm runs the first 60 s (not eligible) at quiet inputs and checks the rate stayed at the floor.
func warm(t *testing.T, c *Ctl, sec *int64) {
	t.Helper()
	if r, _ := feed(c, sec, 60, 20, 0, true, 2); r != floor || c.Current() != floor {
		t.Fatalf("after the 60-s warm-up: step %d, current %d, want the floor", r, c.Current())
	}
}

func TestRisesAfterThreeEligibleSeconds(t *testing.T) {
	c, sec := New(floor, ceil), int64(0)
	if c.Current() != floor {
		t.Fatalf("starts at %d, want the floor", c.Current())
	}
	warm(t, c, &sec)
	for i := range 2 {
		if r, ch := feed(c, &sec, 1, 20, 0, true, 2); r != floor || ch {
			t.Fatalf("eligible step %d: %d %v, want the floor, no change", i+1, r, ch)
		}
	}
	if r, ch := feed(c, &sec, 1, 20, 0, true, 2); r != ceil || !ch || c.Current() != ceil {
		t.Fatalf("third eligible step: %d %v (current %d), want the ceiling", r, ch, c.Current())
	}
}

func TestHysteresis(t *testing.T) {
	c, sec := New(floor, ceil), int64(0)
	warm(t, c, &sec)
	if r, _ := feed(c, &sec, 10, 75, 0, true, 2); r != floor {
		t.Fatalf("from the floor at 75 %% busy: %d, want the floor", r)
	}
	feed(c, &sec, 3, 20, 0, true, 2)
	if c.Current() != ceil {
		t.Fatalf("not at the ceiling: %d", c.Current())
	}
	if r, ch := feed(c, &sec, 10, 75, 0, true, 2); r != ceil || ch {
		t.Fatalf("at the ceiling at 75 %% busy: %d %v, want the ceiling", r, ch)
	}
}

func TestDropsAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name     string
		busy, rq float64
		self     float64
	}{{"busy 85", 85, 0, 2}, {"run queue 3", 20, 3, 2}} {
		c, sec := New(floor, ceil), int64(0)
		warm(t, c, &sec)
		feed(c, &sec, 3, 20, 0, true, 2)
		if r, ch := feed(c, &sec, 1, tc.busy, tc.rq, true, tc.self); r != floor || !ch {
			t.Errorf("%s: %d %v, want the floor at once", tc.name, r, ch)
		}
	}
	// self60 at 13 %: at the ceiling with 2 % for 60 s, then 13 % seconds raise the average past 12 % (60 x 13 % = 13 %).
	c, sec := New(floor, ceil), int64(0)
	warm(t, c, &sec)
	feed(c, &sec, 3, 20, 0, true, 2)
	dropped := false
	for i := 0; i < 60 && !dropped; i++ { // the drop comes on the first step whose self60 is above 12 %, not later
		r, _ := feed(c, &sec, 1, 20, 0, true, 13)
		dropped = c.Self60() > 12
		if want := map[bool]uint32{false: ceil, true: floor}[dropped]; r != want {
			t.Fatalf("step %d, self60 %.2f: %d, want %d", i+1, c.Self60(), r, want)
		}
	}
	if !dropped {
		t.Fatal("self60 never passed 12 %")
	}
	feed(c, &sec, 5, 20, 0, true, 13)
	if got := c.Self60(); got < 12.99 || got > 13.01 {
		t.Errorf("self60 %.3f, want 13", got)
	}
}

func TestStaleRunQueueIgnored(t *testing.T) {
	c, sec := New(floor, ceil), int64(0)
	warm(t, c, &sec)
	if r, _ := feed(c, &sec, 3, 20, 10, false, 2); r != ceil {
		t.Fatalf("stale run queue 10: %d, want the ceiling", r)
	}
	if r, _ := feed(c, &sec, 1, 20, 10, false, 2); r != ceil {
		t.Fatalf("stale run queue 10 at the ceiling: %d, want no drop", r)
	}
}

func TestWindowMovingAverage(t *testing.T) {
	c, sec := New(floor, ceil), int64(0)
	feed(c, &sec, 59, 20, 0, true, 6)
	if c.Eligible() {
		t.Fatal("eligible before 60 s")
	}
	feed(c, &sec, 1, 20, 0, true, 6)
	feed(c, &sec, 30, 20, 0, true, 20)
	if got := c.Self60(); got < 12.99 || got > 13.01 {
		t.Fatalf("self60 %.3f, want (30 x 6 + 30 x 20) / 60 = 13", got)
	}
	if c.Current() != floor {
		t.Fatalf("current %d at self60 13 %%, want the floor", c.Current())
	}
	// 29 missed seconds and one at 0 count as 0: only the 30 s of 20 % remain inside the window, so 10 %.
	sec += 29
	feed(c, &sec, 1, 20, 0, true, 0)
	if got := c.Self60(); got < 9.99 || got > 10.01 {
		t.Fatalf("after 30 missed seconds: self60 %.3f, want 10", got)
	}
}

func TestResetOnSleepResume(t *testing.T) {
	c, sec := New(floor, ceil), int64(0)
	warm(t, c, &sec)
	c.Reset(t0.Add(time.Duration(sec) * time.Second))
	if c.Eligible() {
		t.Fatal("eligible right after a reset")
	}
	if r, _ := feed(c, &sec, 60, 20, 0, true, 2); r != floor {
		t.Fatalf("within 60 s of the reset: %d, want the floor", r)
	}
	if r, _ := feed(c, &sec, 3, 20, 0, true, 2); r != ceil {
		t.Fatalf("after the reset's 60 s and 3 eligible steps: %d, want the ceiling", r)
	}
}

// Step leaves the current rate alone until the job accepts it, so a refused change keeps reporting the old rate.
func TestStepWaitsForAccepted(t *testing.T) {
	c, sec := New(floor, ceil), int64(0)
	warm(t, c, &sec)
	for range 3 {
		c.Step(t0.Add(time.Duration(sec)*time.Second), 20, 0, true, 20*time.Millisecond)
		sec++
	}
	if c.Current() != floor {
		t.Fatalf("current %d without Accepted, want the floor", c.Current())
	}
}

// A fixed rate is floor == ceiling: it never changes, and it is never "at the ceiling", so pacing stays on.
func TestFixedRateNeverAtCeiling(t *testing.T) {
	c, sec := New(62, 62), int64(0)
	if r, ch := feed(c, &sec, 70, 20, 0, true, 2); r != 62 || ch {
		t.Fatalf("fixed 62: %d %v", r, ch)
	}
	if c.AtCeiling() {
		t.Fatal("floor == ceiling reads as at the ceiling")
	}
	a, sec := New(floor, ceil), int64(0)
	if a.AtCeiling() {
		t.Fatal("at the floor reads as at the ceiling")
	}
	warm(t, a, &sec)
	feed(a, &sec, 3, 20, 0, true, 2)
	if !a.AtCeiling() {
		t.Fatal("at the ceiling reads as not")
	}
}

func TestRateRounding(t *testing.T) {
	for _, tc := range []struct {
		pct  float64
		ncpu int
		want uint32
	}{{15, 16, 94}, {50, 16, 313}, {15, 8, 188}, {50, 8, 625}, {0, 16, 1}, {0.001, 16, 1}, {5000, 16, 10000}} {
		if got := Rate(tc.pct, tc.ncpu); got != tc.want {
			t.Errorf("Rate(%v, %d) = %d, want %d", tc.pct, tc.ncpu, got, tc.want)
		}
	}
	if got := Pct(313, 16); got < 50.07 || got > 50.09 {
		t.Errorf("Pct(313, 16) = %v, want 50.08", got)
	}
	if got := Pct(62, 16); got < 9.91 || got > 9.93 {
		t.Errorf("Pct(62, 16) = %v, want 9.92", got)
	}
	if n := CPUCount(); n < 1 {
		t.Errorf("CPUCount() = %d", n)
	}
}

// A sleep-resume or clock step taken at the ceiling: the reset window is not eligible, so the next step wants the floor
// (it does not stay at the ceiling waiting on an all-zero busy frame).
func TestResetAtCeilingDrops(t *testing.T) {
	c, sec := New(floor, ceil), int64(0)
	warm(t, c, &sec)
	feed(c, &sec, 3, 20, 0, true, 2)
	c.Reset(t0.Add(time.Duration(sec) * time.Second))
	if r, ch := feed(c, &sec, 1, 20, 0, true, 2); r != floor || !ch {
		t.Fatalf("first step after a reset at the ceiling: %d %v, want the floor", r, ch)
	}
}

// A wall clock stepped back restarts the window instead of adding into live slots; a forward gap past the window does too,
// so neither makes the controller eligible early or overstates self60.
func TestClockStepsRestartWindow(t *testing.T) {
	for _, jump := range []int64{-30, 90} {
		c, sec := New(floor, ceil), int64(0)
		warm(t, c, &sec)
		feed(c, &sec, 3, 20, 0, true, 2)
		sec += jump
		if r, _ := feed(c, &sec, 1, 20, 0, true, 2); r != floor || c.Eligible() {
			t.Fatalf("jump %+d s: %d, eligible %v, want the floor and a new window", jump, r, c.Eligible())
		}
		if got := c.Self60(); got > 0.04 { // one second of 20 ms only
			t.Fatalf("jump %+d s: self60 %.3f, want the old seconds gone", jump, got)
		}
		if r, _ := feed(c, &sec, 59, 20, 0, true, 2); r != floor {
			t.Fatalf("jump %+d s: %d within 60 s of the step, want the floor", jump, r)
		}
		if r, _ := feed(c, &sec, 3, 20, 0, true, 2); r != ceil {
			t.Fatalf("jump %+d s: %d after the new window, want the ceiling", jump, r)
		}
	}
}

// A refused rise that falls back to the floor restarts the quiet streak: the next try waits 3 quiet seconds.
func TestRefusedRiseRestartsStreak(t *testing.T) {
	c, sec := New(floor, ceil), int64(0)
	warm(t, c, &sec)
	tries := 0
	for range 9 {
		if r, ch := c.Step(t0.Add(time.Duration(sec)*time.Second), 20, 0, true, 20*time.Millisecond); ch && r == ceil {
			tries++
			c.Accepted(floor) // the job refused the ceiling; the floor retry was accepted
		}
		sec++
	}
	if tries != 3 {
		t.Fatalf("%d tries at the ceiling in 9 quiet seconds, want 3 (one every 3)", tries)
	}
}
