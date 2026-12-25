package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"daybook/memlock"
	"daybook/sample"
	"daybook/stream"
)

const constableMaxAge = 10 // seconds: constable's own t older than this is a stalled ETW ticker, not live data

// limitsIsProbeError: the limits string reports a failed job, working-set floor or lock quota.
func limitsIsProbeError(limits string) bool {
	return strings.HasPrefix(limits, "limits: failed") || strings.Contains(limits, "ws min failed") || strings.Contains(limits, "mem lock failed")
}

// lockFields copies the last completed lock pass into s as fresh pointers; no pass leaves them nil.
func lockFields(s *sample.Self, last func() (memlock.Pass, bool)) {
	p, ok := last()
	if !ok {
		return
	}
	s.LockedMB, s.LockedImageMB, s.LockFail, s.LockRefused = &p.LockedMB, &p.ImageMB, &p.Fail, &p.Refused
}

// prodDeps wires the Windows samplers. host and the group feed run inline on the tick goroutine, procs on the scan
// worker (scanBudget); WinSat and NVML each exist once and run only in their own slot (single-flight).
func prodDeps(cfg Config) deps {
	go sample.CycleHz() // 250 ms of sleep; done before the first tick needs it
	sh := &sample.WinShared{}
	vc := &sample.VerCache{}
	notes := &noteBuf{} // probe errors from the samplers (the Grouper's from the scan worker), emitted with the frame being built
	note := notes.add
	if limitsIsProbeError(cfg.Limits) {
		note(cfg.Limits)
	}
	grp := &sample.Grouper{JobsFile: cfg.JobsFile, JobWrapper: cfg.JobWrapper, Services: func() (map[int][]string, error) {
		m, err := sample.WinServices()
		if err == nil {
			sh.SetServices(m)
		}
		return m, err
	}, Report: func(err error) { note("groups: " + err.Error()) }}
	hs := &sample.WinHostSampler{Shared: sh}
	ps := &sample.WinProcSampler{N: cfg.TopN, Snap: sample.WinSnap, Open: sample.NewWinOpen(), GroupOf: grp.GroupOf, Shared: sh}
	procs, procReset := newProcsFunc(ps.ResetRates, ps.Sample)
	sat := &sample.WinSat{Shared: sh}
	nv := &sample.NVML{Path: cfg.NVMLPath}
	stopPower, err := nv.WatchPower()
	if err != nil {
		msg := "nvml: no suspend notifications (" + err.Error() + "): NVML is reset only after a detected sleep"
		fmt.Fprintln(os.Stderr, "daybook:", msg) // daybook.log
		note(msg)
	}
	feed := &sample.GroupFeed{Shared: sh}
	nr := &sample.ConstableReader{Path: cfg.ConstableFile}
	wf := &sample.WinFiller{Shared: sh, Net: func() ([]sample.NetProg, int64, error) {
		now := time.Now()
		progs, at, err := nr.Read(now)
		if err == nil && now.Unix()-at > constableMaxAge {
			return nil, 0, nil
		}
		return progs, at, err
	}}
	dm := sample.NewDiskMap()
	ds := &sample.DriveSampler{Map: dm}
	ks := sample.NewKnownSizes(dm)
	ts := sample.NewTempSampler(dm)
	ads := sample.NewAdapterSampler()
	cs := sample.NewConnSampler()
	d := deps{
		host:             hs.Sample, // before procs in the same tick: procs scale by its busy reading
		procs:            procs,
		scanBudget:       scanBudget,
		scanReset:        procReset,
		cgroups:          feed.Cgroups,
		groupsAfterProcs: true,
		win:              sat.Sample,
		nvml:             nv.Sample,
		extra: []extraFill{{"winfill", wf.Extra}, {"groupfeed", feed.Extra}, {"drives", ds.Extra}, {"known", ks.Extra}, {"temps", ts.Extra}, {"adapters", ads.Extra}, {"conn", cs.Extra}, {"frame", func(_ time.Time, f *sample.Frame) {
			f.Self.Limits = cfg.Limits        // every frame, so a window opened hours after the start still sees an uncapped collector
			lockFields(&f.Self, memLock.Last) // bound per call: memLock is set before the tick goroutine starts
			for _, n := range notes.drain() {
				f.Events = append(f.Events, sample.Event{T: f.T, Kind: "probe-error", Text: n})
			}
		}}},
		intervals: newIntervals(),
		stop:      stopPower,
		resetRates: func() {
			hs.ResetRates()
			procReset() // the sampler belongs to the scan worker: its next scan resets
			sat.ResetRates()
			ts.ResetRates()
			ads.ResetRates()
			nv.Resume()
		},
		eventKinds:  map[string]bool{"task": true},
		startEvent:  func() *sample.Event { return startEvent(filepath.Join(cfg.DataDir, "health.json"), time.Now()) },
		self:        selfUsageNoting(note),
		threadCPU:   sample.ThreadCPU,
		boostThread: boostTickThread,
		procCPU:     procCPU,
		setCap:      cfg.SetRate, // nil when applyLimits failed: the controller is off
		cap:         cfg.Cap,
		spawn:       func(f func()) { go f() },
		hooks: stream.Hooks{Cmdline: sample.WinCmdline, Conns: sample.TCPConnsByPID, Details: func(pid int, start uint64) sample.ProcDetail {
			d := sh.Detail(pid, start)
			if dm.ProvenExe(d.Exe) {
				d.Desc, d.Company = vc.Lookup(d.Exe)
			}
			return d
		}},
	}
	d.media, d.mediaErr = loadMedia(cfg.MediaCredPath)
	return d
}

// noteBuf holds probe-error texts until the tick's last filler drains them; the scan worker adds to it too.
type noteBuf struct {
	mu sync.Mutex
	s  []string
}

func (b *noteBuf) add(msg string) {
	b.mu.Lock()
	b.s = append(b.s, msg)
	b.mu.Unlock()
}

func (b *noteBuf) drain() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.s
	b.s = nil
	return s
}

type procsFunc = func(time.Time, uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error)

// newProcsFunc wraps a process sampler for the scan worker: resetRates (on the tick, after a sleep) only marks the
// reset, and the next procs call runs it, on the worker, before it samples.
func newProcsFunc(reset func(), sampleFn procsFunc) (procs procsFunc, resetRates func()) {
	var pending atomic.Bool
	procs = func(now time.Time, busy uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		if pending.Swap(false) {
			reset()
		}
		return sampleFn(now, busy)
	}
	return procs, func() { pending.Store(true) }
}

// loadMedia: no media.conf means no media server to watch, so the probe is off and silent; a present but unreadable one is a problem.
func loadMedia(path string) (func(context.Context, time.Time) ([]sample.Session, map[string]string), error) {
	mc, err := sample.LoadMediaConfig(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, mediaConfHint(err, path)
	}
	mp := sample.NewMediaPoller(mc, nil)
	mp.CountOnly = true // session count and bitrate only, stripped at ingest
	return mp.Poll, nil
}

// startEvent is collector-start with the age of the previous run's last health record.
func startEvent(path string, now time.Time) *sample.Event {
	text := "no previous health"
	var h health
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &h) == nil && h.T > 0 {
		text = fmt.Sprintf("previous health %d s old", now.Unix()-h.T)
	}
	return &sample.Event{Kind: "collector-start", Text: text}
}
