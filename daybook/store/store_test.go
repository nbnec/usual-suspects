package store

import (
	"bytes"
	"compress/flate"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"daybook/sample"
)

// base is a minute- and hour-aligned UTC instant.
var base = time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC).Unix()

func plenty() uint64 { return 100 << 30 }

func open(t *testing.T, dir string, free func() uint64) *Store {
	t.Helper()
	s, err := Open(dir, free)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fr(seq uint64, t int64) sample.Frame {
	return sample.Frame{Seq: seq, T: t, Host: sample.Host{CPU: sample.CPUPct{User: float64(seq)}}}
}

func feed(t *testing.T, s *Store, fs ...sample.Frame) {
	t.Helper()
	for _, f := range fs {
		if err := s.Append(f); err != nil {
			t.Fatal(err)
		}
		s.sync() // never drop in tests that are not about dropping
	}
}

func run1Hz(seq0 uint64, t0 int64, n int) []sample.Frame {
	out := make([]sample.Frame, n)
	for i := range out {
		out[i] = fr(seq0+uint64(i), t0+int64(i))
	}
	return out
}

func seqs(fs []sample.Frame) []uint64 {
	out := make([]uint64, len(fs))
	for i, f := range fs {
		out[i] = f.Seq
	}
	return out
}

func TestRollupMinMaxSumCount(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	ms := 7.5
	a, b, c := fr(1, base), fr(2, base+1), fr(3, base+2)
	a.Host.CPU.User, b.Host.CPU.User, c.Host.CPU.User = 10, 30, 20
	b.Probes.InternetMs = &ms // nil latencies are skipped, not counted as 0
	a.Cgroups = []sample.Cgroup{{ID: "docker-1.scope", Name: "jellyfin", Kind: "container", CPU: 4}}
	b.Cgroups = []sample.Cgroup{{ID: "docker-2.scope", Name: "jellyfin", Kind: "container", CPU: 6}} // recreated container
	feed(t, s, a, b, c, fr(4, base+60))                                                              // the last frame closes the minute
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir, plenty)
	defer s.Close()
	bs, err := s.Query(base, base+59, 60)
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 1 || bs[0].T != base || bs[0].Step != 60 {
		t.Fatalf("buckets %+v", bs)
	}
	if g := bs[0].Series["host.cpu.user"]; g != (Agg{Min: 10, Max: 30, Sum: 60, Count: 3}) {
		t.Errorf("host.cpu.user %+v", g)
	}
	if g := bs[0].Series["probe.internet_ms"]; g != (Agg{Min: 7.5, Max: 7.5, Sum: 7.5, Count: 1}) {
		t.Errorf("probe.internet_ms %+v", g)
	}
	if g := bs[0].Series["cg.container/jellyfin.cpu"]; g.Count != 2 || g.Sum != 10 {
		t.Errorf("cgroup series keyed by name: %+v", g)
	}
}

func TestQueryPicksCoarsestTier(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close()
	var fs []sample.Frame
	for i := 0; i <= 2*3600/30; i++ { // every 30 s for two hours, plus one frame that closes hour 2
		fs = append(fs, fr(uint64(i+1), base+int64(i)*30))
	}
	feed(t, s, fs...)
	for _, c := range []struct {
		step, want, to int64
		n              int
	}{{0, 60, 3600, 61}, {1, 60, 3600, 61}, {59, 60, 3600, 61}, {60, 60, 7200, 121}, {600, 60, 7200, 121}, {3600, 3600, 7200, 3}, {86400, 3600, 7200, 3}} {
		bs, err := s.Query(base, base+c.to, c.step)
		if err != nil {
			t.Fatal(err)
		}
		if len(bs) != c.n {
			t.Errorf("step %d: %d buckets, want %d", c.step, len(bs), c.n)
			continue
		}
		for i, b := range bs {
			if b.Step != c.want || (i > 0 && b.T <= bs[i-1].T) {
				t.Errorf("step %d: bucket %d T=%d Step=%d", c.step, i, b.T, b.Step)
				break
			}
		}
	}
	bs, _ := s.Query(base, base+3599, 3600)
	if g := bs[0].Series["host.cpu.user"]; g.Count != 120 || g.Min != 1 || g.Max != 120 {
		t.Errorf("hour bucket %+v", g)
	}
}

func TestTopNPerBucket(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close()
	f := fr(1, base)
	for i := range 30 {
		f.Procs = append(f.Procs, sample.Proc{PID: 100 + i, Comm: fmt.Sprintf("p%02d", i), Group: "system", CPU: float64(i), RSS: uint64(1000-i) << 20})
	}
	f.Procs = append(f.Procs, sample.Proc{PID: 99, Comm: "p00", Group: "system", CPU: 100}) // same name: summed per frame
	feed(t, s, f, fr(2, base+60))
	bs, err := s.Query(base, base, 60)
	if err != nil || len(bs) != 1 {
		t.Fatalf("%v %+v", err, bs)
	}
	cpu, rss := bs[0].Top["cpu"], bs[0].Top["rss"]
	if len(cpu) != 20 || len(rss) != 20 {
		t.Fatalf("top sizes cpu=%d rss=%d", len(cpu), len(rss))
	}
	if cpu[0] != (TopEntry{Name: "system/p00", Group: "system", Sum: 100}) || cpu[1].Name != "system/p29" || cpu[19].Name != "system/p11" {
		t.Errorf("cpu top %+v", cpu)
	}
	if rss[0].Name != "system/p00" || rss[1].Name != "system/p01" {
		t.Errorf("rss top %+v", rss[:2])
	}
	if g := bs[0].Series["proc.system/p00.cpu"]; g.Count != 1 || g.Sum != 100 {
		t.Errorf("proc series %+v", g)
	}
}

func TestSinceResumesBySeq(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	feed(t, s, run1Hz(1, base, 150)...) // 2.5 minutes: the last 30 frames are still in memory
	got, err := s.Since(100, 3600)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 50 || got[0].Seq != 101 || got[49].Seq != 150 {
		t.Fatalf("live Since(100): %v", seqs(got))
	}
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	if got, _ = s.Since(100, 3600); len(got) != 50 || got[0].Seq != 101 {
		t.Fatalf("reopened Since(100): %v", seqs(got))
	}
}

func TestSinceSkipsChunksByHeader(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close()
	feed(t, s, run1Hz(1, base, 181)...) // three closed minutes on disk, one frame pending
	inflates.Store(0)
	got, err := s.Since(170, 3600)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 11 || got[0].Seq != 171 {
		t.Fatalf("Since(170): %v", seqs(got))
	}
	if n := inflates.Load(); n != 1 {
		t.Errorf("decompressed %d chunks, want 1", n)
	}
}

// TestCmdlineNotStored: tier 0 keeps no command line, in its records or anywhere else on disk (owner: no data without a
// reader; the stream strips them, and cmdline requests read the live process).
func TestCmdlineNotStored(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	const cmd = "/usr/bin/secret --token=abc"
	f := fr(1, base)
	f.Procs = []sample.Proc{{PID: 42, Start: 777, Comm: "secret", Cmdline: cmd, Group: "system", CPU: 1}}
	g := fr(2, base+1)
	g.Procs = f.Procs
	feed(t, s, f, g)
	s.Close()
	path := filepath.Join(dir, "t0", "2026-10-31.frames")
	if raw := inflateAll(t, path); strings.Contains(raw, "secret --token") { // gob stores strings raw
		t.Errorf("tier-0 chunk holds the cmdline")
	}
	var stored []sample.Frame
	b, _ := os.ReadFile(path)
	if err := decode(b[hdrLen:hdrLen+parseHdr(b).n], &stored); err != nil || len(stored) != 2 {
		t.Fatalf("decode: %d frames, %v", len(stored), err)
	}
	if p := stored[0].Procs[0]; p.Comm != "secret" || p.Cmdline != "" {
		t.Errorf("stored proc %+v, want comm secret and no cmdline", p)
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "t0"))
	for _, e := range ents {
		if raw, _ := os.ReadFile(filepath.Join(dir, "t0", e.Name())); e.Name() != "2026-10-31.frames" || bytes.Contains(raw, []byte("secret --token")) {
			t.Errorf("t0 holds %s", e.Name())
		}
	}
}

