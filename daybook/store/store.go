// Package store keeps daybook's tiered history: 1 s frames for 7 days, 1 min buckets for T1Days (Linux 30),
// 1 h buckets for T2Days (Linux 2 years; Windows keeps 7 days of each).
//
// Every data file is a sequence of records: a 36-byte header (payload length, first/last Seq,
// first/last T) followed by a flate-compressed payload: gob for tier 0 (codec.go; older tier-0 records are
// JSON and still read), JSON for tiers 1 and 2. Readers skip records by header and stop at a torn tail;
// the writer truncates a torn tail before its first append to a file.
// Tier 0 holds one record per FlushSec of frames (60 s; Windows 10 s), without command lines: none are stored (the
// stream strips them, and cmdline requests read the live process). Retention still deletes the per-day dictionaries
// (t0/*.cmd) older builds wrote.
package store

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"daybook/sample"
)

const (
	MaxBuckets   = 4000 // per Query
	chanCap      = 300
	resumeMargin = 256 << 20 // free space above Floor before tier 0 resumes
	hdrLen       = 36
	maxRecord    = 64 << 20 // a larger length is a torn or corrupt header
	dayLayout    = "2006-01-02"
	monthLayout  = "2006-01"
)

var (
	steps    = [2]int64{60, 3600} // rollup tiers 1 and 2
	tierDirs = [2]string{"t1", "t2"}
	layouts  = [2]string{dayLayout, monthLayout}

	errClosed = errors.New("store closed")
	// ErrTooManyBuckets: the range holds more than MaxBuckets of the chosen tier; ask for a larger step.
	ErrTooManyBuckets = errors.New("store: too many buckets for this range and step")

	// Test seams.
	writeFn    = func(f *os.File, b []byte) (int, error) { return f.Write(b) }
	truncateFn = func(f *os.File, n int64) error { return f.Truncate(n) } // the cut-back after a failed write
	readHook   func()                                                     // runs in readRecords between the header scan and decoding, outside the lock
	inflates   atomic.Int64                                               // records decompressed; tests check header skipping
	framesRead atomic.Int64                                               // tier-0 frames decoded by framesIn; tests check recovery cost
)

// Store persists the frame stream. Append never touches the disk: one writer goroutine does.
type Store struct {
	Floor uint64 // below this many free bytes tier 0 pauses; rollups continue. Set before the first Append.
	// Retention, set like Floor: tier-1 days (default 30) and tier-2 days, where 0 (the default) means 2 calendar years.
	T1Days, T2Days int
	// FlushSec, set like Floor: seconds of frames per tier-0 record (default 60). Windows sets 10: it is killed, never
	// closed, so the pending record is lost.
	FlushSec int64

	dir     string
	free    func() uint64
	hook    func() // test seam: runs on the writer before each frame
	ch      chan item
	quit    chan struct{}
	done    chan struct{}
	closed  atomic.Bool
	dropped atomic.Uint64
	paused  atomic.Bool
	lastSeq atomic.Uint64

	mu      sync.RWMutex   // guards pending and every file mutation
	pending []sample.Frame // the current FlushSec, not yet on disk

	// writer goroutine only
	accs     [2]*acc         // open minute and hour buckets
	repaired map[string]bool // files whose torn tail was already cut this process
	pruneIn  int             // frames until the next prune: about an hour, whatever the frames' T says
	prunedAt int64           // the last prune's now; the first frame seeds it, so a store reopened after days off prunes at once
	lastErr  string
	closeErr error
}

type item struct {
	f    sample.Frame
	done chan struct{} // set: a sync marker, not a frame
}

// Open starts the store in dir. freeFn reports free bytes on dir's volume (nil: unlimited).
func Open(dir string, freeFn func() uint64) (*Store, error) { return open1(dir, freeFn, nil) }

