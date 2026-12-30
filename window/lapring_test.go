package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"math/bits"
	"os"
	"reflect"
	"runtime"
	"testing"
)

// realLapFrame is a local frame at the sizes daybook really sends: 100 processes (a fifth on the
// NVIDIA GPU, some on Intel), groups cgroups, 16 cores, 3 adapters with 8 engine types each, 21 network programs. Five
// process slots drift every 150 s, so names come and go over an hour as they do on a desktop.
func realLapFrame(i, groups int) serverFrame {
	ms := func(x float64) *float64 { return &x }
	st, ctx := 2, 2e4
	f := serverFrame{Seq: uint64(i + 1), T: 1_800_000_000 + int64(i), Self: serverSelf{CPU: 0.4, RSS: 60 << 20, TickMs: 9, Limits: "limits: ok (cpu 5 %, memory 200 MiB)"}}
	f.Host.NCPU = 16
	f.Host.CPU.User, f.Host.CPU.System, f.Host.CPU.Idle = 10+float64(i%7), 3, 85
	f.Host.Mem.Used, f.Host.Mem.Available = 20<<30, 12<<30
	for c := range groups {
		f.Cgroups = append(f.Cgroups, serverCgroup{Kind: []string{"app", "winsvc", "task"}[c%3], Name: fmt.Sprintf("group name %02d", c),
			CPU: float64(c%9) + float64(i%3)/10, MemAnon: uint64(c+1) << 24, IORead: float64(1000 * c), IOWrite: float64(i % 50)})
	}
	w := &serverWin{SatState: "ok", GPUState: "ok", OnAC: true, CtxSwitches: &ctx, DiskReadMs: 0.4, DiskWriteMs: 1.2, DiskQueue: 0.01,
		HardFaults: 12, CommitUsed: 24 << 30, CommitLimit: 40 << 30, RunQueue: 1, CPUPerfPct: 140, CPUMHz: 3200, DPCPct: 0.2, InterruptPct: 0.1, NetAt: f.T}
	for k := range 16 {
		w.Cores = append(w.Cores, serverCore{Util: float64((k*7 + i) % 100), PerfPct: 120 + float64(k)})
	}
	for a, k := range []string{"nvidia", "intel", "gpu-86cc"} {
		g := serverGPU{Key: k, Name: "Some GPU Name Here", LUID: fmt.Sprintf("0x00000000_0x0000d1f%d", a), Util: float64(10 * a), Engines: map[string]float64{},
			DedicatedUsed: 1 << 30, SharedUsed: 300 << 20}
		for e, n := range []string{"3d", "copy", "videodecode", "videoencode", "ofa_0", "security", "vr", "legacyoverlay"} {
			g.Engines[n] = float64(e) + float64(i%5)
		}
		if k == "nvidia" {
			g.TempC, g.PowerW, g.PowerLimitW, g.ClockMHz, g.MemClockMHz = ms(50), ms(30), ms(100), ms(1200), ms(5000)
			g.VideoClockMHz, g.MaxClockMHz, g.MemCtlPct, g.EncPct, g.DecPct, g.PState, g.Throttle, g.MemTotal = ms(1100), ms(1500), ms(10), ms(0), ms(2), &st, 4, 8<<30
		}
		w.GPU = append(w.GPU, g)
	}
	for p := range 21 {
		w.Net = append(w.Net, serverNetProg{Name: fmt.Sprintf("program%02d.exe", p), Up: float64(1000 * p), Down: float64(2000*p + i%9)})
	}
	f.Win = w
	for p := range 100 {
		n := p
		if p < 5 {
			n = 100 + (p+i/150*5)%200
		}
		pr := serverProc{PID: 1000 + n, Comm: fmt.Sprintf("process%03d.exe", n), Group: fmt.Sprintf("group name %02d", n%groups),
			CPU: float64(p%13) / 3, RSS: uint64(n+1) << 21, IO: float64(100 * p), User: `HOST1\user1`}
		if p%5 == 0 {
			pr.GPU, pr.GPUs = 3, []serverProcGPU{{Key: "nvidia", Util: 3, Kind: "3d", Mem: 123456789}}
		}
		if p%7 == 0 {
			pr.GPUs = append(pr.GPUs, serverProcGPU{Key: "intel", Util: 1, Kind: "videodecode", Mem: 1 << 20})
		}
		f.Procs = append(f.Procs, pr)
	}
	f.Other = serverProcOther{CPU: 2, RSS: 1 << 30, Count: 180}
	if i%600 == 0 {
		f.Events = []serverEvent{{T: f.T, Kind: "task-start", Text: "Sample Bot"}}
	}
	return f
}

// fillRing feeds n realistic frames to c through handle, as the socket reader does.
func fillRing(t testing.TB, c *ServerClient, n, groups int) int {
	size := 0
	for i := range n {
		b, err := json.Marshal(serverMsg{Kind: "frame", Frame: new(realLapFrame(i, groups))})
		if err != nil {
			t.Fatal(err)
		}
		size = len(b)
		if !c.handle(b, 0) {
			t.Fatal("frame refused")
		}
	}
	return size
}

