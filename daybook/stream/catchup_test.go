package stream

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"daybook/sample"
	"daybook/store"
)

// TestLocalCatchUpMemoryBounded: the local tab's 60 min step-1 history over 3600 stored
// full-detail Windows frames must not hold the hour in memory. The collector runs under a 200 MiB job commit cap with
// ~121-132 MiB in steady use; the whole-hour read took it past the cap.
func TestLocalCatchUpMemoryBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("builds an hour of local history")
	}
	st, seq := localStore(t, t.TempDir(), time.Now().Unix(), 3600, 60) // the last hour at 1 s: 3600 frames
	defer st.Close()
	_, p := start(t, st)

	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	var peak atomic.Uint64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var ms runtime.MemStats
		for {
			runtime.GC()
			runtime.ReadMemStats(&ms)
			peak.Store(max(peak.Load(), ms.HeapAlloc))
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	c := dial(t, p, `{"fromSeq":0,"range":3600,"step":1}`)
	frames := 0
	for last := uint64(0); last < seq; frames++ {
		c.c.SetReadDeadline(time.Now().Add(60 * time.Second))
		if !c.sc.Scan() {
			t.Fatalf("after %d frames: %v", frames, c.sc.Err())
		}
		var m struct {
			Kind  string
			Frame struct{ Seq uint64 }
		}
		if err := json.Unmarshal(c.sc.Bytes(), &m); err != nil || m.Kind != "frame" || m.Frame.Seq <= last {
			t.Fatalf("got %.200s after seq %d, want the next frame", c.sc.Bytes(), last)
		}
		last = m.Frame.Seq
	}
	close(stop)
	wg.Wait()
	grow := float64(peak.Load()-min(peak.Load(), base.HeapAlloc)) / (1 << 20)
	t.Logf("60 min step 1 over %d local frames: %d sent, live heap %.1f MiB before, peak +%.1f MiB [30]",
		seq, frames, float64(base.HeapAlloc)/(1<<20), grow)
	if frames < 3500 {
		t.Fatalf("%d frames of the last hour", frames)
	}
	if grow >= 30 {
		t.Fatalf("catch-up peak +%.1f MiB, want < 30", grow)
	}
}

// TestCatchUpLinesUnchanged: reading the store in batches sends byte for byte the lines the whole-hour read
// sent (the Seq > LastSeq-3600 part of Since(seq, 3600), plus the ring, stable-sorted by Seq, T >= minT, each Seq once), for the server and Windows frames, on
// the range, resume, far-behind (newest 3600 of 4000) and live-only paths. The store has Seq gaps and the ring holds
// frames the store has not got yet.
func TestCatchUpLinesUnchanged(t *testing.T) {
	if testing.Short() {
		t.Skip("builds 4000 frames per shape")
	}
	for _, shape := range []struct {
		name string
		gen  func(uint64, int64, *rand.Rand) sample.Frame
	}{{"server", realFrame}, {"laptop", localFrame}} {
		t.Run(shape.name, func(t *testing.T) {
			now := time.Now().Unix()
			dir := t.TempDir()
			st, err := store.Open(dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			r := rand.New(rand.NewPCG(1, 2))
			var all []sample.Frame
			seq := uint64(0)
			for i := range 4000 {
				seq += 1 + uint64(i%7/6)        // a gap every 7 frames
				ts := now - 3400 + int64(i-600) // the hour from now-3400 on; 600 frames well before it
				if i < 600 {
					ts = now - 5000 + int64(i)
				}
				f := shape.gen(seq, ts, r)
				all = append(all, f)
				st.Append(f)
				for deadline := time.Now().Add(20 * time.Second); i%200 == 0 && st.LastSeq() < seq; time.Sleep(time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal("store never caught up")
					}
				}
			}
			for deadline := time.Now().Add(60 * time.Second); st.LastSeq() < seq; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("store never caught up")
				}
			}
			if st.Dropped() != 0 {
				t.Fatalf("store dropped %d frames", st.Dropped())
			}
			st.Close() // and reopen, so every frame is on disk before the reference read
			if st, err = store.Open(dir, nil); err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			srv, p := start(t, st)
			ring := slices.Clone(all[len(all)-200:])
			for i := range 3 { // published, not yet stored
				seq++
				ring = append(ring, shape.gen(seq, now+int64(i), r))
			}
			for _, f := range ring {
				srv.Publish(f)
			}

			want := func(seq uint64, minT int64) [][]byte { // the catch-up before the batched read, minus the stored frames it cuts
				var hist []sample.Frame // the stored (quantized) frames after seq
				if err := st.FramesEach(math.MinInt64, math.MaxInt64, 500, nil, func(fs []sample.Frame) bool {
					for _, f := range fs {
						if f.Seq > seq {
							hist = append(hist, f)
						}
					}
					return true
				}); err != nil {
					t.Fatal(err)
				}
				if minT == 0 { // a resume: SinceEach starts at LastSeq-sinceMax, not at the sinceMax-th newest frame
					from := seq
					if last := st.LastSeq(); last > seq {
						from = max(seq, last-min(last, sinceMax))
					}
					hist = slices.DeleteFunc(hist, func(f sample.Frame) bool { return f.Seq <= from })
				} // a first-line history is chosen by T alone
				hist = append(hist, ring...)
				slices.SortStableFunc(hist, func(a, b sample.Frame) int { return cmp.Compare(a.Seq, b.Seq) })
				var out [][]byte
				last := uint64(0)
				for _, f := range hist {
					if f.T < minT || f.Seq <= last {
						continue
					}
					last = f.Seq
					f.Procs = slices.Clone(f.Procs)
					for i := range f.Procs {
						f.Procs[i].Cmdline = ""
					}
					b, _ := json.Marshal(Msg{Kind: "frame", Frame: &f})
					out = append(out, b)
				}
				return out
			}
			for _, c := range []struct {
				req   string
				lines [][]byte
			}{
				{`{"fromSeq":0,"range":3600,"step":1}`, want(0, now-3600)},
				{`{"fromSeq":` + jsonNum(all[2000].Seq) + `}`, want(all[2000].Seq, 0)},
				{`{"fromSeq":1}`, want(1, 0)},
				{`{"fromSeq":0}`, nil}, // live only: no store read, no ring replay
			} {
				cn := dial(t, p, c.req)
				for i, w := range c.lines {
					cn.c.SetReadDeadline(time.Now().Add(30 * time.Second))
					if !cn.sc.Scan() {
						t.Fatalf("%s: line %d: %v", c.req, i, cn.sc.Err())
					}
					if !bytes.Equal(cn.sc.Bytes(), w) {
						t.Fatalf("%s: line %d of %d:\n got %.300s\nwant %.300s", c.req, i, len(c.lines), cn.sc.Bytes(), w)
					}
				}
				cn.send(`{"kind":"clock","c":1}`)
				if m := cn.read(); m.Kind != "ping" {
					t.Fatalf("%s: after %d lines got %+v, want nothing more", c.req, len(c.lines), m)
				}
				cn.c.Close()
				t.Logf("%s: %d lines identical", c.req, len(c.lines))
			}
		})
	}
}

func jsonNum(n uint64) string { b, _ := json.Marshal(n); return string(b) }
