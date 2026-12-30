package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"runtime"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"time"

	"daybook/capctl"
	"daybook/logline"
	"daybook/sample"
	"daybook/stream"
)

// Clock is injectable so tests drive the loop without sleeping.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

const (
	shedAfter      = time.Second
	shedFor        = 30                    // seconds of coarse per-process scans after a shed
	shedScanSec    = 10                    // under shed, one scan per this many seconds; copies of it in between
	shedScanRun    = 2                     // slow scans in a row that shed: one blocked read is noise, two are a pattern
	shedCPUShare   = 0.5                   // a tick may spend at most half the per-second budget before the scan is shed
	shedCPUMax     = 69 * time.Millisecond // 3 × the measured p99.9 of non-shed tickCpuMs (23 ms)
	shedCPUMin     = 20 * time.Millisecond // a small budget (a 5 % quota, 0.05) must not shed ordinary ticks
	shedBudget0    = 0.1                   // the budget when none is known (no job, or no cgroup cap): a tenth of one core
	pingTimeout    = 900 * time.Millisecond
	mediaTimeout   = 3 * time.Second
	cifsWindow     = 10              // seconds of share byte readings behind MountInUse
	jumpMin        = 5 * time.Second // a sleep or a wall-clock step, not a stall
	stuckAfter     = 5               // seconds a sat or NVML call may be outstanding before it shows as stuck
	satOpenAfter   = 60              // the sat slot's first call opens the PDH query (~0.25 CPU-s, > 5 s under the cap)
	stageMinTickMs = 100             // a tick this slow or slower says where its time went (Self.Stages)
)

// The fixed stages of a tick, as Self.Stages names them; each filler adds extra.<name>, and rest is the remainder.
const (
	stPre = iota
	stSlots
	stHost
	stGroups
	stScan
	stSelf
	stWin
	nStages
)

var stageNames = [nStages]string{"pre", "slots", "host", "groups", "scan", "self", "win"}

// extraFill is a synchronous filler run at the end of each tick; Name labels its time in Self.Stages.
type extraFill struct {
	Name string
	Fill func(now time.Time, f *sample.Frame)
}

const (
	scanBudget = 500 * time.Millisecond // Windows: the tick waits for its scan until this far into its second
	scanMaxAge = 15                     // copies of a scan stop this many seconds after it; the frame delivering a scan shows it however old
)

// defaultEventKinds are the group kinds whose start/stop become events when deps.eventKinds is empty.
var defaultEventKinds = map[string]bool{"container": true, "service": true}

type spaceResult struct {
	aFree, aTotal, bFree, bTotal uint64
	at                           int64
	state                        string
}

// deps are the samplers Run drives; tests replace them with fakes. Any probe (ping, peer, cifs, mount) may be nil:
// it is then never started nor reported. The hooks below the probes are nil or false on Linux.
type deps struct {
	host         func(time.Time) (sample.Host, uint64, error) // host + BusyTicks
	cgroups      func(time.Time) ([]sample.Cgroup, error)
	procs        func(time.Time, uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) // top, other, full
	cifs         func() (uint64, error)
	pingInternet func(context.Context) (float64, error)
	pingWatcher  func(context.Context) (float64, error)
	peer         func(time.Time) (rx, tx float64, online bool, err error)
	media        func(context.Context, time.Time) ([]sample.Session, map[string]string) // nil: disabled
	mediaErr     error                                                                  // why media is disabled
	mountLatency func() (*float64, string)
	mountSpace   func() spaceResult
	self         func() (ticks, rss, commit uint64, ok bool) // commit 0: not reported (Linux)
	threadCPU    func() time.Duration                        // the calling thread's CPU; nil or negative: unavailable
	boostThread  func() string                               // raises the tick thread's priority; "" or a failure text; nil: no boost
	procCPU      func() time.Duration                        // the process's CPU; nil or negative: unavailable
	setCap       func(uint32) error                          // moves the job's hard CPU cap; nil: no job (or Linux), no controller
	cap          *capctl.Ctl                                 // the cap controller setCap applies (option D)
	procScanSec  int64                                       // 0 means 1
	scanBudget   time.Duration                               // > 0: the scan runs on its own worker thread and the tick waits for it until this far into its second; 0: inline
	scanTimer    func(time.Duration) <-chan time.Time        // the scan deadline's timer; nil: time.After (tests replace it)
	scanSent     func()                                      // tests: called by the worker after each hand-over; nil in production
	scanExit     func()                                      // tests: called when the worker exits; nil in production
	scanReset    func()                                      // after a discarded scan: the process sampler's next scan drops its rate baseline; nil: none
	budgetPerSec float64                                     // CPU-s per s the shed rule counts on; 0 means shedBudget0
	spawn        func(func())
	startSeq     uint64
	startNotes   []string // probe-error texts for the first frame (mask extra file problems)

	extra            []extraFill // synchronous fillers, run at the end of each tick
	groupsAfterProcs bool        // call cgroups after procs (groups built from the process scan)
	// intervals returns the biased and unbiased interrupt-time deltas since its previous call; nil: no sleep detection.
	intervals  func() (biased, unbiased time.Duration)
	resetRates func()               // after a sleep: samplers drop their rate baselines
	eventKinds map[string]bool      // group kinds with start/stop events; empty: defaultEventKinds
	startEvent func() *sample.Event // its event goes into the first frame
	// win (PDH saturation, GPU engines, power) and nvml (NVIDIA detail, gated by the last win result) run in
	// their own slots; with win set, every frame gets a Win for the extra fillers to complete.
	win  func(time.Time) (sample.Win, error)
	nvml func(time.Time, sample.NVMLGate) ([]sample.GPU, string)

	hooks stream.Hooks // request-path lookups handed to the stream server once, before the first tick (nil funcs on Linux)
	stop  func()       // when Run returns (unsubscribes power notifications); may be nil
}

