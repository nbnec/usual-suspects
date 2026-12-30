package sample

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	knownEvery     = 300 * time.Second
	knownMaxCPU    = 50 * time.Millisecond
	knownStopCPU   = knownMaxCPU - 10*time.Millisecond // a directory read cannot be cut short, and overran by up to 7 ms live
	knownBatch     = 1000
	knownYield     = 10 * time.Millisecond // a yield to the capped collector's tick, not a timer: Windows sleeps in about 15 ms steps
	knownCursorMax = 72 * time.Hour        // measured: 115 runs for 54,612 entries, 9.5 to 13.5 h awake; this limit counts sleep, and at 24 h a laptop awake less than that kept restarting
	shadowSuffix   = "{3808876b-c176-4e48-b7ae-04046e6cc752}"
)

var knownMaxDirs = 200_000 // directories waiting in a walk's cursor: past it the walk ends and its row reads unavailable

// bgSlot is a single-flight goroutine: nothing slow runs on the tick, Extra methods only kick and copy.
type bgSlot[T any] struct {
	mu      sync.Mutex
	running bool
	at      time.Time // last start
	ended   time.Time // last completion
	from    time.Time // start of the run that produced v
	resumed time.Time // last wake from a sleep: time asleep is not time stuck
	v       T
}

// kick starts fn if it is due and not running.
func (s *bgSlot[T]) kick(every time.Duration, fn func() T) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.running || (!s.at.IsZero() && now.Sub(s.at) < every) {
		return
	}
	s.running, s.at = true, now
	go func() {
		v := fn()
		s.mu.Lock()
		s.v, s.running, s.ended, s.from = v, false, time.Now(), s.at
		s.mu.Unlock()
	}()
}

// latest returns the last result, zero before the first ends.
func (s *bgSlot[T]) latest() T {
	v, _ := s.latestAt()
	return v
}

// inFlight is the start of the run in progress, if there is one.
func (s *bgSlot[T]) inFlight() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.at, s.running
}

// latestAt is latest with the time that run completed.
func (s *bgSlot[T]) latestAt() (T, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.v, s.ended
}

// fresh is the last result while the run that produced it started at most max ago. The start counts, not the end: a read
// that waited through a stall or a sleep says how things were before it.
func (s *bgSlot[T]) fresh(max time.Duration) (v T, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended.IsZero() || time.Since(s.from) > max {
		return v, false
	}
	return s.v, true
}

// stuck is the start of a run in progress for longer than limit, not counting a sleep.
func (s *bgSlot[T]) stuck(limit time.Duration) (since time.Time, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	from := s.at
	if s.resumed.After(from) {
		from = s.resumed
	}
	return s.at, s.running && time.Since(from) > limit
}

func (s *bgSlot[T]) resume() {
	s.mu.Lock()
	s.resumed = time.Now()
	s.mu.Unlock()
}

type knownResult struct {
	sizes []KnownSize
	cpuMs float64
}

// KnownSizes fills Win.Known. Extra only kicks and copies; Run measures on its own goroutine.
type KnownSizes struct {
	Drives func() []fixedDrive // the disk map; nil result: not built yet
	Run    func(drives []fixedDrive) knownResult
	slot   bgSlot[knownResult]
	msg    string
}

func (k *KnownSizes) Extra(_ time.Time, f *Frame) {
	if f.Win == nil {
		return
	}
	if drives := k.Drives(); drives != nil { // the page files are looked for on included drives only
		k.slot.kick(knownEvery, func() knownResult { return k.Run(drives) })
	}
	r := k.slot.latest()
	f.Win.Known, f.Win.KnownCPUMs = r.sizes, r.cpuMs
	var bad []string
	for _, s := range r.sizes {
		if strings.HasPrefix(s.State, "unavailable") {
			bad = append(bad, s.Name+": "+s.State)
		}
	}
	msg := strings.Join(bad, "; ")
	if msg != "" && msg != k.msg { // once per distinct error
		f.Events = append(f.Events, Event{T: f.T, Kind: "probe-error", Text: "known sizes: " + msg})
	}
	k.msg = msg
}

// errText drops the path from a file error: a temp path carries a user name.
func errText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

func unavailable(name string, err error) KnownSize {
	return KnownSize{Name: name, State: "unavailable: " + errText(err)}
}

var (
	errLink    = errors.New("a link or junction in the path")
	errTooMany = errors.New("too many folders")
)

func isLink(m fs.FileMode) bool { return m&(fs.ModeSymlink|fs.ModeIrregular) != 0 }

// noLink checks every component of an absolute path, so a junction planted at AppData or Temp cannot lead a walk off C:.
func noLink(path string) error {
	vol := filepath.VolumeName(path)
	p := vol + string(filepath.Separator)
	for _, c := range strings.Split(path[len(vol):], string(filepath.Separator)) {
		if c == "" {
			continue
		}
		p = filepath.Join(p, c)
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if isLink(fi.Mode()) {
			return errLink
		}
	}
	return nil
}