func open1(dir string, freeFn func() uint64, hook func()) (*Store, error) {
	for _, sub := range []string{"t0", "t1", "t2"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o750); err != nil {
			return nil, err
		}
	}
	if freeFn == nil {
		freeFn = func() uint64 { return math.MaxUint64 }
	}
	s := &Store{Floor: 2 << 30, T1Days: 30, FlushSec: 60, dir: dir, free: freeFn, hook: hook, ch: make(chan item, chanCap),
		quit: make(chan struct{}), done: make(chan struct{}), repaired: map[string]bool{}}
	if err := s.recover(); err != nil {
		return nil, err
	}
	go s.loop()
	return s, nil
}

// recover finds the last Seq on disk and rebuilds the minute and hour buckets that were open.
func (s *Store) recover() error {
	days, err := s.files("t0", ".frames", dayLayout)
	if err != nil {
		return err
	}
	var seq uint64
	var lastT int64
	for i := len(days) - 1; i >= 0 && lastT == 0; i-- {
		if err := scanFile(days[i].path, func(h hdr, _ int64) { seq, lastT = max(seq, h.seq1), max(lastT, h.t1) }); err != nil {
			return err
		}
	}
	// Rollups run on while tier 0 is paused, so the newest minute bucket may hold a later Seq.
	t1, err := s.files("t1", ".agg", dayLayout)
	if err != nil {
		return err
	}
	if len(t1) > 0 {
		if err := scanFile(t1[len(t1)-1].path, func(h hdr, _ int64) { seq = max(seq, h.seq1) }); err != nil {
			return err
		}
	}
	s.lastSeq.Store(seq)
	if lastT == 0 {
		return nil
	}
	for i, step := range steps {
		start := lastT - lastT%step
		last := int64(math.MinInt64)
		if err := scanFile(s.aggPath(i, start), func(h hdr, _ int64) { last = max(last, h.t0) }); err != nil {
			return err
		}
		if last < start { // not written yet (it may be, if tier 0 was paused)
			s.accs[i] = newAcc(start, step)
		}
	}
	// The hour's closed minutes come from tier 1: decoding a whole hour of frames under the CPU
	// quota delayed the first frame by tens of seconds. Only the open minute is read from tier 0.
	if h := s.accs[1]; h != nil {
		end := h.b.T + steps[1]
		want := func(r hdr) bool {
			ok := r.t0 >= h.b.T && r.t0 < end && (s.accs[0] == nil || r.t0 != s.accs[0].b.T)
			if ok {
				h.seq = max(h.seq, r.seq1)
			}
			return ok
		}
		err := readRecords(period{path: s.aggPath(0, h.b.T), size: -1}, want, false, func(b Bucket) bool { h.merge(&b); return true })
		if err != nil {
			return err
		}
	}
	m := s.accs[0]
	if m == nil {
		return nil
	}
	fs, err := framesIn(days, nil, m.b.T, lastT)
	for i := range fs {
		for _, a := range s.accs {
			if a != nil {
				a.add(&fs[i])
			}
		}
	}
	return err
}

// Append queues f for the writer. It never blocks: when the queue is full the frame is dropped.
// The caller must not modify f after passing it in, including its slices and pointers: the writer
// and readers share them.
func (s *Store) Append(f sample.Frame) error {
	if s.closed.Load() {
		return errClosed
	}
	select {
	case s.ch <- item{f: f}:
	default:
		s.dropped.Add(1)
	}
	return nil
}

func (s *Store) Dropped() uint64 { return s.dropped.Load() }
func (s *Store) Paused() bool    { return s.paused.Load() }
func (s *Store) LastSeq() uint64 { return s.lastSeq.Load() }

// Close drains the queue, writes the pending frames and stops the writer. Open rollup buckets are
// not written: the next Open rebuilds them from tier 1 and the open minute of tier 0.
func (s *Store) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	close(s.quit)
	<-s.done
	return s.closeErr
}

// sync waits until the writer has handled everything queued before it.
func (s *Store) sync() {
	d := make(chan struct{})
	s.ch <- item{done: d}
	<-d
}