// inflateAll decompresses every chunk of a store file into one string.
func inflateAll(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for len(b) >= hdrLen {
		h := parseHdr(b)
		p, _ := io.ReadAll(flate.NewReader(bytes.NewReader(b[hdrLen : hdrLen+int(h.n)])))
		out.Write(p)
		b = b[hdrLen+int(h.n):]
	}
	return out.String()
}

func exists(dir, rel string) bool {
	_, err := os.Stat(filepath.Join(dir, rel))
	return err == nil
}

func TestPruneDropsOldTiers(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close()
	now := base
	var seq uint64
	for _, at := range []int64{now - 3*365*day, now - 100*day, now - 90*day + 3600, now - 30*day + 3600, now - 20*day, now - 10*day, now - 7*day + 3600, now - 1*day} {
		seq += 2
		feed(t, s, fr(seq-1, at), fr(seq, at+3600)) // the second frame closes the minute and the hour
	}
	if err := s.Prune(now); err != nil {
		t.Fatal(err)
	}
	dayName := func(t int64) string { return time.Unix(t, 0).UTC().Format("2006-01-02") }
	month := func(t int64) string { return time.Unix(t, 0).UTC().Format("2006-01") }
	for _, c := range []struct {
		rel  string
		want bool
	}{
		{"t0/" + dayName(now-10*day) + ".frames", false},
		{"t0/" + dayName(now-7*day+3600) + ".frames", false}, // its day started more than 7 days ago
		{"t1/" + dayName(now-90*day+3600) + ".agg", false},
		{"t1/" + dayName(now-30*day+3600) + ".agg", false}, // its day started more than 30 days ago
		{"t1/" + dayName(now-20*day) + ".agg", true},
		{"t0/" + dayName(now-1*day) + ".frames", true},
		{"t1/" + dayName(now-100*day) + ".agg", false},
		{"t1/" + dayName(now-10*day) + ".agg", true},
		{"t2/" + month(now-3*365*day) + ".agg", false},
		{"t2/" + month(now-100*day) + ".agg", true},
	} {
		if exists(dir, c.rel) != c.want {
			t.Errorf("%s exists=%v, want %v", c.rel, !c.want, c.want)
		}
	}
}

func TestCmdlineGoneAfter7Days(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close()
	const cmd = "/usr/bin/old --password=hunter2"
	f := fr(1, base-8*day)
	f.Procs = []sample.Proc{{PID: 7, Start: 1, Comm: "old", Cmdline: cmd, Group: "system", CPU: 1}}
	feed(t, s, f, fr(2, base-8*day+3600))
	if err := os.WriteFile(filepath.Join(dir, "t0", "2026-10-23.cmd"), []byte(`["7:1","`+cmd+`"]`+"\n"), 0o600); err != nil {
		t.Fatal(err) // a dictionary an older build wrote still ages out
	}
	if err := s.Prune(base); err != nil {
		t.Fatal(err)
	}
	if exists(dir, "t0/2026-10-23.cmd") || exists(dir, "t0/2026-10-23.frames") {
		t.Error("tier-0 day or its dictionary survived 7 days")
	}
	var all []Bucket
	for _, step := range []int64{60, 3600} {
		bs, _ := s.Query(base-9*day, base, step)
		all = append(all, bs...)
	}
	if len(all) == 0 {
		t.Fatal("rollups missing")
	}
	b, _ := json.Marshal(all)
	if strings.Contains(string(b), "hunter2") {
		t.Error("rollups hold a cmdline")
	}
}

func TestTitlesBecomeCountsAfter90Days(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close()
	sess := []sample.Session{
		{App: "jellyfin", User: "alice", Title: "Film A", Start: 1},
		{App: "jellyfin", User: "alice", Title: "Film B", Start: 2},
		{App: "navidrome", User: "bob", Title: "Song", Start: 3},
	}
	var seq uint64
	for _, at := range []int64{base - 100*day, base - 1*day} {
		a, b := fr(seq+1, at), fr(seq+2, at+1)
		a.Media, b.Media = sess, sess[:1] // the repeat counts once
		seq += 3
		feed(t, s, a, b, fr(seq, at+3600))
	}
	if err := s.Prune(base); err != nil {
		t.Fatal(err)
	}
	old, _ := s.Query(base-100*day, base-100*day, 3600)
	if len(old) != 1 || old[0].Sessions != nil {
		t.Fatalf("old bucket still has sessions: %+v", old)
	}
	if c := old[0].SessionCounts; len(c) != 2 || c["jellyfin/alice"] != 2 || c["navidrome/bob"] != 1 {
		t.Errorf("counts %v", c)
	}
	recent, _ := s.Query(base-1*day, base-1*day, 3600)
	if len(recent) != 1 || len(recent[0].Sessions) != 3 || recent[0].SessionCounts != nil {
		t.Errorf("recent bucket %+v", recent)
	}
	b, _ := json.Marshal(old)
	if strings.Contains(string(b), "Film A") {
		t.Error("title survived 90 days")
	}
}

func TestDiskFloorPausesTier0Only(t *testing.T) {
	dir := t.TempDir()
	var free atomic.Uint64
	free.Store(10 << 30)
	s := open(t, dir, free.Load)
	defer s.Close()
	if s.Floor != 2<<30 {
		t.Fatalf("default Floor %d", s.Floor)
	}
	feed(t, s, run1Hz(1, base, 60)...)
	free.Store(1 << 30)
	feed(t, s, run1Hz(61, base+60, 60)...)
	free.Store(2<<30 + 100<<20) // above the floor but inside the resume margin: still paused
	feed(t, s, run1Hz(121, base+120, 60)...)
	if !s.Paused() {
		t.Error("not paused below the floor")
	}
	free.Store(3 << 30)
	feed(t, s, run1Hz(181, base+180, 61)...)
	if s.Paused() {
		t.Error("still paused after recovery")
	}
	got, _ := s.Since(0, 3600)
	if len(got) != 121 || got[59].Seq != 60 || got[60].Seq != 181 {
		t.Errorf("tier 0 kept %d frames: %v", len(got), seqs(got))
	}
	bs, _ := s.Query(base, base+239, 60)
	if len(bs) != 4 {
		t.Fatalf("rollups stopped: %d minute buckets", len(bs))
	}
	kinds := map[string]int{}
	for _, b := range bs {
		if b.Series["host.cpu.user"].Count != 60 {
			t.Errorf("bucket %d count %d", b.T, b.Series["host.cpu.user"].Count)
		}
		for _, e := range b.Events {
			kinds[e.Kind]++
		}
	}
	if len(kinds) != 0 { // the caller's frames carry them, once
		t.Errorf("store added events %v", kinds)
	}
}

func TestTornLastRecordIgnored(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	feed(t, s, run1Hz(1, base, 120)...)
	s.Close()
	path := filepath.Join(dir, "t0", "2026-10-31.frames")
	st, _ := os.Stat(path)
	if err := os.Truncate(path, st.Size()-10); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir, plenty)
	got, err := s.Since(0, 3600)
	if err != nil || len(got) != 60 {
		t.Fatalf("after tear: %v %d frames", err, len(got))
	}
	if s.LastSeq() != 60 {
		t.Errorf("LastSeq %d", s.LastSeq())
	}
	feed(t, s, run1Hz(121, base+120, 10)...) // appending repairs the torn tail first
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	if got, _ = s.Since(0, 3600); len(got) != 70 || got[60].Seq != 121 {
		t.Fatalf("after repair: %v", seqs(got))
	}
}