// Run samples once per wall-clock second until ctx ends. out gets each frame plus the full scaled
// process list (nil on a shed copy tick, a failed scan or a frame without procs; between normal scans, a copy of the
// last one) for the flight recorder; f.Self.ScanT is the time of the scan it came from. out is called synchronously
// on the tick goroutine and must not block.
func Run(ctx context.Context, cfg Config, clk Clock, out func(sample.Frame, []sample.Proc), setHooks func(stream.Hooks)) error {
	if clk == nil {
		clk = realClock{}
	}
	d := prodDeps(cfg)
	if d.stop != nil {
		defer d.stop()
	}
	if setHooks != nil {
		setHooks(d.hooks)
	}
	d.startSeq = cfg.StartSeq
	d.procScanSec = int64(cfg.ProcScanSec)
	d.budgetPerSec = shedBudget(cfg)
	d.startNotes = cfg.MaskErr
	return run(ctx, clk, d, out)
}

// slot runs one probe single-flight off the tick goroutine and holds its latest unread result.
type slot[T any] struct {
	next  int64 // touched only by the tick goroutine
	mu    sync.Mutex
	busy  bool
	fresh bool
	stale bool  // the running call was kicked before a sleep: discard its result
	since int64 // tick second the running call was kicked
	val   T
}

func (s *slot[T]) kick(spawn func(func()), t, every int64, f func() T) {
	if t < s.next {
		return
	}
	s.next = t + every
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		return
	}
	s.busy, s.since = true, t
	s.mu.Unlock()
	spawn(func() {
		v := f()
		s.mu.Lock()
		if !s.stale {
			s.val, s.fresh = v, true
		}
		s.busy, s.stale = false, false
		s.mu.Unlock()
	})
}

// drop discards the unread result and the result of a call still running.
func (s *slot[T]) drop() {
	s.mu.Lock()
	s.fresh, s.stale = false, s.busy
	s.mu.Unlock()
}

// stuck reports a call outstanding for more than after seconds, and its kick second.
func (s *slot[T]) stuck(t, after int64) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.since, s.busy && t-s.since > after
}

// rebase restarts the outstanding call's clock: time asleep is not time stuck.
func (s *slot[T]) rebase(t int64) {
	s.mu.Lock()
	if s.busy {
		s.since = t
	}
	s.mu.Unlock()
}

// take returns the result completed since the last take, if any.
func (s *slot[T]) take() (v T, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok = s.val, s.fresh
	s.fresh = false
	return v, ok
}

type pingRes struct {
	ms  float64
	err error
}

type peerRes struct {
	rx, tx float64
	online bool
	err    error
}

type mediaRes struct {
	s  []sample.Session
	st map[string]string
}

type latRes struct {
	ms    *float64
	state string
}

// satRes and nvmlRes carry their kick second: a result that took longer than stuckAfter is dropped, not shown as live.
type satRes struct {
	w   sample.Win
	err error
	at  int64
}

type nvmlRes struct {
	g  []sample.GPU
	st string
	at int64
}

type reading struct {
	t int64
	v uint64
}

// scanJob is a scan the tick hands to the scan worker; scanRes is its result, handed back.
type scanJob struct {
	t    int64
	now  time.Time
	busy uint64
}

type scanRes struct {
	procs, full []sample.Proc
	other       sample.ProcOther
	recon       *sample.Recon
	err         error
	t           int64         // the kick tick's T
	wall        time.Duration // real time: the scan's true duration
	cpu         *float64      // the worker thread's CPU, ms; nil inline or unmeasured
}

// scanCache is the last per-process scan, reused on ticks between scans.
type scanCache struct {
	ok          bool
	t, fromT    int64 // the scan's T and the start of the interval its rates cover (0: unknown)
	procs, full []sample.Proc
	other       sample.ProcOther
	recon       sample.Recon
	hasRecon    bool
}

type runner struct {
	d                     deps
	clk                   Clock
	seq                   uint64
	lastSec               int64
	lastNow               time.Time // wall time of the last tick, for intervals
	missed                int
	shedUntil             int64
	slowScans             int // scans over shedAfter in a row; ticks without a scan neither count nor reset it
	internet, watcher     slot[pingRes]
	peer                  slot[peerRes]
	media                 slot[mediaRes]
	lat                   slot[latRes]
	space                 slot[spaceResult]
	probes                sample.Probes // state that persists between results
	peerKnown             bool
	sessions              []sample.Session
	mediaSt               map[string]string
	latState, prevMountSt string
	cifs                  []reading
	cgPrev                []sample.Cgroup
	haveCg                bool
	errs                  map[string]string // source -> last reported error
	selfTicks, selfRSS    uint64
	selfCommit            uint64
	selfAt                time.Time
	started, stepNoted    bool
	pending               []sample.Event // detected between frames, emitted with the next one
	scan                  scanCache
	sat                   slot[satRes]
	nvml                  slot[nvmlRes]
	gate                  sample.NVMLGate // from the last sat result
	nvmlSt                string
	satStuck, nvmlStuck   bool
	satAnswered           bool                   // the sat slot's first call (the PDH open) has returned
	lastScanOK            int64                  // T of the last successful per-process scan; its run queue is fresh within 2 s
	lastScanT             int64                  // T of the last scan attempt, successful or not: the shed cadence
	rateFrom              int64                  // T of the successful scan the samplers' rate baseline is from; 0 after a sleep-resume
	wasShed               bool                   // the previous tick was shed: the next unshed tick scans
	stages                [nStages]time.Duration // the current tick's time per fixed stage
	fills                 []time.Duration        // and per filler, in d.extra order
	fillNames             []string               // "extra.<name>" per filler, built once
	capProc               time.Duration          // the process CPU read at the previous tick's start, for the controller's self60; negative: none
	capStuck              bool                   // a refused rate and a refused floor: the controller stops adjusting
	capRefused            bool                   // a refused rate was noted once (the floor held)
	// The scan worker (deps.scanBudget > 0): at most one scan in flight, so no job identity is needed.
	scanJobs    chan scanJob
	scanDone    chan scanRes
	scanTimer   func(time.Duration) <-chan time.Time
	scanBusy    bool  // a scan is in flight
	scanDiscard bool  // the scan in flight was kicked before a sleep: drop its result
	scanStuck   bool  // its probe-stuck event went out
	scanSince   int64 // T of its kick (rebased on a sleep-resume)
}