func (s *Store) loop() {
	defer close(s.done)
	for {
		select {
		case it := <-s.ch:
			s.handle(it)
		case <-s.quit:
			for {
				select {
				case it := <-s.ch:
					s.handle(it)
				default:
					s.mu.Lock()
					s.closeErr = s.flush()
					s.mu.Unlock()
					return
				}
			}
		}
	}
}

func (s *Store) handle(it item) {
	if it.done != nil {
		close(it.done)
		return
	}
	if s.hook != nil {
		s.hook()
	}
	f := quantize(it.f)
	if f.Seq > s.lastSeq.Load() {
		s.lastSeq.Store(f.Seq)
	}
	free := s.free()
	s.mu.Lock() // Query reads the open buckets
	for i, step := range steps {
		start := f.T - f.T%step
		if a := s.accs[i]; a != nil && a.b.T != start {
			s.report(s.writeBucket(i, a.bucket(), a.seq))
			s.accs[i] = nil
		}
		if s.accs[i] == nil {
			s.accs[i] = newAcc(start, step)
		}
	}
	// The paused/resumed events come from the caller's frames (main's newOut), so they are recorded once.
	if p := s.paused.Load(); !p && free < s.Floor || p && free > s.Floor+resumeMargin {
		s.paused.Store(!p)
	}
	for _, a := range s.accs {
		a.add(&f)
	}
	if fs := max(s.FlushSec, 1); len(s.pending) > 0 && s.pending[0].T/fs != f.T/fs { // 0 (unset) would divide by zero
		s.report(s.flush())
	}
	if !s.paused.Load() {
		s.pending = append(s.pending, f)
	}
	s.mu.Unlock()

	if slices.ContainsFunc(f.Events, func(e sample.Event) bool { return e.Kind == "sleep-resume" }) {
		s.prunedAt, s.pruneIn = 0, 0 // the jump in T is a sleep, not a clock step: prune at this frame's own T
	}
	if s.pruneIn--; s.pruneIn <= 0 {
		s.pruneIn = 3600
		if s.prunedAt == 0 {
			s.prunedAt = f.T
		}
		// A frame stamped days ahead (a wall-clock step) must not erase the history: at most 2 h past the last prune.
		s.prunedAt = min(f.T, s.prunedAt+2*3600)
		s.report(s.Prune(s.prunedAt))
	}
}

// report prints a writer error once per distinct message; the tick has no error path.
func (s *Store) report(err error) {
	if err == nil || err.Error() == s.lastErr {
		return
	}
	s.lastErr = err.Error()
	fmt.Fprintln(os.Stderr, "daybook: store:", err)
}

// flush writes the pending frames as one tier-0 record. Caller holds mu.
func (s *Store) flush() error {
	fs := s.pending
	if len(fs) == 0 {
		return nil
	}
	s.pending = nil
	day := time.Unix(fs[0].T, 0).UTC().Format(dayLayout)
	out := make([]sample.Frame, len(fs))
	h := hdr{seq0: math.MaxUint64, t0: math.MaxInt64, t1: math.MinInt64}
	for i, f := range fs {
		f.MediaStatus = nil // gob ignores json tags: clear what json:"-" kept out of the store
		if len(f.Procs) > 0 {
			f.Procs = slices.Clone(f.Procs)
			for j := range f.Procs {
				f.Procs[j].Cmdline, f.Procs[j].IORead = "", 0
			}
		}
		out[i] = f
		h.seq0, h.seq1, h.t0, h.t1 = min(h.seq0, f.Seq), max(h.seq1, f.Seq), min(h.t0, f.T), max(h.t1, f.T)
	}
	p, err := encodeT0(out)
	var b []byte
	if err == nil {
		b, err = packRecord(h, func(w io.Writer) error { _, err := w.Write(p); return err })
	}
	if err == nil {
		err = s.appendRecord(filepath.Join(s.dir, "t0", day+".frames"), b)
	}
	return err
}

