package main

import (
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const rollB = int64(60 * 1000) // a step boundary

// rollBuckets is n one-minute buckets ending at rollB.
func rollBuckets(n int) []serverBucket {
	var bs []serverBucket
	for k := range n {
		bs = append(bs, serverBucket{T: rollB - int64(n-k)*60, Step: 60, Series: map[string]serverAgg{
			"host.cpu.user": {Min: 1, Max: 1, Sum: 60, Count: 60}}})
	}
	return bs
}

// cpuFrames are n frames from t0 whose host.cpu.user is the frame's index.
func cpuFrames(t0 int64, n int) []serverFrame {
	fs := make([]serverFrame, n)
	for i := range fs {
		fs[i] = serverFrame{T: t0 + int64(i)}
		fs[i].Host.CPU.User = float64(i)
	}
	return fs
}

func TestRollAggregates(t *testing.T) {
	d := buildData(ServerView{Buckets: rollBuckets(10), Frames: cpuFrames(rollB, 150)}, false)
	if len(d.Ts) != 10+3 || !d.Rolled {
		t.Fatalf("points %d, rolled %v", len(d.Ts), d.Rolled)
	}
	c := d.Series["host.cpu.user"]
	lo, hi := c.bounds()
	for k, w := range []struct{ n, from, to float64 }{{60, 0, 59}, {60, 60, 119}, {30, 120, 149}} {
		i := 10 + k
		if d.N[i] != w.n || d.Step[i] != int64(w.n) || d.Ts[i] != rollB+int64(w.from) {
			t.Fatalf("point %d: ts %d N %v step %d", i, d.Ts[i], d.N[i], d.Step[i])
		}
		if want := (w.from + w.to) / 2; math.Abs(c.Mean[i]-want) > 1e-9 || lo[i] != w.from || hi[i] != w.to {
			t.Fatalf("point %d: mean %v min %v max %v, want %v %v %v", i, c.Mean[i], lo[i], hi[i], want, w.from, w.to)
		}
	}
}

func procFrames(t0 int64, n int) []serverFrame {
	fs := make([]serverFrame, n)
	for i := range fs {
		fs[i] = rowFrame(t0+int64(i), serverProc{PID: 1, Comm: "a", Group: "g", CPU: 10 + float64(i%7), RSS: 100},
			serverProc{PID: 2, Comm: "b", Group: "g", CPU: 5, RSS: 50})
		fs[i].Win.Net = []serverNetProg{{Name: "x", Up: float64(i % 5), Down: 1}}
	}
	return fs
}

func TestRollKeepsRangeQuery(t *testing.T) {
	fs := procFrames(rollB, 150)
	rolled := buildData(ServerView{Buckets: rollBuckets(10), Frames: fs}, false)
	plain := buildData(ServerView{Frames: fs}, false)
	if !rolled.Rolled || plain.Rolled {
		t.Fatalf("rolled %v, plain %v", rolled.Rolled, plain.Rolled)
	}
	a, sa, fa := rangeQuery(rolled, rollB, rollB+120)
	b, sb, fb := rangeQuery(plain, rollB, rollB+120)
	if sa != sb || fa != fb || sa != 120 || len(a) != len(b) || len(a) == 0 {
		t.Fatalf("scanned %v/%v frames %v/%v contributors %d/%d", sa, sb, fa, fb, len(a), len(b))
	}
	for i := range a {
		if a[i].Resource != b[i].Resource || a[i].Name != b[i].Name || math.Abs(a[i].Value-b[i].Value) > 1e-9 {
			t.Fatalf("contributor %d: %+v vs %+v", i, a[i], b[i])
		}
	}
}

// Series A (a Windows disk reading) is in frames 0-29 of a step, B (connectivity) from frame 40.
func TestRollSeriesComesAndGoes(t *testing.T) {
	bs := rollBuckets(2)
	for i := range bs {
		bs[i].Series["win.hard_faults"] = serverAgg{Min: 1, Max: 1, Sum: 60, Count: 60}
	}
	fs := make([]serverFrame, 60)
	for i := range fs {
		fs[i] = rowFrame(rollB + int64(i))
		if i < 30 {
			fs[i].Win.SatState, fs[i].Win.HardFaults = "ok", float64(i)
		}
		if i >= 40 {
			c := uint32(0x40 * (i % 2))
			fs[i].Win.Connectivity = &c
		}
	}
	d := buildData(ServerView{Buckets: bs, Frames: fs}, false)
	a, b := d.Series["win.hard_faults"], d.Series["win.net.internet"]
	if len(d.Ts) != 3 || len(a.Mean) != 3 || len(b.Mean) != 3 {
		t.Fatalf("points %d, columns %d %d", len(d.Ts), len(a.Mean), len(b.Mean))
	}
	if math.Abs(a.Mean[2]-14.5) > 1e-9 {
		t.Fatalf("A mean %v, want the mean of frames 0-29", a.Mean[2])
	}
	lo, hi := a.bounds()
	if lo[0] != 1 || hi[0] != 1 || lo[1] != 1 || hi[1] != 1 || lo[2] != 0 || hi[2] != 29 {
		t.Fatalf("A bounds %v..%v", lo, hi)
	}
	if !math.IsNaN(b.Mean[0]) || !math.IsNaN(b.Mean[1]) || math.Abs(b.Mean[2]-0.5) > 1e-9 {
		t.Fatalf("B %v", b.Mean)
	}
	if blo, bhi := b.bounds(); !math.IsNaN(blo[0]) || !math.IsNaN(bhi[1]) || blo[2] != 0 || bhi[2] != 1 {
		t.Fatalf("B bounds %v..%v", blo, bhi)
	}
}

func TestRollNowIsNewestFrame(t *testing.T) {
	fs := cpuFrames(rollB, 90)
	for i := range 89 {
		fs[i].Win = &serverWin{SatState: "ok", HardFaults: 7}
	}
	d := buildData(ServerView{Buckets: rollBuckets(3), Frames: fs}, false)
	if v, ok := d.newest("host.cpu.user"); !ok || v != 89 {
		t.Fatalf("newest cpu = %v %v, want 89", v, ok)
	}
	if v, ok := d.newest("win.hard_faults"); ok {
		t.Fatalf("a series missing from the newest frame gave %v", v)
	}
	p := buildData(ServerView{Frames: cpuFrames(rollB, 5)}, false)
	if v, ok := p.newest("host.cpu.user"); p.Now != nil || !ok || v != 4 {
		t.Fatalf("without buckets: Now %v, newest %v %v", p.Now, v, ok)
	}
}

func TestNoRollWithoutBuckets(t *testing.T) {
	d := buildData(ServerView{Frames: cpuFrames(rollB, 200)}, false)
	if len(d.Ts) != 200 || d.Rolled || d.Now != nil {
		t.Fatalf("points %d, rolled %v, now %v", len(d.Ts), d.Rolled, d.Now)
	}
	for _, s := range d.Step {
		if s != 1 {
			t.Fatalf("step %d", s)
		}
	}
}

// A 6 h tab whose open point holds 5 frames after a step of 60 with high faults: the rolled data sees only 5 seconds, the
// recent data judges the newest 60 s like 60-min data does.
func TestRollRecentForMemStatus(t *testing.T) {
	const gib = 1 << 30
	frame := func(ts int64, faults, avail float64) serverFrame {
		f := rowFrame(ts)
		f.Win.SatState, f.Win.HardFaults, f.Win.CommitLimit, f.Win.CommitUsed = "ok", faults, 100*gib, 50*gib
		f.Host.Mem.Available, f.Host.Mem.Used = uint64(avail*gib), uint64((100-avail)*gib)
		return f
	}
	var fs []serverFrame
	for i := range 65 {
		if i < 60 {
			fs = append(fs, frame(rollB+int64(i), 500, 5))
		} else {
			fs = append(fs, frame(rollB+int64(i), 0, 50))
		}
	}
	v := ServerView{Buckets: rollBuckets(5), Frames: fs, FrameCount: 65}
	s := &srvTab{data: buildData(v, false), shown: v}
	if !s.data.Rolled {
		t.Fatal("not rolled")
	}
	if lv, _ := memStatus(s.data); lv != memOK {
		t.Fatalf("rolled data judges the newest 5 s: level %d", lv)
	}
	want, _ := memStatus(buildData(ServerView{Frames: fs[5:]}, false))
	got, why := memStatus(s.recentData())
	if want != memWarn || got != want || why == "" {
		t.Fatalf("recent verdict %d %q, 60-min data %d", got, why, want)
	}
	if r := s.recentData(); r != s.recent || len(r.Ts) != 60 || r.Rolled || r.Series["host.cpu.user"] != nil {
		t.Fatalf("recent: %d points, rolled %v, cpu kept %v", len(r.Ts), r.Rolled, r.Series["host.cpu.user"] != nil)
	}
	s.dropData()
	if s.recent != nil {
		t.Fatal("dropData keeps the recent cache")
	}
}

// Rolled is set once a point is opened with buckets before it, not only at the first merge.
func TestRolledFromFirstFrame(t *testing.T) {
	d := buildData(ServerView{Buckets: rollBuckets(3), Frames: cpuFrames(rollB, 1)}, false)
	if !d.Rolled {
		t.Fatal("not rolled after the first frame")
	}
	if buildData(ServerView{Frames: cpuFrames(rollB, 1)}, false).Rolled {
		t.Fatal("a view without buckets is rolled")
	}
}

// lapRollView is a local client's n realistic frames (the shared ring frames, with their lapPre) after 4 one-minute buckets
// that end where the frames begin (1_800_000_000 is a multiple of 60).
func lapRollView(t *testing.T, n int) ServerView {
	t.Helper()
	c := newLocalClientAt("unused")
	fillRing(t, c, n, 20)
	v := c.Snapshot()
	t0 := v.Frames[0].T
	for k := range 4 {
		v.Buckets = append(v.Buckets, serverBucket{T: t0 - int64(4-k)*60, Step: 60, Series: map[string]serverAgg{
			"host.cpu.user": {Min: 1, Max: 3, Sum: 120, Count: 60}}})
	}
	v.BucketVer = 1
	return v
}

// cloneTop copies a Top table so the test can compare it after the builder ran.
func cloneTop(top map[string][]serverTopEntry) map[string][]serverTopEntry {
	out := map[string][]serverTopEntry{}
	for r, l := range top {
		out[r] = slices.Clone(l)
	}
	return out
}

// sortedTop is a copy of top with every list ordered by name (a rolled point's list order is not part of the contract).
func sortedTop(top map[string][]serverTopEntry) map[string][]serverTopEntry {
	out := cloneTop(top)
	for _, l := range out {
		slices.SortFunc(l, func(a, b serverTopEntry) int { return strings.Compare(a.Name, b.Name) })
	}
	return out
}

// Rolling merges a frame's Top into the point's own copy: the local ring's lapPre.top, shared with the client, never changes.
func TestRollNeverMutatesRingTop(t *testing.T) {
	v := lapRollView(t, 150)
	before := make([]map[string][]serverTopEntry, len(v.Frames))
	for i := range v.Frames {
		if v.Frames[i].pre == nil || len(v.Frames[i].pre.top) == 0 {
			t.Fatalf("fixture: frame %d has no pre.top", i)
		}
		before[i] = cloneTop(v.Frames[i].pre.top)
	}
	a, b := buildData(v, false), buildData(v, false)
	if !a.Rolled || a.N[len(a.N)-1] < 2 {
		t.Fatalf("fixture: rolled %v, N %v", a.Rolled, a.N)
	}
	for i := range v.Frames {
		if !reflect.DeepEqual(before[i], v.Frames[i].pre.top) {
			t.Fatalf("frame %d: pre.top changed by a build", i)
		}
	}
	for i := range a.Top {
		if !reflect.DeepEqual(sortedTop(a.Top[i]), sortedTop(b.Top[i])) {
			t.Fatalf("point %d: the two builds' Top differ", i)
		}
	}
}

// Feeding rolled frames in batches through update gives the data a full build of the final view gives.
func TestRollIncrementalEqualsFull(t *testing.T) {
	v := lapRollView(t, 200)
	frames := v.Frames
	for _, procs := range []bool{false, true} {
		var b *dataBuilder
		for _, end := range []int{40, 61, 62, 139, 200} { // inside a minute, on its first frame, across a boundary
			v.Frames = frames[:end]
			b = b.update(v, procs)
			b.finish()
		}
		got, want := b.d, buildData(v, procs)
		if !reflect.DeepEqual(got.Ts, want.Ts) || !reflect.DeepEqual(got.Step, want.Step) || !reflect.DeepEqual(got.N, want.N) ||
			!reflect.DeepEqual(got.Scanned, want.Scanned) || !got.Rolled || len(got.Ts) != 4+4 {
			t.Fatalf("procs=%v: axis %v/%v step %v/%v N %v/%v scanned %v/%v rolled %v", procs, got.Ts, want.Ts, got.Step, want.Step, got.N, want.N, got.Scanned, want.Scanned, got.Rolled)
		}
		same := func(x, y []float64) bool {
			return slices.EqualFunc(x, y, func(p, q float64) bool { return p == q || math.IsNaN(p) && math.IsNaN(q) })
		}
		if !slices.Equal(slices.Sorted(maps.Keys(got.Series)), slices.Sorted(maps.Keys(want.Series))) {
			t.Fatalf("procs=%v: the series sets differ", procs)
		}
		for n, c := range got.Series {
			w := want.Series[n]
			if !same(c.Mean, w.Mean) || !same(c.Min, w.Min) || !same(c.Max, w.Max) {
				t.Fatalf("procs=%v: series %s differs", procs, n)
			}
		}
		for i := range got.Top {
			if !reflect.DeepEqual(sortedTop(got.Top[i]), sortedTop(want.Top[i])) {
				t.Fatalf("procs=%v: point %d: Top differs", procs, i)
			}
		}
	}
}