func run(ctx context.Context, clk Clock, d deps, out func(sample.Frame, []sample.Proc)) error {
	r := &runner{d: d, clk: clk, latState: "idle", errs: map[string]string{}, seq: max(d.startSeq, 1) - 1, nvmlSt: "nvml: pending", capProc: -1, fills: make([]time.Duration, len(d.extra))}
	for _, x := range d.extra {
		r.fillNames = append(r.fillNames, "extra."+x.Name)
	}
	// The tick goroutine keeps one thread for good, so threadCPU measures the tick alone and the boost below lands on it.
	runtime.LockOSThread() // stays locked when run() returns: harmless, the process exits right after
	if d.boostThread != nil {
		if msg := d.boostThread(); msg != "" {
			r.pending = append(r.pending, sample.Event{Kind: "probe-error", Text: msg})
		}
	}
	if d.scanBudget > 0 {
		r.scanJobs, r.scanDone, r.scanTimer = make(chan scanJob, 1), make(chan scanRes, 1), d.scanTimer
		if r.scanTimer == nil {
			r.scanTimer = time.After
		}
		ready := make(chan string)
		go r.scanWorker(ready)
		if msg := <-ready; msg != "" {
			r.pending = append(r.pending, sample.Event{Kind: "probe-error", Text: "scan thread: " + msg})
		}
		defer close(r.scanJobs) // the worker finishes a running scan, hands it to the empty buffer and exits
	}
	gcPrev, gcCur := gcSamples(), gcSamples()
	if d.startEvent != nil {
		if e := d.startEvent(); e != nil {
			r.pending = append(r.pending, *e)
		}
	}
	for _, n := range d.startNotes {
		r.pending = append(r.pending, sample.Event{Kind: "probe-error", Text: n})
	}
	note := func(kind, msg string) {
		logline.Print("daybook: " + msg)
		r.pending = append(r.pending, sample.Event{Kind: kind, Text: msg})
	}
	var tickEnd time.Time  // the end of the last tick, until the next loop top takes the tail from it
	var tail time.Duration // held for the next frame: a pass that ends in continue builds none
	for {
		now := clk.Now()
		if !tickEnd.IsZero() {
			tail, tickEnd = now.Sub(tickEnd), time.Time{}
		}
		aim := now.Truncate(time.Second).Add(time.Second)
		select {
		case <-ctx.Done():
			return nil
		case <-clk.After(aim.Sub(now)):
		}
		if ctx.Err() != nil {
			return nil
		}
		now = clk.Now()
		t := now.Unix()
		wake := now.Sub(aim)
		late := 0
		if r.lastSec != 0 {
			if t <= r.lastSec { // woke early or the wall clock stepped back: freeze until it passes lastSec
				if back := r.lastSec + 1 - t; back > 1 && !r.stepNoted {
					note("clock-step", fmt.Sprintf("wall clock stepped back %d s", back))
					r.stepNoted = true
				}
				continue
			}
			late = int(t - r.lastSec - 1)
		}
		stepped := false
		if r.d.intervals != nil {
			biased, unbiased := r.d.intervals() // on every tick, so each delta spans one tick interval
			// Wall time: on Windows time.Now's monotonic reading is the biased interrupt time it is compared with.
			wall := now.Round(0).Sub(r.lastNow.Round(0))
			switch {
			case r.lastSec == 0:
			case biased-unbiased > jumpMin:
				note("sleep-resume", fmt.Sprintf("slept %d s", int((biased-unbiased).Round(time.Second).Seconds())))
				late = 0
				wake, tail = 0, 0 // the time asleep is neither a late timer nor a slow tail
				if r.d.resetRates != nil {
					r.d.resetRates()
				}
				r.scan, r.rateFrom = scanCache{}, 0 // copies from before the sleep are stale, and the rates restart
				if r.scanBusy {
					r.scanDiscard, r.scanSince = true, t // time asleep is not time stuck
				}
				for _, s := range []interface{ drop() }{&r.internet, &r.watcher, &r.peer, &r.media, &r.lat, &r.space, &r.sat, &r.nvml} {
					s.drop()
				}
				r.sat.rebase(t)
				r.nvml.rebase(t)
				if r.d.cap != nil {
					r.d.cap.Reset(now) // the self60 window restarts: no rise for 60 s
				}
			case wall-biased > jumpMin:
				if !r.stepNoted {
					note("clock-step", fmt.Sprintf("wall clock stepped forward %d s", int((wall-biased).Round(time.Second).Seconds())))
				}
				late, stepped = 0, true
				wake = 0 // the wall clock moved, not the timer
				if r.d.cap != nil {
					r.d.cap.Reset(now) // the self60 ring is indexed by wall second (a step back restarts it inside Step)
				}
			}
		}
		r.missed += late // never caught up: late seconds are skipped
		r.lastSec, r.lastNow, r.stepNoted = t, now, stepped
		thr0, proc0 := cpuOf(r.d.threadCPU), cpuOf(r.d.procCPU)
		metrics.Read(gcPrev)
		r.stages[stPre] = clk.Now().Sub(now)
		f, full := r.tick(ctx, now)
		tickEnd = clk.Now()
		dur := tickEnd.Sub(now)
		f.Self.TickCPUMs, f.Self.TickProcCPUMs = cpuDelta(r.d.threadCPU, thr0), cpuDelta(r.d.procCPU, proc0)
		// gcCpuMs is a cycle-end lump: the runtime updates /cpu/classes/gc/total only at mark termination. Mark-worker bursts show in tickProcCpuMs - tickCpuMs with gcCycles > 0
		// (minus scanCpuMs when set: the worker's scan CPU while the tick waits also lands in tickProcCpuMs).
		metrics.Read(gcCur)
		f.Self.GCCycles, f.Self.GCPauseMs, f.Self.GCCPUMs = gcDelta(gcPrev, gcCur)
		f.Self.TickMs = msOf(dur)
		if f.Self.TickMs >= stageMinTickMs {
			f.Self.Stages = r.stageMs(dur)
		}
		f.Self.WakeMs, f.Self.TailMs = lateMs(wake), lateMs(tail)
		tail = 0
		if reason := r.shedReason(f.Self, dur); reason != "" {
			if !f.Self.Shed { // on entry only: a shed reason while shedding extends the shed silently
				s := f.Self
				note("shed", fmt.Sprintf("shed %d s: reason=%s tickMs=%.1f tickCpuMs=%s scanMs=%s scanCpuMs=%s procCpuMs=%s gcPauseMs=%s",
					shedFor, reason, s.TickMs, msText(s.TickCPUMs), msText(s.ScanMs), msText(s.ScanCPUMs), msText(s.TickProcCPUMs), msText(s.GCPauseMs)))
			}
			r.shedUntil = t + shedFor
		}
		if r.d.setCap != nil && r.d.cap != nil {
			r.stepCap(&f, now, proc0)
		}
		r.seq++
		f.Seq = r.seq
		f.Self.Missed = r.missed
		out(f, full)
	}
}

