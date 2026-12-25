package stream

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"daybook/sample"
	"daybook/store"
)

// realFrame is a server-sized frame: 40 processes with command lines, 37 cgroups, 2 media sessions.
func realFrame(seq uint64, t int64, r *rand.Rand) sample.Frame {
	psi := func() sample.PSI {
		return sample.PSI{CPUSome: r.Float64() * 5, MemSome: r.Float64(), IOSome: r.Float64() * 9, CPUSomeUs: r.Float64() * 5e4}
	}
	f := sample.Frame{Seq: seq, T: t, Other: sample.ProcOther{CPU: r.Float64() * 5, RSS: uint64(r.IntN(1 << 30)), Count: 180}}
	f.Host = sample.Host{CPU: sample.CPUPct{User: 20 * r.Float64(), System: 5 * r.Float64(), IOWait: r.Float64(), Idle: 70},
		Mem: sample.Mem{Used: uint64(r.IntN(8 << 30)), Cache: 3 << 30, Available: 4 << 30}, PSI: psi(), RootFree: 40 << 30, RootTotal: 80 << 30, NCPU: 4}
	for i := range 37 {
		kind := "container"
		if i >= 25 {
			kind = "service"
		}
		f.Cgroups = append(f.Cgroups, sample.Cgroup{ID: fmt.Sprintf("docker-%064d.scope", i), Name: fmt.Sprintf("unit-%02d", i), Kind: kind,
			CPU: r.Float64() * 30, MemAnon: uint64(r.IntN(1 << 30)), MemFile: uint64(r.IntN(1 << 28)), IORead: r.Float64() * 1e6,
			IOWrite: r.Float64() * 1e6, PSI: psi(), ThrottledPct: r.Float64()})
	}
	for i := range 40 {
		f.Procs = append(f.Procs, sample.Proc{PID: 1000 + i, Start: uint64(5000 + i), Comm: fmt.Sprintf("proc-%02d", i),
			Cmdline: fmt.Sprintf("/usr/bin/proc-%02d --config /etc/proc-%02d/config.yaml --verbose --data /srv/data/%02d", i, i, i),
			Group:   fmt.Sprintf("unit-%02d", i%37), CPU: r.Float64() * 20, RSS: uint64(r.IntN(1 << 29))})
	}
	ms := 10 + r.Float64()*5
	f.Probes = sample.Probes{InternetMs: &ms, WatcherRx: r.Float64() * 1e6, MountState: "idle", MountFree: 1 << 40, MountTotal: 5 << 40}
	f.Media = []sample.Session{{App: "jellyfin", User: "user2", Title: "Some Show S01E01", Client: "Desktop Player", Method: "Transcode", Start: t - 600},
		{App: "jellyfin", User: "guest", Title: "Some Film (2019)", Client: "Android", Method: "DirectPlay", Start: t - 1200}}
	f.Self = sample.Self{CPU: 0.4, RSS: 30 << 20, TickMs: 3}
	return f
}

