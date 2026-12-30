// Package flight keeps a 300 s ring of frames and saves it when the host is in trouble.
package flight

import (
	"bytes"
	"compress/flate"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"daybook/logline"
	"daybook/sample"
)

const (
	nameLayout  = "20060102T150405Z" // no colons: Windows-safe and sortable
	psiLimit    = 20.0
	cpuLimit    = 90.0
	cpuSeconds  = 30
	cooldownSec = 600
)

type entry struct {
	f     sample.Frame  // Procs nil: the full list lives in procs
	procs []sample.Proc // Cmdline stripped; see Recorder.cmd
}

// Recorder is driven from the tick goroutine; Add and Check never touch the disk.
type Recorder struct {
	dir                string
	ringSec, maxFiles  int
	maxAge             time.Duration
	cooldown           int64
	skip               func() bool
	beforeWrite        func() // test seam
	mu                 sync.Mutex
	ring               []entry
	cmd                map[procKey]*cmdRef // pid+start for identities in the ring
	consec             int
	prevSeq            uint64
	lastSave           int64
	haveSave, skipping bool
	busy               chan struct{}
	wg                 sync.WaitGroup
	pruneCh            chan time.Time // hourly prune requests from Check, served off the tick
	pruneHour          int64
	pruneMu            sync.Mutex // the pruner and a finished save may prune at once
}

type cmdRef struct {
	line string
	n    int
}

// New prunes the directory once in the background, then again whenever Check sees a frame cross an hour boundary.
func New(dir string, ringSec, maxFiles int, maxAgeDays int) *Recorder {
	r := &Recorder{
		dir: dir, ringSec: ringSec, maxFiles: maxFiles,
		maxAge:   time.Duration(maxAgeDays) * 24 * time.Hour,
		cooldown: cooldownSec,
		cmd:      map[procKey]*cmdRef{},
		busy:     make(chan struct{}, 1),
		pruneCh:  make(chan time.Time, 1),
	}
	go func() { // lives as long as the process; prunes are idempotent, so an exit mid-prune loses nothing
		r.prune(time.Now())
		for t := range r.pruneCh {
			r.prune(t)
		}
	}()
	return r
}

// Skip installs a predicate that, when true (disk low), suppresses saves.
func (r *Recorder) Skip(f func() bool) { r.skip = f }

// Close waits for an in-flight save; call it only after the tick loop has stopped.
func (r *Recorder) Close() { r.wg.Wait() }

type procKey struct {
	pid   int
	start uint64
}

func key(p sample.Proc) procKey { return procKey{p.PID, p.Start} }

// Add stores the frame (shallow copy: the caller must not reuse its slices) and the full process list. fullProcs falls back to f.Procs when nil (shedding).
func (r *Recorder) Add(f sample.Frame, fullProcs []sample.Proc) {
	if fullProcs == nil {
		fullProcs = f.Procs
	}
	e := entry{f: f, procs: make([]sample.Proc, len(fullProcs))}
	e.f.Procs = nil
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := make(map[procKey]bool, len(fullProcs))
	for i, p := range fullProcs {
		k := key(p)
		if !seen[k] {
			seen[k] = true
			if c := r.cmd[k]; c != nil {
				c.n++
			} else {
				r.cmd[k] = &cmdRef{line: p.Cmdline, n: 1}
			}
		}
		p.Cmdline = ""
		e.procs[i] = p
	}
	r.ring = append(r.ring, e)
	for len(r.ring) > r.ringSec {
		r.release(r.ring[0])
		r.ring[0] = entry{}
		r.ring = r.ring[1:]
	}
}

func (r *Recorder) release(e entry) {
	seen := map[procKey]bool{}
	for _, p := range e.procs {
		k := key(p)
		if seen[k] {
			continue
		}
		seen[k] = true
		if c := r.cmd[k]; c != nil {
			if c.n--; c.n <= 0 {
				delete(r.cmd, k)
			}
		}
	}
}

