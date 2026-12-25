package store

import (
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"daybook/sample"
)

// recoverFrames: realistic frames from base, with a kernel thread whose comm holds a '/', a session
// that starts mid-way and an event every 7 minutes.
func recoverFrames(n int) []sample.Frame {
	rng := rand.New(rand.NewPCG(3, 4))
	messy := func(k int) float64 { return float64(rng.IntN(k)) / 100 / 1.0003 * 100 }
	out := make([]sample.Frame, n)
	for i := range out {
		t := base + int64(i)
		f := realistic(uint64(i+1), t, rng, messy, i%2 == 0)
		f.Procs = append(f.Procs, sample.Proc{PID: 7, Comm: "kworker/0:1", Group: "kernel", CPU: messy(30)})
		if i >= 1500 {
			f.Media = append(f.Media, sample.Session{App: "jellyfin", User: "carol", Title: "Late Show", Start: base + 1500})
		}
		if i%420 == 0 {
			f.Events = []sample.Event{{T: t, Kind: "note", Text: "tick " + time.Unix(t, 0).UTC().Format(time.TimeOnly)}}
		}
		out[i] = f
	}
	return out
}

func openBuckets(s *Store) [2]*Bucket {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out [2]*Bucket
	for i, a := range s.accs {
		if a != nil {
			b := a.bucket()
			out[i] = &b
		}
	}
	return out
}

// sameBucket: Min, Max, Count and membership exact; sums may differ in the last bits because the
// recovered hour adds per-minute sums instead of per-frame values.
func sameBucket(t *testing.T, name string, got, want *Bucket) {
	t.Helper()
	if got == nil || want == nil {
		t.Fatalf("%s: got %v, want %v", name, got != nil, want != nil)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1e-9*max(1, math.Abs(b)) }
	if got.T != want.T || got.Step != want.Step || len(got.Series) != len(want.Series) {
		t.Fatalf("%s: T/Step/len %d/%d/%d, want %d/%d/%d", name, got.T, got.Step, len(got.Series), want.T, want.Step, len(want.Series))
	}
	for k, w := range want.Series {
		g, ok := got.Series[k]
		if !ok || g.Min != w.Min || g.Max != w.Max || g.Count != w.Count || !near(g.Sum, w.Sum) {
			t.Errorf("%s: series %s = %+v, want %+v", name, k, g, w)
		}
	}
	if len(got.Top) != len(want.Top) {
		t.Errorf("%s: top resources %d, want %d", name, len(got.Top), len(want.Top))
	}
	for res, w := range want.Top {
		g := got.Top[res]
		if len(g) != len(w) {
			t.Errorf("%s: top %s has %d, want %d", name, res, len(g), len(w))
			continue
		}
		for i := range w {
			if g[i].Name != w[i].Name || g[i].Group != w[i].Group || !near(g[i].Sum, w[i].Sum) {
				t.Errorf("%s: top %s[%d] = %+v, want %+v", name, res, i, g[i], w[i])
			}
		}
	}
	if !reflect.DeepEqual(got.Sessions, want.Sessions) || !reflect.DeepEqual(got.Events, want.Events) {
		t.Errorf("%s: sessions %+v events %+v, want %+v %+v", name, got.Sessions, got.Events, want.Sessions, want.Events)
	}
}

// TestRecoveredBucketsMatchUnstopped: a store closed and reopened after 90.5 minutes has the same
// open minute and hour buckets as one that never stopped.
func TestRecoveredBucketsMatchUnstopped(t *testing.T) {
	fs := recoverFrames(90*60 + 30)
	live := open(t, t.TempDir(), plenty)
	defer live.Close()
	feed(t, live, fs...)
	want := openBuckets(live)

	dir := t.TempDir()
	s := open(t, dir, plenty)
	feed(t, s, fs...)
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	got := openBuckets(s)
	sameBucket(t, "minute", got[0], want[0])
	sameBucket(t, "hour", got[1], want[1])
	if want[1].Top["cpu"][0].Name == "" || len(want[1].Sessions) != 3 || len(want[1].Events) == 0 {
		t.Fatalf("fixture too thin: %+v %+v", want[1].Sessions, want[1].Events)
	}
	if s.LastSeq() != uint64(len(fs)) {
		t.Errorf("LastSeq %d, want %d", s.LastSeq(), len(fs))
	}
}

// TestOpenDecodesOnlyOpenMinute: recovery reads the closed minutes from tier 1, so at most one
// minute of frames is decoded however far into the hour the store stopped.
func TestOpenDecodesOnlyOpenMinute(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	feed(t, s, recoverFrames(59*60)...)
	s.Close()
	framesRead.Store(0)
	start := time.Now()
	s = open(t, dir, plenty)
	took := time.Since(start)
	defer s.Close()
	n := framesRead.Load()
	t.Logf("Open: %v, %d tier-0 frames decoded", took, n)
	if n > 60 {
		t.Errorf("decoded %d tier-0 frames, want at most 60", n)
	}
	if b := openBuckets(s)[1]; b == nil || b.Series["host.cpu.user"].Count != 59*60 {
		t.Errorf("hour bucket not fully recovered: %+v", b)
	}
}