func (r *runner) tick(ctx context.Context, now time.Time) (sample.Frame, []sample.Proc) {
	mark := r.clk.Now()
	lap := func(d *time.Duration) { // the time since mark is one stage's
		n := r.clk.Now()
		*d, mark = n.Sub(mark), n
	}
	t := now.Unix()
	f := sample.Frame{T: t}
	ev := func(kind, text string) { f.Events = append(f.Events, sample.Event{T: t, Kind: kind, Text: text}) }
	report := func(src, msg string) { // once per distinct error per source
		if msg != "" && msg != r.errs[src] {
			ev("probe-error", src+": "+msg)
		}
		r.errs[src] = msg
	}
	for _, e := range r.pending {
		ev(e.Kind, e.Text)
	}
	r.pending = nil
	if !r.started && r.d.mediaErr != nil {
		report("media", "config: "+r.d.mediaErr.Error())
	}
	r.started = true

	// Results that completed since the last tick.
	// A timeout is the normal "no answer" (a nil latency); any other ping error is reported once until a success.
	for _, p := range []struct {
		src string
		s   *slot[pingRes]
		dst **float64
	}{{"ping internet", &r.internet, &f.Probes.InternetMs}, {"ping watcher", &r.watcher, &f.Probes.WatcherMs}} {
		if v, ok := p.s.take(); ok && v.err == nil {
			*p.dst = &v.ms
			report(p.src, "")
		} else if ok && !isTimeout(v.err) {
			report(p.src, v.err.Error())
		}
	}
	if v, ok := r.peer.take(); ok {
		report("peer", errText(v.err))
		if v.err == nil {
			r.probes.WatcherRx, r.probes.WatcherTx = v.rx, v.tx
			if r.peerKnown && v.online == r.probes.WatcherOffline {
				ev(map[bool]string{true: "peer-online", false: "peer-offline"}[v.online], "watcher")
			}
			r.peerKnown, r.probes.WatcherOffline = true, !v.online
		}
	}
	if v, ok := r.media.take(); ok {
		r.sessions, r.mediaSt = v.s, v.st
		apps := make([]string, 0, len(v.st))
		for app := range v.st {
			apps = append(apps, app)
		}
		slices.Sort(apps)
		for _, app := range apps {
			report("media "+app, strings.TrimPrefix(v.st[app], "ok"))
		}
	}
	if v, ok := r.lat.take(); ok {
		f.Probes.MountMs, r.latState = v.ms, v.state
	}
	if v, ok := r.space.take(); ok {
		if v.aTotal != 0 {
			r.probes.MountFree, r.probes.MountTotal = v.aFree, v.aTotal
		}
		if v.at != 0 {
			r.probes.SpaceFree, r.probes.SpaceTotal, r.probes.SpaceAt = v.bFree, v.bTotal, v.at
		}
		report("storage", strings.TrimPrefix(v.state, "ok"))
	}

	// Mount gating: share bytes over the last 10 s, or an open media session.
	var delta uint64
	cifsErr := ""
	v, err := uint64(0), error(fs.ErrNotExist) // no cifs sampler: no traffic
	if r.d.cifs != nil {
		v, err = r.d.cifs()
	}
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, sample.ErrNoCIFSShare):
		r.cifs = r.cifs[:0] // share unmounted (autofs idle) or cifs not loaded: no traffic
	case err != nil:
		cifsErr = "cifs stats: " + err.Error()
	default:
		if n := len(r.cifs); n > 0 && v < r.cifs[n-1].v {
			r.cifs = r.cifs[:0] // counter reset (remount): a gap, not a negative delta
		}
		r.cifs = append(r.cifs, reading{t, v})
		for len(r.cifs) > 1 && r.cifs[0].t < t-cifsWindow {
			r.cifs = r.cifs[1:]
		}
		delta = r.cifs[len(r.cifs)-1].v - r.cifs[0].v
	}
	mountSt := "idle"
	// An unhealthy last result (timeout, stuck, error) keeps showing and keeps probing until an "ok".
	if r.d.mountLatency != nil && ((cifsErr == "" && sample.MountInUse(delta, len(r.sessions))) || (r.latState != "ok" && r.latState != "idle")) {
		mountSt = r.latState
		r.lat.kick(r.d.spawn, t, 10, func() latRes { ms, st := r.d.mountLatency(); return latRes{ms, st} })
	} else {
		r.latState = "idle"
	}
	if cifsErr != "" {
		mountSt = cifsErr
	}
	if strings.HasPrefix(mountSt, "stuck since") && !strings.HasPrefix(r.prevMountSt, "stuck since") {
		ev("probe-stuck", "mount: "+mountSt)
	}
	r.prevMountSt = mountSt

	// Start probes that are due; none of them blocks the tick.
	sp := r.d.spawn
	if r.d.pingInternet != nil {
		r.internet.kick(sp, t, 1, func() pingRes { ms, err := r.d.pingInternet(ctx); return pingRes{ms, err} })
	}
	if r.d.pingWatcher != nil {
		r.watcher.kick(sp, t, 1, func() pingRes { ms, err := r.d.pingWatcher(ctx); return pingRes{ms, err} })
	}
	if r.d.peer != nil {
		r.peer.kick(sp, t, 5, func() peerRes { rx, tx, on, err := r.d.peer(now); return peerRes{rx, tx, on, err} })
	}
	if r.d.media != nil {
		r.media.kick(sp, t, 10, func() mediaRes {
			c, cancel := context.WithTimeout(ctx, mediaTimeout)
			defer cancel()
			s, st := r.d.media(c, now)
			return mediaRes{s, st}
		})
	}
	if r.d.mountSpace != nil {
		r.space.kick(sp, t, 15*60, r.d.mountSpace)
	}
	lap(&r.stages[stSlots])

	// Inline local reads: host first (procs need its BusyTicks), cgroups before procs (group names),
	// or after them when groups are built from the process scan.
	host, busy, err := r.d.host(now)
	report("host", errText(err))
	f.Host = host
	lap(&r.stages[stHost])
	groups := func() { // timed by itself: it runs before the scan or after it
		defer func(t0 time.Time) { r.stages[stGroups] = r.clk.Now().Sub(t0) }(r.clk.Now())
		switch cgs, err := r.d.cgroups(now); {
		case errors.Is(err, sample.ErrSkip): // no reading this tick: no events, nothing to report
		default:
			report("cgroups", errText(err))
			if err == nil || cgs != nil { // groups can come with an error (an unreadable user.slice)
				f.Cgroups = cgs
				r.cgroupEvents(cgs, ev)
			}
		}
	}
	if !r.d.groupsAfterProcs {
		groups()
	}
	mark = r.clk.Now()
	every := max(r.d.procScanSec, 1)
	f.Self.Shed = t <= r.shedUntil
	if f.Self.Shed {
		every = shedScanSec
	}
	f.Self.ProcScanSec = int(every)
	// A copy tick: under shed until shedScanSec after the last attempt; otherwise between due scans. Anything else is
	// due: the first tick, a due second, and the first tick after a shed or a failed scan.
	copyTick := func() bool {
		return (f.Self.Shed && t-r.lastScanT < shedScanSec) || (!f.Self.Shed && r.scan.ok && !r.wasShed && t%every != 0)
	}
	var full []sample.Proc
	switch {
	case r.d.scanBudget > 0:
		full = r.scanAsync(ctx, &f, now, busy, copyTick, ev, report)
	case !copyTick():
		t0 := r.clk.Now()
		res := scanRes{t: t}
		res.procs, res.other, res.full, res.recon, res.err = r.d.procs(now, busy)
		res.wall = r.clk.Now().Sub(t0)
		r.lastScanT = t
		full = r.applyScan(&f, res, report)
	case r.scan.ok:
		full = r.copyScan(&f)
	}
	r.wasShed = f.Self.Shed
	lap(&r.stages[stScan])
	if r.d.groupsAfterProcs {
		groups()
	}
	mark = r.clk.Now()

	// A failed read keeps the previous baseline and RSS, so the next good read shows no spike.
	if ticks, rss, commit, ok := r.d.self(); ok {
		if dt := now.Sub(r.selfAt).Seconds(); !r.selfAt.IsZero() && dt > 0 && ticks >= r.selfTicks {
			f.Self.CPU = float64(ticks-r.selfTicks) / 100 / dt * 100 // USER_HZ = 100
		}
		r.selfTicks, r.selfAt, r.selfRSS, r.selfCommit = ticks, now, rss, commit
	}
	f.Self.RSS, f.Self.MemCommit = r.selfRSS, r.selfCommit
	lap(&r.stages[stSelf])

	f.Probes.WatcherOffline, f.Probes.WatcherRx, f.Probes.WatcherTx = r.probes.WatcherOffline, r.probes.WatcherRx, r.probes.WatcherTx
	f.Probes.MountState = mountSt
	f.Probes.MountFree, f.Probes.MountTotal = r.probes.MountFree, r.probes.MountTotal
	f.Probes.SpaceFree, f.Probes.SpaceTotal, f.Probes.SpaceAt = r.probes.SpaceFree, r.probes.SpaceTotal, r.probes.SpaceAt
	f.Media, f.MediaStatus = r.sessions, r.mediaSt
	mark = r.clk.Now()
	if r.d.win != nil {
		f.Win = r.winFrame(now, ev, report)
		lap(&r.stages[stWin])
	}
	for i, x := range r.d.extra {
		x.Fill(now, &f)
		lap(&r.fills[i])
	}
	return f, full
}