// ringHeap is the live heap an hour of realistic frames holds in c (MiB).
func ringHeap(t testing.TB, c *ServerClient, groups int) (mib float64, frameJSON int) {
	runtime.GC()
	var a, z runtime.MemStats
	runtime.ReadMemStats(&a)
	frameJSON = fillRing(t, c, serverRingMax, groups)
	runtime.GC()
	runtime.ReadMemStats(&z)
	runtime.KeepAlive(c)
	return float64(int64(z.HeapAlloc)-int64(a.HeapAlloc)) / (1 << 20), frameJSON
}

// The local client's hour of realistic frames stays within 72 MiB of live heap. The budget was raised
// from 60: 51.05 MiB measured before plus about 13.7 MiB for the fixture's 100 lapRows a frame (100 x 40 B x 3600).
// Then from 70: one unlisted-CPU value a program group (60 x 8 B x 3600 = 1.65 MiB).
func TestLocalRingHeapBudget(t *testing.T) {
	for _, groups := range []int{60, 80} {
		got, size := ringHeap(t, newLocalClientAt("unused"), groups)
		t.Logf("%d groups: frame JSON %d B; %d local frames hold %.1f MiB", groups, size, serverRingMax, got)
		if groups == 60 && got > 72 {
			t.Errorf("local ring %.1f MiB, budget 72 MiB", got)
		}
	}
}

// BenchmarkLocalRing reports the live heap of the local ring (3600 realistic frames, 60 groups); the remote client,
// which keeps whole frames, is the comparison.
func BenchmarkLocalRing(b *testing.B) {
	for b.Loop() {
		lap, _ := ringHeap(b, newLocalClientAt("unused"), 60)
		srv, _ := ringHeap(b, newServerClientWith(noLaunch, ""), 60)
		b.ReportMetric(lap, "MiB-local")
		b.ReportMetric(srv, "MiB-whole-frames")
	}
}

// sameData compares two serverData point for point (NaN equal to NaN).
func sameData(t *testing.T, what string, a, b *serverData) {
	t.Helper()
	if !reflect.DeepEqual(a.Ts, b.Ts) || !reflect.DeepEqual(a.Step, b.Step) || !reflect.DeepEqual(a.N, b.N) {
		t.Fatalf("%s: axis differs (%d vs %d points)", what, len(a.Ts), len(b.Ts))
	}
	if len(a.Series) != len(b.Series) {
		t.Fatalf("%s: %d series vs %d", what, len(a.Series), len(b.Series))
	}
	eq := func(x, y []float64) bool {
		if len(x) != len(y) {
			return false
		}
		for i := range x {
			if x[i] != y[i] && !(math.IsNaN(x[i]) && math.IsNaN(y[i])) {
				return false
			}
		}
		return true
	}
	for n, c := range a.Series {
		d := b.Series[n]
		if d == nil || !eq(c.Mean, d.Mean) || !eq(c.Min, d.Min) || !eq(c.Max, d.Max) {
			t.Fatalf("%s: series %s differs", what, n)
		}
	}
	if !reflect.DeepEqual(a.Top, b.Top) || !reflect.DeepEqual(a.Events, b.Events) || !reflect.DeepEqual(a.Sessions, b.Sessions) {
		t.Fatalf("%s: top, events or sessions differ", what)
	}
}