// gpuFrames: 1 Hz Windows frames with three processes: a.exe on both adapters, b.exe with I/O only, c.exe holding
// NVIDIA memory without load.
func gpuFrames(n int) []sample.Frame {
	out := make([]sample.Frame, n)
	for i := range out {
		u := float64(i % 7)
		out[i] = sample.Frame{Seq: uint64(i + 1), T: base + int64(i), Win: &sample.Win{SatState: "ok"},
			Procs: []sample.Proc{
				{PID: 1, Comm: "a.exe", Group: "app1", CPU: 1, RSS: 1 << 20, IO: 100 + u, GPU: u,
					GPUs: []sample.ProcGPU{{Key: "intel", Util: u, Mem: 2 << 20}, {Key: "nvidia", Util: u / 2, Mem: 3 << 20}}},
				{PID: 2, Comm: "b.exe", Group: "app2", CPU: 2, RSS: 2 << 20, IO: 50},
				{PID: 3, Comm: "c.exe", Group: "app2", CPU: 0.5, RSS: 1 << 20, GPUs: []sample.ProcGPU{{Key: "nvidia", Mem: 8 << 20}}},
			}}
	}
	return out
}

// TestTopIncludesIOAndGPUAtAllTiers: a closed minute, a closed hour and an open hour rebuilt on Open (merge)
// all rank io, gpu and gpumem; gpumem sums the adapters and leaves out names without GPU memory.
func TestTopIncludesIOAndGPUAtAllTiers(t *testing.T) {
	fs := gpuFrames(90*60 + 30)
	live := open(t, t.TempDir(), plenty)
	defer live.Close()
	feed(t, live, fs...)
	want := openBuckets(live)
	dir := t.TempDir()
	s := open(t, dir, plenty)
	feed(t, s, fs...)
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	rebuilt := openBuckets(s)[1]
	sameBucket(t, "hour", rebuilt, want[1])

	names := func(l []TopEntry) []string {
		var out []string
		for _, e := range l {
			out = append(out, e.Name)
		}
		return out
	}
	minute, _ := s.Query(base, base, 60)
	hour, _ := s.Query(base, base, 3600)
	if len(minute) != 1 || len(hour) != 1 {
		t.Fatalf("minute %d, hour %d buckets", len(minute), len(hour))
	}
	for _, c := range []struct {
		tier string
		b    *Bucket
	}{{"t1", &minute[0]}, {"t2", &hour[0]}, {"rebuilt hour", rebuilt}} {
		top := c.b.Top
		if got := names(top["io"]); !slices.Equal(got, []string{"app1/a.exe", "app2/b.exe", "app2/c.exe"}) {
			t.Errorf("%s: io top %v", c.tier, got)
		}
		if got := names(top["gpu"]); len(got) != 3 || got[0] != "app1/a.exe" {
			t.Errorf("%s: gpu top %v", c.tier, got)
		}
		if got := names(top["gpumem"]); !slices.Equal(got, []string{"app2/c.exe", "app1/a.exe"}) {
			t.Errorf("%s: gpumem top %v", c.tier, got)
			continue
		}
		if n := float64(c.b.Series["proc.app2/b.exe.cpu"].Count); top["gpumem"][0].Sum != n*(8<<20) || top["gpumem"][1].Sum != n*(5<<20) {
			t.Errorf("%s: gpumem sums %+v over %v frames", c.tier, top["gpumem"], n)
		}
	}
}

// TestTopIOWriteSurvivesMerge: an hour rebuilt from minute buckets ranks io_write like the hour built from the frames,
// including a comm ("a.io") whose name ends like the "io" series suffix.
func TestTopIOWriteSurvivesMerge(t *testing.T) {
	fs := gpuFrames(90*60 + 30)
	for i := range fs {
		w := float64(1 + i%5)
		fs[i].Procs[0].Comm = "a.io"
		fs[i].Procs[0].IOWrite = 1000 * w
		fs[i].Procs[1].IOWrite = 10 * w
	}
	live := open(t, t.TempDir(), plenty)
	defer live.Close()
	feed(t, live, fs...)
	want := openBuckets(live)
	dir := t.TempDir()
	s := open(t, dir, plenty)
	feed(t, s, fs...)
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	rebuilt := openBuckets(s)[1]
	sameBucket(t, "hour", rebuilt, want[1])
	top := rebuilt.Top["io_write"]
	if len(top) != 3 || top[0].Name != "app1/a.io" || top[1].Name != "app2/b.exe" || top[0].Sum <= top[1].Sum || top[1].Sum == 0 || top[2].Sum != 0 {
		t.Fatalf("io_write top %+v", top)
	}
	if got := want[1].Top["io_write"]; !slices.Equal(got, top) {
		t.Errorf("rebuilt %+v, direct %+v", top, got)
	}
	if rebuilt.Series["proc.app1/a.io.io_write"].Count == 0 || rebuilt.Series["proc.app1/a.io.io"].Count == 0 {
		t.Errorf("series missing")
	}
}
