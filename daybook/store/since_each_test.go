package store

import (
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"daybook/sample"
)

// TestSinceEachMatchesSince: batch by batch, SinceEach hands out Since's frames (contiguous Seqs) or a suffix of
// them (Seq gaps), in order, command lines aside (noCmd), across a day boundary, a reopen and the unflushed minute; fn
// returning false stops it.
func TestSinceEachMatchesSince(t *testing.T) {
	t.Run("contiguous", func(t *testing.T) { sinceEachMatchesSince(t, false) })
	t.Run("gaps", func(t *testing.T) { sinceEachMatchesSince(t, true) })
}

func sinceEachMatchesSince(t *testing.T, gaps bool) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	midnight := base + 12*3600
	var all []sample.Frame
	seq := uint64(0)
	add := func(n int, t0 int64) {
		for i := range n {
			seq++
			if gaps && i%7 == 6 {
				seq++ // a gap every 7 frames, as when the store drops one
			}
			f := fr(seq, t0+int64(i))
			if i%5 == 0 {
				f.Procs = []sample.Proc{{PID: int(seq), Start: 1, Comm: "p", Cmdline: "p --n"}}
			}
			all = append(all, f)
			feed(t, s, f)
		}
	}
	add(250, midnight-200)
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	add(40, midnight+300) // the last minute or so still pending
	last := all[len(all)-1].Seq
	for _, seq := range []uint64{0, 1, 5, 100, 200, last - 10, last - 1, last, last + 5} {
		for _, limit := range []int{0, 1, 7, 60, 150, 3600} {
			want, werr := s.Since(seq, limit)
			for _, batch := range []int{1, 13, 300} {
				var got []sample.Frame
				err := s.SinceEach(seq, limit, batch, nil, func(fs []sample.Frame) bool {
					if len(fs) > batch {
						t.Fatalf("batch of %d, want <= %d", len(fs), batch)
					}
					for _, f := range fs {
						f.Procs = append([]sample.Proc(nil), f.Procs...)
						got = append(got, f)
					}
					return true
				})
				if gaps && len(got) <= len(want) && len(got) <= limit {
					want = want[len(want)-len(got):]
				}
				if (err == nil) != (werr == nil) || !reflect.DeepEqual(noCmd(got), noCmd(want)) {
					t.Fatalf("SinceEach(%d, %d, %d) = %v %v, Since = %v %v", seq, limit, batch, seqs(got), err, seqs(want), werr)
				}
			}
		}
	}
	calls := 0
	s.SinceEach(0, 3600, 10, nil, func([]sample.Frame) bool { calls++; return calls < 3 })
	if calls != 3 {
		t.Fatalf("%d calls after fn returned false at 3", calls)
	}
}

// wantSuffix fails unless got is a suffix of Since(seq, limit) no longer than limit.
func wantSuffix(t *testing.T, s *Store, seq uint64, limit int, got []sample.Frame) {
	t.Helper()
	want, _ := s.Since(seq, limit)
	if len(got) > limit || len(got) > len(want) || !reflect.DeepEqual(noCmd(got), noCmd(want[len(want)-len(got):])) {
		t.Fatalf("SinceEach(%d, %d) = %v, not a suffix of Since = %v", seq, limit, seqs(got), seqs(want))
	}
}

// noCmd copies fs without command lines: Since reattaches them, SinceEach does not.
func noCmd(fs []sample.Frame) []sample.Frame {
	out := make([]sample.Frame, len(fs))
	for i, f := range fs {
		f.Procs = slices.Clone(f.Procs)
		for j := range f.Procs {
			f.Procs[j].Cmdline = ""
		}
		out[i] = f
	}
	return out
}

