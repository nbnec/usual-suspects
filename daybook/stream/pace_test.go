package stream

import (
	"sync"
	"testing"
	"time"
)

// fakePace is a pacer's world: a fake clock, a process CPU clock the test moves, and a sleeper that advances the clock.
type fakePace struct {
	mu      sync.Mutex
	now     time.Time
	cpu     time.Duration
	rate    float64 // CPU-s per s the cap allows
	ceil    bool
	perRead time.Duration // added to the CPU clock on every read: a reader that always wants the longest sleep
	tick    time.Duration // added to the clock on every read: the wall a record's decode takes
	hold    bool          // a sleep lasts until done closes, then reports it
	sleeps  []time.Duration
}

func newFakePace(rate float64) *fakePace {
	return &fakePace{now: time.Unix(1_800_000_000, 0), rate: rate}
}

func (f *fakePace) pacer() *Pacer {
	return NewPacer(func() (float64, bool) { f.mu.Lock(); defer f.mu.Unlock(); return f.rate, f.ceil },
		0.8, 100*time.Millisecond, 250*time.Millisecond,
		func() time.Duration { f.mu.Lock(); defer f.mu.Unlock(); f.cpu += f.perRead; return f.cpu },
		func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); f.now = f.now.Add(f.tick); return f.now },
		func(d time.Duration, done <-chan struct{}) bool {
			if f.hold {
				<-done
				return false
			}
			select {
			case <-done:
				return false
			default:
			}
			f.mu.Lock()
			f.sleeps = append(f.sleeps, d)
			f.now = f.now.Add(d)
			f.mu.Unlock()
			return true
		})
}

// run spends cpu of process CPU over wall.
func (f *fakePace) run(wall, cpu time.Duration) {
	f.mu.Lock()
	f.now, f.cpu = f.now.Add(wall), f.cpu+cpu
	f.mu.Unlock()
}

func (f *fakePace) slept() (total time.Duration, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.sleeps {
		total += d
	}
	return total, len(f.sleeps)
}

// TestPacerNoWaitUnderShare: a read at or under share x rate never sleeps.
func TestPacerNoWaitUnderShare(t *testing.T) {
	f := newFakePace(0.15)
	p := f.pacer()
	for range 50 {
		f.run(10*time.Millisecond, 1*time.Millisecond) // 0.10 CPU-s/s, under 0.8 x 0.15 = 0.12
		if !p.Pause(nil) {
			t.Fatal("Pause false without done")
		}
	}
	if total, n := f.slept(); n != 0 {
		t.Fatalf("slept %d times (%v) under the share", n, total)
	}
}

// TestPacerSleepsOverShare: over the share, Pause sleeps more than 0 and at most maxSleep, about long enough to bring
// the window's average back to the share.
func TestPacerSleepsOverShare(t *testing.T) {
	f := newFakePace(0.15)
	p := f.pacer()
	p.Pause(nil)
	f.run(50*time.Millisecond, 12*time.Millisecond) // 0.24 CPU-s/s, twice the 0.12 share
	p.Pause(nil)
	total, n := f.slept()
	if n != 1 || total <= 0 || total > 250*time.Millisecond {
		t.Fatalf("slept %v in %d sleeps, want one in (0, 250ms]", total, n)
	}
	if want := 50 * time.Millisecond; total < want-time.Millisecond || total > want+time.Millisecond { // 12ms / 0.12 - 50ms
		t.Fatalf("slept %v, want about %v", total, want)
	}
}

// TestPacerBoundsSleep: however far over, one Pause sleeps at most maxSleep, and PauseFrames at most n/45 s.
func TestPacerBoundsSleep(t *testing.T) {
	f := newFakePace(0.15)
	p := f.pacer()
	p.Pause(nil)
	f.run(50*time.Millisecond, 500*time.Millisecond) // 10 cores' worth
	p.Pause(nil)
	if total, n := f.slept(); n != 1 || total != 250*time.Millisecond {
		t.Fatalf("slept %v in %d, want exactly maxSleep", total, n)
	}
	f.run(50*time.Millisecond, 500*time.Millisecond)
	p.PauseFrames(10, nil)
	f.mu.Lock()
	last := f.sleeps[len(f.sleeps)-1]
	f.mu.Unlock()
	if want := 10 * time.Second / paceFloor; last != want {
		t.Fatalf("PauseFrames(10) slept %v, want %v (10 frames at %d frames/s)", last, want, paceFloor)
	}
}

// TestPacerDoneStops: a client that goes away ends the sleep, and Pause says so.
func TestPacerDoneStops(t *testing.T) {
	f := newFakePace(0.15)
	p := f.pacer()
	p.Pause(nil)
	f.run(50*time.Millisecond, 50*time.Millisecond)
	done := make(chan struct{})
	close(done)
	if p.Pause(done) {
		t.Fatal("Pause true after done closed mid-sleep")
	}
	if p.PauseFrames(10, done) {
		t.Fatal("PauseFrames true after done closed mid-sleep")
	}
}