// stageMs is a slow tick's Self.Stages: a new map each time, since the frame outlives the tick. rest is dur less
// the named stages.
func (r *runner) stageMs(dur time.Duration) map[string]float64 {
	m := make(map[string]float64, nStages+len(r.fills)+1)
	rest := dur
	add := func(name string, d time.Duration) { m[name], rest = msOf(d), rest-d }
	for i, name := range stageNames {
		if i != stWin || r.d.win != nil {
			add(name, r.stages[i])
		}
	}
	for i, name := range r.fillNames {
		add(name, r.fills[i])
	}
	m["rest"] = msOf(max(rest, 0))
	return m
}

// lateMs is a wake or tail figure: nil under 1 ms.
func lateMs(d time.Duration) *float64 {
	if d < time.Millisecond {
		return nil
	}
	v := msOf(d)
	return &v
}

// scanAsync is the tick's process-scan section with the scan worker: take a finished scan, kick a due one and wait for
// it until scanBudget into the tick's second (anchored to the second, not to the tick's start), else copy the last scan
// while it is at most scanMaxAge old. One delivery per frame: a frame that delivered a late scan kicks without waiting
// (at procScanSec 1 it does not kick at all).
func (r *runner) scanAsync(ctx context.Context, f *sample.Frame, now time.Time, busy uint64, copyTick func() bool,
	ev func(kind, text string), report func(src, msg string)) []sample.Proc {
	t := f.T
	var full []sample.Proc
	got := false
	take := func(res scanRes) { // every receive clears the in-flight state
		r.scanBusy, r.scanStuck = false, false
		if r.scanDiscard {
			r.scanDiscard = false
			if r.d.scanReset != nil { // the stale job may have used up the resume's reset after the sleep: reset again
				r.d.scanReset()
			}
			return
		}
		full, got = r.applyScan(f, res, report), true
	}
	if r.scanBusy {
		select {
		case res := <-r.scanDone:
			take(res)
		default:
		}
	}
	// At 1 s every tick is due: kicking after a late delivery would leave each next tick a delivery to take, so the
	// scan would stay a second late for good. Skip this second; the next tick starts with nothing in flight and waits.
	if !r.scanBusy && !copyTick() && !(got && f.Self.ProcScanSec == 1) {
		r.scanJobs <- scanJob{t, now, busy} // never blocks: the worker took the previous job before it handed its result over
		r.scanBusy, r.scanSince, r.lastScanT = true, t, t
		// Truncate drops the monotonic reading, so remaining is wall-based: a backward step must not stretch the wait.
		if remaining := min(now.Truncate(time.Second).Add(r.d.scanBudget).Sub(r.clk.Now()), r.d.scanBudget); !got && remaining > 0 {
			select {
			case res := <-r.scanDone:
				take(res)
			case <-r.scanTimer(remaining):
				select { // select picks at random among ready cases: a scan that finished as the timer fired is not a miss
				case res := <-r.scanDone:
					take(res)
				default:
				}
			case <-ctx.Done():
			}
		}
	}
	if !got && r.scan.ok && t-r.scan.t <= scanMaxAge {
		full = r.copyScan(f)
	}
	if r.scanBusy && t-r.scanSince > stuckAfter && !r.scanStuck {
		ev("probe-stuck", "procs: "+stuckSince(r.scanSince))
		r.scanStuck = true
	}
	return full
}