// appendFile adds a file's size. An absent file has no row: hibernation off is a fact, not a failure. Lstat, so a link
// is not followed; these files sit at a volume root.
func appendFile(rows []KnownSize, name, path string) []KnownSize {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return rows
	case err != nil:
		return append(rows, unavailable(name, err))
	case isLink(fi.Mode()):
		return append(rows, unavailable(name, errLink))
	}
	return append(rows, KnownSize{Name: name, Bytes: uint64(fi.Size())})
}

// knownPagefiles adds the page file of each included drive.
func knownPagefiles(drives []fixedDrive) []KnownSize {
	var out []KnownSize
	for _, d := range drives {
		out = appendFile(out, "pagefile."+strings.ToLower(d.Root[:1]), d.Dev+string(filepath.Separator)+"pagefile.sys")
	}
	return out
}

// suffixSize sums the files directly in dir whose names end in suffix, ignoring case.
func suffixSize(name, dir, suffix string) KnownSize {
	if err := noLink(dir); err != nil {
		return unavailable(name, err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return unavailable(name, err)
	}
	var sum uint64
	for _, e := range ents {
		if strings.HasSuffix(strings.ToLower(e.Name()), suffix) {
			if fi, err := e.Info(); err == nil {
				sum += uint64(fi.Size())
			}
		}
	}
	return KnownSize{Name: name, Bytes: sum}
}

// userTemps lists every profile's temp folder. Links are skipped: "Default User" is a junction to "Default".
func userTemps(users string) []string {
	ents, _ := os.ReadDir(users) // unreadable: no roots, so the walk reports unavailable
	var out []string
	for _, e := range ents {
		if e.IsDir() && !isLink(e.Type()) {
			out = append(out, filepath.Join(users, e.Name(), "AppData", "Local", "Temp"))
		}
	}
	return out
}

// dirReader enumerates one directory in batches.
type dirReader interface {
	ReadDir(n int) ([]fs.DirEntry, error)
	Close() error
}

func openDirPlain(path string) (dirReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// tempWalk is the size of a set of folders, measured over as many runs as the CPU cap needs. The cursor is the list of
// directories still to visit, plus the directory a run was cut inside: its unread entries, and its open handle only if
// it has more than a read-ahead can reach (park). A held handle goes on enumerating where it stopped.
// shortcut: a held handle, for a directory over about 1000 entries, stops another program renaming a parent folder, and
// a folder deleted while held stays pending, until the walk reaches it again, at most a few runs; closing at the end of
// every run would need a resume by name.
type tempWalk struct {
	Name  string
	Roots func() []string
	Open  func(string) (dirReader, error) // nil: os.Open

	dirs     []string // the cursor; with cur nil and pending empty, no walk is in progress
	cur      dirReader
	curPath  string
	pending  []fs.DirEntry // read, not yet counted: at most two batches
	ended    bool          // the directory has nothing more to give; cur may already be closed
	began    time.Time
	sum      uint64
	n        int // entries counted so far
	readable bool
	firstErr error
	done     KnownSize // the last complete walk
	finished bool      // ended this round (unavailable counts); waits, with done shown, until every walk has
}

func (w *tempWalk) row() KnownSize {
	if w.done.Name != "" {
		return w.done
	}
	return KnownSize{Name: w.Name, State: fmt.Sprintf("partial: %d entries so far, %d folders queued", w.n, len(w.dirs))}
}

// release drops the cursor and its handle.
func (w *tempWalk) release() {
	w.finished = false
	w.closeDir()
	w.dirs = nil
}

func (w *tempWalk) closeDir() {
	if w.cur != nil {
		w.cur.Close()
	}
	w.cur, w.pending, w.ended = nil, nil, false
}

// step continues the walk until it ends (true) or over says the budget is gone (false).
func (w *tempWalk) step(now time.Time, over func() bool) bool {
	if w.finished {
		return true
	}
	if !w.inDir() && len(w.dirs) == 0 || now.Sub(w.began) > knownCursorMax {
		w.release()
		w.began, w.sum, w.n, w.readable, w.firstErr = now, 0, 0, false, nil
		w.dirs = w.Roots()
	}
	for w.inDir() || len(w.dirs) > 0 {
		if !w.walkOne(over) {
			return false
		}
	}
	switch {
	case w.readable:
		w.done = KnownSize{Name: w.Name, Bytes: w.sum, Since: w.began.Unix()}
	case w.firstErr != nil:
		w.done = unavailable(w.Name, w.firstErr)
	default:
		w.done = KnownSize{Name: w.Name, State: "unavailable: no folders"}
	}
	w.finished = true
	return true
}

// inDir: a directory is part way through, open or down to its buffered entries.
func (w *tempWalk) inDir() bool { return w.cur != nil || len(w.pending) > 0 }

// walkOne finishes the current directory, or opens the next and works through it. Links and junctions are skipped; a
// folder that cannot be read is left out of the sum, and a read error ends that directory, so a deleted folder cannot
// wedge the walk. Every path is checked just before its open: the queue lives up to 72 h, so a parent checked when the
// folder was queued may be a junction by now.
func (w *tempWalk) walkOne(over func() bool) bool {
	if !w.inDir() {
		if over() { // a tree of empty folders has no entries to check at
			return false
		}
		open := w.Open
		if open == nil {
			open = openDirPlain
		}
		w.curPath, w.dirs = w.dirs[0], w.dirs[1:]
		err := noLink(w.curPath)
		if err == nil {
			w.cur, err = open(w.curPath)
		}
		if err != nil {
			w.noteErr(err)
			return true
		}
	}
	for {
		for len(w.pending) > 0 {
			if over() {
				w.park()
				return false
			}
			e := w.pending[0]
			w.pending = w.pending[1:]
			if w.n++; w.n%knownBatch == 0 {
				time.Sleep(knownYield)
			}
			switch {
			case isLink(e.Type()):
			case e.IsDir():
				if len(w.dirs) >= knownMaxDirs {
					w.readable, w.firstErr = false, errTooMany
					w.release()
					return true
				}
				w.dirs = append(w.dirs, filepath.Join(w.curPath, e.Name()))
			default:
				if fi, err := e.Info(); err == nil {
					w.sum += uint64(fi.Size())
				}
			}
		}
		if w.ended {
			w.closeDir()
			return true
		}
		w.read()
	}
}

// read buffers the next batch and returns its size.
func (w *tempWalk) read() int {
	ents, err := w.cur.ReadDir(knownBatch)
	w.pending, w.ended = append(w.pending, ents...), err != nil
	if err == nil || err == io.EOF {
		w.readable = true
	} else {
		w.noteErr(err)
	}
	return len(ents)
}

// park ends a cut. If a read-ahead reaches the end of the directory the handle closes and only buffered entries stay,
// because a handle held between runs blocks a rename of any parent folder. Buffering stops at two batches.
func (w *tempWalk) park() {
	if w.cur == nil {
		return
	}
	if !w.ended && len(w.pending) <= knownBatch && w.read() < knownBatch && !w.ended {
		w.read() // a short batch: the end, which only the next read reports
	}
	if w.ended {
		w.cur.Close()
		w.cur = nil
	}
}

func (w *tempWalk) noteErr(err error) {
	if w.firstErr == nil {
		w.firstErr = err
	}
}

// knownWalker shares one CPU budget per run between its walks, starting each run at the walk after the last one
// started, so a slow walk cannot starve the others. A walk that has finished does not restart until every walk has
// finished the round, so small walks cannot spend the budget a big one needs.
type knownWalker struct {
	CPU   func() time.Duration // this thread's CPU time; negative: the clock failed
	Max   time.Duration
	Now   func() time.Time
	C     func() []KnownSize // the C: sizes that are not walks
	walks []*tempWalk
	next  int
}

// sizes measures one run. Page files are on the proven drives. The C: names are fixed paths, so they run only while the
// map holds C:.
func (k *knownWalker) sizes(drives []fixedDrive) knownResult {
	rows := knownPagefiles(drives)
	if !slices.ContainsFunc(drives, func(d fixedDrive) bool { return d.Root == `C:\` }) {
		k.releaseAll()
		return knownResult{sizes: rows}
	}
	rows = append(rows, k.C()...)
	cpu := k.run()
	return knownResult{sizes: append(rows, k.rows()...), cpuMs: float64(cpu) / float64(time.Millisecond)}
}

func (k *knownWalker) releaseAll() {
	for _, w := range k.walks {
		w.release()
	}
}

// run returns the CPU the walks used. No clock means no cap, so nothing is walked.
func (k *knownWalker) run() time.Duration {
	start := k.CPU()
	if start < 0 {
		for _, w := range k.walks {
			w.release()
			w.done = KnownSize{Name: w.Name, State: "unavailable: no thread CPU clock"}
		}
		return 0
	}
	over := func() bool {
		d := k.CPU()
		return d < 0 || d-start >= k.Max
	}
	if !slices.ContainsFunc(k.walks, func(w *tempWalk) bool { return !w.finished }) {
		for _, w := range k.walks { // every walk has finished: a new round
			w.finished = false
		}
	}
	now := k.Now()
	for range k.walks {
		w := k.walks[k.next]
		k.next = (k.next + 1) % len(k.walks)
		if !w.step(now, over) {
			break
		}
	}
	return max(k.CPU()-start, 0)
}

func (k *knownWalker) rows() []KnownSize {
	out := make([]KnownSize, len(k.walks))
	for i, w := range k.walks {
		out[i] = w.row()
	}
	return out
}