// TestNilPacerNoop: pace_reads off (or no cap) is a nil *Pacer, which never waits.
func TestNilPacerNoop(t *testing.T) {
	var p *Pacer
	if !p.Pause(nil) || !p.PauseFrames(10, nil) {
		t.Fatal("nil pacer returned false")
	}
}

// TestPacerFollowsRateChange: the cap steps down 313 -> 94 (50 % -> 15 % of one core on 16 CPUs) mid-read; the next
// Pause paces against 94.
func TestPacerFollowsRateChange(t *testing.T) {
	f := newFakePace(313 * 16 / 10000.0)
	p := f.pacer()
	p.Pause(nil)
	f.run(50*time.Millisecond, 12*time.Millisecond) // 0.24 CPU-s/s: under 0.8 x 0.5, over 0.8 x 0.15
	p.Pause(nil)
	if _, n := f.slept(); n != 0 {
		t.Fatal("slept at 313")
	}
	f.mu.Lock()
	f.rate = 94 * 16 / 10000.0
	f.mu.Unlock()
	f.run(50*time.Millisecond, 12*time.Millisecond)
	p.Pause(nil)
	total, n := f.slept()
	share := 0.8 * 94 * 16 / 10000
	want := time.Duration(float64(24*time.Millisecond)/share) - 100*time.Millisecond // the window's 24 ms at 0.8 x 94
	if n != 1 || total < want-time.Millisecond || total > want+time.Millisecond {
		t.Fatalf("slept %v in %d after the step down, want about %v", total, n, want)
	}
}

// TestPacerOffAtCeiling: at the adaptive ceiling reads run unpaced.
func TestPacerOffAtCeiling(t *testing.T) {
	f := newFakePace(0.5)
	f.ceil = true
	p := f.pacer()
	p.Pause(nil)
	f.run(50*time.Millisecond, 500*time.Millisecond)
	p.Pause(nil)
	if _, n := f.slept(); n != 0 {
		t.Fatal("slept at the ceiling")
	}
}

// TestConcurrentReadersSharePacer: the budget is the process's, so a reader pauses for CPU another reader spent, and
// readers calling at once never deadlock or double the budget.
func TestConcurrentReadersSharePacer(t *testing.T) {
	f := newFakePace(0.15)
	p := f.pacer()
	p.Pause(nil) // reader A starts
	f.run(50*time.Millisecond, 12*time.Millisecond)
	p.Pause(nil) // reader B spent nothing itself, yet waits for A's CPU
	if _, n := f.slept(); n != 1 {
		t.Fatalf("%d sleeps, want reader B to wait for the shared budget", n)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				f.run(time.Millisecond, time.Millisecond)
				p.PauseFrames(10, nil)
			}
		}()
	}
	wg.Wait()
	total, _ := f.slept()
	f.mu.Lock()
	wall := f.now.Sub(time.Unix(1_800_000_000, 0))
	f.mu.Unlock()
	// 400 ms of CPU at 0.12: about 3.3 s of wall all told; sleeping per reader would have needed 4x that.
	if cpu := 412 * time.Millisecond; wall < time.Duration(float64(cpu)/0.12)-time.Second || total > 4*time.Second {
		t.Fatalf("wall %v, slept %v for %v CPU", wall, total, cpu)
	}
}

// TestPacerPacesSparseCalls: calls more than window+maxSleep apart (the server's 60-frame records at 5 %, backfill's one
// call per chunk) still pace: a gap the reader spent working is not idle credit.
func TestPacerPacesSparseCalls(t *testing.T) {
	f := newFakePace(0.15)
	p := f.pacer()
	p.Pause(nil)
	for i := range 5 {
		f.run(400*time.Millisecond, 100*time.Millisecond) // 0.25 CPU-s/s, over the 0.12 share
		_, before := f.slept()
		p.Pause(nil)
		if _, n := f.slept(); n != before+1 {
			t.Fatalf("call %d: no sleep after 100 ms of CPU in 400 ms", i)
		}
	}
}

// TestPacerIdleEarnsLittleCredit: after a long idle gap, credit is at most about one window's worth.
func TestPacerIdleEarnsLittleCredit(t *testing.T) {
	f := newFakePace(0.15)
	p := f.pacer()
	p.Pause(nil)
	f.run(time.Minute, 0) // idle
	p.Pause(nil)
	f.run(50*time.Millisecond, 50*time.Millisecond) // a full core
	p.Pause(nil)
	f.run(50*time.Millisecond, 50*time.Millisecond)
	p.Pause(nil)
	if _, n := f.slept(); n == 0 {
		t.Fatal("a minute of idle bought a whole burst unpaced")
	}
}