// scanWorker runs the scans the tick kicks, one at a time, on its own OS thread, boosted like the tick's. It reports
// the boost on ready before the first job and exits when scanJobs closes.
func (r *runner) scanWorker(ready chan<- string) {
	if r.d.scanExit != nil {
		defer r.d.scanExit()
	}
	runtime.LockOSThread() // never unlocked: the boosted thread goes down with the goroutine, never back to the pool
	msg := ""
	if r.d.boostThread != nil {
		msg = r.d.boostThread()
	}
	ready <- msg
	for job := range r.scanJobs {
		c0, w0 := cpuOf(r.d.threadCPU), time.Now()
		res := scanRes{t: job.t}
		res.procs, res.other, res.full, res.recon, res.err = r.d.procs(job.now, job.busy)
		res.wall, res.cpu = time.Since(w0), cpuDelta(r.d.threadCPU, c0)
		r.scanDone <- res // never blocks: the tick drained the buffer before it sent this job
		if r.d.scanSent != nil {
			r.d.scanSent()
		}
	}
}

// applyScan puts a scan into the frame and, when it succeeded, into r.scan; it returns the full list.
func (r *runner) applyScan(f *sample.Frame, res scanRes, report func(src, msg string)) []sample.Proc {
	f.Procs, f.Other, f.Recon = res.procs, res.other, res.recon
	wall := msOf(res.wall)
	f.Self.ScanMs, f.Self.ScanCPUMs = &wall, res.cpu
	report("procs", errText(res.err))
	r.scan = scanCache{}
	if res.err != nil {
		// ScanT stays 0 beside the ScanMs: harmless, the Windows sampler returns nil procs on error and the window reads ScanT 0 as an older collector.
		return res.full // a failed scan leaves the samplers' baseline (rateFrom) where it was
	}
	r.lastScanOK = res.t
	r.scan = scanCache{ok: true, t: res.t, fromT: r.rateFrom, procs: cloneProcs(res.procs), full: cloneProcs(res.full), other: res.other}
	r.rateFrom = res.t
	if res.recon != nil {
		r.scan.recon, r.scan.hasRecon = *res.recon, true
	}
	f.Self.ScanT, f.Self.ScanFromT = r.scan.t, r.scan.fromT
	return res.full
}