// writeBucket appends a closed bucket to its tier. Caller holds mu.
func (s *Store) writeBucket(i int, b Bucket, seq uint64) error {
	h := hdr{seq1: seq, t0: b.T, t1: b.T}
	if len(b.Sessions) > 0 {
		h.seq0 = 1 // flag: holds titles, for the 90-day rewrite
	}
	rec, err := encodeRecord(h, b)
	if err != nil {
		return err
	}
	return s.appendRecord(s.aggPath(i, b.T), rec)
}

func (s *Store) aggPath(i int, t int64) string {
	return filepath.Join(s.dir, tierDirs[i], time.Unix(t, 0).UTC().Format(layouts[i])+".agg")
}

// appendRecord appends one record, first cutting a torn tail left by a crash. Caller holds mu.
func (s *Store) appendRecord(path string, rec []byte) error {
	var repair func(f *os.File) error
	if !s.repaired[path] {
		repair = func(f *os.File) error {
			end, err := scan(f, -1, nil)
			if err == nil {
				err = f.Truncate(end)
			}
			return err
		}
	}
	if err := appendAtomic(path, repair, rec); err != nil {
		delete(s.repaired, path) // the cut-back may have failed: rescan before the next append
		return err
	}
	s.repaired[path] = true
	return nil
}

// appendAtomic appends b, or on a failed or short write cuts the file back to where it ended, so a
// later append never lands behind a torn record. No O_APPEND: on Windows it denies Truncate.
func appendAtomic(path string, repair func(*os.File) error, b []byte) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	if repair != nil {
		if err := repair(f); err != nil {
			return err
		}
	}
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if _, err := writeFn(f, b); err != nil {
		return errors.Join(err, truncateFn(f, end))
	}
	return nil
}

// SinceEach hands fn the frames with Seq > seq, at most the newest limit Seqs of them, oldest first, batch at a time (the
// slice is reused after fn returns), the pending frames included, until fn returns false; so a Windows hour is never all
// in memory. It starts at Seq LastSeq-limit without reading anything first, so where stored Seqs have gaps (frames the
// store dropped, or not kept while tier 0 was paused: lastSeq still advances then; a restart's skip) it returns fewer
// frames, and after a long pause a reconnecting client gets the frames since the pause and nothing older. Stored frames
// carry no command lines (the dictionary is not read: the stream strips them anyway); pending ones may.
// pause (nil: none) runs after each decoded tier-0 record with its frame count, inside a batch, so a reader can pace
// itself; false stops the read.
func (s *Store) SinceEach(seq uint64, limit, batch int, pause func(int) bool, fn func([]sample.Frame) bool) error {
	s.mu.RLock()
	pend := slices.Clone(s.pending)
	days, err := s.files("t0", ".frames", dayLayout)
	s.mu.RUnlock()
	if limit <= 0 {
		return err
	}
	from := seq // the frames sent have Seq > from
	if last := s.LastSeq(); last > seq {
		from = max(seq, last-min(last, uint64(limit)))
	}
	out := make([]sample.Frame, 0, batch)
	stopped := false
	add := func(f sample.Frame) bool {
		if f.Seq > from {
			if out = append(out, f); len(out) == batch {
				stopped = !fn(out)
				clear(out)
				out = out[:0]
			}
		}
		return !stopped
	}
	for _, d := range days {
		err = errors.Join(err, readRecords(d, func(h hdr) bool { return h.seq1 > from }, false, func(fs []sample.Frame) bool {
			for _, f := range fs {
				if !add(f) {
					return false
				}
			}
			stopped = pause != nil && !pause(len(fs))
			return !stopped
		}))
		if stopped {
			return err
		}
	}
	for _, f := range pend {
		if !add(f) {
			return err
		}
	}
	if len(out) > 0 {
		fn(out)
	}
	return err
}