// The local ring loses nothing the tab shows. Built from the client's ring or from the whole frames, the data
// (series, top lists, events), the per-process GPU kinds, the NVIDIA memory total and the header are the same, for a
// full build (the hourly rebuild) and an incremental one, with and without the by-process toggle.
func TestLocalRingKeepsWhatTheTabShows(t *testing.T) {
	const n = 900
	c := newLocalClientAt("unused")
	fillRing(t, c, n, 60)
	got := c.Snapshot()
	want := got
	want.Frames, want.Names = nil, nil
	for i := range n {
		want.Frames = append(want.Frames, realLapFrame(i, 60))
	}
	gl, _ := readGolden(t, "series-golden-win.json") // the golden frame: per-process GPU kinds, gpu-<hex> adapters, a gap-free set
	gl.Frame.T, gl.Frame.Seq = want.Frames[n-1].T+1, uint64(n+1)
	b, _ := json.Marshal(serverMsg{Kind: "frame", Frame: &gl.Frame})
	c.handle(b, 0)
	want.Frames = append(want.Frames, gl.Frame)
	got = c.Snapshot()
	if got.Frames[0].Procs != nil || got.Frames[0].Cgroups != nil || got.Frames[0].pre == nil {
		t.Fatal("the local ring keeps whole frames")
	}
	for _, procs := range []bool{false, true} {
		sameData(t, fmt.Sprintf("full procs=%v", procs), buildData(want, procs), buildData(got, procs))
		part := got
		part.Frames = got.Frames[:300]
		bl := (*dataBuilder)(nil).update(part, procs)
		for k := 300; k < len(got.Frames); k += 97 {
			part.Frames = got.Frames[:min(k+97, len(got.Frames))]
			bl = bl.update(part, procs)
		}
		sameData(t, fmt.Sprintf("incremental procs=%v", procs), buildData(want, procs), bl.finish())
	}
	for _, key := range []string{"nvidia", "intel"} {
		for _, tf := range []int{len(got.Frames) - 1, 0} { // the golden frame, then the first realistic one
			kw, kg := frameKinds(&want.Frames[tf], key, nil), frameKinds(&got.Frames[tf], key, got.Names)
			if len(kw) == 0 && key == "nvidia" || !reflect.DeepEqual(kw, kg) {
				t.Fatalf("%s kinds at frame %d: %v vs %v", key, tf, kg, kw)
			}
		}
	}
	if a, b := gpuMemTotal(want, "nvidia"), gpuMemTotal(got, "nvidia"); a == 0 || a != b {
		t.Fatalf("memory total %d vs %d", b, a)
	}
	want.AgeSec = got.AgeSec // taken at the first snapshot
	got.Frames[len(got.Frames)-1].Win.GPUState, want.Frames[len(want.Frames)-1].Win.GPUState = "nvml: unavailable: x", "nvml: unavailable: x"
	if !reflect.DeepEqual(headerItems(tabLocal, want, "0.4 %", false), headerItems(tabLocal, got, "0.4 %", false)) || latestGPUState(got) == "" {
		t.Fatalf("header differs:\n%v\n%v", headerItems(tabLocal, want, "0.4 %", false), headerItems(tabLocal, got, "0.4 %", false))
	}
}

// BenchmarkLocalBuildDataRing is BenchmarkLocalBuildData on the production path: a full rebuild from this computer
// client's ring of 3600 realistic frames. Same budget: 250 ms per rebuild, 50 MB of serverData.
func BenchmarkLocalBuildDataRing(b *testing.B) {
	c := newLocalClientAt("unused")
	fillRing(b, c, serverRingMax, 60)
	v := c.Snapshot()
	var ms0, ms1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms0)
	d := buildData(v, false)
	runtime.GC()
	runtime.ReadMemStats(&ms1)
	runtime.KeepAlive(d)
	for b.Loop() {
		buildData(v, false)
	}
	b.ReportMetric(float64(ms1.HeapAlloc-ms0.HeapAlloc)/1e6, "MB-data")
	b.ReportMetric(float64(len(d.Series)), "series")
}

// The slim fixture pair (daybook/stream/testdata) must reduce to the same lapPre as the whole frame.
func TestLapCompactSlimEqualsFull(t *testing.T) {
	fh, err := os.Open("../daybook/stream/testdata/slim-pairs.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(nil, 16<<20)
	n := 0
	for sc.Scan() {
		var pair struct{ Full, Slim serverFrame }
		if err := json.Unmarshal(sc.Bytes(), &pair); err != nil {
			t.Fatal(err)
		}
		// The slim line is decoded as handle does: users resolved, held lists applied. The held lists are seeded from the
		// whole frame, as if an earlier send second had delivered them (slim sends adapters every 5 s, known every 60 s).
		resolveUsers(&pair.Slim)
		if fw, sw := pair.Full.Win, pair.Slim.Win; fw != nil && sw != nil {
			h := heldWin{adapters: fw.Adapters, known: fw.Known, zones: fw.Zones}
			h.apply(pair.Slim.T, sw)
		}
		ca, cb := newLapCompactor(), newLapCompactor()
		a, b := ca.compact(pair.Full), cb.compact(pair.Slim)
		if a.pre == nil || b.pre == nil {
			t.Fatal("no lapPre")
		}
		// ids follow map iteration order inside frameSeries, so two compactors number names differently: compare by name.
		if !reflect.DeepEqual(preNamed(ca, a.pre), preNamed(cb, b.pre)) || !reflect.DeepEqual(a.pre.top, b.pre.top) {
			t.Errorf("pair %d: slim reduces differently from full", n)
		}
		a.pre, b.pre = nil, nil
		if !reflect.DeepEqual(a, b) {
			t.Errorf("pair %d: header fields differ", n)
		}
		n++
	}
	if n == 0 {
		t.Fatal("empty fixture")
	}
}

// preNamed: the series (name -> value) and the GPU kinds (as names) of a reduced frame.
func preNamed(c *lapCompactor, p *lapPre) (out struct {
	vals  map[string]float64
	kinds map[[3]string]bool
}) {
	out.vals, out.kinds = map[string]float64{}, map[[3]string]bool{}
	k := 0
	for i, w := range p.set {
		for ; w != 0; w &= w - 1 {
			out.vals[c.names[i*64+bits.TrailingZeros64(w)]] = p.vals[k]
			k++
		}
	}
	for _, x := range p.kinds {
		out.kinds[[3]string{c.names[x[0]], c.names[x[1]], c.names[x[2]]}] = true
	}
	return
}
