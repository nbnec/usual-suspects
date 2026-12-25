package stream

import (
	"sync"
	"time"
)

// paceFloor is the slowest a paced catch-up may run, in frames/s: sinceMax frames in the time chanLen frames of live
// buffer last, with a 1.5 margin (3600 / 120 x 1.5 = 45), so a resuming client never lags behind its own catch-up.
const paceFloor = sinceMax / chanLen * 3 / 2

// Pacer keeps history reads (catch-up, backfill, range) to share of the CPU the hard cap currently allows, so the
// collector's tick never meets an exhausted job budget. It measures the whole process's CPU over the last window, as
// cmd/capbench's sweep did (0.8 and 100 ms are its values), and sleeps the reader until the average is back at share.
// One Pacer serves every reader: the budget is the process's.
type Pacer struct {
	rate            func() (cpuPerSec float64, atCeiling bool)
	share           float64
	window, maxWait time.Duration
	cpu             func() time.Duration
	clk             func() time.Time
	sleep           func(time.Duration, <-chan struct{}) bool

	mu   sync.Mutex
	hist []paceMark // the readings of the last window and the one before it, oldest first
}

type paceMark struct {
	t time.Time
	c time.Duration
}

// NewPacer returns a pacer against rate (CPU-s per s the cap allows now; atCeiling: run unpaced). cpu is the process's
// CPU (negative: unavailable, no pacing); sleep waits d or until done closes, false then.
func NewPacer(rate func() (cpuPerSec float64, atCeiling bool), share float64, window, maxSleep time.Duration,
	cpu func() time.Duration, clk func() time.Time, sleep func(time.Duration, <-chan struct{}) bool) *Pacer {
	return &Pacer{rate: rate, share: share, window: window, maxWait: maxSleep, cpu: cpu, clk: clk, sleep: sleep}
}

// Pause sleeps, at most maxSleep, while the process is over share of the cap; false when done closed meanwhile. A nil
// *Pacer (pace_reads off, or no cap) never waits.
func (p *Pacer) Pause(done <-chan struct{}) bool {
	if p == nil {
		return true
	}
	return p.pause(done, p.maxWait)
}

// PauseFrames is Pause after n frames were decoded: it sleeps at most n/paceFloor s, so a reader paced at every record
// still delivers paceFloor frames/s.
func (p *Pacer) PauseFrames(n int, done <-chan struct{}) bool {
	if p == nil {
		return true
	}
	return p.pause(done, min(p.maxWait, time.Duration(n)*time.Second/paceFloor))
}

func (p *Pacer) pause(done <-chan struct{}, most time.Duration) bool {
	rate, atCeiling := p.rate()
	allowed := p.share * rate // CPU-s per s
	if atCeiling || allowed <= 0 {
		return true
	}
	now, c := p.clk(), p.cpu()
	if c < 0 {
		return true
	}
	p.mu.Lock()
	p.hist = append(p.hist, paceMark{now, c})
	// Keep one reading at or past the window's start, so calls further apart than the window still pace. An idle gap
	// earns at most about one window of credit: once the next reading is a window old, the idle base is dropped.
	for len(p.hist) > 1 && now.Sub(p.hist[1].t) >= p.window {
		p.hist = p.hist[1:]
	}
	used, span := c-p.hist[0].c, now.Sub(p.hist[0].t)
	p.mu.Unlock()
	if span < p.window/4 { // too short to tell a burst from the clocks' granularity
		return true
	}
	need := time.Duration(float64(used)/allowed) - span // until the window's average is back at share
	if need <= 0 {
		return true
	}
	return p.sleep(min(need, most), done)
}

// SleepDone waits d, or until done closes (false then): Pacer's sleep.
func SleepDone(d time.Duration, done <-chan struct{}) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-done:
		return false
	}
}