// Query is QueryEach collected into a slice (tests and small ranges; the stream uses QueryEach).
func (s *Store) Query(from, to, step int64) ([]Bucket, error) {
	var out []Bucket
	err := s.QueryEach(from, to, step, func(b Bucket) bool { out = append(out, b); return true })
	return out, err
}

// QueryEach calls fn, oldest first, for each bucket overlapping [from, to] from tier 2 when step >= 3600, else tier 1,
// until fn returns false; or returns ErrTooManyBuckets before the first call. Only one record is decoded at a time, so
// memory does not grow with the range. The lock is held only to copy in-memory state and the file sizes.
// shortcut: order is file order (buckets are appended as they close, in T order), not re-sorted; a wall clock stepped
// back across a restart could interleave buckets, sort per chunk in the reader if that ever shows.
func (s *Store) QueryEach(from, to, step int64, fn func(Bucket) bool) error {
	i := 0
	if step >= steps[1] {
		i = 1
	}
	if (to-from)/steps[i] > MaxBuckets {
		return ErrTooManyBuckets
	}
	s.mu.RLock()
	return queryTier(s, i, from, to, func(b Bucket) Bucket { return b }, fn)
}

// QueryEachRaw is QueryEach with each bucket as its JSON encoding, exactly the bytes
// json.Marshal gives: records on disk are inflated, not decoded, so a backfill does no JSON (de)coding. A corrupt
// record is not detected here: fn must check what it uses (json.Valid, or the decode that reads it). The bytes are
// valid only until fn returns.
func (s *Store) QueryEachRaw(from, to, step int64, fn func(json.RawMessage) bool) error {
	i := 0
	if step >= steps[1] {
		i = 1
	}
	if (to-from)/steps[i] > MaxBuckets {
		return ErrTooManyBuckets
	}
	s.mu.RLock()
	return queryTier(s, i, from, to, func(b Bucket) json.RawMessage { r, _ := json.Marshal(b); return r }, fn)
}

// queryTier is QueryEach's rollup half; the caller holds s.mu.RLock, which it releases. open converts the in-memory
// bucket to T, which the file records decode to.
func queryTier[T any](s *Store, i int, from, to int64, open func(Bucket) T, fn func(T) bool) error {
	native := steps[i]
	ps, err := s.files(tierDirs[i], ".agg", layouts[i])
	var cur *T
	if a := s.accs[i]; a != nil && a.b.T+native > from && a.b.T <= to {
		b := open(a.bucket()) // in progress, so a backfill reaches now
		cur = &b
	}
	s.mu.RUnlock()
	stop := false
	for _, p := range ps {
		if stop || p.end <= from || p.start > to {
			continue
		}
		err = errors.Join(err, readRecords(p, func(h hdr) bool { return h.t0+native > from && h.t0 <= to }, false,
			func(b T) bool { stop = !fn(b); return !stop }))
	}
	if cur != nil && !stop {
		fn(*cur)
	}
	return err
}

// framesIn reads tier-0 frames with T in [from, to] from days (up to their listed sizes), then
// pend, without command lines.
func framesIn(days []period, pend []sample.Frame, from, to int64) ([]sample.Frame, error) {
	var out []sample.Frame
	var err error
	keep := func(f sample.Frame) bool { return f.T >= from && f.T <= to }
	for _, d := range days {
		if d.end <= from || d.start > to {
			continue
		}
		err = errors.Join(err, readRecords(d, func(h hdr) bool { return h.t1 >= from && h.t0 <= to }, false,
			func(fs []sample.Frame) bool {
				framesRead.Add(int64(len(fs)))
				for _, f := range fs {
					if keep(f) {
						out = append(out, f)
					}
				}
				return true
			}))
	}
	for _, f := range pend {
		if keep(f) {
			out = append(out, f)
		}
	}
	return out, err
}