// copyScan fills the frame from the last scan (each frame owns its slices: the store and flight contracts forbid
// sharing). Under shed the copy has no full list and no Recon: flight falls back, memory stays bounded.
func (r *runner) copyScan(f *sample.Frame) []sample.Proc {
	f.Procs, f.Other = cloneProcs(r.scan.procs), r.scan.other
	f.Self.ScanT, f.Self.ScanFromT = r.scan.t, r.scan.fromT
	if f.Self.Shed {
		return nil
	}
	if r.scan.hasRecon {
		rc := r.scan.recon
		f.Recon = &rc
	}
	return cloneProcs(r.scan.full)
}

// winFrame takes the sat and NVML results and kicks both again. A call outstanding for more than stuckAfter
// seconds shows as "stuck since T" and blocks new kicks; no older values stand in for its result.
func (r *runner) winFrame(now time.Time, ev func(kind, text string), report func(src, msg string)) *sample.Win {
	t := now.Unix()
	stuck := func(on *bool, st string) {
		if !*on {
			ev("probe-stuck", st)
		}
		*on = true
	}
	w := sample.Win{SatState: "pdh: pending"}
	satAfter := int64(stuckAfter)
	if !r.satAnswered {
		satAfter = satOpenAfter
	}
	v, ok := r.sat.take()
	r.satAnswered = r.satAnswered || ok
	if ok && t-v.at <= satAfter {
		switch {
		case v.err == nil:
			w, r.gate = v.w, sample.GateOf(v.w)
			w.SatState = "ok"
		case errors.Is(v.err, sample.ErrSkip): // the first collect after open or a sleep
		default:
			w.SatState = "pdh: " + v.err.Error()
		}
		if !errors.Is(v.err, sample.ErrSkip) {
			report("pdh", errText(v.err))
		}
	}
	if since, ok := r.sat.stuck(t, satAfter); ok {
		w = sample.Win{SatState: "pdh: " + stuckSince(since)}
		stuck(&r.satStuck, w.SatState)
	} else {
		r.satStuck = false
	}
	r.sat.kick(r.d.spawn, t, 1, func() satRes { v, err := r.d.win(now); return satRes{v, err, t} })

	w.GPUState = ""
	if r.d.nvml != nil {
		var gpus []sample.GPU
		if v, ok := r.nvml.take(); ok && t-v.at <= stuckAfter {
			gpus, r.nvmlSt = v.g, v.st
			why, _ := strings.CutPrefix(v.st, "nvml: unavailable: ")
			if why == v.st {
				why = "" // up, partial or idle: not an error
			}
			report("nvml", why)
		}
		w.GPUState = r.nvmlSt
		if since, ok := r.nvml.stuck(t, stuckAfter); ok {
			w.GPUState, gpus = "nvml: "+stuckSince(since), nil
			stuck(&r.nvmlStuck, w.GPUState)
		} else {
			r.nvmlStuck = false
		}
		gate := r.gate
		r.nvml.kick(r.d.spawn, t, 1, func() nvmlRes { g, st := r.d.nvml(now, gate); return nvmlRes{g, st, t} })
		w.GPU = sample.MergeNVML(w.GPU, gpus)
	}
	switch { // the GPU utilisation comes from PDH, so its state shows here too
	case w.SatState != "ok" && w.GPUState != "":
		w.GPUState = w.SatState + "; " + w.GPUState
	case w.SatState != "ok":
		w.GPUState = w.SatState
	case w.GPUState == "":
		w.GPUState = "ok"
	}
	return &w
}

// cloneProcs deep-copies a process list, GPUs included, so no two frames share a backing array.
func cloneProcs(ps []sample.Proc) []sample.Proc {
	out := slices.Clone(ps)
	for i := range out {
		out[i].GPUs = slices.Clone(out[i].GPUs)
	}
	return out
}