func collect(t *testing.T, s *Store, seq uint64, limit int) []sample.Frame {
	t.Helper()
	var got []sample.Frame
	err := s.SinceEach(seq, limit, 50, nil, func(fs []sample.Frame) bool { got = append(got, fs...); return true })
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// TestSinceEachNoCmdlines: the stream strips command lines from every frame it sends, so SinceEach does not read the
// day's dictionary: its stored frames carry none.
func TestSinceEachNoCmdlines(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	fs := run1Hz(1, base, 90) // one record on disk, 30 frames pending
	for i := range fs {
		fs[i].Procs = []sample.Proc{{PID: 9, Start: 1, Comm: "p", Cmdline: "p --secret"}}
	}
	feed(t, s, fs...)
	for _, f := range collect(t, s, 0, 3600)[:60] {
		if f.Procs[0].Cmdline != "" {
			t.Fatalf("stored frame %d carries its command line", f.Seq)
		}
	}
}

// TestSinceEachFreshStore: a store whose Seqs start at 1 and run contiguously gives the whole history.
func TestSinceEachFreshStore(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	feed(t, s, run1Hz(1, base, 290)...)
	if got := collect(t, s, 0, 3600); len(got) != 290 || got[0].Seq != 1 {
		t.Fatalf("got %d frames: %v", len(got), seqs(got))
	}
}

// TestSinceEachDecodesOnce: no decode pass; only the records holding the returned frames are inflated (plus one).
func TestSinceEachDecodesOnce(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	feed(t, s, run1Hz(1, base, 600)...) // ten minute records, the last still pending
	inflates.Store(0)
	got := collect(t, s, 0, 150)
	if len(got) != 150 {
		t.Fatalf("got %d frames", len(got))
	}
	// 150 frames from the pending minute (31) and the closed minutes before it: at most 3 records on disk.
	if n := inflates.Load(); n > 3+1 {
		t.Errorf("inflated %d records for 150 frames, want <= 4", n)
	}
}

// TestSinceEachDrops: 40 frames dropped by a full queue and 100 skipped while tier 0 is paused leave Seq gaps;
// SinceEach still returns a suffix of Since.
func TestSinceEachDrops(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	var free atomic.Uint64
	free.Store(100 << 30)
	s, err := open1(t.TempDir(), free.Load, func() {
		if once.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n, ts := uint64(1), base
	next := func() sample.Frame { f := fr(n, ts); n++; ts++; return f }
	s.Append(next())
	<-entered
	for range chanCap + 40 {
		s.Append(next())
	}
	if d := s.Dropped(); d != 40 {
		t.Fatalf("Dropped %d, want 40", d)
	}
	close(release)
	s.sync()
	free.Store(1 << 30) // below Floor: tier 0 pauses, lastSeq keeps rising
	for range 100 {
		feed(t, s, next())
	}
	free.Store(100 << 30)
	for range 200 {
		feed(t, s, next())
	}
	if s.Paused() {
		t.Fatal("still paused")
	}
	for _, limit := range []int{1, 60, 150, 400, 3600} {
		got := collect(t, s, 0, limit)
		wantSuffix(t, s, 0, limit, got)
		if limit <= 150 && len(got) == 0 {
			t.Errorf("limit %d: empty", limit)
		}
	}
}

// TestFramesEach: batches of 300, oldest first, across a reopen and into the pending minute, with no command lines
// (the pending frames still hold theirs), the caller's frames untouched, and fn returning false stops it.
func TestFramesEach(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	t0 := base + 12*3600 - 500 // spans a day boundary
	all := run1Hz(1, t0, 950)
	for i := range all {
		all[i].Procs = []sample.Proc{{PID: i + 1, Start: 1, Comm: "p", Cmdline: "p --secret"}}
	}
	feed(t, s, all[:600]...)
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	feed(t, s, all[600:]...)

	var got []uint64
	var sizes []int
	if err := s.FramesEach(t0+100, t0+949, 300, nil, func(fs []sample.Frame) bool {
		sizes = append(sizes, len(fs))
		for _, f := range fs {
			if f.Procs[0].Cmdline != "" {
				t.Fatalf("frame %d carries a command line", f.Seq)
			}
			got = append(got, f.Seq)
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sizes, []int{300, 300, 250}) {
		t.Fatalf("batches %v", sizes)
	}
	if want := seqs(all[100:]); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %d frames, want %d", len(got), len(want))
	}
	if all[949].Procs[0].Cmdline == "" {
		t.Fatal("the writer's pending frame was modified")
	}

	calls := 0
	s.FramesEach(t0, t0+949, 300, nil, func([]sample.Frame) bool { calls++; return false })
	if calls != 1 {
		t.Fatalf("%d calls after fn returned false", calls)
	}
	calls = 0
	if err := s.FramesEach(t0+2000, t0+3000, 300, nil, func([]sample.Frame) bool { calls++; return true }); err != nil || calls != 0 {
		t.Fatalf("empty range: %d calls, %v", calls, err)
	}
}
