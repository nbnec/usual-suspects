package sample

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock advances 1 ms per reading: about one reading per entry.
func fakeClock() func() time.Duration {
	var ms time.Duration
	return func() time.Duration { ms += time.Millisecond; return ms }
}

func writeTree(t *testing.T, root string, files int) (total uint64) {
	t.Helper()
	for i := range files {
		dir := filepath.Join(root, fmt.Sprintf("d%d", i%2))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		n := 1 + i%7
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d", i)), make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
		total += uint64(n)
	}
	return total
}

func oneRoot(p string) func() []string { return func() []string { return []string{p} } }

type countedDir struct {
	*os.File
	open *atomic.Int32
}

func (d countedDir) Close() error {
	d.open.Add(-1)
	return d.File.Close()
}

type failDir struct{}

func (failDir) ReadDir(int) ([]fs.DirEntry, error) { return nil, errors.New("gone") }
func (failDir) Close() error                       { return nil }

func TestKnownSizesWalkCapped(t *testing.T) {
	t.Run("the cap stops the walk at about 50 entries", func(t *testing.T) {
		root := t.TempDir()
		for i := range 200 {
			os.WriteFile(filepath.Join(root, fmt.Sprint(i)), []byte("x"), 0o644)
		}
		w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: time.Now, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(root)}}}
		t.Cleanup(w.releaseAll)
		cpu := w.run()
		rows := w.rows()
		var n, q int
		if _, err := fmt.Sscanf(rows[0].State, "partial: %d entries so far, %d folders queued", &n, &q); err != nil {
			t.Fatalf("state %q: %v", rows[0].State, err)
		}
		if n < 45 || n > 50 || rows[0].Bytes != 0 {
			t.Fatalf("row %+v", rows[0])
		}
		if cpu < 45*time.Millisecond || cpu > 55*time.Millisecond {
			t.Fatalf("cpu %v", cpu)
		}
	})
	t.Run("three runs resume, count each file once and give the true total", func(t *testing.T) {
		root := t.TempDir()
		total := writeTree(t, root, 120)
		now := time.Unix(1000, 0)
		w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: func() time.Time { return now }, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(root)}}}
		t.Cleanup(w.releaseAll)
		for run := 1; run <= 3; run++ {
			w.run()
			got := w.rows()[0]
			if run < 3 {
				if !strings.HasPrefix(got.State, "partial: ") {
					t.Fatalf("run %d: %+v", run, got)
				}
			} else if got != (KnownSize{Name: "temp.x", Bytes: total, Since: 1000}) {
				t.Fatalf("run 3: %+v, want %d bytes since 1000", got, total)
			}
			now = now.Add(300 * time.Second)
		}
	})
	t.Run("the last complete size stays while the next walk runs", func(t *testing.T) {
		root := t.TempDir()
		total := writeTree(t, root, 120)
		now := time.Unix(1000, 0)
		w := &knownWalker{CPU: fakeClock(), Max: time.Second, Now: func() time.Time { return now }, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(root)}}}
		t.Cleanup(w.releaseAll)
		w.run()
		w.Max, now = 10*time.Millisecond, now.Add(300*time.Second)
		w.run()
		if got := w.rows()[0]; got != (KnownSize{Name: "temp.x", Bytes: total, Since: 1000}) {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("an expired cursor restarts the walk", func(t *testing.T) {
		root := t.TempDir()
		total := writeTree(t, root, 120)
		now := time.Unix(1000, 0)
		w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: func() time.Time { return now }, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(root)}}}
		t.Cleanup(w.releaseAll)
		w.run()
		now = now.Add(knownCursorMax + time.Second)
		start := now.Unix()
		w.Max = time.Second
		w.run()
		if got := w.rows()[0]; got != (KnownSize{Name: "temp.x", Bytes: total, Since: start}) {
			t.Fatalf("%+v, want %d bytes since %d", got, total, start)
		}
	})
	t.Run("a cursor is kept for 72 h: a laptop awake a few hours a day still finishes", func(t *testing.T) {
		root := t.TempDir()
		total := writeTree(t, root, 120)
		now := time.Unix(1000, 0)
		w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: func() time.Time { return now }, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(root)}}}
		t.Cleanup(w.releaseAll)
		w.run()
		now = now.Add(72*time.Hour - time.Second)
		w.Max = time.Second
		w.run()
		if got := w.rows()[0]; got != (KnownSize{Name: "temp.x", Bytes: total, Since: 1000}) {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a queue over the cap ends the walk and frees the cursor", func(t *testing.T) {
		defer func(n int) { knownMaxDirs = n }(knownMaxDirs)
		knownMaxDirs = 3
		root := t.TempDir()
		for i := range 5 {
			if err := os.Mkdir(filepath.Join(root, fmt.Sprintf("d%d", i)), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		w := &knownWalker{CPU: fakeClock(), Max: time.Second, Now: time.Now, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(root)}}}
		t.Cleanup(w.releaseAll)
		w.run()
		wk := w.walks[0]
		if got := w.rows()[0]; got != (KnownSize{Name: "temp.x", State: "unavailable: too many folders"}) {
			t.Fatalf("%+v", got)
		}
		if wk.inDir() || len(wk.dirs) != 0 {
			t.Fatalf("cursor kept: %d dirs, in a directory %v", len(wk.dirs), wk.inDir())
		}
		knownMaxDirs = 100 // the next walk starts clean
		w.run()
		if got := w.rows()[0]; got != (KnownSize{Name: "temp.x", Since: wk.began.Unix()}) {
			t.Fatalf("after the cap rose: %+v", got)
		}
	})
	t.Run("a slow walk does not starve the next one", func(t *testing.T) {
		a, b := t.TempDir(), t.TempDir()
		writeTree(t, a, 500)
		total := writeTree(t, b, 7)
		w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: time.Now, walks: []*tempWalk{{Name: "temp.a", Roots: oneRoot(a)}, {Name: "temp.b", Roots: oneRoot(b)}}}
		t.Cleanup(w.releaseAll)
		w.run()
		w.run()
		rows := w.rows()
		if !strings.HasPrefix(rows[0].State, "partial: ") || rows[1].State != "" || rows[1].Bytes != total {
			t.Fatalf("%+v", rows)
		}
	})
	t.Run("a flat folder larger than one read keeps moving", func(t *testing.T) {
		root := t.TempDir()
		for i := range 2500 {
			os.WriteFile(filepath.Join(root, fmt.Sprint(i)), []byte("x"), 0o644)
		}
		now := time.Unix(1000, 0)
		tw := &tempWalk{Name: "temp.x", Roots: oneRoot(root)}
		w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: func() time.Time { return now }, walks: []*tempWalk{tw}}
		t.Cleanup(w.releaseAll)
		last := -1
		for run := 0; ; run++ {
			w.run()
			if tw.done.Name != "" {
				break
			}
			if tw.n <= last {
				t.Fatalf("run %d: stalled at %d", run, tw.n)
			}
			last = tw.n
		}
		if got := w.rows()[0]; got != (KnownSize{Name: "temp.x", Bytes: 2500, Since: 1000}) {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("files added during a cut walk are not double counted", func(t *testing.T) {
		root := t.TempDir()
		for i := range 500 {
			os.WriteFile(filepath.Join(root, fmt.Sprintf("m%03d", i)), []byte("x"), 0o644)
		}
		w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: time.Now, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(root)}}}
		t.Cleanup(w.releaseAll)
		w.run()
		for _, n := range []string{"a0", "a1"} { // sort before the cursor in NTFS order
			os.WriteFile(filepath.Join(root, n), []byte("x"), 0o644)
		}
		w.Max = time.Hour
		w.run()
		if got := w.rows()[0]; got.State != "" || got.Bytes < 500 || got.Bytes > 502 {
			t.Fatalf("%+v, want 500 to 502", got)
		}
	})
	t.Run("a small folder cut mid-entries holds no handle and loses nothing", func(t *testing.T) {
		root := t.TempDir()
		for i := range 200 {
			os.WriteFile(filepath.Join(root, fmt.Sprint(i)), []byte("x"), 0o644)
		}
		now := time.Unix(1000, 0)
		tw := &tempWalk{Name: "temp.x", Roots: oneRoot(root)}
		w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: func() time.Time { return now }, walks: []*tempWalk{tw}}
		t.Cleanup(w.releaseAll)
		for range 3 {
			w.run()
			if tw.cur != nil {
				t.Fatal("a handle held for a folder under one batch")
			}
			if tw.done.Name != "" {
				break
			}
			if len(tw.pending) == 0 {
				t.Fatal("cut with nothing buffered")
			}
		}
		w.Max = time.Hour
		w.run()
		if got := w.rows()[0]; got != (KnownSize{Name: "temp.x", Bytes: 200, Since: 1000}) {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a 5000-entry folder cut mid-way resumes with nothing lost or doubled", func(t *testing.T) {
		root := t.TempDir()
		for i := range 5000 {
			os.WriteFile(filepath.Join(root, fmt.Sprint(i)), []byte("x"), 0o644)
		}
		now := time.Unix(1000, 0)
		tw := &tempWalk{Name: "temp.x", Roots: oneRoot(root)}
		w := &knownWalker{CPU: fakeClock(), Max: 300 * time.Millisecond, Now: func() time.Time { return now }, walks: []*tempWalk{tw}}
		t.Cleanup(w.releaseAll)
		held := 0
		for tw.done.Name == "" {
			w.run()
			if tw.cur != nil {
				held++
			}
			if len(tw.pending) > 2*knownBatch {
				t.Fatalf("%d entries buffered", len(tw.pending))
			}
		}
		if got := w.rows()[0]; got != (KnownSize{Name: "temp.x", Bytes: 5000, Since: 1000}) || tw.n != 5000 {
			t.Fatalf("%+v, %d entries", got, tw.n)
		}
		if held == 0 {
			t.Fatal("a folder over one batch never held its handle: resume cannot have been tested")
		}
	})
	t.Run("the held directory closes on completion, expiry and clock failure", func(t *testing.T) {
		root := t.TempDir()
		for i := range 2500 {
			os.WriteFile(filepath.Join(root, fmt.Sprint(i)), []byte("x"), 0o644)
		}
		var open atomic.Int32
		counting := func(p string) (dirReader, error) {
			f, err := os.Open(p)
			if err != nil {
				return nil, err
			}
			open.Add(1)
			return countedDir{f, &open}, nil
		}
		now := time.Unix(1000, 0)
		tw := &tempWalk{Name: "temp.x", Roots: oneRoot(root), Open: counting}
		w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: func() time.Time { return now }, walks: []*tempWalk{tw}}
		t.Cleanup(w.releaseAll)
		w.run()
		if open.Load() != 1 {
			t.Fatalf("cut walk holds %d", open.Load())
		}
		now = now.Add(knownCursorMax + time.Second)
		w.run()
		if open.Load() != 1 { // the expired one closed, the restarted one is held
			t.Fatalf("after expiry %d", open.Load())
		}
		w.Max = time.Hour
		w.run()
		if open.Load() != 0 {
			t.Fatalf("after completion %d", open.Load())
		}
		w.Max = 5 * time.Millisecond
		w.run()
		if open.Load() != 1 {
			t.Fatalf("cut again %d", open.Load())
		}
		w.CPU = func() time.Duration { return -1 }
		w.run()
		if open.Load() != 0 || tw.cur != nil {
			t.Fatalf("after clock failure %d", open.Load())
		}
	})
	t.Run("a read error ends the directory and the walk", func(t *testing.T) {
		root := t.TempDir()
		tw := &tempWalk{Name: "temp.x", Roots: oneRoot(root), Open: func(string) (dirReader, error) { return failDir{}, nil }}
		w := &knownWalker{CPU: fakeClock(), Max: time.Second, Now: time.Now, walks: []*tempWalk{tw}}
		t.Cleanup(w.releaseAll)
		w.run()
		if got := w.rows()[0]; !strings.HasPrefix(got.State, "unavailable: ") || tw.cur != nil {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a link in a root path is not walked", func(t *testing.T) {
		root := t.TempDir()
		real := filepath.Join(root, "real")
		os.Mkdir(real, 0o755)
		os.WriteFile(filepath.Join(real, "f"), []byte("abc"), 0o644)
		link := filepath.Join(root, "link")
		if err := os.Symlink(real, link); err != nil {
			t.Skip("symlink not permitted:", err)
		}
		for _, p := range []string{link, filepath.Join(link, "sub")} {
			w := &knownWalker{CPU: fakeClock(), Max: time.Second, Now: time.Now, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(p)}}}
			t.Cleanup(w.releaseAll)
			w.run()
			if got := w.rows()[0]; !strings.HasPrefix(got.State, "unavailable: ") {
				t.Fatalf("%s: %+v", p, got)
			}
		}
	})
	t.Run("a directory symlink loop does not hang", func(t *testing.T) {
		root := t.TempDir()
		os.WriteFile(filepath.Join(root, "f"), []byte("abc"), 0o644)
		if err := os.Symlink(root, filepath.Join(root, "loop")); err != nil {
			t.Skip("symlink not permitted:", err)
		}
		w := &knownWalker{CPU: fakeClock(), Max: time.Second, Now: time.Now, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(root)}}}
		t.Cleanup(w.releaseAll)
		w.run()
		if got := w.rows()[0]; got.State != "" || got.Bytes != 3 {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("an unreadable subfolder does not stop the sum", func(t *testing.T) {
		root := t.TempDir()
		os.WriteFile(filepath.Join(root, "f"), []byte("abc"), 0o644)
		w := &tempWalk{Name: "temp.x", Roots: func() []string { return []string{root} }}
		w.dirs = []string{filepath.Join(root, "missing"), root} // a folder that fails to open, then a good one
		w.began = time.Unix(1, 0)
		if !w.step(time.Unix(2, 0), func() bool { return false }) {
			t.Fatal("not finished")
		}
		if got := w.row(); got.State != "" || got.Bytes != 3 {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("an unreadable root is unavailable with no path in the text", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "someuser", "gone")
		w := &knownWalker{CPU: fakeClock(), Max: time.Second, Now: time.Now, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(missing)}}}
		t.Cleanup(w.releaseAll)
		w.run()
		got := w.rows()[0]
		if !strings.HasPrefix(got.State, "unavailable: ") || strings.Contains(got.State, "someuser") {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a failed CPU clock walks nothing", func(t *testing.T) {
		root := t.TempDir()
		w := &knownWalker{CPU: func() time.Duration { return -1 }, Max: time.Second, Now: time.Now, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(root)}}}
		t.Cleanup(w.releaseAll)
		w.run()
		if got := w.rows()[0]; !strings.HasPrefix(got.State, "unavailable: ") {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("Extra returns at once while a walk runs", func(t *testing.T) {
		release := make(chan struct{})
		k := &KnownSizes{Drives: func() []fixedDrive { return []fixedDrive{} }, Run: func([]fixedDrive) knownResult {
			<-release
			return knownResult{sizes: []KnownSize{{Name: "hiberfil", Bytes: 5}}, cpuMs: 1.5}
		}}
		done := make(chan struct{})
		go func() {
			k.Extra(time.Now(), &Frame{Win: &Win{}})
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Extra blocked on the walk")
		}
		close(release)
		deadline := time.Now().Add(5 * time.Second)
		for {
			f := Frame{Win: &Win{}}
			k.Extra(time.Now(), &f)
			if len(f.Win.Known) == 1 {
				if f.Win.KnownCPUMs != 1.5 {
					t.Fatalf("%+v", f.Win)
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("the result never arrived")
			}
			time.Sleep(time.Millisecond)
		}
	})
}

func TestKnownWaitsForTheDiskMap(t *testing.T) {
	var runs atomic.Int32
	var drives []fixedDrive
	k := &KnownSizes{Drives: func() []fixedDrive { return drives }, Run: func([]fixedDrive) knownResult {
		runs.Add(1)
		return knownResult{}
	}}
	k.Extra(time.Now(), &Frame{Win: &Win{}})
	time.Sleep(20 * time.Millisecond)
	if runs.Load() != 0 {
		t.Fatal("ran before the disk map was built")
	}
}

func TestKnownReportsUnavailableOnce(t *testing.T) {
	k := &KnownSizes{Drives: func() []fixedDrive { return []fixedDrive{} }}
	k.slot.at = time.Now()
	k.slot.v = knownResult{sizes: []KnownSize{{Name: "shadow", State: "unavailable: denied"}, {Name: "temp.x", State: "partial: 3 entries so far"}}}
	for i, want := range []int{1, 0} {
		f := Frame{Win: &Win{}}
		k.Extra(time.Now(), &f)
		if len(f.Events) != want {
			t.Fatalf("tick %d: %+v", i, f.Events)
		}
		if want == 1 && (f.Events[0].Kind != "probe-error" || !strings.Contains(f.Events[0].Text, "shadow") || strings.Contains(f.Events[0].Text, "temp.x")) {
			t.Fatalf("%+v", f.Events[0])
		}
	}
}

func TestBgSlot(t *testing.T) {
	var s bgSlot[int]
	release := make(chan struct{})
	var starts atomic.Int32
	fn := func() int {
		starts.Add(1)
		<-release
		return 7
	}
	s.kick(0, fn)
	s.kick(0, fn) // running: single flight
	if s.latest() != 0 {
		t.Fatal("result before completion")
	}
	close(release)
	for s.latest() != 7 {
		runtime.Gosched()
	}
	if starts.Load() != 1 {
		t.Fatalf("started %d times", starts.Load())
	}
	s.kick(time.Hour, fn) // not due
	time.Sleep(5 * time.Millisecond)
	if starts.Load() != 1 {
		t.Fatal("started before it was due")
	}
}

// backdate moves the start of the slot's run in progress into the past.
func backdate[T any](s *bgSlot[T], d time.Duration) {
	s.mu.Lock()
	s.at = s.at.Add(-d)
	s.mu.Unlock()
}

// A result is as old as the start of its run.
func TestSlotFreshCountsFromStart(t *testing.T) {
	var s bgSlot[int]
	if _, ok := s.fresh(time.Hour); ok {
		t.Fatal("fresh before the first run ended")
	}
	gate := make(chan struct{})
	s.kick(0, func() int { <-gate; time.Sleep(30 * time.Millisecond); return 7 })
	close(gate)
	waitIdle(&s)
	if v, ok := s.fresh(time.Hour); !ok || v != 7 {
		t.Fatalf("%d %v", v, ok)
	}
	if _, ok := s.fresh(20 * time.Millisecond); ok {
		t.Fatal("a result just returned by a 30-ms run counts as under 20 ms old")
	}
}

func TestUserTempsSkipLinks(t *testing.T) {
	users := t.TempDir()
	os.Mkdir(filepath.Join(users, "one"), 0o755)
	os.WriteFile(filepath.Join(users, "desktop.ini"), nil, 0o644)
	if err := os.Symlink(filepath.Join(users, "one"), filepath.Join(users, "link")); err != nil {
		t.Log("symlink not permitted:", err)
	}
	if got := userTemps(users); !slices.Equal(got, []string{filepath.Join(users, "one", "AppData", "Local", "Temp")}) {
		t.Fatalf("%v", got)
	}
}

func TestKnownFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.sys")
	os.WriteFile(p, []byte("abcd"), 0o644)
	if got := appendFile(nil, "hiberfil", p); !slices.Equal(got, []KnownSize{{Name: "hiberfil", Bytes: 4}}) {
		t.Fatalf("%+v", got)
	}
	if got := appendFile(nil, "hiberfil", filepath.Join(dir, "gone")); len(got) != 0 { // hibernation off is a fact, not a failure
		t.Fatalf("%+v", got)
	}
	link := filepath.Join(dir, "link.sys")
	if err := os.Symlink(p, link); err != nil {
		t.Skip("symlink not permitted:", err)
	}
	if got := appendFile(nil, "hiberfil", link); len(got) != 1 || !strings.HasPrefix(got[0].State, "unavailable: ") {
		t.Fatalf("%+v", got)
	}
}

func TestKnownPagefilesOnIncludedDrivesOnly(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "pagefile.sys"), []byte("abc"), 0o644)
	got := knownPagefiles([]fixedDrive{{`C:\`, dir}, {`D:\`, filepath.Join(dir, "none")}})
	if !slices.Equal(got, []KnownSize{{Name: "pagefile.c", Bytes: 3}}) {
		t.Fatalf("%+v", got)
	}
}

func TestCNamesNeedCInTheMap(t *testing.T) {
	root := t.TempDir()
	for i := range 2500 {
		os.WriteFile(filepath.Join(root, fmt.Sprint(i)), []byte("x"), 0o644)
	}
	tw := &tempWalk{Name: "temp.x", Roots: oneRoot(root)}
	calls := 0
	w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: time.Now, walks: []*tempWalk{tw}, C: func() []KnownSize {
		calls++
		return []KnownSize{{Name: "swapfile", Bytes: 1}}
	}}
	t.Cleanup(w.releaseAll)
	withC := w.sizes([]fixedDrive{{`C:\`, t.TempDir()}})
	if calls != 1 || len(withC.sizes) != 2 || tw.cur == nil {
		t.Fatalf("with C: %+v", withC)
	}
	without := w.sizes([]fixedDrive{{`D:\`, t.TempDir()}})
	if calls != 1 || len(without.sizes) != 0 || tw.cur != nil {
		t.Fatalf("without C: %+v, held %v", without, tw.cur)
	}
}

func TestSuffixSize(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "{a}{3808876B-c176-4e48-b7ae-04046e6cc752}"), []byte("ab"), 0o644)
	os.WriteFile(filepath.Join(dir, "{b}{3808876b-c176-4e48-b7ae-04046e6cc752}"), []byte("abc"), 0o644)
	os.WriteFile(filepath.Join(dir, "other"), []byte("abcd"), 0o644)
	if got := suffixSize("shadow", dir, shadowSuffix); got != (KnownSize{Name: "shadow", Bytes: 5}) {
		t.Fatalf("%+v", got)
	}
	if got := suffixSize("shadow", filepath.Join(dir, "gone"), shadowSuffix); !strings.HasPrefix(got.State, "unavailable: ") {
		t.Fatalf("%+v", got)
	}
}

// A finished walk waits for the round, so the budget goes to the walks that are not finished.
func TestKnownRoundsShareTheBudget(t *testing.T) {
	flat := func(n int) string {
		dir := t.TempDir()
		for i := range n {
			os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), []byte("x"), 0o644)
		}
		return dir
	}
	const budget = 40
	setup := func(big *tempWalk, now *time.Time) (*knownWalker, []*tempWalk) {
		a, b := &tempWalk{Name: "temp.a", Roots: oneRoot(flat(3))}, &tempWalk{Name: "temp.b", Roots: oneRoot(flat(3))}
		ws := []*tempWalk{a, b, big}
		w := &knownWalker{CPU: fakeClock(), Max: budget * time.Millisecond, Now: func() time.Time { return *now }, walks: ws}
		t.Cleanup(w.releaseAll)
		return w, ws
	}
	t.Run("the big walk gets the whole budget and a new round restarts all", func(t *testing.T) {
		now := time.Unix(1000, 0)
		big := &tempWalk{Name: "temp.big", Roots: oneRoot(flat(5000))}
		w, ws := setup(big, &now)
		runs := 0
		for ; big.done.Name == ""; runs++ {
			if runs > 200 {
				t.Fatal("never completes")
			}
			before := big.n
			w.run()
			if runs >= 1 && big.done.Name == "" && big.n-before < budget-3 {
				t.Fatalf("run %d: big walk moved only %d entries", runs, big.n-before)
			}
		}
		if runs > 5000/(budget-3)+3 || big.n != 5000 || big.done.Bytes != 5000 {
			t.Fatalf("runs %d, n %d, %+v", runs, big.n, big.done)
		}
		if ws[0].done.Since != 1000 || ws[0].done.Bytes != 3 {
			t.Fatalf("%+v", ws[0].done)
		}
		now = time.Unix(2000, 0)
		w.run() // everything has finished: a new round
		if ws[0].done != (KnownSize{Name: "temp.a", Bytes: 3, Since: 2000}) || ws[1].done.Since != 2000 || big.done.Since != 1000 {
			t.Fatalf("%+v %+v %+v", ws[0].done, ws[1].done, big.done)
		}
	})
	t.Run("an unavailable walk does not block the round and retries next round", func(t *testing.T) {
		now := time.Unix(1000, 0)
		var tries int
		gone := &tempWalk{Name: "temp.gone", Roots: func() []string { tries++; return nil }}
		w, ws := setup(gone, &now)
		w.run()
		if gone.done.State == "" || ws[0].done.Name == "" || tries != 1 {
			t.Fatalf("%+v tries %d", gone.done, tries)
		}
		w.run() // all finished: next round
		if tries != 2 {
			t.Fatalf("tries %d", tries)
		}
	})
}

func TestTempWalkRowShowsQueueDepth(t *testing.T) {
	w := &tempWalk{Name: "temp.x", n: 12, dirs: make([]string, 40)}
	if got, want := w.row().State, "partial: 12 entries so far, 40 folders queued"; got != want {
		t.Fatalf("state %q, want %q", got, want)
	}
}