// FramesEach hands fn the tier-0 frames with T in [from, to], oldest first, batch at a time (the slice is reused after
// fn returns), the pending frames included, until fn returns false. It leaves out command lines: the dictionary is not
// read, and the pending frames are copied without theirs. The lock is held only to copy the pending frames and the file
// sizes, so memory is one batch plus one record, whatever the range. pause is SinceEach's.
func (s *Store) FramesEach(from, to int64, batch int, pause func(int) bool, fn func([]sample.Frame) bool) error {
	s.mu.RLock()
	pend := slices.Clone(s.pending)
	days, err := s.files("t0", ".frames", dayLayout)
	s.mu.RUnlock()
	out := make([]sample.Frame, 0, batch)
	stopped := false
	add := func(f sample.Frame) bool {
		if f.T >= from && f.T <= to {
			if out = append(out, f); len(out) == batch {
				stopped = !fn(out)
				clear(out)
				out = out[:0]
			}
		}
		return !stopped
	}
	for _, d := range days {
		if d.end <= from || d.start > to {
			continue
		}
		err = errors.Join(err, readRecords(d, func(h hdr) bool { return h.t1 >= from && h.t0 <= to }, false,
			func(fs []sample.Frame) bool {
				for _, f := range fs {
					if !add(f) {
						return false
					}
				}
				stopped = pause != nil && !pause(len(fs))
				return !stopped
			}))
		if stopped {
			return err
		}
	}
	for _, f := range pend {
		if slices.ContainsFunc(f.Procs, func(p sample.Proc) bool { return p.Cmdline != "" }) {
			f.Procs = slices.Clone(f.Procs) // shared with the writer
			for j := range f.Procs {
				f.Procs[j].Cmdline = ""
			}
		}
		if !add(f) {
			return err
		}
	}
	if len(out) > 0 {
		fn(out)
	}
	return err
}

type period struct {
	path       string
	size       int64 // at listing time; readers stop there, so later appends are not half-seen
	start, end int64
}

// files lists sub's files named by date, oldest first.
func (s *Store) files(sub, ext, layout string) ([]period, error) {
	ents, err := os.ReadDir(filepath.Join(s.dir, sub))
	var out []period
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ext)
		if !ok {
			continue
		}
		t, perr := time.Parse(layout, name)
		if perr != nil {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue // deleted since ReadDir
		}
		end := t.AddDate(0, 0, 1)
		if layout == monthLayout {
			end = t.AddDate(0, 1, 0)
		}
		out = append(out, period{filepath.Join(s.dir, sub, e.Name()), info.Size(), t.Unix(), end.Unix()})
	}
	return out, err
}

// hdr: payload length, Seq range, T range. Agg records use t0 = t1 = bucket T and seq0 as a flag.
type hdr struct {
	n          uint32
	seq0, seq1 uint64 // agg records: seq0 = 1 flags a bucket that still holds session titles
	t0, t1     int64
}

func parseHdr(b []byte) hdr {
	le := binary.LittleEndian
	return hdr{le.Uint32(b), le.Uint64(b[4:]), le.Uint64(b[12:]), int64(le.Uint64(b[20:])), int64(le.Uint64(b[28:]))}
}

func encodeRecord(h hdr, v any) ([]byte, error) {
	return packRecord(h, func(w io.Writer) error { return json.NewEncoder(w).Encode(v) })
}

// packRecord is a record: h, then the flate-compressed bytes write gives.
func packRecord(h hdr, write func(io.Writer) error) ([]byte, error) {
	var buf bytes.Buffer
	buf.Write(make([]byte, hdrLen))
	zw, _ := flate.NewWriter(&buf, flate.BestCompression)
	if err := write(zw); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	le := binary.LittleEndian
	le.PutUint32(b, uint32(len(b)-hdrLen))
	le.PutUint64(b[4:], h.seq0)
	le.PutUint64(b[12:], h.seq1)
	le.PutUint64(b[20:], uint64(h.t0))
	le.PutUint64(b[28:], uint64(h.t1))
	return b, nil
}