func TestDropCounterWhenChannelFull(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	s, err := open1(t.TempDir(), plenty, func() {
		if once.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	s.Append(fr(1, base))
	<-entered // the writer is stuck on frame 1
	for i := range chanCap + 5 {
		if err := s.Append(fr(uint64(i+2), base+int64(i+1))); err != nil {
			t.Fatal(err)
		}
	}
	if d := s.Dropped(); d != 5 {
		t.Errorf("Dropped %d, want 5", d)
	}
	close(release)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(fr(999, base+999)); err == nil {
		t.Error("Append after Close succeeded")
	}
}

func TestLastSeqAfterReopen(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	if s.LastSeq() != 0 {
		t.Errorf("empty store LastSeq %d", s.LastSeq())
	}
	feed(t, s, run1Hz(500, base-day+3, 100)...) // spans the previous day file
	feed(t, s, run1Hz(600, base+10, 25)...)
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	if s.LastSeq() != 624 {
		t.Errorf("LastSeq %d, want 624", s.LastSeq())
	}
}

func TestRollupStateRecoveredOnOpen(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	feed(t, s, run1Hz(1, base, 90)...) // minute 1 and hour 0 are open at Close
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	feed(t, s, run1Hz(91, base+90, 30)...)
	feed(t, s, fr(200, base+3600))
	bs, _ := s.Query(base, base+3599, 60)
	if len(bs) != 2 || bs[1].Series["host.cpu.user"].Count != 60 {
		t.Fatalf("minute buckets %+v", bs)
	}
	bs, _ = s.Query(base, base+3599, 3600)
	if len(bs) != 1 || bs[0].Series["host.cpu.user"].Count != 120 {
		t.Fatalf("hour bucket %+v", bs)
	}
}

// TestBytesPerDay reports disk use for a realistic frame: 40 procs, 20 cgroups, 2 sessions; once with
// every proc busy, once with about 2/3 of them near idle.
func TestBytesPerDay(t *testing.T) {
	for _, idle := range []bool{false, true} {
		dir := t.TempDir()
		s := open(t, dir, plenty)
		rng := rand.New(rand.NewPCG(1, 2))
		messy := func(n int) float64 { return float64(rng.IntN(n)) / 100 / 1.0003 * 100 } // ticks/USER_HZ/dt like the samplers
		const mins = 10
		for i := range mins*60 + 1 {
			feed(t, s, realistic(uint64(i+1), base+int64(i), rng, messy, idle))
		}
		s.mu.RLock()
		hour := s.accs[1].bucket()
		s.mu.RUnlock()
		s.Close()
		size := func(rel string) int64 { st, _ := os.Stat(filepath.Join(dir, rel)); return st.Size() }
		t0 := float64(size("t0/2026-10-31.frames")) * 1440 / mins / 1e6
		t1 := float64(size("t1/2026-10-31.agg")) * 1440 / mins / 1e6
		rec, _ := encodeRecord(hdr{}, hour)
		t2 := float64(len(rec)) * 24 / 1e6
		t.Logf("idle=%v: tier 0 %.1f MB/day, tier 1 %.2f MB/day, tier 2 %.3f MB/day; steady state t0x7d %.0f MB + t1x90d %.0f MB + t2x730d %.0f MB = %.0f MB",
			idle, t0, t1, t2, t0*7, t1*90, t2*730, t0*7+t1*90+t2*730)
		if t0 >= 100 {
			t.Errorf("tier 0 %.1f MB/day, budget 100", t0)
		}
	}
}

func realistic(seq uint64, t int64, rng *rand.Rand, messy func(int) float64, idle bool) sample.Frame {
	f := sample.Frame{Seq: seq, T: t}
	f.Host = sample.Host{
		CPU:      sample.CPUPct{User: messy(4000) / 40, System: messy(1000) / 40, IOWait: messy(200) / 40, Idle: 70},
		Mem:      sample.Mem{Used: 3<<30 + uint64(rng.IntN(1<<20))*4096, Cache: 2 << 30, Available: 4 << 30},
		PSI:      sample.PSI{CPUSome: float64(rng.IntN(300)) / 100, IOSome: float64(rng.IntN(100)) / 100, CPUSomeUs: messy(50000)},
		RootFree: 40<<30 + uint64(rng.IntN(1000))*4096, RootTotal: 80 << 30,
	}
	for i := range 20 {
		kind := "service"
		if i < 8 {
			kind = "container"
		}
		f.Cgroups = append(f.Cgroups, sample.Cgroup{
			ID: fmt.Sprintf("docker-%064x.scope", i), Name: fmt.Sprintf("unit-%02d", i), Kind: kind,
			CPU: messy(300), MemAnon: uint64(100+i) << 20, MemFile: uint64(50+i)<<20 + uint64(rng.IntN(100))*4096,
			IORead: messy(2000) * 40.96, IOWrite: messy(2000) * 40.96,
			PSI: sample.PSI{CPUSome: float64(rng.IntN(50)) / 100, CPUSomeUs: messy(10000)},
		})
	}
	for i := range 40 {
		cpu, rss := messy(200), uint64(20+i)<<20+uint64(rng.IntN(64))*4096
		if idle && i%3 != 0 { // sleeping: a tick now and then, steady RSS
			cpu, rss = messy(10)/10, uint64(20+i)<<20
		}
		f.Procs = append(f.Procs, sample.Proc{
			PID: 1000 + i, Start: 123456 + uint64(i), Comm: fmt.Sprintf("proc%02d", i%30),
			Cmdline: fmt.Sprintf("/usr/lib/proc%02d/bin/proc%02d --config /etc/proc%02d/config.yaml --log-level=info", i, i, i),
			Group:   fmt.Sprintf("unit-%02d", i%20), CPU: cpu, RSS: rss,
		})
	}
	f.Other = sample.ProcOther{CPU: messy(100), RSS: 300 << 20, Count: 170}
	ms := 9 + messy(300)/100
	f.Probes = sample.Probes{InternetMs: &ms, WatcherMs: &ms, WatcherRx: messy(100000), WatcherTx: messy(50000), MountState: "idle",
		MountFree: 500 << 30, MountTotal: 1 << 40, SpaceAt: t - t%900}
	f.Media = []sample.Session{
		{App: "jellyfin", User: "alice", Title: "Some Film (2019)", Client: "Jellyfin Web", Method: "DirectPlay", Start: base - 600},
		{App: "navidrome", User: "bob", Title: "Artist - Track", Client: "Phone App", Method: "transcode", Start: base - 120},
	}
	f.Self = sample.Self{CPU: messy(5), RSS: 30 << 20, TickMs: messy(5000) / 100}
	return f
}

func TestSinceCap(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	feed(t, s, run1Hz(1, base-30, 150)...) // crosses into a new day; the last 30 frames are in memory
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	feed(t, s, run1Hz(151, base+120, 20)...)
	for _, c := range []struct {
		seq   uint64
		limit int
		first uint64
		n     int
	}{{0, 50, 121, 50}, {10, 3600, 11, 160}, {160, 50, 161, 10}, {0, 5, 166, 5}, {170, 50, 0, 0}} {
		got, err := s.Since(c.seq, c.limit)
		if err != nil || len(got) != c.n || (c.n > 0 && (got[0].Seq != c.first || got[c.n-1].Seq != 170)) {
			t.Errorf("Since(%d, %d): %v %v", c.seq, c.limit, err, seqs(got))
		}
	}
}

func TestQueryIncludesOpenBuckets(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	feed(t, s, run1Hz(1, base, 90)...)
	bs, err := s.Query(base, base+120, 60)
	if err != nil || len(bs) != 2 || bs[1].T != base+60 || bs[1].Series["host.cpu.user"].Count != 30 {
		t.Fatalf("minutes: %v %+v", err, bs)
	}
	bs, _ = s.Query(base, base+120, 3600)
	if len(bs) != 1 || bs[0].Series["host.cpu.user"] != (Agg{Min: 1, Max: 90, Sum: 90 * 91 / 2, Count: 90}) {
		t.Fatalf("hour: %+v", bs)
	}
	feed(t, s, fr(91, base+90)) // the copy handed out must not change under the writer
	if bs[0].Series["host.cpu.user"].Count != 90 {
		t.Error("open bucket copy shares state with the writer")
	}
}

func TestValuesQuantized(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	ms := 7.46
	f := fr(1, base)
	f.Host.CPU.User = 12.345
	f.Host.PSI.CPUSomeUs = 1234.6
	f.Host.Mem.Used = 1536 + 1<<20
	f.Probes.InternetMs = &ms
	f.Cgroups = []sample.Cgroup{{Name: "x", Kind: "service", IORead: 99.5, ThrottledPct: 3.33}}
	f.Procs = []sample.Proc{{PID: 1, Comm: "a", Group: "g", CPU: 0.04, RSS: 1500}}
	feed(t, s, f)
	got, _ := s.Since(0, 10)
	g := got[0]
	if g.Host.CPU.User != 12.3 || g.Host.PSI.CPUSomeUs != 1235 || g.Host.Mem.Used != 2048+1<<20 || *g.Probes.InternetMs != 7.5 ||
		g.Cgroups[0].IORead != 100 || g.Cgroups[0].ThrottledPct != 3.3 || g.Procs[0].CPU != 0 || g.Procs[0].RSS != 1024 {
		t.Errorf("not quantized: %+v", g)
	}
	if ms != 7.46 || f.Procs[0].CPU != 0.04 {
		t.Error("quantize changed the caller's frame")
	}
	bs, _ := s.Query(base, base, 60)
	if g := bs[0].Series["host.cpu.user"]; g.Sum != 12.3 {
		t.Errorf("rollup not quantized: %+v", g)
	}
}

func TestQueryCap(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	for _, c := range []struct {
		span, step int64
		err        bool
	}{{4000 * 60, 1, false}, {4001 * 60, 1, true}, {4000 * 60, 60, false}, {4001 * 60, 60, true}, {4001 * 60, 3600, false}, {4001 * 3600, 3600, true}} {
		_, err := s.Query(base, base+c.span, c.step)
		if errors.Is(err, ErrTooManyBuckets) != c.err {
			t.Errorf("span %d step %d: %v", c.span, c.step, err)
		}
	}
}

func TestQueryDoesNotBlockWriter(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	feed(t, s, run1Hz(1, base, 61)...) // minute 0 on disk
	entered, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	readHook = func() {
		if once.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}
	defer func() { readHook = nil }()
	res := make(chan int, 1)
	go func() {
		n := 0
		s.FramesEach(base, base+200, 300, nil, func(fs []sample.Frame) bool { n += len(fs); return true })
		res <- n
	}()
	<-entered // FramesEach is paused mid-read
	wrote := make(chan struct{})
	go func() {
		for _, f := range run1Hz(62, base+61, 60) { // the last frame flushes minute 1 under the write lock
			s.Append(f)
		}
		s.sync()
		close(wrote)
	}()
	select {
	case <-wrote:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("writer blocked by a running FramesEach")
	}
	close(release)
	if n := <-res; n != 61 { // its snapshot: the records of minute 0 and the one pending frame
		t.Errorf("FramesEach saw %d frames, want 61", n)
	}
	if got, _ := s.Since(0, 3600); len(got) != 121 {
		t.Errorf("after the flush: %d frames", len(got))
	}
}

func TestFailedWriteLeavesNoTornRecord(t *testing.T) { failedWrite(t, false) }

// The cut-back after the failed write fails too: the next append must still not land behind garbage.
func TestFailedWriteAndTruncateLeavesNoTornRecord(t *testing.T) { failedWrite(t, true) }

func failedWrite(t *testing.T, badTruncate bool) {
	origW, origT := writeFn, truncateFn
	defer func() { writeFn, truncateFn = origW, origT }()
	if badTruncate {
		truncateFn = func(*os.File, int64) error { return errors.New("io error") }
	}
	var frameWrites int
	short := func(f *os.File, b []byte) (int, error) {
		n, _ := f.Write(b[:len(b)/2])
		return n, errors.New("disk full")
	}
	writeFn = func(f *os.File, b []byte) (int, error) {
		switch {
		case strings.HasSuffix(f.Name(), ".frames"):
			if frameWrites++; frameWrites == 2 {
				return short(f, b)
			}
		}
		return f.Write(b)
	}
	dir := t.TempDir()
	s := open(t, dir, plenty)
	const cmd = "/usr/bin/worker --id 7"
	fs := run1Hz(1, base, 181)
	for i := range fs {
		fs[i].Procs = []sample.Proc{{PID: 42, Start: 1, Comm: "worker", Cmdline: cmd, Group: "system"}}
	}
	feed(t, s, fs...) // minute 1: chunk write fails
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	got, err := s.Since(0, 3600)
	if err != nil || len(got) != 121 || got[59].Seq != 60 || got[60].Seq != 121 {
		t.Fatalf("%v: %v", err, seqs(got))
	}
	for _, f := range got {
		if f.Procs[0].Comm != "worker" || f.Procs[0].Cmdline != "" {
			t.Fatalf("frame %d proc %+v", f.Seq, f.Procs[0])
		}
	}
}

func TestLastSeqIncludesRollups(t *testing.T) {
	dir := t.TempDir()
	var free atomic.Uint64
	free.Store(10 << 30)
	s := open(t, dir, free.Load)
	feed(t, s, run1Hz(1, base, 60)...)
	free.Store(1 << 30) // paused: tier 0 stops at 60, rollups go on
	feed(t, s, run1Hz(61, base+60, 70)...)
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	if s.LastSeq() != 120 { // minute 1 closed with Seq 120
		t.Errorf("LastSeq %d, want 120", s.LastSeq())
	}
}

func TestQueryEachInOrderAndStops(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	feed(t, s, run1Hz(1, base, 300)...)
	for _, step := range []int64{60} {
		var ts []int64
		err := s.QueryEach(base, base+299, step, func(b Bucket) bool { ts = append(ts, b.T); return true })
		want := map[int64]int{60: 5}[step]
		if err != nil || len(ts) != want || !slices.IsSorted(ts) {
			t.Fatalf("step %d: %d buckets, sorted %v, err %v", step, len(ts), slices.IsSorted(ts), err)
		}
		n := 0
		s.QueryEach(base, base+299, step, func(Bucket) bool { n++; return n < 3 })
		if n != 3 {
			t.Fatalf("step %d: %d calls after fn returned false at 3", step, n)
		}
	}
}

// localFrame is a Windows frame in full detail: 16 cores, both GPUs (NVIDIA polled), 40 processes of which a third use
// both adapters and two thirds idle, 60 groups of the Windows kinds and 20 network programs.
func localFrame(seq uint64, t int64, rng *rand.Rand) sample.Frame {
	messy := func(n int) float64 { return float64(rng.IntN(n)) / 100 / 1.0003 * 100 }
	f := sample.Frame{Seq: seq, T: t}
	f.Host = sample.Host{CPU: sample.CPUPct{User: messy(2000) / 100, System: messy(500) / 100, Idle: 75},
		Mem: sample.Mem{Used: 20<<30 + uint64(rng.IntN(1<<16))*4096, Cache: 6 << 30, Available: 11 << 30}, RootFree: 300<<30 + uint64(rng.IntN(100))*4096,
		RootTotal: 900 << 30, NCPU: 16}
	kinds := []string{"winsvc", "task", "app", "unattributed"}
	for i := range 60 {
		f.Cgroups = append(f.Cgroups, sample.Cgroup{ID: fmt.Sprintf("%s/group-%02d", kinds[i%4], i), Name: fmt.Sprintf("group-%02d", i), Kind: kinds[i%4],
			CPU: messy(300) / 10, MemAnon: uint64(50+i)<<20 + uint64(rng.IntN(64))*4096, IORead: messy(2000) * 40.96, IOWrite: messy(2000) * 40.96})
	}
	for i := range 40 {
		p := sample.Proc{PID: 1000 + 4*i, Start: uint64(133_700_000_000_000_000 + i), Comm: fmt.Sprintf("proc-%02d.exe", i%30), User: "user1",
			Cmdline: fmt.Sprintf(`"C:\Program Files\Vendor%02d\proc-%02d.exe" --profile default --log-level info`, i, i),
			Group:   fmt.Sprintf("group-%02d", i%60), CPU: messy(200) / 10, RSS: uint64(20+i)<<20 + uint64(rng.IntN(64))*4096, IO: messy(1000) * 40.96}
		if i%3 != 0 { // idle: a tick now and then, steady memory, no I/O
			p.CPU, p.RSS, p.IO = messy(10)/100, uint64(20+i)<<20, 0
		} else {
			p.GPUs = []sample.ProcGPU{{Key: "intel", Util: messy(1000) / 100, Kind: "3d", Mem: uint64(8+i) << 20},
				{Key: "nvidia", Util: messy(3000) / 100, Kind: "3d", Mem: uint64(100+i) << 20}}
			p.GPU = max(p.GPUs[0].Util, p.GPUs[1].Util)
		}
		f.Procs = append(f.Procs, p)
	}
	f.Other = sample.ProcOther{CPU: messy(500) / 10, RSS: 3 << 30, Count: 530}
	f.Self = sample.Self{CPU: messy(5), RSS: 40 << 20, TickMs: messy(500) / 100, ProcScanSec: 2}
	f.Recon = &sample.Recon{Raw: messy(4000) / 10, Host: messy(4000) / 10}
	pv := func(n int) *float64 { v := messy(n) / 10; return &v }
	ps := 0
	w := &sample.Win{DiskReadMs: messy(50) / 10, DiskWriteMs: messy(50) / 10, DiskQueue: messy(10) / 100, HardFaults: messy(20),
		CommitUsed: 24<<30 + uint64(rng.IntN(1<<16))*4096, CommitLimit: 40 << 30, RunQueue: float64(rng.IntN(4)), CPUPerfPct: 90 + messy(400)/10,
		CPUMHz: 2000 + messy(10000)/10, DPCPct: messy(10) / 10, InterruptPct: messy(10) / 10, SatState: "ok", OnAC: true, GPUState: "ok", NetAt: t - 1}
	cs := messy(3000000) / 100
	w.CtxSwitches = &cs
	for range 16 {
		w.Cores = append(w.Cores, sample.Core{Util: messy(400) / 10, PerfPct: 90 + messy(400)/10})
	}
	eng := func(types ...string) map[string]float64 {
		m := map[string]float64{}
		for _, ty := range types {
			m[ty] = messy(300) / 10
		}
		return m
	}
	w.GPU = []sample.GPU{
		{Key: "intel", Name: "Intel(R) UHD Graphics", LUID: "0x00000000_0x0000d1a2", Util: messy(300) / 10,
			Engines: eng("3d", "copy", "videodecode", "videoprocessing", "legacyoverlay"), SharedUsed: 300<<20 + uint64(rng.IntN(64))*4096},
		{Key: "nvidia", Name: "NVIDIA Example GPU", LUID: "0x00000000_0x0000e3f4", Util: messy(1000) / 10,
			Engines:       eng("3d", "copy", "videodecode", "videoencode", "ofa_0", "security", "vr", "legacyoverlay"),
			DedicatedUsed: 2<<30 + uint64(rng.IntN(64))*4096, SharedUsed: 100 << 20, TempC: pv(800), PowerW: pv(1300), PowerLimitW: pv(1000),
			ClockMHz: pv(18000), MemClockMHz: pv(50000), VideoClockMHz: pv(15000), MaxClockMHz: pv(15000), MemCtlPct: pv(1000),
			EncPct: pv(100), DecPct: pv(100), PState: &ps, Throttle: 0x4, MemTotal: 8 << 30},
	}
	for i := range 20 {
		w.Net = append(w.Net, sample.NetProg{Name: fmt.Sprintf(`c:\program files\vendor%02d\net-%02d.exe`, i, i), Up: messy(10000), Down: messy(100000)})
	}
	f.Win = w
	return f
}

// TestLocalStorageBudget (advisory): bytes per tier-0 frame and per tier-1 minute for full-detail Windows frames,
// projected to the Windows steady state of 7 days per tier. Synthetic data compresses unlike real data, so this fails
// only above 2 GB; the gate is a real 7-day measurement (<= 1 GB).
func TestLocalStorageBudget(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	s.T1Days, s.T2Days, s.FlushSec = 7, 7, 10 // as main sets them on Windows
	rng := rand.New(rand.NewPCG(5, 6))
	const mins = 10
	for i := range mins*60 + 1 {
		feed(t, s, localFrame(uint64(i+1), base+int64(i), rng))
	}
	s.mu.RLock()
	hour := s.accs[1].bucket()
	s.mu.RUnlock()
	s.Close()
	size := func(rel string) int64 { st, _ := os.Stat(filepath.Join(dir, rel)); return st.Size() }
	perFrame := float64(size("t0/2026-10-31.frames")) / (mins * 60)
	perMin := float64(size("t1/2026-10-31.agg")) / mins
	rec, _ := encodeRecord(hdr{}, hour)
	perHour := float64(len(rec))
	t0, t1, t2 := perFrame*86400*7/1e6, perMin*1440*7/1e6, perHour*24*7/1e6
	t.Logf("tier 0 %.0f B/frame, tier 1 %.0f B/minute, tier 2 %.0f B/hour (10-min hour); steady state at 7 d each: t0 %.0f MB + t1 %.1f MB + t2 %.1f MB = %.0f MB "+
		"(a t2 month file can outlive 7 d by up to a month: +%.1f MB)", perFrame, perMin, perHour, t0, t1, t2, t0+t1+t2, perHour*24*31/1e6)
	if total := t0 + t1 + t2; total > 2000 {
		t.Errorf("projected %.0f MB, advisory ceiling 2000 MB", total)
	}
}

func TestWinValuesQuantized(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	v := func(x float64) *float64 { return &x }
	f := fr(1, base)
	f.Procs = []sample.Proc{{PID: 1, Comm: "a", Group: "g", IO: 99.6, GPU: 3.33, GPUs: []sample.ProcGPU{{Key: "nvidia", Util: 3.33, Mem: 1500}}}}
	f.Win = &sample.Win{DiskReadMs: 1.234, CommitUsed: 1500, CPUMHz: 2345.67, CtxSwitches: v(1234.6), SatState: "ok",
		Cores: []sample.Core{{Util: 12.34, PerfPct: 99.99}},
		GPU:   []sample.GPU{{Key: "nvidia", Util: 4.44, Engines: map[string]float64{"3d": 4.44}, DedicatedUsed: 1500, TempC: v(55.55)}},
		Net:   []sample.NetProg{{Name: "x", Up: 10.6}}}
	feed(t, s, f)
	got, _ := s.Since(0, 10)
	g, w := got[0], got[0].Win
	if p := g.Procs[0]; p.IO != 100 || p.GPU != 3.3 || p.GPUs[0].Util != 3.3 || p.GPUs[0].Mem != 1024 {
		t.Errorf("proc not quantized: %+v", p)
	}
	if w.DiskReadMs != 1.2 || w.CommitUsed != 1024 || w.CPUMHz != 2345.7 || *w.CtxSwitches != 1235 || w.Cores[0] != (sample.Core{Util: 12.3, PerfPct: 100}) ||
		w.GPU[0].Util != 4.4 || w.GPU[0].Engines["3d"] != 4.4 || w.GPU[0].DedicatedUsed != 1024 || *w.GPU[0].TempC != 55.6 || w.Net[0].Up != 11 {
		t.Errorf("win not quantized: %+v %+v", w, w.GPU[0])
	}
	if fw := f.Win; fw.DiskReadMs != 1.234 || fw.Cores[0].Util != 12.34 || fw.GPU[0].Engines["3d"] != 4.44 || *fw.GPU[0].TempC != 55.55 ||
		fw.Net[0].Up != 10.6 || f.Procs[0].GPUs[0].Util != 3.33 {
		t.Error("quantize changed the caller's frame")
	}
}

// TestThrottleBitsSurviveRollup: reason bits 0x4 then 0x40 leave both reasons set in the minute.
func TestThrottleBitsSurviveRollup(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	ps := 0
	gpu := func(seq uint64, at int64, bits uint64) sample.Frame {
		f := fr(seq, at)
		f.Win = &sample.Win{SatState: "ok", GPU: []sample.GPU{{Key: "nvidia", PState: &ps, Throttle: bits}}}
		return f
	}
	feed(t, s, gpu(1, base, 0x4), gpu(2, base+1, 0x40), fr(3, base+60))
	bs, err := s.Query(base, base, 60)
	if err != nil || len(bs) != 1 {
		t.Fatalf("%v %d", err, len(bs))
	}
	for _, r := range []string{"sw_power_cap", "hw_thermal"} {
		if g := bs[0].Series["gpu.nvidia.throttle."+r]; g.Max != 1 || g.Count != 2 || g.Sum != 1 {
			t.Errorf("%s = %+v, want Max 1, Sum 1, Count 2", r, g)
		}
	}
	if g := bs[0].Series["gpu.nvidia.throttle.idle"]; g.Max != 0 || g.Count != 2 {
		t.Errorf("idle = %+v", g)
	}
}

// TestPruneLocalSevenDays: with T1Days 7 and T2Days 7, a tier-1 day goes once its start is 7 days old, and a
// tier-2 month only once its end is.
func TestPruneLocalSevenDays(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close()
	s.T1Days, s.T2Days = 7, 7
	at := func(m time.Month, d int) int64 { return time.Date(2026, m, d, 12, 0, 0, 0, time.UTC).Unix() }
	var seq uint64
	for _, ts := range []int64{at(10, 20), at(10, 29), at(10, 30), at(11, 4)} {
		seq += 2
		feed(t, s, fr(seq-1, ts), fr(seq, ts+3600))
	}
	check := func(now int64, want map[string]bool) {
		t.Helper()
		if err := s.Prune(now); err != nil {
			t.Fatal(err)
		}
		for rel, w := range want {
			if exists(dir, rel) != w {
				t.Errorf("after Prune(%s): %s exists=%v, want %v", time.Unix(now, 0).UTC().Format(time.DateOnly), rel, !w, w)
			}
		}
	}
	check(at(11, 5), map[string]bool{
		"t1/2026-10-20.agg": false, "t1/2026-10-29.agg": false, // started 7.5 days ago
		"t1/2026-10-30.agg": true, "t1/2026-11-04.agg": true,
		"t2/2026-10.agg": true, // ended 4.5 days ago
		"t2/2026-11.agg": true,
	})
	check(at(11, 8), map[string]bool{"t1/2026-10-30.agg": false, "t1/2026-11-04.agg": true, "t2/2026-10.agg": false, "t2/2026-11.agg": true})
}

// TestFutureFrameKeepsHistory: one frame stamped 8 days ahead (a forward wall-clock step) lands on a prune and must not
// erase the history with the Windows 7/7/7 retention: a prune advances at most 2 h past the previous one.
func TestFutureFrameKeepsHistory(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close()
	s.T1Days, s.T2Days = 7, 7
	feed(t, s, run1Hz(1, base, 7200)...)
	feed(t, s, fr(7201, base+8*day))
	feed(t, s, run1Hz(7202, base+7200, 600)...)
	n := 0
	s.FramesEach(base, base+7199, 300, nil, func(fs []sample.Frame) bool { n += len(fs); return true })
	if n != 7200 {
		t.Errorf("tier 0 kept %d of the first 7200 frames", n)
	}
	for _, step := range []int64{60, 3600} {
		if bs, _ := s.Query(base, base, step); len(bs) != 1 {
			t.Errorf("step %d: the first bucket was pruned", step)
		}
	}
}

// TestSleepResumeReseedsPrune: the collector runs through a sleep, so the frame after a 10-day sleep jumps by 10 days.
// Its sleep-resume event says the jump is real: the prune re-seeds at its T, and the day 10 days back goes at once.
func TestSleepResumeReseedsPrune(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close()
	s.T1Days, s.T2Days = 7, 7
	feed(t, s, run1Hz(1, base, 3600)...)
	wake := fr(3601, base+3600+10*day)
	wake.Events = []sample.Event{{T: wake.T, Kind: "sleep-resume", Text: "slept 864000 s"}}
	feed(t, s, wake)
	feed(t, s, run1Hz(3602, wake.T+1, 7200)...)
	if rel := "t0/" + time.Unix(base, 0).UTC().Format(dayLayout) + ".frames"; exists(dir, rel) {
		t.Errorf("%s (10 days old) survived the sleep", rel)
	}
}

// TestTier0RecordPerFlush: tier 0 writes one record per FlushSec of frames: 60 s by default (Linux), 10 s as
// the Windows collector sets it.
func TestTier0RecordPerFlush(t *testing.T) {
	for _, c := range []struct {
		flush int64
		want  int
	}{{0, 2}, {10, 7}} {
		dir := t.TempDir()
		s := open(t, dir, plenty)
		if c.flush != 0 {
			s.FlushSec = c.flush
		}
		feed(t, s, run1Hz(1, base, 70)...)
		s.Close()
		n := 0
		scanFile(filepath.Join(dir, "t0", time.Unix(base, 0).UTC().Format(dayLayout)+".frames"), func(hdr, int64) { n++ })
		if n != c.want {
			t.Errorf("FlushSec %d: %d records for 70 frames, want %d", c.flush, n, c.want)
		}
	}
}

// TestHardStopKeepsTenSeconds: the Windows collector is killed, never closed; tier 0 flushes every 10 s, so of 15 frames at
// least 10 are on disk for the next Open.
func TestHardStopKeepsTenSeconds(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close() // after the check: Close would flush the rest
	s.FlushSec = 10
	feed(t, s, run1Hz(1, base, 15)...)
	s2 := open(t, dir, plenty)
	defer s2.Close()
	if s2.LastSeq() < 10 {
		t.Fatalf("after a hard stop the next Open sees LastSeq %d, want >= 10", s2.LastSeq())
	}
}

// TestPruneSrvDefaults: a new store keeps 30 days of tier 1 and two calendar years of tier 2. On 31 Jan 2030
// the cut is 31 Jan 2028 12:00: January 2028 (ending 1 Feb) stays, which 730 days (across 29 Feb 2028) would have deleted.
func TestPruneSrvDefaults(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close()
	if s.T1Days != 30 || s.T2Days != 0 {
		t.Fatalf("defaults T1Days %d T2Days %d, want 30 and 0", s.T1Days, s.T2Days)
	}
	now := time.Date(2030, 1, 31, 12, 0, 0, 0, time.UTC).Unix()
	d := func(y int, m time.Month, dd int) int64 { return time.Date(y, m, dd, 12, 0, 0, 0, time.UTC).Unix() }
	var seq uint64
	for _, ts := range []int64{d(2027, 12, 15), d(2028, 1, 20), d(2028, 2, 29), now - 30*day + 3600, now - 20*day, now - 7*day + 3600, now - day} {
		seq += 2
		feed(t, s, fr(seq-1, ts), fr(seq, ts+3600))
	}
	if err := s.Prune(now); err != nil {
		t.Fatal(err)
	}
	name := func(ts int64, layout string) string { return time.Unix(ts, 0).UTC().Format(layout) }
	for rel, want := range map[string]bool{
		"t2/2027-12.agg": false, "t2/2028-01.agg": true, "t2/2028-02.agg": true,
		"t1/" + name(now-30*day+3600, dayLayout) + ".agg": false, "t1/" + name(now-20*day, dayLayout) + ".agg": true,
		"t0/" + name(now-7*day+3600, dayLayout) + ".frames": false, "t0/" + name(now-day, dayLayout) + ".frames": true,
	} {
		if exists(dir, rel) != want {
			t.Errorf("%s exists=%v, want %v", rel, !want, want)
		}
	}
}

// TestQueryEachRawMatchesMarshal: the raw buckets (closed records inflated, the open one marshalled) are byte for byte
// json.Marshal of QueryEach's, for the server and Windows frames, at both rollup tiers.
func TestQueryEachRawMatchesMarshal(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	rng := rand.New(rand.NewPCG(9, 10))
	messy := func(n int) float64 { return float64(rng.IntN(n)) / 100 / 1.0003 * 100 }
	for i := range 3*3600 + 90 {
		var f sample.Frame
		if i%60 < 30 {
			f = realistic(uint64(i+1), base+int64(i), rng, messy, false)
		} else {
			f = localFrame(uint64(i+1), base+int64(i), rng)
		}
		if i%3 != 0 && i < 3*3600 { // a few frames per minute keep this fast; the open minute is at 1 s
			continue
		}
		feed(t, s, f)
	}
	for _, step := range []int64{60, 3600} {
		var want []Bucket
		var got [][]byte
		if err := s.QueryEach(base, base+4*3600, step, func(b Bucket) bool { want = append(want, b); return true }); err != nil {
			t.Fatal(err)
		}
		if err := s.QueryEachRaw(base, base+4*3600, step, func(r json.RawMessage) bool { got = append(got, bytes.Clone(r)); return true }); err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) || len(want) < 4 {
			t.Fatalf("step %d: %d raw, %d decoded", step, len(got), len(want))
		}
		for i := range want {
			if w, _ := json.Marshal(want[i]); !bytes.Equal(got[i], w) {
				t.Fatalf("step %d bucket %d: raw differs from json.Marshal (%d vs %d bytes)", step, i, len(got[i]), len(w))
			}
		}
	}
}

func TestRollupPerCoreUtil(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	a, b := fr(1, base), fr(2, base+1)
	a.Host.Cores = []sample.CoreCPU{{User: 10, System: 5, IOWait: 3, Steal: 1}, {User: 40}}
	b.Host.Cores = []sample.CoreCPU{{User: 20, System: 10}, {User: 60}}
	feed(t, s, a, b, fr(3, base+60))
	bs, err := s.Query(base, base+59, 60)
	if err != nil {
		t.Fatal(err)
	}
	if g := bs[0].Series["cpu.core0.util"]; g != (Agg{Min: 15, Max: 30, Sum: 45, Count: 2}) {
		t.Errorf("cpu.core0.util %+v", g)
	}
	if g := bs[0].Series["cpu.core1.util"]; g.Sum != 100 || g.Count != 2 {
		t.Errorf("cpu.core1.util %+v", g)
	}
	for k := range bs[0].Series {
		if strings.Contains(k, "iowait") && strings.HasPrefix(k, "cpu.core") {
			t.Errorf("per-core iowait must not be rolled up: %s", k)
		}
	}
	s.Close()
}

func TestQuantizeClonesCores(t *testing.T) {
	f := fr(1, base)
	f.Host.Cores = []sample.CoreCPU{{User: 12.34, System: 5.55, IOWait: 1.26, Steal: 0.04}}
	q := quantize(f)
	if q.Host.Cores[0] != (sample.CoreCPU{User: 12.3, System: 5.6, IOWait: 1.3}) {
		t.Errorf("not rounded: %+v", q.Host.Cores[0])
	}
	if f.Host.Cores[0].User != 12.34 {
		t.Error("quantize changed the caller's Cores")
	}
}

// TestWinSeriesMemory: the memory-composition and page-file series exist only while the PDH query is ok.
func TestWinSeriesMemory(t *testing.T) {
	s := open(t, t.TempDir(), plenty)
	defer s.Close()
	comp := uint64(300 << 20)
	win := func(state string) *sample.Win {
		return &sample.Win{SatState: state, MemModified: 64 << 20, MemStandby: 2 << 30, MemFree: 1 << 30, MemCompressed: &comp,
			PageFiles: []sample.PageFile{{Name: "a", Total: 8 << 30, Used: 1 << 30, Peak: 2 << 30}, {Name: "b", Total: 1 << 30, Used: 1 << 20, Peak: 1 << 20}}}
	}
	f1, f2 := fr(1, base), fr(2, base+1)
	f1.Win, f2.Win = win("ok"), win("pdh: stuck since 12:00:00")
	feed(t, s, f1, f2, fr(3, base+60))
	bs, err := s.Query(base, base, 60)
	if err != nil || len(bs) != 1 {
		t.Fatalf("%v %d", err, len(bs))
	}
	// One ok frame only; the quantizer stores KiB.
	for name, want := range map[string]float64{"win.mem.modified": 64 << 20, "win.mem.standby": 2 << 30, "win.mem.free": 1 << 30,
		"win.mem.compressed": 300 << 20, "win.pagefile.used": 1<<30 + 1<<20, "win.pagefile.peak": 2<<30 + 1<<20, "win.pagefile.total": 9 << 30} {
		if g := bs[0].Series[name]; g.Count != 1 || g.Max != want {
			t.Errorf("%s = %+v, want one sample of %v", name, g, want)
		}
	}
}

// TestWinSeriesMemoryAbsent: a zero memory value is an absent counter and emits no series.
func TestWinSeriesMemoryAbsent(t *testing.T) {
	for _, c := range []struct {
		w    sample.Win
		want []string
	}{
		{sample.Win{SatState: "ok"}, nil},
		{sample.Win{SatState: "ok", MemModified: 1 << 20, MemFree: 2 << 20}, []string{"win.mem.modified", "win.mem.free"}},
	} {
		var got []string
		winSeries(&c.w, func(n string, _ float64) {
			if strings.HasPrefix(n, "win.mem.") {
				got = append(got, n)
			}
		})
		if !slices.Equal(got, c.want) {
			t.Errorf("%+v: series %v, want %v", c.w, got, c.want)
		}
	}
}

func TestWinSeriesDisk(t *testing.T) {
	w := &sample.Win{
		Drives: []sample.Drive{{Root: "C:\\", Free: 10, Total: 20}, {Root: "E:\\", State: "unavailable: gone"}},
		Known: []sample.KnownSize{
			{Name: "pagefile.c", Bytes: 7}, {Name: "temp.users", Bytes: 9, Since: 5},
			{Name: "temp.windows", State: "partial: 3 entries so far"}, {Name: "shadow", State: "unavailable: denied"},
		},
	}
	got := map[string]float64{}
	winSeries(w, func(n string, v float64) {
		if strings.HasPrefix(n, "win.drive.") || strings.HasPrefix(n, "win.known.") {
			got[n] = v
		}
	})
	want := map[string]float64{"win.drive.c.free": 10, "win.drive.c.total": 20, "win.known.pagefile.c": 7, "win.known.temp.users": 9}
	if !maps.Equal(got, want) {
		t.Fatalf("series %v", got)
	}
}

func TestWinSeriesBattery(t *testing.T) {
	series := func(w *sample.Win) map[string]float64 {
		got := map[string]float64{}
		winSeries(w, func(n string, v float64) {
			if strings.HasPrefix(n, "battery.") {
				got[n] = v
			}
		})
		return got
	}
	capacity, full, zero := 50000.0, 90000.0, 0.0
	// SatState is empty on purpose: the battery does not come from PDH.
	got := series(&sample.Win{Battery: &sample.Battery{CapacityMWh: &capacity, FullMWh: &full, RateMW: &zero}})
	if want := map[string]float64{"battery.capacity_mwh": 50000, "battery.full_mwh": 90000, "battery.rate_mw": 0}; !maps.Equal(got, want) {
		t.Fatalf("series %v", got)
	}
	if got := series(&sample.Win{Battery: &sample.Battery{}}); len(got) != 0 {
		t.Fatalf("nil fields put %v", got)
	}
	if got := series(&sample.Win{}); len(got) != 0 {
		t.Fatalf("no battery put %v", got)
	}
}

func TestWinSeriesTemps(t *testing.T) {
	c := 30.0
	w := &sample.Win{
		SatState: "ok", BatteryTempC: &c, Disks: []sample.DiskTemp{{Index: 2, TempC: 52, WarnC: 110}},
		Zones: []sample.ThermalZone{{Name: "z", TempC: 45, PassivePct: 100, Reasons: 0b101}, {Name: "y", TempC: 40}},
	}
	want := map[string]float64{
		"temp.disk2": 52, "temp.battery": 30,
		"thermal.z.temp": 45, "thermal.z.passive": 100, "thermal.z.reason0": 1, "thermal.z.reason2": 1,
		"thermal.y.temp": 40, // a missing % Passive Limit is 0, not a reading
	}
	series := func(w *sample.Win) map[string]float64 {
		got := map[string]float64{}
		winSeries(w, func(n string, v float64) {
			if strings.HasPrefix(n, "temp.") || strings.HasPrefix(n, "thermal.") {
				got[n] = v
			}
		})
		return got
	}
	if got := series(w); !maps.Equal(got, want) {
		t.Fatalf("series %v", got)
	}
	w.SatState = "pdh: stuck" // zones come from PDH, the disks and the battery do not
	for n := range want {
		if strings.HasPrefix(n, "thermal.") {
			delete(want, n)
		}
	}
	if got := series(w); !maps.Equal(got, want) {
		t.Fatalf("stuck PDH: series %v", got)
	}
}

// TestBenignThrottleBits ties sample.GPUThrottleBenign to the reason names: idle and display clocks never count as
// throttling.
func TestBenignThrottleBits(t *testing.T) {
	if throttleReasons[0] != "idle" || throttleReasons[8] != "display_clocks" {
		t.Fatalf("%q", throttleReasons)
	}
	if sample.GPUThrottleBenign != 1<<0|1<<8 {
		t.Fatalf("%#x", sample.GPUThrottleBenign)
	}
}

func TestQWinTemps(t *testing.T) {
	c := 29.95
	z := []sample.ThermalZone{{Name: "z", TempC: 27.85000001, PassivePct: 99.96, Reasons: 3}}
	q := qWin(sample.Win{BatteryTempC: &c, Zones: z})
	if *q.BatteryTempC != 30 || q.Zones[0].TempC != 27.9 || q.Zones[0].PassivePct != 100 || q.Zones[0].Reasons != 3 {
		t.Fatalf("%+v %v", q.Zones, *q.BatteryTempC)
	}
	if c != 29.95 || z[0].TempC != 27.85000001 {
		t.Fatal("quantizing changed the frame's own values")
	}
}

func TestQWinDisk(t *testing.T) {
	d := []sample.Drive{{Root: "C:\\", Free: 5000, Total: 9000}}
	k := []sample.KnownSize{{Name: "hiberfil", Bytes: 3000, Since: 7}}
	q := qWin(sample.Win{Drives: d, Known: k, KnownCPUMs: 1.26})
	if q.Drives[0].Free != kib(5000) || q.Drives[0].Total != kib(9000) || q.Known[0].Bytes != kib(3000) || q.Known[0].Since != 7 || q.KnownCPUMs != 1.3 {
		t.Fatalf("%+v", q)
	}
	if d[0].Free != 5000 || k[0].Bytes != 3000 {
		t.Fatal("quantizing changed the frame's own slices")
	}
}

// TestWinSeriesAdapters: rx, tx and state per adapter, never ".up" (the window reads net.*.up as constable's upload), and
// names with spaces, dots and brackets stay whole.
func TestWinSeriesAdapters(t *testing.T) {
	w := &sample.Win{Adapters: []sample.NetAdapter{
		{Name: "Tailscale", Up: true, Rx: 10, Tx: 20},
		{Name: "vEthernet (WSL (Hyper-V firewall))", Rx: 1.4, Tx: 0},
		{Name: "Local Area Connection* 1.up", Up: true},
	}}
	got := map[string]float64{}
	winSeries(w, func(n string, v float64) {
		if strings.HasPrefix(n, "net.") {
			got[n] = v
		}
	})
	want := map[string]float64{
		"net.if.Tailscale.rx": 10, "net.if.Tailscale.tx": 20, "net.if.Tailscale.state": 1,
		"net.if.vEthernet (WSL (Hyper-V firewall)).rx": 1.4, "net.if.vEthernet (WSL (Hyper-V firewall)).tx": 0, "net.if.vEthernet (WSL (Hyper-V firewall)).state": 0,
		"net.if.Local Area Connection* 1.up.rx": 0, "net.if.Local Area Connection* 1.up.tx": 0, "net.if.Local Area Connection* 1.up.state": 1,
	}
	if !maps.Equal(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	for n := range got {
		if strings.HasSuffix(n, ".up") || strings.HasSuffix(n, ".down") || strings.HasSuffix(n, ".total") {
			t.Errorf("%q would be read as a constable series", n)
		}
	}
	if q := quantize(sample.Frame{Win: w}); q.Win.Adapters[1].Rx != 1 || w.Adapters[1].Rx != 1.4 {
		t.Errorf("quantized %+v, original %+v", q.Win.Adapters, w.Adapters)
	}
}

func TestStrippedSessionsStayDistinct(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	defer s.Close()
	sess := []sample.Session{ // CountOnly output: same App and Start, no user or title, told apart by Key
		{App: "jellyfin", Start: 5, Key: "s1", Bitrate: 1}, {App: "jellyfin", Start: 5, Key: "s2", Bitrate: 2},
	}
	var seq uint64
	for _, at := range []int64{base - 100*day, base - 1*day} {
		a, b := fr(seq+1, at), fr(seq+2, at+1)
		a.Media, b.Media = sess, sess // the repeat counts once
		seq += 3
		feed(t, s, a, b, fr(seq, at+3600))
	}
	if err := s.Prune(base); err != nil {
		t.Fatal(err)
	}
	for _, step := range []int64{60, 3600} {
		recent, _ := s.Query(base-1*day, base-1*day, step)
		if len(recent) != 1 || len(recent[0].Sessions) != 2 {
			t.Errorf("step %d: recent bucket %+v", step, recent)
		}
	}
	old, _ := s.Query(base-100*day, base-100*day, 3600)
	if len(old) != 1 || old[0].SessionCounts["jellyfin/"] != 2 {
		t.Errorf("old counts %+v", old)
	}
}

// A frame without PDH state (collector start, sleep resume) has OnAC false but says nothing about the power source.
func TestWinSeriesOnACNeedsPDH(t *testing.T) {
	got := func(w sample.Win) (float64, bool) {
		var v float64
		var ok bool
		winSeries(&w, func(n string, x float64) {
			if n == "win.on_ac" {
				v, ok = x, true
			}
		})
		return v, ok
	}
	if _, ok := got(sample.Win{SatState: "pdh: starting", OnAC: false}); ok {
		t.Error("a frame with no PDH state emitted win.on_ac")
	}
	if v, ok := got(sample.Win{SatState: "ok", OnAC: false}); !ok || v != 0 {
		t.Errorf("battery: %v %v", v, ok)
	}
	if v, ok := got(sample.Win{SatState: "ok", OnAC: true}); !ok || v != 1 {
		t.Errorf("AC: %v %v", v, ok)
	}
}

// TestDecodePausesInsideBatch: SinceEach and FramesEach call the pause hook once per decoded tier-0 record, with its
// frame count, so a 300-frame batch at the Windows FlushSec 10 sees 300/10 calls (>= 18) before fn gets it; Linux's
// FlushSec 60 gives 5. A false return stops the read.
func TestDecodePausesInsideBatch(t *testing.T) {
	const flush, batch = 10, 300 // the Windows tier0FlushSec; the stream's sinceBatch
	dir := t.TempDir()
	s := open(t, dir, plenty)
	s.FlushSec = flush
	feed(t, s, run1Hz(1, base, 600)...)
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	reads := map[string]func(pause func(int) bool, fn func([]sample.Frame) bool) error{
		"SinceEach": func(p func(int) bool, fn func([]sample.Frame) bool) error { return s.SinceEach(0, 3600, batch, p, fn) },
		"FramesEach": func(p func(int) bool, fn func([]sample.Frame) bool) error {
			return s.FramesEach(base, base+599, batch, p, fn)
		},
	}
	for name, read := range reads {
		calls, frames := 0, 0
		var before []int // pause calls made before each batch
		err := read(func(n int) bool {
			if n != flush {
				t.Errorf("%s: a record of %d frames, want %d", name, n, flush)
			}
			calls++
			frames += n
			return true
		}, func(fs []sample.Frame) bool { before = append(before, calls); return true })
		if err != nil || frames != 600 || len(before) != 2 {
			t.Fatalf("%s: %d frames in %d batches, %v", name, frames, len(before), err)
		}
		if want := batch/flush - 1; before[0] < 18 || before[0] < want || before[1]-before[0] < want {
			t.Errorf("%s: pause calls before each batch %v, want >= %d per batch", name, before, want)
		}
		calls = 0
		read(func(int) bool { calls++; return false }, func([]sample.Frame) bool { t.Errorf("%s: fn after pause returned false", name); return true })
		if calls != 1 {
			t.Errorf("%s: %d pause calls after the first returned false", name, calls)
		}
	}
}