// msOf is d in ms to the µs.
func msOf(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// shedReason decides whether this tick sheds the per-process scan, and why: "cpu" when the tick thread's own CPU (plus,
// on the scan worker, the CPU of the scan delivered in this frame) passed shedCPU, "scan-wall" on the shedScanRun-th slow scan in a row, "wall" for a slow tick when there is no thread CPU
// figure; "" for none. A tick that was slow only because the thread waited (paused, preempted, asleep) does not shed.
// The slow-scan run is not reset by a shed: a scan still slow after the shed sheds again at once.
func (r *runner) shedReason(s sample.Self, dur time.Duration) string {
	slowScan := s.ScanMs != nil && *s.ScanMs > msOf(shedAfter)
	if s.ScanMs != nil {
		if slowScan {
			r.slowScans++
		} else {
			r.slowScans = 0
		}
	}
	switch {
	case s.TickCPUMs != nil && *s.TickCPUMs+deref(s.ScanCPUMs) > shedCPUMs(r.d.budgetPerSec):
		return "cpu"
	case slowScan && r.slowScans >= shedScanRun:
		return "scan-wall"
	case s.TickCPUMs == nil && dur > shedAfter:
		return "wall"
	}
	return ""
}

// shedCPUMs is the tick CPU (ms) over which a tick sheds: shedCPUShare of the budget, within shedCPUMin..shedCPUMax.
func shedCPUMs(budget float64) float64 {
	if budget <= 0 {
		budget = shedBudget0
	}
	return max(msOf(shedCPUMin), min(msOf(shedCPUMax), shedCPUShare*budget*1000))
}

func deref(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

// msText is a figure for an event text: "n/a" when not measured.
func msText(v *float64) string {
	if v == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.1f", *v)
}

// cpuOf reads a CPU clock; negative when there is none or the read failed.
func cpuOf(clock func() time.Duration) time.Duration {
	if clock == nil {
		return -1
	}
	return clock()
}

// cpuDelta is the clock's advance since before, in ms; nil when either read failed.
func cpuDelta(clock func() time.Duration, before time.Duration) *float64 {
	after := cpuOf(clock)
	if before < 0 || after < 0 {
		return nil
	}
	v := msOf(after - before)
	return &v
}

// The runtime's GC figures, read before and after each tick (each set is its own, so Read reuses its histogram).
const (
	gcCyclesMetric = "/gc/cycles/total:gc-cycles"
	gcPausesMetric = "/sched/pauses/total/gc:seconds"
	gcCPUMetric    = "/cpu/classes/gc/total:cpu-seconds"
)

func gcSamples() []metrics.Sample {
	return []metrics.Sample{{Name: gcCyclesMetric}, {Name: gcPausesMetric}, {Name: gcCPUMetric}}
}

// gcDelta is the cycles, pause ms and GC CPU ms between two reads of gcSamples; each nil when its metric is missing.
func gcDelta(prev, cur []metrics.Sample) (cycles *int, pause, cpuMs *float64) {
	if prev[0].Value.Kind() == metrics.KindUint64 && cur[0].Value.Kind() == metrics.KindUint64 {
		n := int(cur[0].Value.Uint64() - prev[0].Value.Uint64())
		cycles = &n
	}
	if prev[1].Value.Kind() == metrics.KindFloat64Histogram && cur[1].Value.Kind() == metrics.KindFloat64Histogram {
		v := pauseMs(prev[1].Value.Float64Histogram(), cur[1].Value.Float64Histogram())
		pause = &v
	}
	if prev[2].Value.Kind() == metrics.KindFloat64 && cur[2].Value.Kind() == metrics.KindFloat64 {
		v := math.Round((cur[2].Value.Float64()-prev[2].Value.Float64())*1e6) / 1000
		cpuMs = &v
	}
	return cycles, pause, cpuMs
}

// pauseMs reduces the pause histogram's growth to one figure: Σ new count × the bucket's upper bound, so an upper bound
// on the pause time. An unbounded last bucket counts at its lower bound, which keeps the figure finite.
func pauseMs(prev, cur *metrics.Float64Histogram) float64 {
	s := 0.0
	for i, c := range cur.Counts {
		if i >= len(prev.Counts) || c <= prev.Counts[i] {
			continue
		}
		ub := cur.Buckets[i+1]
		if math.IsInf(ub, 1) {
			ub = cur.Buckets[i]
		}
		s += float64(c-prev.Counts[i]) * ub
	}
	return math.Round(s*1e6) / 1000
}

func stuckSince(t int64) string { return "stuck since " + time.Unix(t, 0).UTC().Format(time.RFC3339) }

// cgroupEvents reports units of the event kinds that appeared or vanished since the last good sample;
// the first is the baseline.
func (r *runner) cgroupEvents(cur []sample.Cgroup, ev func(kind, text string)) {
	has := func(list []sample.Cgroup, id string) bool {
		return slices.ContainsFunc(list, func(c sample.Cgroup) bool { return c.ID == id })
	}
	kinds := r.d.eventKinds
	if len(kinds) == 0 {
		kinds = defaultEventKinds
	}
	if r.haveCg {
		for _, c := range cur {
			if kinds[c.Kind] && !has(r.cgPrev, c.ID) {
				ev(c.Kind+"-start", c.Name)
			}
		}
		for _, c := range r.cgPrev {
			if kinds[c.Kind] && !has(cur, c.ID) {
				ev(c.Kind+"-stop", c.Name)
			}
		}
	}
	r.cgPrev, r.haveCg = cur, true
}

func isTimeout(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// stepCap runs the cap controller once per tick, after the frame is built. capRate shows the rate in force during this
// second; a change decided here shows from the next frame. A refused rate is retried once at the floor; a refused floor
// is reported once and the controller stops, so capRate stays the last rate the job accepted.
func (r *runner) stepCap(f *sample.Frame, now time.Time, proc time.Duration) {
	c := r.d.cap
	f.Self.CapRate = c.Current()
	var self time.Duration // the process's CPU since the previous tick started: about one second's worth
	if proc >= 0 && r.capProc >= 0 {
		self = proc - r.capProc
	}
	r.capProc = proc
	if r.capStuck {
		return
	}
	busy := 100 - f.Host.CPU.Idle - f.Host.CPU.IOWait // a failed host read is all zero: 100 % busy, so the floor
	var rq float64
	if f.Win != nil {
		rq = f.Win.RunQueue
	}
	fresh := f.Win != nil && r.lastScanOK > 0 && f.T-r.lastScanOK <= 2 // frozen between shed scans and after a failed scan
	rate, change := c.Step(now, busy, rq, fresh, self)
	if !change {
		return
	}
	note := func(msg string) {
		logline.Print("daybook: " + msg)
		f.Events = append(f.Events, sample.Event{T: f.T, Kind: "probe-error", Text: msg})
	}
	err := r.d.setCap(rate)
	if err != nil {
		want := rate
		rate = c.Floor()
		if err2 := r.d.setCap(rate); err2 != nil {
			r.capStuck = true
			c.MarkStuck()
			note(fmt.Sprintf("cap: stuck at %d: %v", c.Current(), err2))
			return
		}
		if !r.capRefused { // the floor held; Accepted restarts the streak, so the rise is retried every 3 quiet seconds
			r.capRefused = true
			note(fmt.Sprintf("cap: rate %d refused, at the floor %d: %v", want, rate, err))
		}
	}
	c.Accepted(rate)
}