// TestBackfillMemoryBounded: a store with the last hour at 1 s and the 23 h before at one frame a minute, so a
// 24 h step-60 request returns ~1440 full buckets. Serving the 60 min step-1 view (frames) and the 24 h view (chunks)
// keeps every line to one frame or <= 100 buckets, and the live heap after GC under 150 MiB.
func TestBackfillMemoryBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a day of realistic history")
	}
	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := rand.New(rand.NewPCG(1, 2))
	now := time.Now().Unix()
	var seq uint64
	add := func(t0 int64) {
		seq++
		st.Append(realFrame(seq, t0, r))
		for deadline := time.Now().Add(60 * time.Second); seq%200 == 0 && st.LastSeq() < seq; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("store never caught up")
			}
		}
	}
	for ts := now - 86400 + 60; ts < now-3600; ts += 60 {
		add(ts)
	}
	for ts := now - 3600; ts <= now; ts++ {
		add(ts)
	}
	for deadline := time.Now().Add(30 * time.Second); st.LastSeq() < seq; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("store never caught up")
		}
	}
	if st.Dropped() != 0 {
		t.Fatalf("store dropped %d frames", st.Dropped())
	}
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
			if ms.HeapAlloc > peak.Load() {
				peak.Store(ms.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()

	// 60 min at step 1: frames, one per line, no backfill.
	c := dial(t, p, `{"fromSeq":0,"range":3600,"step":1}`)
	frames, maxFrame := 0, 0 // building took a while, so the hour now starts a little later than the data
	for last := uint64(0); last < seq; {
		c.c.SetReadDeadline(time.Now().Add(30 * time.Second))
		if !c.sc.Scan() {
			t.Fatalf("after %d frames: %v", frames, c.sc.Err())
		}
		var m Msg
		if err := json.Unmarshal(c.sc.Bytes(), &m); err != nil || m.Kind != "frame" {
			t.Fatalf("got %.200s, want frames only", c.sc.Bytes())
		}
		frames, maxFrame, last = frames+1, max(maxFrame, len(c.sc.Bytes())), m.Frame.Seq
	}
	if frames < 3500 {
		t.Fatalf("%d frames of the last hour", frames)
	}
	c.c.Close()
	peakFrames := peak.Swap(0)

	// 24 h at step 60: chunks of at most 100 buckets.
	c = dial(t, p, `{"fromSeq":0,"range":86400,"step":60}`)
	buckets, chunks, maxChunk, maxN := 0, 0, 0, 0
	for {
		c.c.SetReadDeadline(time.Now().Add(30 * time.Second))
		if !c.sc.Scan() {
			t.Fatal(c.sc.Err())
		}
		var m msgLine
		if err := json.Unmarshal(c.sc.Bytes(), &m); err != nil || m.Kind != "backfill" {
			t.Fatalf("got %.200s, want backfill", c.sc.Bytes())
		}
		buckets, chunks = buckets+len(m.Buckets), chunks+1
		maxChunk, maxN = max(maxChunk, len(c.sc.Bytes())), max(maxN, len(m.Buckets))
		if !m.More {
			break
		}
	}
	c.c.Close()
	close(stop)
	wg.Wait()

	t.Logf("live heap before serving %.1f MiB", float64(base.HeapAlloc)/(1<<20))
	t.Logf("60 min step 1: %d frames, largest line %d B, peak live heap %.1f MiB; 24 h step 60: %d buckets in %d chunks, largest %d B (%d buckets), peak live heap %.1f MiB",
		frames, maxFrame, float64(peakFrames)/(1<<20), buckets, chunks, maxChunk, maxN, float64(peak.Load())/(1<<20))
	if buckets < 1400 || maxN > chunkLen {
		t.Fatalf("%d buckets, largest chunk %d", buckets, maxN)
	}
	if p := max(peak.Load(), peakFrames); p > 150<<20 {
		t.Fatalf("peak live heap %d MiB, want < 150", p>>20)
	}
}

// localFrame is a Windows frame in full detail: 16 cores, both GPUs (NVIDIA polled), 40 processes (a third on both
// adapters, names rotating every 10 minutes like a real top 40), 60 groups of the Windows kinds, 20 network programs.
func localFrame(seq uint64, t int64, r *rand.Rand) sample.Frame {
	f := sample.Frame{Seq: seq, T: t, Other: sample.ProcOther{CPU: r.Float64() * 50, RSS: 3 << 30, Count: 530}}
	f.Host = sample.Host{CPU: sample.CPUPct{User: 20 * r.Float64(), System: 5 * r.Float64(), Idle: 75},
		Mem: sample.Mem{Used: uint64(r.IntN(20 << 30)), Cache: 6 << 30, Available: 11 << 30}, RootFree: 300 << 30, RootTotal: 900 << 30, NCPU: 16}
	kinds := []string{"winsvc", "task", "app", "unattributed"}
	for i := range 60 {
		f.Cgroups = append(f.Cgroups, sample.Cgroup{ID: fmt.Sprintf("%s/group-%02d", kinds[i%4], i), Name: fmt.Sprintf("group-%02d", i), Kind: kinds[i%4],
			CPU: r.Float64() * 30, MemAnon: uint64(r.IntN(1 << 30)), IORead: r.Float64() * 1e6, IOWrite: r.Float64() * 1e6})
	}
	for i := range 40 {
		n := (i + int(t/600)) % 50
		p := sample.Proc{PID: 1000 + 4*n, Start: uint64(133_700_000_000_000_000 + n), Comm: fmt.Sprintf("proc-%02d.exe", n), User: "user1",
			Cmdline: fmt.Sprintf(`"C:\Program Files\Vendor%02d\proc-%02d.exe" --profile default --log-level info`, n, n),
			Group:   fmt.Sprintf("group-%02d", n), CPU: r.Float64() * 20, RSS: uint64(r.IntN(1 << 29)), IO: r.Float64() * 1e5}
		if i%3 == 0 {
			p.GPUs = []sample.ProcGPU{{Key: "intel", Util: r.Float64() * 10, Kind: "3d", Mem: uint64(r.IntN(1 << 26))},
				{Key: "nvidia", Util: r.Float64() * 30, Kind: "3d", Mem: uint64(r.IntN(1 << 30))}}
			p.GPU = max(p.GPUs[0].Util, p.GPUs[1].Util)
		}
		f.Procs = append(f.Procs, p)
	}
	f.Self = sample.Self{CPU: 0.4, RSS: 40 << 20, TickMs: 3, ProcScanSec: 2}
	pv := func(k float64) *float64 { v := r.Float64() * k; return &v }
	ps := 0
	w := &sample.Win{DiskReadMs: r.Float64() * 5, DiskWriteMs: r.Float64() * 5, DiskQueue: r.Float64(), HardFaults: r.Float64() * 20,
		CommitUsed: uint64(r.IntN(30 << 30)), CommitLimit: 40 << 30, RunQueue: float64(r.IntN(4)), CPUPerfPct: 90 + r.Float64()*40,
		CPUMHz: 2000 + r.Float64()*1000, DPCPct: r.Float64(), InterruptPct: r.Float64(), CtxSwitches: pv(3e4), SatState: "ok", OnAC: true,
		GPUState: "ok", NetAt: t - 1}
	for range 16 {
		w.Cores = append(w.Cores, sample.Core{Util: r.Float64() * 40, PerfPct: 90 + r.Float64()*40})
	}
	eng := func(types ...string) map[string]float64 {
		m := map[string]float64{}
		for _, ty := range types {
			m[ty] = r.Float64() * 30
		}
		return m
	}
	w.GPU = []sample.GPU{
		{Key: "intel", Name: "Intel(R) UHD Graphics", LUID: "0x00000000_0x0000d1a2", Util: r.Float64() * 30,
			Engines: eng("3d", "copy", "videodecode", "videoprocessing", "legacyoverlay"), SharedUsed: uint64(r.IntN(1 << 30))},
		{Key: "nvidia", Name: "NVIDIA Example GPU", LUID: "0x00000000_0x0000e3f4", Util: r.Float64() * 100,
			Engines:       eng("3d", "copy", "videodecode", "videoencode", "ofa_0", "security", "vr", "legacyoverlay"),
			DedicatedUsed: uint64(r.IntN(8 << 30)), SharedUsed: uint64(r.IntN(1 << 28)), TempC: pv(80), PowerW: pv(130), PowerLimitW: pv(100),
			ClockMHz: pv(1800), MemClockMHz: pv(5000), VideoClockMHz: pv(1500), MaxClockMHz: pv(1500), MemCtlPct: pv(100), EncPct: pv(10),
			DecPct: pv(10), PState: &ps, Throttle: uint64(r.IntN(512)), MemTotal: 8 << 30},
	}
	for i := range 20 {
		w.Net = append(w.Net, sample.NetProg{Name: fmt.Sprintf(`c:\program files\vendor%02d\net-%02d.exe`, i, i), Up: r.Float64() * 1e5, Down: r.Float64() * 1e6})
	}
	f.Win = w
	return f
}

// localStore fills a store in dir with Windows frames: one every gap seconds from end-span to end-3600, then the
// last hour at 1 s, ending at end. It waits for the writer and returns the store and the last Seq.
func localStore(t *testing.T, dir string, end, span, gap int64) (*store.Store, uint64) {
	t.Helper()
	st, err := store.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(7, 8))
	var seq uint64
	add := func(t0 int64) {
		seq++
		st.Append(localFrame(seq, t0, r))
		for deadline := time.Now().Add(60 * time.Second); seq%200 == 0 && st.LastSeq() < seq; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("store never caught up")
			}
		}
	}
	for ts := end - span + gap; ts < end-3599; ts += gap {
		add(ts)
	}
	for ts := end - 3599; ts <= end; ts++ {
		add(ts)
	}
	for deadline := time.Now().Add(60 * time.Second); st.LastSeq() < seq; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("store never caught up")
		}
	}
	if st.Dropped() != 0 {
		t.Fatalf("store dropped %d frames", st.Dropped())
	}
	return st, seq
}