// decode inflates and decodes a record payload: gob tier 0 when the first inflated byte is gobMark, else JSON. Into a
// *json.RawMessage (tiers 1 and 2 only) it only inflates: the payload is json.Encoder output, so the bytes are
// json.Marshal's plus a newline. They are not checked; the reader must (QueryEachRaw).
func decode(p []byte, v any) error {
	inflates.Add(1)
	r := inflaters.Get().(io.ReadCloser) // a new one allocates ~70 KB: per record, that was most of a band fetch's garbage
	defer inflaters.Put(r)
	if err := r.(flate.Resetter).Reset(bytes.NewReader(p), nil); err != nil {
		return err
	}
	raw, ok := v.(*json.RawMessage)
	if !ok {
		b := inflated.Get().(*bytes.Buffer)
		defer inflated.Put(b)
		b.Reset()
		if _, err := b.ReadFrom(r); err != nil {
			return err
		}
		in := b.Bytes()
		if len(in) == 0 || in[0] != gobMark {
			return json.Unmarshal(in, v)
		}
		fs, ok := v.(*[]sample.Frame)
		if !ok {
			return fmt.Errorf("store: a gob tier-0 record decodes only into *[]sample.Frame, not %T", v)
		}
		return decodeT0(in, fs)
	}
	b := bytes.NewBuffer((*raw)[:0]) // the caller's reused buffer
	b.Grow(10 * len(p))              // about the compression ratio, so it rarely grows
	_, err := b.ReadFrom(r)
	*raw = bytes.TrimSuffix(b.Bytes(), []byte("\n"))
	return err
}

var (
	inflaters = sync.Pool{New: func() any { return flate.NewReader(bytes.NewReader(nil)) }}
	inflated  = sync.Pool{New: func() any { return new(bytes.Buffer) }} // decoders copy what they keep
)

// scan calls fn for each complete record within the first limit bytes (-1: the whole file) and
// returns the offset after the last one.
func scan(f *os.File, limit int64, fn func(h hdr, off int64)) (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := st.Size()
	if limit >= 0 {
		size = min(size, limit)
	}
	b := make([]byte, hdrLen)
	var off int64
	for off+hdrLen <= size {
		if _, err := f.ReadAt(b, off); err != nil {
			return off, err
		}
		h := parseHdr(b)
		end := off + hdrLen + int64(h.n)
		if h.n > maxRecord || end > size {
			break // torn tail
		}
		if fn != nil {
			fn(h, off)
		}
		off = end
	}
	return off, nil
}

func scanFile(path string, fn func(h hdr, off int64)) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = scan(f, -1, fn)
	return err
}

// readRecords decodes the records of p (up to p.size) that want accepts, newest first if rev, until
// use returns false. A file deleted or replaced meanwhile gives an error or a partial result.
func readRecords[T any](p period, want func(hdr) bool, rev bool, use func(T) bool) error {
	f, err := os.Open(p.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	type at struct {
		h   hdr
		off int64
	}
	var hits []at
	if _, err := scan(f, p.size, func(h hdr, off int64) {
		if want(h) {
			hits = append(hits, at{h, off})
		}
	}); err != nil {
		return err
	}
	if readHook != nil {
		readHook()
	}
	if rev {
		slices.Reverse(hits)
	}
	var buf, raw []byte // reused: a decode copies what it keeps, and raw bytes are valid only until use returns
	for _, a := range hits {
		buf = slices.Grow(buf[:0], int(a.h.n))[:a.h.n]
		if _, err := f.ReadAt(buf, a.off+hdrLen); err != nil {
			return err
		}
		var v T
		r, isRaw := any(&v).(*json.RawMessage)
		if isRaw {
			*r = raw[:0]
		}
		if decode(buf, &v) != nil {
			continue // a corrupt record loses only itself
		}
		if isRaw {
			raw = *r
		}
		if !use(v) {
			break
		}
	}
	return nil
}
