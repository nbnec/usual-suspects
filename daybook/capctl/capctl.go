// Package capctl decides the collector's hard CPU cap (option D): the Job Object's CpuRate moves between a floor and a
// ceiling by machine load and the collector's own CPU over the last 60 s. It holds no handle; the caller applies a rate
// and reports it back with Accepted. Importable, so cmd/capbench drives the same controller.
package capctl

import (
	"math"
	"sync/atomic"
	"time"
)

// The rule's thresholds. The 70/80 and 10/12 pairs are hysteresis bands; the run-queue figures come from Build A's data
// (run queue p90 0, p95 2).
const (
	busyUp, busyDown = 70.0, 80.0 // host busy %
	rqUp, rqDown     = 1.0, 2.0   // run queue, used only when its scan is fresh
	selfUp, selfDown = 10.0, 12.0 // self60, % of one core
	upAfter          = 3          // consecutive eligible quiet ticks before rising
	window           = 60         // seconds in the self60 ring
)

// Rate is the CpuRate (1/100 % of the whole machine) for pct % of one core on ncpu CPUs, rounded up and clamped to the
// API's 1..10000. The one rate<->percent formula: Pct is its inverse.
func Rate(pct float64, ncpu int) uint32 {
	return uint32(min(max(math.Ceil(pct*100/float64(max(ncpu, 1))), 1), 10000))
}

// Pct is the share of one core, in %, that rate allows on ncpu CPUs.
func Pct(rate uint32, ncpu int) float64 { return float64(rate) * float64(ncpu) / 100 }

// Ctl is the controller. Step, Accepted and Reset run on one goroutine (the tick); Current and AtCeiling may be read
// from any goroutine (the read pacer).
type Ctl struct {
	floor, ceil uint32
	cur         atomic.Uint32 // the last rate the job accepted
	stuck       atomic.Bool   // the job refused a change and the floor: the controller stopped, and reads pace to the floor
	streak      int           // consecutive eligible quiet ticks
	ring        [window]time.Duration
	started     bool
	start, last int64 // second of the first step (or reset), and of the last one written
}

// New returns a controller at the floor, the rate the job starts with. floor == ceil is a fixed cap that never moves.
func New(floor, ceil uint32) *Ctl {
	c := &Ctl{floor: floor, ceil: ceil}
	c.cur.Store(floor)
	return c
}

// Floor is the lowest rate, the one a refused change falls back to.
func (c *Ctl) Floor() uint32 { return c.floor }

// Current is the last rate the job accepted.
func (c *Ctl) Current() uint32 { return c.cur.Load() }

// MarkStuck records that the job refused a change and then the floor: the controller stops moving, and the pacer treats
// the cap as the floor (PaceRate, AtCeiling false) although the job may still run at a higher rate.
func (c *Ctl) MarkStuck() { c.stuck.Store(true) }

// PaceRate is the rate reads pace against: Current, or the floor once stuck.
func (c *Ctl) PaceRate() uint32 {
	if c.stuck.Load() {
		return c.floor
	}
	return c.cur.Load()
}

// AtCeiling: the job runs at the ceiling, so reads need no pacing. A fixed cap (floor == ceiling) never is, nor is a
// stuck one.
func (c *Ctl) AtCeiling() bool { return c.ceil > c.floor && c.cur.Load() >= c.ceil && !c.stuck.Load() }

// Accepted records the rate the job took. Anything below the ceiling restarts the quiet streak, so a refused rise that
// fell back to the floor waits another 3 quiet seconds before it is tried again.
func (c *Ctl) Accepted(rate uint32) {
	c.cur.Store(rate)
	if rate < c.ceil {
		c.streak = 0
	}
}

// Reset restarts the self60 window (after a sleep-resume or a wall-clock step): the next 60 s are not eligible, and
// while not eligible the rule wants the floor, so a reset taken at the ceiling drops on the next Step.
func (c *Ctl) Reset(now time.Time) {
	c.ring = [window]time.Duration{}
	c.streak = 0
	c.started, c.start, c.last = true, now.Unix(), now.Unix()-1
}

// Eligible: a whole window of self CPU is known, so self60 may decide.
func (c *Ctl) Eligible() bool { return c.started && c.last-c.start >= window }

// Self60 is the collector's CPU over the last 60 s, in % of one core; missed seconds count as 0.
func (c *Ctl) Self60() float64 {
	var sum time.Duration
	for _, d := range c.ring {
		sum += d
	}
	return sum.Seconds() / window * 100
}

// Step adds the CPU the process used since the previous step to the second of now, then returns the rate the rule wants
// and whether it differs from Current. A second before the last one, or a gap longer than the window, restarts the
// window (Reset): the collector also resets on a detected clock step or sleep, this guards any other caller. hostBusy is % of the machine; runQueue counts only when rqFresh. It changes
// nothing the job sees: apply the rate, then call Accepted.
func (c *Ctl) Step(now time.Time, hostBusy, runQueue float64, rqFresh bool, selfCPUDelta time.Duration) (rate uint32, change bool) {
	sec := now.Unix()
	if !c.started || sec < c.last || sec-c.last > window { // a backward step would rewrite live slots; a gap past the window left none
		c.Reset(now)
	}
	if sec > c.last {
		for s := max(c.last+1, sec-window+1); s < sec; s++ { // missed seconds count as 0
			c.ring[s%window] = 0
		}
		c.ring[sec%window], c.last = 0, sec
	}
	c.ring[sec%window] += max(selfCPUDelta, 0)
	eligible := c.Eligible()
	self := c.Self60()
	rqHigh := rqFresh && runQueue > rqDown
	rqLow := !rqFresh || runQueue <= rqUp
	rate = c.Current()
	switch {
	case !eligible || hostBusy > busyDown || rqHigh || self > selfDown:
		c.streak, rate = 0, c.floor
	case hostBusy < busyUp && rqLow && self < selfUp:
		if c.streak++; c.streak >= upAfter {
			rate = c.ceil
		}
	default:
		c.streak = 0
	}
	return rate, rate != c.Current()
}