// readBackfill reads backfill lines to the last and returns buckets, lines and the longest line. It counts buckets by
// their "step" key instead of decoding, so a CPU measurement holds the server's work only.
func readBackfill(t *testing.T, c *conn) (buckets, lines, longest int) {
	t.Helper()
	for {
		c.c.SetReadDeadline(time.Now().Add(60 * time.Second))
		if !c.sc.Scan() {
			t.Fatal(c.sc.Err())
		}
		b := c.sc.Bytes()
		if !bytes.HasPrefix(b, []byte(`{"kind":"backfill","buckets":[`)) {
			t.Fatalf("got %.200s, want backfill", b)
		}
		buckets, lines, longest = buckets+bytes.Count(b, []byte(`"step":`)), lines+1, max(longest, len(b))
		if bytes.HasSuffix(b, []byte(`"more":false}`)) {
			return
		}
	}
}

// TestLocalBackfillChunked: a 24 h step-60 backfill of full-detail Windows history (40 processes, 60 groups, 2 GPUs,
// 20 network programs) keeps every line <= 4 MiB and the live heap <= 100 MiB.
func TestLocalBackfillChunked(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a day of local history")
	}
	st, _ := localStore(t, t.TempDir(), time.Now().Unix(), 86400, 60)
	defer st.Close()
	_, p := start(t, st)
	runtime.GC()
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
	c := dial(t, p, `{"fromSeq":0,"range":86400,"step":60}`)
	buckets, lines, longest := readBackfill(t, c)
	c.c.Close()
	close(stop)
	wg.Wait()
	t.Logf("24 h step 60: %d buckets in %d lines, longest %d B (%.2f MiB); peak live heap %.1f MiB",
		buckets, lines, longest, float64(longest)/(1<<20), float64(peak.Load())/(1<<20))
	if buckets < 1400 {
		t.Errorf("%d buckets, want ~1440", buckets)
	}
	if longest > 4<<20 {
		t.Errorf("longest line %d B, want <= 4 MiB", longest)
	}
	if pk := peak.Load(); pk > 100<<20 {
		t.Errorf("peak live heap %d MiB, want <= 100", pk>>20)
	}
}