// Check evaluates the trigger for f and, if it fires, schedules a background save.
// It returns the path that WILL be written, or "": scheduled, not yet written, so callers must not
// report it as saved. Write errors go to stderr.
func (r *Recorder) Check(f sample.Frame) (string, error) {
	if h := f.T / 3600; h != r.pruneHour {
		if r.pruneHour != 0 {
			select { // a prune still queued covers this one
			case r.pruneCh <- time.Unix(f.T, 0):
			default:
			}
		}
		r.pruneHour = h
	}
	c := f.Host.CPU
	busy := 100 - c.Idle - c.IOWait
	if r.prevSeq != 0 && f.Seq != r.prevSeq+1 {
		r.consec = 0
	}
	r.prevSeq = f.Seq
	// all-zero CPU is a gap frame (first sample, counter reset, failed read): no data
	if c.User+c.System+c.IOWait+c.Steal+c.Idle == 0 {
		r.consec = 0
	} else if busy > cpuLimit {
		r.consec++
	} else {
		r.consec = 0
	}
	p := f.Host.PSI
	var reason string
	switch {
	case p.CPUSome > psiLimit:
		reason = fmt.Sprintf("psi cpu some avg10 %.1f%%", p.CPUSome)
	case p.MemSome > psiLimit:
		reason = fmt.Sprintf("psi memory some avg10 %.1f%%", p.MemSome)
	case p.IOSome > psiLimit:
		reason = fmt.Sprintf("psi io some avg10 %.1f%%", p.IOSome)
	case r.consec >= cpuSeconds:
		reason = fmt.Sprintf("host cpu above %.0f%% for %d s", cpuLimit, cpuSeconds)
	default:
		return "", nil
	}
	if r.haveSave && f.T-r.lastSave < r.cooldown {
		return "", nil
	}
	if r.skip != nil && r.skip() {
		if !r.skipping {
			r.skipping = true
			logline.Print("flight: disk low, recordings skipped")
		}
		return "", nil
	}
	r.skipping = false
	select {
	case r.busy <- struct{}{}:
	default: // a save is still running
		return "", nil
	}
	r.consec = 0
	r.haveSave, r.lastSave = true, f.T
	path := filepath.Join(r.dir, "flight", time.Unix(f.T, 0).UTC().Format(nameLayout)+".json.z")
	s := r.snapshot()
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer func() { <-r.busy }()
		if r.beforeWrite != nil {
			r.beforeWrite()
		}
		if err := r.write(path, reason, f.T, s); err != nil {
			fmt.Fprintln(os.Stderr, "flight: save failed:", err)
			return
		}
		r.prune(time.Unix(f.T, 0))
	}()
	return path, nil
}

// snap is a save's view of the ring: the entries (their procs are never written after Add, so sharing them is safe) and
// the command lines of the identities in them.
type snap struct {
	ring []entry
	cmd  map[procKey]string
}

// snapshot is shallow: copying the full tables of a Windows ring (300 x ~570 processes) cost ~190 MiB under a
// 200 MiB commit cap.
func (r *Recorder) snapshot() snap {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := snap{ring: slices.Clone(r.ring), cmd: make(map[procKey]string, len(r.cmd))}
	for k, c := range r.cmd {
		s.cmd[k] = c.line
	}
	return s
}

// write streams the record one frame at a time; the bytes equal json.NewEncoder(zw).Encode of
// {trigger, t, frames} with the command lines reattached, so readers see the format they always did.
func (r *Recorder) write(path, reason string, t int64, s snap) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	zw, err := flate.NewWriter(tmp, flate.BestSpeed)
	if err != nil {
		tmp.Close()
		return err
	}
	if err := encodeRecord(zw, reason, t, s); err != nil {
		tmp.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func encodeRecord(w io.Writer, reason string, t int64, s snap) error {
	head, err := json.Marshal(struct {
		Trigger string `json:"trigger"`
		T       int64  `json:"t"`
	}{reason, t})
	if err != nil {
		return err
	}
	if _, err := w.Write(append(head[:len(head)-1], `,"frames":[`...)); err != nil {
		return err
	}
	procs := []sample.Proc{} // reused, one frame's table at a time; never nil: an empty table encodes as [] like before
	var buf bytes.Buffer     // reused too: per-frame Marshal garbage alone grew the heap ~30 MiB
	enc := json.NewEncoder(&buf)
	for i, e := range s.ring {
		procs = procs[:0]
		for _, p := range e.procs {
			p.Cmdline = s.cmd[key(p)]
			procs = append(procs, p)
		}
		f := e.f
		f.Procs = procs
		buf.Reset()
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := enc.Encode(f); err != nil {
			return err
		}
		if _, err := w.Write(buf.Bytes()[:buf.Len()-1]); err != nil { // without Encode's newline
			return err
		}
	}
	_, err = io.WriteString(w, "]}\n")
	return err
}

// prune removes stale tmp-* files, drops recordings older than maxAge, then the oldest beyond maxFiles; foreign files are left alone.
func (r *Recorder) prune(now time.Time) {
	r.pruneMu.Lock()
	defer r.pruneMu.Unlock()
	fd := filepath.Join(r.dir, "flight")
	des, err := os.ReadDir(fd)
	if err != nil {
		return
	}
	type rec struct {
		path string
		t    time.Time
	}
	var recs []rec
	for _, de := range des {
		if strings.HasPrefix(de.Name(), "tmp-") {
			if fi, err := de.Info(); err == nil && now.Sub(fi.ModTime()) > time.Hour {
				os.Remove(filepath.Join(fd, de.Name()))
			}
			continue
		}
		name, ok := strings.CutSuffix(de.Name(), ".json.z")
		if !ok {
			continue
		}
		t, err := time.Parse(nameLayout, name)
		if err != nil {
			continue
		}
		recs = append(recs, rec{filepath.Join(fd, de.Name()), t})
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].t.Before(recs[j].t) })
	for len(recs) > 0 && (now.Sub(recs[0].t) > r.maxAge || len(recs) > r.maxFiles) {
		if err := os.Remove(recs[0].path); err != nil {
			fmt.Fprintln(os.Stderr, "flight: prune:", err)
		}
		recs = recs[1:]
	}
}
