package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"usualsuspects/ui/chart"

	"usualsuspects/ui/theme"
)

func TestStableColourPerName(t *testing.T) {
	names := []string{"container/jellyfin", "container/backup", "service/sshd", "jellyfin/ffmpeg", "a", "b"}
	for _, n := range names {
		if ColourFor(n) != ColourFor(n) {
			t.Fatalf("%s: colour changes between calls", n)
		}
		if ColourFor(n) == darkTok.Other {
			t.Fatalf("%s: got the colour reserved for other", n)
		}
	}
	seen := map[[4]uint8]bool{}
	for i := range 200 {
		c := ColourFor(strings.Repeat("x", i))
		seen[[4]uint8{c.R, c.G, c.B, c.A}] = true
	}
	if len(seen) != len(darkTok.Series) {
		t.Fatalf("200 names used %d colours, want all %d", len(seen), len(darkTok.Series))
	}
}

// No hashed name takes a status colour: status never colours data.
func TestColourForNoStatusInPalette(t *testing.T) {
	for i := range 2000 {
		c := ColourFor(fmt.Sprintf("name-%d", i))
		if c == darkTok.Warn || c == darkTok.Crit || c == darkTok.OK {
			t.Fatalf("name-%d hashed to a status colour %v", i, c)
		}
	}
}

// Eight slots, six layers that hash to two of them: every layer still gets its own colour, the same on every run.
func TestStackLayersDistinctColours(t *testing.T) {
	by := map[color.NRGBA][]string{}
	var names []string
	for i := 0; len(names) < 6; i++ {
		n := fmt.Sprintf("layer-%d", i)
		c := ColourFor(n)
		if len(by) < 2 || by[c] != nil {
			if len(by[c]) < 3 {
				by[c] = append(by[c], n)
				names = append(names, n)
			}
		}
	}
	if len(by) != 2 {
		t.Fatalf("setup: names hash to %d slots, want 2", len(by))
	}
	got := distinctColours(names)
	seen := map[color.NRGBA]bool{}
	for _, c := range got {
		seen[c] = true
	}
	if len(seen) != 6 {
		t.Fatalf("six layers got %d colours: %v", len(seen), got)
	}
	if again := distinctColours(names); !slices.Equal(got, again) {
		t.Fatalf("colours change between runs: %v vs %v", got, again)
	}
	if got[0] != ColourFor(names[0]) {
		t.Fatalf("the first layer keeps ColourFor(name)")
	}
}

// TestOtherIsDimViolet: "other" takes the theme's Other, a dim violet (not grey: grey is reserved for alerts) darker
// than every series colour.
func TestOtherIsDimViolet(t *testing.T) {
	if ColourFor("other") != darkTok.Other {
		t.Fatalf("other = %v, want the theme's Other %v", ColourFor("other"), darkTok.Other)
	}
	c := darkTok.Other
	if hslSat(c) < 0.15 || c.B <= c.G || c.R <= c.G { // a violet: red and blue above green
		t.Fatalf("darkTok.Other %v is not a violet", c)
	}
	for i, sc := range darkTok.Series {
		if black := (color.NRGBA{A: 255}); theme.Contrast(c, black) >= theme.Contrast(sc, black) { // luminance order
			t.Fatalf("darkTok.Other %v is not darker than Series[%d] %v", c, i, sc)
		}
	}
	// Five cgroups, top 3: the two smallest become "other", which takes Other and holds their sum.
	var fs []serverFrame
	for i := range 10 {
		f := serverFrame{T: 1000 + int64(i)}
		for k, n := range []string{"a", "b", "c", "d", "e"} {
			f.Cgroups = append(f.Cgroups, serverCgroup{Kind: "container", Name: n, CPU: float64(50 - 10*k)})
		}
		fs = append(fs, f)
	}
	d := buildData(ServerView{Frames: fs}, false)
	layers, other := StackTopN(d, "cg.cpu", 3)
	if len(layers) != 3 || layers[0].Name != "container/a" || layers[2].Name != "container/c" {
		t.Fatalf("layers = %v", names(layers))
	}
	if other.Name != "other" || other.Colour != darkTok.Other || other.Mean[0] != 20+10 {
		t.Fatalf("other = %s %v %v", other.Name, other.Colour, other.Mean[0])
	}
	if layers[0].Colour != ColourFor("container/a") {
		t.Fatalf("layer colour is not ColourFor(name)")
	}
}

func names(ls []Layer) (out []string) {
	for _, l := range ls {
		out = append(out, l.Name)
	}
	return
}

// procFrame: one second with jellyfin/ffmpeg at jf % CPU and sshd at 3 %.
func procFrame(t int64, jf float64) serverFrame {
	return serverFrame{T: t, Procs: []serverProc{
		{PID: 1, Comm: "ffmpeg", Group: "jellyfin", CPU: jf, RSS: 300 << 20},
		{PID: 2, Comm: "sshd", Group: "sshd", CPU: 3, RSS: 10 << 20},
		{PID: 3, Comm: "backup", Group: "backup", CPU: 12, RSS: 500 << 20},
	}}
}

func TestRoseVersusBeforeRanks(t *testing.T) {
	var fs []serverFrame
	for i := range 600 { // 10 min before at 20 %, then 10 min at 40 %
		jf := 20.0
		if i >= 300 {
			jf = 40
		}
		fs = append(fs, procFrame(10_000+int64(i), jf))
	}
	d := buildData(ServerView{Frames: fs}, false)
	got, _, before, _ := RoseVersusBefore(d, 10_300, 10_600)
	if before != 300 {
		t.Fatalf("before covered %v frames, want 300", before)
	}
	var cpu []Contributor
	for _, c := range got {
		if c.Resource == "cpu" {
			cpu = append(cpu, c)
		}
	}
	if len(cpu) == 0 || cpu[0].Name != "jellyfin/ffmpeg" {
		t.Fatalf("cpu ranking = %+v", cpu)
	}
	if cpu[0].Value != 40 || cpu[0].Before != 20 || cpu[0].Delta != 20 {
		t.Fatalf("jellyfin = %+v, want 40 vs 20", cpu[0])
	}
	// Buckets give the same answer: Top sums divided by frames.
	b := func(t0 int64, jf float64) serverBucket {
		return serverBucket{T: t0, Step: 60, Series: map[string]serverAgg{"host.cpu.user": {Count: 60}, "host.procs.other.cpu": {Count: 60}},
			Top: map[string][]serverTopEntry{"cpu": {{Name: "jellyfin/ffmpeg", Group: "jellyfin", Sum: jf * 60}, {Name: "sshd/sshd", Group: "sshd", Sum: 3 * 60}}}}
	}
	d = buildData(ServerView{Buckets: []serverBucket{b(0, 10), b(60, 10), b(120, 30), b(180, 30)}}, false)
	got, _, _, _ = RoseVersusBefore(d, 120, 240)
	if got[0].Name != "jellyfin/ffmpeg" || got[0].Value != 30 || got[0].Before != 10 {
		t.Fatalf("bucket ranking = %+v", got)
	}
	at, n := RangeQuery(d, 120, 180)
	if n != 60 || at[0].Name != "jellyfin/ffmpeg" || at[0].Value != 30 {
		t.Fatalf("RangeQuery = %+v", at)
	}
}

func hourly(n int) []serverBucket {
	var bs []serverBucket
	for i := range n {
		v := float64(i % 24)
		bs = append(bs, serverBucket{T: int64(i) * 3600, Step: 3600,
			Series: map[string]serverAgg{"host.psi.cpu.some": {Min: v, Max: v, Sum: v * 3600, Count: 3600}}})
	}
	return bs
}

func TestNormalBandHiddenUnder72h(t *testing.T) {
	if b := normalBands(hourly(71), []string{"host.psi.cpu.some"}, time.UTC); b != nil {
		t.Fatalf("71 h: band shown: %v", b)
	}
	b := normalBands(hourly(72), []string{"host.psi.cpu.some"}, time.UTC)
	if b == nil || b["host.psi.cpu.some"] == nil {
		t.Fatalf("72 h: no band")
	}
	h := b["host.psi.cpu.some"]
	if !h.ok[5] || h.lo[5] != 5 || h.hi[5] != 5 {
		t.Fatalf("hour 5 = %v %v %v, want 5..5", h.ok[5], h.lo[5], h.hi[5])
	}
}

// fakeStream: a launcher whose server prints lines, then blocks until the context is cancelled.
type fakeStream struct {
	lines  []string
	req    bytes.Buffer
	killed chan struct{}
	waited bool
}

type nopWC struct{ w *bytes.Buffer }

func (n nopWC) Write(p []byte) (int, error) { return n.w.Write(p) }
func (n nopWC) Close() error                { return nil }

func (f *fakeStream) launch(ctx context.Context) (io.WriteCloser, io.Reader, func() error, error) {
	pr, pw := io.Pipe()
	go func() {
		for _, l := range f.lines {
			if _, err := pw.Write([]byte(l + "\n")); err != nil {
				return
			}
		}
	}()
	go func() {
		<-ctx.Done() // a live stream never ends on its own: only killing it does
		close(f.killed)
		pw.CloseWithError(ctx.Err())
	}()
	return nopWC{&f.req}, pr, func() error { f.waited = true; return nil }, nil
}

func TestFetchBucketsStopsAfterBackfill(t *testing.T) {
	key := filepath.Join(t.TempDir(), "key")
	os.WriteFile(key, []byte("k"), 0o600)
	bs3 := hourly(3)
	b1, _ := json.Marshal(serverMsg{Kind: "backfill", Buckets: bs3[:2], More: true})
	b2, _ := json.Marshal(serverMsg{Kind: "backfill", Buckets: bs3[2:]})
	f := &fakeStream{killed: make(chan struct{}), lines: []string{`{"kind":"ping","t":1,"rx":1}`, string(b1), string(b2), `{"kind":"frame","frame":{"seq":1,"t":5}}`}}
	c := newServerClientWith(f.launch, key)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	bs, err := c.FetchBuckets(ctx, 30*86400, 3600, bandNames)
	if err != nil || len(bs) != 3 || bs[2].T != bs3[2].T {
		t.Fatalf("FetchBuckets = %d buckets, %v", len(bs), err)
	}
	select {
	case <-f.killed:
	case <-time.After(2 * time.Second):
		t.Fatal("process not killed after the backfill")
	}
	if !f.waited {
		t.Fatal("wait not called")
	}
	var req serverRequest
	if json.Unmarshal(bytes.TrimSpace(f.req.Bytes()), &req) != nil || req.FromSeq != 0 || req.Range != 30*86400 || req.Step != 3600 ||
		!slices.Equal(req.Series, []string{"host.psi.cpu.some", "probe.internet_ms", "probe.watcher_rx"}) {
		t.Fatalf("request = %q", f.req.String())
	}
	// An error line ends the fetch with that error.
	f = &fakeStream{killed: make(chan struct{}), lines: []string{`{"kind":"error","msg":"history: boom"}`}}
	c = newServerClientWith(f.launch, key)
	if _, err := c.FetchBuckets(ctx, 30*86400, 3600, nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error line: err = %v", err)
	}
}

func TestRoseVersusBeforeEmptyBefore(t *testing.T) {
	var fs []serverFrame
	for i := range 300 {
		fs = append(fs, procFrame(10_000+int64(i), 20))
	}
	d := buildData(ServerView{Frames: fs}, false)
	got, _, before, _ := RoseVersusBefore(d, 10_000, 10_300) // the 5 min before lie outside the data
	if before != 0 {
		t.Fatalf("before = %v frames, want 0", before)
	}
	if len(got) == 0 || got[0].Before != 0 {
		t.Fatalf("got %+v", got)
	}
	if _, _, before, _ = RoseVersusBefore(d, 10_100, 10_300); before != 100 { // 100 s of the 200 s before
		t.Fatalf("partial before = %v, want 100", before)
	}
}

// The backfill's last hourly bucket is still in progress: the live frames inside it must be kept, the bucket must end
// where they begin, and older ring frames the buckets already cover are dropped. The frames roll into hour-sized points
// (rolling): 358201..359999 is one point of 1799 frames, 360000 opens the next, so 3 buckets + 2 points.
func TestBucketFrameHandover(t *testing.T) {
	now := int64(100 * 3600)
	b := func(t0, n int64) serverBucket {
		return serverBucket{T: t0, Step: 3600, Series: map[string]serverAgg{"self.cpu": {Min: 1, Max: 1, Sum: float64(n), Count: int(n)}}}
	}
	bs := []serverBucket{b(now-2*3600, 3600), b(now-3600, 3600), b(now/3600*3600-1800, 1200)}
	bs[2].T = now - 1800 // in progress since 30 min, backfilled 10 min ago
	var fs []serverFrame
	for t0 := now - 4000; t0 <= now; t0++ { // ring older than the last bucket's start, then live
		f := serverFrame{T: t0}
		f.Self.CPU = 2
		fs = append(fs, f)
	}
	d := buildData(ServerView{Buckets: bs, Frames: fs}, false)
	if len(d.Ts) != 3+2 {
		t.Fatalf("points = %d, want 3 buckets + 2 rolled points", len(d.Ts))
	}
	if d.Ts[3] != now-1800+1 || d.Ts[4] != now || d.N[3] != 1799 || d.N[4] != 1 || d.Step[3] != 1799 || d.Step[4] != 1 || !d.Rolled {
		t.Fatalf("points at %v, N %v, step %v, rolled %v", d.Ts[3:], d.N[3:], d.Step[3:], d.Rolled)
	}
	if d.Step[2] != 1 {
		t.Fatalf("last bucket step = %d, want it cut to 1 s where the frames begin", d.Step[2])
	}
	if !slices.IsSorted(d.Ts) {
		t.Fatal("times not sorted")
	}
	if needsRefill(ServerView{Buckets: bs, Frames: fs}) {
		t.Fatal("refill asked although the frames overlap the backfill")
	}
	if !needsRefill(ServerView{Buckets: bs[:1], Frames: fs[len(fs)-60:]}) {
		t.Fatal("no refill for a hole between the backfill and the ring")
	}
}

func TestOutOfBandWholeHours(t *testing.T) {
	hb := &hourBand{}
	for h := range 24 {
		hb.lo[h], hb.hi[h], hb.ok[h] = 1, 2, true
	}
	a := chart.Axis{T0: 0, T1: 3 * 3600, X0: 0, X1: 30} // 10 columns per hour
	cols := make([]chart.Column, 30)
	for k := range cols {
		cols[k] = chart.Column{Mean: 1.5, N: 1}
	}
	cols[3].Mean = 50                                                                 // one high column: the hour's mean (6.35) is out of band
	cols[15], cols[16] = chart.Column{Mean: 2.4, N: 1}, chart.Column{Mean: 0.6, N: 1} // outside each, mean 1.5 in band
	out := outOfBandHours(cols, a, hb, time.UTC)
	for k, o := range out {
		if o != (k < 10) {
			t.Fatalf("column %d marked %v", k, o)
		}
	}
}

// BenchmarkBuildData: one rebuild of a full 60-min view (3600 frames, 15 cgroups, 100 processes each).
func BenchmarkBuildData(b *testing.B) {
	v := ServerView{}
	for i := range 3600 {
		f := serverFrame{T: 1_800_000_000 + int64(i)}
		ms := 12.5
		f.Probes.InternetMs, f.Probes.WatcherMs = &ms, &ms
		for c := range 15 {
			f.Cgroups = append(f.Cgroups, serverCgroup{Kind: "container", Name: fmt.Sprintf("c%02d", c), CPU: float64(c), MemAnon: uint64(c) << 20})
		}
		for p := range 100 {
			f.Procs = append(f.Procs, serverProc{PID: p, Comm: fmt.Sprintf("proc%03d", p), Group: fmt.Sprintf("c%02d", p%15), CPU: float64(p % 7), RSS: uint64(p) << 20})
		}
		v.Frames = append(v.Frames, f)
	}
	b.ResetTimer()
	for b.Loop() {
		buildData(v, false)
	}
}

// Appending frames step by step gives the same data as one full build.
func TestBuilderAppendMatchesFull(t *testing.T) {
	now := int64(100 * 3600)
	v := demoView(now, 7*86400, 3600)
	full := buildData(v, false)
	part := v
	part.Frames = v.Frames[:1000]
	b := (*dataBuilder)(nil).update(part, false)
	for i := 1000; i < len(v.Frames); i += 250 {
		part.Frames = v.Frames[:min(i+250, len(v.Frames))]
		b = b.update(part, false)
	}
	inc := b.finish()
	if !slices.Equal(inc.Ts, full.Ts) || !slices.Equal(inc.Step, full.Step) || len(inc.Series) != len(full.Series) {
		t.Fatalf("incremental %d points, full %d", len(inc.Ts), len(full.Ts))
	}
	for name, c := range full.Series {
		if ic := inc.Series[name]; ic == nil || len(ic.Mean) != len(c.Mean) {
			t.Fatalf("%s differs", name)
		}
	}
	if len(inc.Sessions) != len(full.Sessions) || len(inc.Events) != len(full.Events) {
		t.Fatalf("sessions %d/%d events %d/%d", len(inc.Sessions), len(full.Sessions), len(inc.Events), len(full.Events))
	}
}

// BenchmarkAppendFrame: the per-second cost once the builder holds an hour (one new frame, then finish).
func BenchmarkAppendFrame(b *testing.B) {
	var all []serverFrame
	for i := range 7200 {
		f := serverFrame{T: 1_800_000_000 + int64(i)}
		for c := range 15 {
			f.Cgroups = append(f.Cgroups, serverCgroup{Kind: "container", Name: fmt.Sprintf("c%02d", c), CPU: float64(c)})
		}
		for p := range 100 {
			f.Procs = append(f.Procs, serverProc{PID: p, Comm: fmt.Sprintf("proc%03d", p), Group: fmt.Sprintf("c%02d", p%15), CPU: float64(p % 7)})
		}
		all = append(all, f)
	}
	reset := func() (*dataBuilder, int) {
		return (*dataBuilder)(nil).update(ServerView{Frames: all[:3600]}, false), 3600
	}
	bl, i := reset()
	for b.Loop() {
		if i == len(all) {
			b.StopTimer()
			bl, i = reset()
			b.StartTimer()
		}
		i++
		bl = bl.update(ServerView{Frames: all[i-3600 : i]}, false)
		bl.finish()
	}
}

var goldenFiles = []string{"series-golden.json", "series-golden-win.json"} // The server's and this computer's

type goldenFile struct {
	Frame  serverFrame        `json:"frame"`
	Series map[string]float64 `json:"series"`
}

func readGolden(t *testing.T, name string) (goldenFile, []byte) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "daybook", "store", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var g goldenFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g, b
}

// TestFrameSeriesMatchesRollup reads daybook's golden frames and the series its rollup makes from them.
func TestFrameSeriesMatchesRollup(t *testing.T) {
	for _, name := range goldenFiles {
		g, _ := readGolden(t, name)
		got := map[string]float64{}
		frameSeries(&g.Frame, true, func(n string, v float64) { got[n] = v })
		if !maps.Equal(got, g.Series) {
			for n, v := range g.Series {
				if w, ok := got[n]; !ok || w != v {
					t.Errorf("%s: %s: window %v (present %v), daybook %v", name, n, w, ok, v)
				}
			}
			for n := range got {
				if _, ok := g.Series[n]; !ok {
					t.Errorf("%s: %s: only in the window", name, n)
				}
			}
		}
	}
}

// Free space that was not read is not "0 bytes free"; a full disk is.
func TestRootFreeUnknownWritesNoPoint(t *testing.T) {
	for _, total := range []uint64{0, 100} {
		f, got := serverFrame{}, false
		f.Host.RootTotal = total
		frameSeries(&f, true, func(n string, _ float64) { got = got || n == "host.root.free" })
		if got != (total != 0) {
			t.Errorf("total %d: point %v", total, got)
		}
	}
}

// TestWinMirrorFieldForField: the golden Windows frame's win and process GPU detail survive the window's mirror types
// unchanged, so no field or JSON tag is missing.
func TestWinMirrorFieldForField(t *testing.T) {
	_, b := readGolden(t, "series-golden-win.json")
	var raw struct {
		Frame struct {
			Win   json.RawMessage   `json:"win"`
			Procs []json.RawMessage `json:"procs"`
		} `json:"frame"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	same := func(what string, in json.RawMessage, v any) {
		var want, got any
		out, _ := json.Marshal(v)
		json.Unmarshal(in, &want)
		json.Unmarshal(out, &got)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %s\nwant %s", what, out, in)
		}
	}
	var w serverWin
	if err := json.Unmarshal(raw.Frame.Win, &w); err != nil {
		t.Fatal(err)
	}
	same("win", raw.Frame.Win, w)
	for i, p := range raw.Frame.Procs {
		var full struct {
			serverProc
			Cmdline string `json:"cmdline"` // not mirrored: daybook streams no command lines
		}
		if err := json.Unmarshal(p, &full); err != nil {
			t.Fatal(err)
		}
		same(fmt.Sprintf("proc %d", i), p, full)
	}
}

// TestFrameSeriesSaturationOnlyWhenOK: a stuck PDH collect gives no saturation or per-core series, a nil
// context-switch rate none, and no win.on_ac; GPU and network stay.
func TestFrameSeriesSaturationOnlyWhenOK(t *testing.T) {
	g, _ := readGolden(t, "series-golden-win.json")
	g.Frame.Win.SatState = "pdh: stuck since 2026-10-31T12:00:00Z"
	got := map[string]float64{}
	frameSeries(&g.Frame, true, func(n string, v float64) { got[n] = v })
	for n := range got {
		for _, p := range []string{"win.disk.", "win.hard_faults", "win.commit.", "win.run_queue", "win.cpu.", "win.ctx_switches", "cpu.core"} {
			if strings.HasPrefix(n, p) {
				t.Errorf("stuck PDH gave %s", n)
			}
		}
	}
	for _, n := range []string{"gpu.nvidia.temp", "net.firefox.exe.up"} {
		if _, ok := got[n]; !ok {
			t.Errorf("no %s", n)
		}
	}
	if _, ok := got["win.on_ac"]; ok {
		t.Error("stuck PDH gave win.on_ac")
	}
	g.Frame.Win.SatState, g.Frame.Win.CtxSwitches = "ok", nil
	clear(got)
	frameSeries(&g.Frame, true, func(n string, v float64) { got[n] = v })
	if _, ok := got["win.on_ac"]; !ok {
		t.Error("ok PDH gave no win.on_ac")
	}
	if _, ok := got["win.ctx_switches"]; ok {
		t.Error("nil context-switch rate gave a series")
	}
}

// TestFrameTopLocal: a local frame ranks io, gpu and gpumem too (gpumem summed over adapters, without names that
// hold none); a server frame ranks cpu and rss only.
func TestFrameTopLocal(t *testing.T) {
	g, _ := readGolden(t, "series-golden-win.json")
	top := frameTop(&g.Frame)
	names := func(l []serverTopEntry) (out []string) {
		for _, e := range l {
			out = append(out, e.Name)
		}
		return out
	}
	if got := names(top["gpumem"]); !slices.Equal(got, []string{"firefox/firefox.exe", "JellyfinServer/jellyfin.exe"}) || top["gpumem"][0].Sum != 1<<30+164<<20 {
		t.Errorf("gpumem top %v %+v", got, top["gpumem"])
	}
	if got := names(top["io"]); len(got) != 3 || got[0] != "firefox/firefox.exe" || top["io"][0].Sum != 5120 {
		t.Errorf("io top %+v", top["io"])
	}
	if got := top["gpu"]; len(got) != 3 || got[0].Name != "firefox/firefox.exe" || got[0].Sum != 13 {
		t.Errorf("gpu top %+v", got)
	}
	h, _ := readGolden(t, "series-golden.json")
	if top := frameTop(&h.Frame); len(top) != 2 || top["cpu"] == nil || top["rss"] == nil {
		t.Errorf("server top resources %v", slices.Collect(maps.Keys(top)))
	}
}

func TestProcOtherIncludesBelowTopN(t *testing.T) {
	f := serverFrame{T: 100, Procs: []serverProc{{Comm: "a", Group: "g", CPU: 10}, {Comm: "b", Group: "g", CPU: 5}},
		Other: serverProcOther{CPU: 7, Count: 30}}
	d := buildData(ServerView{Frames: []serverFrame{f}}, true)
	layers, other := StackTopN(d, "proc.cpu", 1)
	if len(layers) != 1 || other.Mean[0] != 5+7 {
		t.Fatalf("layers %d, other %v; want b (5) + host.procs.other.cpu (7)", len(layers), other.Mean)
	}
	if _, other = StackTopN(d, "cg.cpu", 1); other.Mean[0] != 0 {
		t.Fatalf("cgroup other %v picked up the process remainder", other.Mean)
	}
}

func TestLastingStates(t *testing.T) {
	f := serverFrame{T: 1}
	f.Probes.MountState = "idle"
	v := ServerView{Frames: []serverFrame{f}}
	if got := lastingStates(v); got != nil {
		t.Fatalf("idle: %q", got)
	}
	f.Probes.MountState, f.Self.Paused = "stuck since 14:02", true
	v.Frames = append(v.Frames, f)
	if got := lastingStates(v); !slices.Equal(got, []string{"mount probe stuck since 14:02", "recording paused (disk low)"}) {
		t.Fatalf("got %q", got)
	}
}

func TestProcScanSecFromNewestFrame(t *testing.T) {
	var v ServerView
	if procScanSec(v) != 0 {
		t.Fatal("no frames: 0")
	}
	v.Frames = []serverFrame{{}, {Self: serverSelf{ProcScanSec: 5}}}
	if got := procScanSec(v); got != 5 {
		t.Fatalf("procScanSec = %d, want 5", got)
	}
}

// ---------- local tab ----------

// lapView: n one-second local frames ending now, each a copy of daybook's golden local frame; mod edits frame i.
func lapView(t *testing.T, n int, mod func(f *serverFrame, i int)) ServerView {
	t.Helper()
	_, raw := readGolden(t, "series-golden-win.json")
	var g struct {
		Frame json.RawMessage `json:"frame"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	// Freeze the view's clock for the whole test: frames end at now, and a wall-clock second ticking between two draws
	// shifts the axis (TestPlotRightClickOpensMenu failed a release this way). A clock a caller already pinned is kept.
	at, old := wallNow(), wallNow
	t.Cleanup(func() { wallNow = old })
	wallNow = func() time.Time { return at }
	now := at.Unix()
	v := ServerView{State: "live", AgeSec: 1}
	for i := range n {
		var f serverFrame
		if err := json.Unmarshal(g.Frame, &f); err != nil {
			t.Fatal(err)
		}
		f.T, f.Seq = now-int64(n-1-i), uint64(i+1)
		if mod != nil {
			mod(&f, i)
		}
		v.Frames = append(v.Frames, f)
	}
	v.FrameCount, v.LastSeq = n, uint64(n)
	return v
}

// lapUI shows v on the local tab (60 min) in the given view, through the demo path so no client runs.
func lapUI(t *testing.T, v ServerView, view int) (*ui, *srvTab) {
	t.Helper()
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	s := u.hosts[1].tab
	s.rangeSec, s.lview, s.byProc = 3600, view, false
	s.demo, s.demoKey = &v, [2]int64{3600, 1}
	u.tab = tabLocal
	return u, s
}

// legendOf is the legend text the last frame drew for chart slot idx ("" when none drew).
func legendOf(s *srvTab, idx int) string {
	for _, d := range s.drawn {
		if d.idx == idx {
			return strings.Join(d.legend, " | ")
		}
	}
	return ""
}

func TestLocalStacksUseGroups(t *testing.T) {
	u, s := lapUI(t, lapView(t, 300, nil), lvOverview)
	u.settings.Proc.Names = "technical" // the layer keys as text: by process is group/comm
	drawFrames(u, 2)
	cpu, mem := legendOf(s, ovCPU), legendOf(s, ovMem)
	if !strings.Contains(cpu, "CPU by group") || !strings.Contains(cpu, "■ firefox ") || strings.Contains(cpu, "firefox.exe") {
		t.Fatalf("CPU legend %q", cpu)
	}
	if !strings.Contains(mem, "Memory by group") || !strings.Contains(mem, "■ JellyfinServer ") {
		t.Fatalf("memory legend %q", mem)
	}
	s.byProc = true
	drawFrames(u, 1)
	if cpu := legendOf(s, ovCPU); !strings.Contains(cpu, "CPU by process") || !strings.Contains(cpu, "firefox/firefox.exe") {
		t.Fatalf("by process: CPU legend %q", cpu)
	}
	if strings.Contains(legendOf(s, ovCPU), "cgroup") {
		t.Fatal("the local says cgroup")
	}
}

// A 5-min hole (a sleep) is a run of empty columns in every chart's input, never zeros.
func TestGapDrawsAsBreak(t *testing.T) {
	v := lapView(t, 900, nil)
	v.Frames = append(v.Frames[:300], v.Frames[600:]...)
	u, s := lapUI(t, v, lvCPU)
	drawFrames(u, 2)
	a := s.axis
	gx := a.BinCol(v.Frames[299].T + 150) // the column of a bin: columns between bins are empty by design
	dx := a.BinCol(v.Frames[0].T + 10)
	if float32(a.X(v.Frames[300].T)-a.X(v.Frames[299].T)) <= s.gapPx() {
		t.Fatal("the hole is not wider than the gap threshold")
	}
	if c := s.env("host.cpu.busy_core"); c[gx].N != 0 || c[dx].N == 0 {
		t.Fatalf("busy column in the hole %+v, before %+v", c[gx], c[dx])
	}
	if st := s.stack("cg.cpu", 6); st.has[gx] || !st.has[dx] {
		t.Fatal("stack has a point in the hole")
	}
	cells := heatCells(s, []string{"cpu.core0.util"}, 0, 100)
	if cells[0][gx] != 0 || cells[0][dx] == 0 {
		t.Fatalf("heat cell in the hole %d, before %d", cells[0][gx], cells[0][dx])
	}
}

func TestRoseVersusBeforeNet(t *testing.T) {
	v := lapView(t, 600, func(f *serverFrame, i int) {
		if i < 300 {
			f.Win.Net[1].Up = 1e5 // jellyfin.exe uploads 0.1 MB/s, then 2 MB/s
		}
	})
	d := buildData(v, false)
	got, _, before, _ := RoseVersusBefore(d, v.Frames[300].T, v.Frames[599].T+1)
	if before != 300 {
		t.Fatalf("before %v", before)
	}
	var net []Contributor
	for _, c := range got {
		if c.Resource == "net" {
			net = append(net, c)
		}
	}
	if len(net) != 2 || net[0].Name != "jellyfin.exe" || net[0].Value != 2e6+3000 || net[0].Before != 1e5+3000 {
		t.Fatalf("net ranking %+v", net)
	}
	h, _ := readGolden(t, "series-golden.json")
	h.Frame.T = 1
	at, _ := RangeQuery(buildData(ServerView{Frames: []serverFrame{h.Frame}}, false), 0, 10)
	if slices.ContainsFunc(at, func(c Contributor) bool { return c.Resource == "net" }) {
		t.Fatal("server got net contributors")
	}
}

func TestUnattributedShareShown(t *testing.T) {
	u, s := lapUI(t, lapView(t, 300, nil), lvOverview)
	drawFrames(u, 2)
	side := strings.Join(s.sideLines, "\n")
	if !strings.Contains(side, "unattributed: 0.08 % of host CPU") {
		t.Fatalf("side panel:\n%s", side)
	}
	if strings.Contains(side, "session bar") || !strings.Contains(side, "This computer") {
		t.Fatalf("remote text on this computer's side panel:\n%s", side)
	}
	s.pinT = s.data.Ts[100]
	drawFrames(u, 1)
	side = strings.Join(s.sideLines, "\n")
	for _, w := range []string{"unattributed: 0.08 % of host CPU", "I/O", "GPU", "Network", "jellyfin.exe"} {
		if !strings.Contains(side, w) {
			t.Fatalf("pinned side panel lacks %q:\n%s", w, side)
		}
	}
}

func TestCollectorStartOnEventLane(t *testing.T) {
	v := lapView(t, 300, func(f *serverFrame, i int) {
		if i == 100 {
			f.Events = []serverEvent{{T: f.T, Kind: "collector-start", Text: "previous health 5 s old"}}
		}
	})
	u, s := lapUI(t, v, lvOverview)
	drawFrames(u, 1)
	s.hoverX, s.hoverY, s.hoverChart = s.axis.X(v.Frames[100].T), 20, chEvents
	drawFrames(u, 1)
	if l := legendOf(s, chEvents); !strings.Contains(l, "collector-start") {
		t.Fatalf("event lane legend %q", l)
	}
}

func TestThrottleLaneRows(t *testing.T) {
	v := lapView(t, 60, nil) // the golden throttle mask 0x44: software power cap and hardware thermal
	names, labels := throttleRows(buildData(v, false))
	if !slices.Equal(labels, []string{"software power cap", "hardware thermal"}) ||
		!slices.Equal(names, []string{"gpu.nvidia.throttle.sw_power_cap", "gpu.nvidia.throttle.hw_thermal"}) {
		t.Fatalf("rows %v %v", names, labels)
	}
	u, s := lapUI(t, v, lvGPU)
	drawFrames(u, 2)
	if l := legendOf(s, gpuNvThrottle); !strings.Contains(l, "Throttle reasons") || strings.Contains(l, "idle, not polled") {
		t.Fatalf("throttle legend %q", l)
	}
	// Rolled up, a row's value is the fraction of time the reason was set.
	b := serverBucket{T: 0, Step: 3600, Series: map[string]serverAgg{"host.cpu.user": {Count: 3600},
		"gpu.nvidia.throttle.idle": {Min: 0, Max: 1, Sum: 900, Count: 3600}, "gpu.nvidia.throttle.hw_slowdown": {Count: 3600}}}
	d := buildData(ServerView{Buckets: []serverBucket{b}}, false)
	if _, l := throttleRows(d); !slices.Equal(l, []string{"idle"}) || d.Series["gpu.nvidia.throttle.idle"].Mean[0] != 0.25 {
		t.Fatalf("bucket rows %v", l)
	}
}

func TestLocalProcSeriesWithoutToggle(t *testing.T) {
	d := buildData(lapView(t, 10, nil), false)
	for _, n := range []string{"proc.firefox/firefox.exe.gpumem.nvidia", "proc.firefox/firefox.exe.io", "proc.firefox/firefox.exe.gpu",
		"proc.firefox/firefox.exe.gpu.intel"} {
		if d.Series[n] == nil {
			t.Errorf("no %s without the toggle", n)
		}
	}
	for _, n := range []string{"proc.firefox/firefox.exe.cpu", "proc.firefox/firefox.exe.rss"} {
		if d.Series[n] != nil {
			t.Errorf("%s kept without the toggle", n)
		}
	}
	for _, fam := range []string{"proc.gpumem.nvidia", "proc.io", "proc.gpu"} {
		if l, _ := StackTopN(d, fam, 6); len(l) == 0 {
			t.Errorf("%s stack empty", fam)
		}
	}
	b := serverBucket{T: 0, Step: 60, Series: map[string]serverAgg{"host.cpu.user": {Count: 60},
		"proc.a/b.exe.gpumem.intel": {Min: 1, Max: 1, Sum: 60, Count: 60}, "proc.a/b.exe.cpu": {Min: 1, Max: 1, Sum: 60, Count: 60}}}
	if d := buildData(ServerView{Buckets: []serverBucket{b}}, false); d.Series["proc.a/b.exe.gpumem.intel"] == nil || d.Series["proc.a/b.exe.cpu"] != nil {
		t.Error("bucket allow-list")
	}
	for n, want := range map[string]bool{"proc.g/x.io": true, "proc.g/x.gpu": true, "proc.g/x.gpu.nvidia": true, "proc.g/x.gpumem.intel": true,
		"proc.g/x.cpu": false, "proc.g/x.rss": false, "proc.g/x.gpux": false, "proc.g/x.gpumem": false, "host.cpu.user": false} {
		if localProcSeries(n) != want {
			t.Errorf("localProcSeries(%q) != %v", n, want)
		}
	}
}

func TestGPUBlocksPerAdapter(t *testing.T) {
	v := lapView(t, 300, func(f *serverFrame, i int) {
		f.Procs = append(f.Procs, serverProc{PID: 20, Comm: "teams.exe", Group: "teams", CPU: 1, RSS: 1 << 20, GPU: 9,
			GPUs: []serverProcGPU{{Key: "intel", Util: 9, Kind: "3d", Mem: 8 << 20}}})
	})
	u, s := lapUI(t, v, lvGPU)
	u.settings.Proc.Names = "technical" // the layer keys as text
	s.gpuByProc = true
	drawFrames(u, 2)
	intel, nv, nvMem := legendOf(s, gpuIntel), legendOf(s, gpuNvLoad), legendOf(s, gpuNvMem)
	if !strings.Contains(intel, "teams/teams.exe") {
		t.Fatalf("Intel block %q", intel)
	}
	if strings.Contains(nv, "teams") || strings.Contains(nvMem, "teams") {
		t.Fatalf("NVIDIA block shows an Intel-only process: %q / %q", nv, nvMem)
	}
	if !strings.Contains(nv, "firefox/firefox.exe") || !strings.Contains(nv, "videodecode") {
		t.Fatalf("NVIDIA by process lacks firefox and its engine kind: %q", nv)
	}
	if !strings.Contains(nvMem, "JellyfinServer/jellyfin.exe") || !strings.Contains(nvMem, "of 8.0 GiB") {
		t.Fatalf("NVIDIA memory %q", nvMem)
	}
	// The adapter leads, per-process allocations are lines (no stack, no mode entry) and have no "other" sum.
	ad, jf := strings.Index(nvMem, "adapter dedicated in use"), strings.Index(nvMem, "jellyfin.exe")
	if ad < 0 || ad > jf || strings.Contains(nvMem, "■ other") || strings.Contains(nvMem, "as lines") || strings.Contains(nvMem, "as stack") {
		t.Fatalf("NVIDIA memory legend order or entries %q", nvMem)
	}
	for _, d := range s.drawn {
		if d.idx == gpuNvMem && !d.lines {
			t.Fatal("NVIDIA memory drawn as a stack")
		}
	}
	s.gpuByProc = false
	drawFrames(u, 1)
	if nv := legendOf(s, gpuNvLoad); !strings.Contains(nv, "■ 3d ") || !strings.Contains(nv, "■ videoencode ") {
		t.Fatalf("NVIDIA by engine %q", nv)
	}
}

func TestEveryViewHoverLastChart(t *testing.T) {
	for view, slots := range viewSlots {
		seen := map[int]bool{}
		for _, i := range slots {
			if i < 0 || i >= nCharts || seen[i] {
				t.Fatalf("view %d: slot %d out of range or shared", view, i)
			}
			seen[i] = true
		}
		if slots[len(slots)-1] != chEvents {
			t.Fatalf("view %d: the events lane is not last", view)
		}
		for _, hover := range []int{slots[len(slots)-2], chEvents} {
			u, s := lapUI(t, lapView(t, 300, nil), view)
			drawFrames(u, 1)
			s.hoverX, s.hoverY, s.hoverChart = (s.axis.X0+s.axis.X1)/2, 25, hover
			drawFrames(u, 2)
			var got []int
			for _, d := range s.drawn {
				got = append(got, d.idx)
			}
			slices.Sort(got) // fixed-height charts lay out before flexed ones
			if !slices.Equal(got, slices.Sorted(slices.Values(slots))) {
				t.Fatalf("view %d hover %d: drew slots %v, want each of %v once", view, hover, got, slots)
			}
		}
	}
}

func TestHeatStripRowsPerCore(t *testing.T) {
	v := lapView(t, 120, func(f *serverFrame, i int) {
		f.Win.Cores = nil
		for k := range 16 {
			f.Win.Cores = append(f.Win.Cores, serverCore{Util: float64(k) * 6, PerfPct: 100})
		}
	})
	u, s := lapUI(t, v, lvCPU)
	drawFrames(u, 2)
	names := coreNames(s.data, "util")
	if len(names) != 16 || names[0] != "cpu.core0.util" || names[10] != "cpu.core10.util" || names[15] != "cpu.core15.util" {
		t.Fatalf("names %v", names)
	}
	x := s.axis.X(v.Frames[60].T) - s.axis.X0
	cells := heatCells(s, names, 0, 100)
	for k := 1; k < 16; k++ {
		if cells[k][x] <= cells[k-1][x] {
			t.Fatalf("row %d level %d not above row %d's %d", k, cells[k][x], k-1, cells[k-1][x])
		}
	}
	delete(s.data.Series, "cpu.core5.util")
	clear(s.envs)
	cells = heatCells(s, names, 0, 100)
	if len(cells) != 16 || slices.ContainsFunc(cells[5], func(l uint8) bool { return l != 0 }) || cells[6][x] == 0 {
		t.Fatal("a missing core is not a blank row")
	}
	drawFrames(u, 1)
}

func TestGPUViewIdleState(t *testing.T) {
	v := lapView(t, 300, func(f *serverFrame, i int) {
		g := &f.Win.GPU[3]
		g.TempC, g.PowerW, g.PowerLimitW, g.ClockMHz, g.MemClockMHz, g.VideoClockMHz, g.MaxClockMHz = nil, nil, nil, nil, nil, nil, nil
		g.MemCtlPct, g.EncPct, g.DecPct, g.PState, g.Throttle = nil, nil, nil, nil, 0
	})
	u, s := lapUI(t, v, lvGPU)
	drawFrames(u, 2)
	for _, i := range []int{gpuNvTemp, gpuNvClock, gpuNvEnc, gpuNvThrottle} {
		l := legendOf(s, i)
		if !strings.Contains(l, "idle, not polled") || strings.Contains(l, "■") {
			t.Fatalf("slot %d legend %q", i, l)
		}
	}
	if l := legendOf(s, gpuNvLoad); strings.Contains(l, "idle, not polled") {
		t.Fatalf("load (PDH) is not NVML: %q", l)
	}
	u2, s2 := lapUI(t, lapView(t, 300, nil), lvGPU)
	drawFrames(u2, 2)
	if l := legendOf(s2, gpuNvTemp); strings.Contains(l, "idle") || !strings.Contains(l, "■ temperature 55.0") {
		t.Fatalf("polled: %q", l)
	}
}

func TestLocalRangesMaxSevenDays(t *testing.T) {
	label := func(s *srvTab) (out []string) {
		for _, i := range s.shownRanges() {
			out = append(out, serverRanges[i].label)
		}
		return out
	}
	if got := label(newLocalSrvTab(3600)); !slices.Equal(got, []string{"5 min", "15 min", "30 min", "60 min", "3 h", "6 h", "12 h", "24 h", "7 d"}) {
		t.Fatalf("local ranges %v", got)
	}
	if got := label(newSrvTab(3600)); len(got) != 11 || got[9] != "15 d" || got[10] != "30 d" {
		t.Fatalf("remote ranges %v", got)
	}
}

func TestViewsShareAxisAndPin(t *testing.T) {
	u, s := lapUI(t, lapView(t, 600, nil), lvOverview)
	drawFrames(u, 1)
	pin := s.axis.T((s.axis.X0 + s.axis.X1) / 2)
	s.pinT, s.selA, s.selB = pin, 0, 0
	a0 := s.axis
	for _, view := range []int{lvGPU, lvCPU, lvOverview} {
		s.lview = view
		drawFrames(u, 1)
		// T1 may move one bin when the wall clock crosses a boundary between draws, and X0 is each view's own gutter;
		// the rest must not move.
		if s.pinT != pin || s.axis.Bin != a0.Bin || abs(int(s.axis.T1-a0.T1)) > int(a0.Bin) || s.axis.X1 != a0.X1 {
			t.Fatalf("view %d: pin %d (want %d), axis %+v vs %+v", view, s.pinT, pin, s.axis, a0)
		}
	}
}

// BenchmarkLocalBuildData: a full rebuild of a 60-min local view (60 groups, 120 process names drifting through
// the top 20, 16 cores, both GPUs). Budget: 250 ms per rebuild, serverData about 52 MB
// (measured: 906 series).
func BenchmarkLocalBuildData(b *testing.B) {
	v := localBenchView()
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
	b.ReportMetric(float64(ms1.HeapAlloc-ms0.HeapAlloc)/1e6, "MB-data") // after the loop: b.Loop resets the metrics
	b.ReportMetric(float64(len(d.Series)), "series")
}

func localBenchView() ServerView {
	v := ServerView{}
	ms := func(x float64) *float64 { return &x }
	st := 2
	for i := range 3600 {
		f := serverFrame{T: 1_800_000_000 + int64(i), Win: &serverWin{SatState: "ok", GPUState: "ok", OnAC: true, CtxSwitches: ms(2e4)}}
		f.Host.NCPU = 16
		f.Host.CPU.User, f.Host.CPU.Idle = 10, 88
		for c := range 60 {
			f.Cgroups = append(f.Cgroups, serverCgroup{Kind: "app", Name: fmt.Sprintf("g%02d", c), CPU: float64(c % 9), MemAnon: uint64(c) << 22, IORead: 1})
		}
		for k := range 16 {
			f.Win.Cores = append(f.Win.Cores, serverCore{Util: float64(k), PerfPct: 100})
		}
		f.Win.GPU = []serverGPU{
			{Key: "nvidia", LUID: "0x00000000_0x0000e3f4", Util: 30, Engines: map[string]float64{"3d": 30, "copy": 1, "videodecode": 2, "videoencode": 0, "ofa_0": 0, "security": 0, "vr": 0, "legacyoverlay": 0},
				TempC: ms(50), PowerW: ms(30), PowerLimitW: ms(100), ClockMHz: ms(1200), MemClockMHz: ms(5000), VideoClockMHz: ms(1100), MaxClockMHz: ms(1500),
				MemCtlPct: ms(10), EncPct: ms(0), DecPct: ms(2), PState: &st, Throttle: 4},
			{Key: "intel", LUID: "0x00000000_0x0000d1a2", Util: 5, Engines: map[string]float64{"3d": 5, "copy": 0, "videodecode": 0, "videoprocessing": 0, "legacyoverlay": 0}},
		}
		for p := range 20 {
			f.Win.Net = append(f.Win.Net, serverNetProg{Name: fmt.Sprintf("n%02d.exe", p), Up: 1e4, Down: 1e5})
		}
		for p := range 20 { // the top 20 drift: every 150 s five slots move on, so 120 names pass in the hour
			n := (p + i/150*5) % 120
			pr := serverProc{PID: n, Comm: fmt.Sprintf("p%03d.exe", n), Group: fmt.Sprintf("g%02d", n%60), CPU: float64(p), RSS: uint64(n) << 20, IO: 1000, GPU: float64(p % 4)}
			if n%3 == 0 {
				pr.GPUs = []serverProcGPU{{Key: "nvidia", Util: float64(p % 4), Kind: "3d", Mem: 64 << 20}}
			}
			if n%4 == 0 {
				pr.GPUs = append(pr.GPUs, serverProcGPU{Key: "intel", Util: 1, Kind: "3d", Mem: 16 << 20})
			}
			f.Procs = append(f.Procs, pr)
		}
		v.Frames = append(v.Frames, f)
	}
	return v
}

// Paging (thousands of hard faults per second) must not flatten the disk latency lines.
func TestDiskLatencyNotFlattenedByFaults(t *testing.T) {
	u, s := lapUI(t, lapView(t, 300, func(f *serverFrame, i int) {
		f.Win.HardFaults, f.Win.DiskReadMs, f.Win.DiskWriteMs = 5000, 3, 3
	}), lvOverview)
	drawFrames(u, 2)
	var lat, faults drawnChart
	for _, d := range s.drawn {
		if d.idx == ovLatency {
			lat = d
		}
	}
	if lat.ymax == 0 || lat.ymax > 20 || !strings.Contains(strings.Join(lat.legend, " "), "hard faults/s (CPU view) 5000") {
		t.Fatalf("latency y-max %v, legend %q", lat.ymax, lat.legend)
	}
	s.lview = lvCPU
	drawFrames(u, 1)
	for _, d := range s.drawn {
		if d.idx == cpuFaults {
			faults = d
		}
	}
	if !strings.Contains(strings.Join(faults.legend, " "), "Hard faults (page reads/s)") || faults.ymax < 5000 {
		t.Fatalf("faults chart %+v", faults)
	}
}

// With buckets and frames mixed, every point's bounds are its source bucket's Min/Max or the min and max of the
// frames rolled into it (the last bucket is hourly, so the frames form one or two hour points), both for a full build and
// an incremental one (the lazy Min/Max must not change what the remote draws).
func TestBuilderBoundsMatchSource(t *testing.T) {
	now := int64(100*3600 + 1800) // the last bucket is in progress: the frames after its start are kept
	v := demoView(now, 7*86400, 3600)
	frames := map[int64]map[string]float64{}
	for i := range v.Frames {
		m := map[string]float64{}
		frameSeries(&v.Frames[i], false, func(n string, x float64) {
			if _, ok := m[n]; !ok {
				m[n] = x
			}
		})
		frames[v.Frames[i].T] = m
	}
	check := func(what string, d *serverData) {
		nb := 0
		for i := range d.Ts {
			if i < len(v.Buckets) && d.Ts[i] == v.Buckets[i].T {
				nb++
			}
		}
		if nb != len(v.Buckets) || nb == len(d.Ts) {
			t.Fatalf("%s: %d bucket points of %d", what, nb, len(d.Ts))
		}
		same := func(a, b float64) bool { return a == b || math.IsNaN(a) && math.IsNaN(b) }
		for name, c := range d.Series {
			lo, hi := c.bounds()
			for i, ts := range d.Ts {
				wlo, whi := math.NaN(), math.NaN()
				if i < nb {
					if a, ok := v.Buckets[i].Series[name]; ok && a.Count > 0 {
						wlo, whi = a.Min, a.Max
					}
				} else {
					for t := ts; t < ts+d.Step[i]; t++ {
						if x, ok := frames[t][name]; ok {
							wlo, whi = min(nanOr(wlo, x), x), max(nanOr(whi, x), x)
						}
					}
				}
				if !same(lo[i], wlo) || !same(hi[i], whi) {
					t.Fatalf("%s: %s point %d (t %d): bounds %v..%v, source %v..%v", what, name, i, ts, lo[i], hi[i], wlo, whi)
				}
			}
		}
	}
	check("full", buildData(v, false))
	part := v
	part.Frames = v.Frames[:1000]
	b := (*dataBuilder)(nil).update(part, false)
	for i := 1000; i < len(v.Frames); i += 250 {
		part.Frames = v.Frames[:min(i+250, len(v.Frames))]
		b = b.update(part, false)
	}
	check("incremental", b.finish())
}

// An NVML entry without a LUID gives no util or memory series in the window either.
func TestFrameSeriesNVMLOnlyGPU(t *testing.T) {
	g, _ := readGolden(t, "series-golden-win.json")
	for i := range g.Frame.Win.GPU {
		if g.Frame.Win.GPU[i].Key == "nvidia" {
			g.Frame.Win.GPU[i].LUID, g.Frame.Win.GPU[i].Engines = "", nil
		}
	}
	got := map[string]float64{}
	frameSeries(&g.Frame, true, func(n string, v float64) { got[n] = v })
	for _, s := range []string{"util", "ded_mem", "shared_mem"} {
		if _, ok := got["gpu.nvidia."+s]; ok {
			t.Errorf("NVML-only entry gave %s", s)
		}
	}
	for _, s := range []string{"temp", "pstate", "throttle.idle"} {
		if _, ok := got["gpu.nvidia."+s]; !ok {
			t.Errorf("NVML-only entry lost %s", s)
		}
	}
	if _, ok := got["gpu.intel.util"]; !ok {
		t.Error("intel lost util")
	}
}

func TestYmaxHold(t *testing.T) {
	s := &srvTab{rangeSec: 3600, builder: newDataBuilder(false)}
	s.axis = chart.Axis{T0: 1_800_000_000 - 3600, T1: 1_800_000_000, X0: 0, X1: 1500, Bin: 3}
	if got := s.holdYmax(chCPU, 10, false); got != 10 {
		t.Fatalf("first frame: %v", got)
	}
	if got := s.holdYmax(chCPU, 50, false); got != 50 {
		t.Fatalf("a spike in the newest bin must raise ymax in the same frame: %v", got)
	}
	if got := s.holdYmax(chCPU, 20, false); got != 50 {
		t.Fatalf("ymax fell inside a bin: %v", got)
	}
	s.dataVer++ // a live frame below the held max, same builder
	if got := s.holdYmax(chCPU, 20, false); got != 50 {
		t.Fatalf("a live frame moved ymax: %v", got)
	}
	s.axis.T0, s.axis.T1 = s.axis.T0+3, s.axis.T1+3 // a bin closes
	if got := s.holdYmax(chCPU, 20, false); got != 20 {
		t.Fatalf("ymax must fall at a bin close: %v", got)
	}
	for _, c := range []struct {
		name   string
		change func()
	}{
		{"byProc", func() { s.byProc = !s.byProc }},
		{"view", func() { s.lview = (s.lview + 1) % 3 }},
		{"Bin", func() { s.axis.Bin++ }},
		{"rebuild", func() { s.builder = newDataBuilder(false) }},
		{"range", func() { s.rangeSec *= 2 }},
		{"width", func() { s.axis.X1-- }},
	} {
		s.holdYmax(chCPU, 90, false)
		c.change()
		if got := s.holdYmax(chCPU, 20, false); got != 20 {
			t.Errorf("%s must reset ymax at once: %v", c.name, got)
		}
	}
}

func TestHostCoresSeries(t *testing.T) { // the rollup puts user+system per core and leaves iowait per-second only
	f := serverFrame{Host: serverHost{Cores: []serverCoreCPU{{User: 10, System: 5, IOWait: 7}}}}
	got := map[string]float64{}
	frameSeries(&f, false, func(n string, v float64) { got[n] = v })
	if v, ok := got["cpu.core0.util"]; !ok || v != 15 {
		t.Fatalf("cpu.core0.util = %v (present %v)", v, ok)
	}
	if _, ok := got["cpu.core0.iowait"]; ok {
		t.Fatal("cpu.core0.iowait must not exist")
	}
}

// TestConnectivityBitsMirror: the same cases as daybook's TestConnectivityBits.
func TestConnectivityBitsMirror(t *testing.T) {
	for _, c := range []struct {
		flags           uint32
		internet, local bool
	}{{0x440, true, true}, {0x22, false, true}, {0x40, true, true}, {0, false, false}, {0x3, false, false}} {
		if i, l := connInternet(c.flags), connLocal(c.flags); i != c.internet || l != c.local {
			t.Errorf("%#x: internet %v local %v, want %v %v", c.flags, i, l, c.internet, c.local)
		}
	}
}

// A view whose buckets cover its frames builds columns sized to the points, not to the frames it holds.
func TestColumnsSizedToPoints(t *testing.T) {
	now := int64(1_800_000_000)
	now -= now % 60
	v := ServerView{BucketVer: 1}
	for i := range 360 {
		v.Buckets = append(v.Buckets, serverBucket{T: now - int64(360-i)*60, Step: 60, Series: map[string]serverAgg{
			"host.cpu.user": {Min: 1, Max: 3, Sum: 120, Count: 60}, "host.mem.used": {Min: 5, Max: 5, Sum: 300, Count: 60}}})
	}
	for i := range 3600 {
		f := serverFrame{T: now - 61 - int64(3599-i)}
		f.Host.CPU.User = 2
		v.Frames = append(v.Frames, f)
	}
	d := buildData(v, false)
	if len(d.Ts) != 360 {
		t.Fatalf("points = %d, want the 360 buckets", len(d.Ts))
	}
	for name, c := range d.Series {
		for _, col := range [][]float64{c.Mean, c.Min, c.Max} {
			if cap(col) > len(d.Ts)+61 {
				t.Errorf("%s: capacity %d for %d points", name, cap(col), len(d.Ts))
			}
		}
	}
}

// nanOr is x when v is NaN, else v.
func nanOr(v, x float64) float64 {
	if math.IsNaN(v) {
		return x
	}
	return v
}

// A frame without PDH state (collector start, sleep resume) has OnAC false but says nothing about the power source.
func TestWinSeriesOnACNeedsPDH(t *testing.T) {
	got := func(w serverWin) (float64, bool) {
		var v float64
		var ok bool
		winSeries(&w, func(n string, x float64) {
			if n == "win.on_ac" {
				v, ok = x, true
			}
		})
		return v, ok
	}
	if _, ok := got(serverWin{SatState: "pdh: starting", OnAC: false}); ok {
		t.Error("a frame with no PDH state emitted win.on_ac")
	}
	if v, ok := got(serverWin{SatState: "ok", OnAC: false}); !ok || v != 0 {
		t.Errorf("battery: %v %v", v, ok)
	}
	if v, ok := got(serverWin{SatState: "ok", OnAC: true}); !ok || v != 1 {
		t.Errorf("AC: %v %v", v, ok)
	}
}

// scanRun is a process scan for the back-date tests: its time, the start of its interval, and process g/p's values.
type scanRun struct {
	t, from  int64
	cpu, rss float64
	other    float64
}

// scanFrames are frames t0..t1: each carries the newest scan delivered at or before it (deliver: frame T -> scan), as the
// collector copies it; shed (nil: never) marks the shed seconds.
func scanFrames(t0, t1 int64, first scanRun, deliver map[int64]scanRun, shed func(t int64) bool) []serverFrame {
	cur := first
	var fs []serverFrame
	for t := t0; t <= t1; t++ {
		if sc, ok := deliver[t]; ok {
			cur = sc
		}
		f := rowFrame(t, serverProc{PID: 1, Start: 1, Comm: "p", Group: "g", CPU: cur.cpu, RSS: uint64(cur.rss)})
		f.Other = serverProcOther{CPU: cur.other, Count: 3}
		f.Self.ScanT, f.Self.ScanFromT = cur.t, cur.from
		f.Self.Shed = shed != nil && shed(t)
		fs = append(fs, f)
	}
	return fs
}

// valueAt is series name at second ts.
func valueAt(t *testing.T, d *serverData, name string, ts int64) float64 {
	t.Helper()
	j := d.at(ts)
	if j < 0 || d.Series[name] == nil {
		t.Fatalf("no point at %d for %s", ts, name)
	}
	return d.Series[name].Mean[j]
}

// backdateView: frames 101..121, scans at 110 (from 100, cpu 50) and 120 (from 110, cpu 90); 101..109 copy a scan at 100.
func backdateView() ServerView {
	first := scanRun{t: 100, from: 90, cpu: 10, rss: 500, other: 1}
	return ServerView{Frames: scanFrames(101, 121, first, map[int64]scanRun{
		110: {t: 110, from: 100, cpu: 50, rss: 1000, other: 5},
		120: {t: 120, from: 110, cpu: 90, rss: 2000, other: 9}}, nil)}
}

func checkBackdated(t *testing.T, d *serverData) {
	t.Helper()
	for ts := int64(101); ts <= 121; ts++ {
		want, other := 50.0, 5.0
		if ts > 110 {
			want, other = 90, 9
		}
		if g := valueAt(t, d, "proc.g/p.cpu", ts); g != want {
			t.Errorf("cpu at %d: %v, want %v", ts, g, want)
		}
		if g := valueAt(t, d, scanSeries, ts); g != other {
			t.Errorf("other cpu at %d: %v, want %v", ts, g, other)
		}
		if g := d.Held[d.at(ts)]; g != (ts == 121) {
			t.Errorf("held at %d: %v", ts, g)
		}
	}
}

func TestBackdateRatesToScanInterval(t *testing.T) {
	checkBackdated(t, buildData(backdateView(), true))
	v := backdateView() // before the scan of 120 arrives, 111..119 hold the 110 scan provisionally
	v.Frames = v.Frames[:19]
	d := buildData(v, true)
	for ts := int64(111); ts <= 119; ts++ {
		if g := valueAt(t, d, "proc.g/p.cpu", ts); g != 50 || !d.Held[d.at(ts)] {
			t.Errorf("at %d: cpu %v held %v, want 50 held", ts, g, d.Held[d.at(ts)])
		}
	}
	// incrementally, frame by frame, as the live window builds it
	var b *dataBuilder
	full := backdateView()
	for i := range full.Frames {
		b = b.update(ServerView{Frames: full.Frames[:i+1]}, true)
	}
	checkBackdated(t, b.finish())
}

// The other processes' CPU is a rate like a process's.
func TestBackdateOtherCPU(t *testing.T) {
	d := buildData(backdateView(), true)
	if valueAt(t, d, scanSeries, 105) != 5 || valueAt(t, d, scanSeries, 115) != 9 {
		t.Fatalf("other cpu %v %v", valueAt(t, d, scanSeries, 105), valueAt(t, d, scanSeries, 115))
	}
	if g := valueAt(t, d, "host.procs.other.rss", 105); g != 0 { // a level: as the frames carried it
		t.Fatalf("other rss %v", g)
	}
}

func TestRateProcSeries(t *testing.T) {
	for name, want := range map[string]bool{"proc.g/p.cpu": true, "proc.g/p.io": true, "proc.g/p.io_read": true, "proc.g/p.io_write": true, "proc.g/p.gpu": true,
		"proc.g/p.gpu.nvidia": true, "proc.g/p.rss": false, "proc.g/p.gpumem.nvidia": false, "proc.g/a.gpu.rss": false,
		"cg.app/x.cpu": false, "host.cpu.user": false, scanSeries: true, "host.procs.other.rss": false} {
		if rateProcSeries(name) != want {
			t.Errorf("%s: want %v", name, want)
		}
	}
}

// Levels are point readings at ScanT: held forward from the scan, never written backwards.
func TestBackdateLeavesLevels(t *testing.T) {
	d := buildData(backdateView(), true)
	for ts, want := range map[int64]float64{101: 500, 109: 500, 110: 1000, 119: 1000, 120: 2000, 121: 2000} {
		if g := valueAt(t, d, "proc.g/p.rss", ts); g != want {
			t.Errorf("rss at %d: %v, want %v", ts, g, want)
		}
	}
}

func TestBackdateNoFromT(t *testing.T) {
	v := backdateView()
	for i := range v.Frames {
		v.Frames[i].Self.ScanFromT = 0
	}
	d := buildData(v, true)
	for ts, want := range map[int64]float64{105: 10, 110: 50, 115: 50, 120: 90} {
		if g := valueAt(t, d, "proc.g/p.cpu", ts); g != want {
			t.Errorf("cpu at %d: %v, want %v (nothing back-dated)", ts, g, want)
		}
	}
}

// A scan with no start (after a sleep or a restart) rewrites nothing, but the hold before it ends: no later scan will
// replace those seconds.
func TestBackdateNoFromTClearsHold(t *testing.T) {
	v := backdateView()
	for i := range v.Frames {
		if f := &v.Frames[i]; f.T >= 120 {
			f.Self.ScanFromT = 0
		}
	}
	d := buildData(v, true)
	for ts := int64(111); ts <= 121; ts++ {
		if g := d.Held[d.at(ts)]; g != (ts == 121) {
			t.Errorf("held at %d: %v", ts, g)
		}
		if want := map[bool]float64{true: 50, false: 90}[ts < 120]; valueAt(t, d, "proc.g/p.cpu", ts) != want {
			t.Errorf("cpu at %d: %v, want %v", ts, valueAt(t, d, "proc.g/p.cpu", ts), want)
		}
	}
}

// A process missing from a fresh scan has no rate over the seconds that scan covers: its copies go.
func TestBackdateAbsentProcess(t *testing.T) {
	v := backdateView()
	for i := range v.Frames {
		if f := &v.Frames[i]; f.T < 120 {
			f.Procs = append(f.Procs, serverProc{PID: 2, Start: 1, Comm: "q", Group: "g", CPU: 30})
		}
	}
	d := buildData(v, true)
	for ts := int64(111); ts <= 121; ts++ {
		if g := valueAt(t, d, "proc.g/q.cpu", ts); !math.IsNaN(g) {
			t.Errorf("q at %d: %v, want none", ts, g)
		}
	}
	if g := valueAt(t, d, "proc.g/q.cpu", 110); g != 30 {
		t.Errorf("q in the scan of 110: %v", g)
	}
}

// In a rolled view (60-s buckets) the live frames merge into rolled points that are not back-dated: a rolled point keeps
// its frames' own mean (skew at most 15 s, as in a bucket), and nothing is held.
func TestBackdateRolledPointNotRewritten(t *testing.T) {
	v := backdateView()
	base := v.Frames[0].T / 60 * 60
	v.Buckets = []serverBucket{{T: base - 60, Step: 60, Series: map[string]serverAgg{"host.cpu.user": {Sum: 60, Count: 60, Max: 1, Min: 1}}}}
	d := buildData(v, true)
	if !d.Rolled || len(d.Ts) < 2 {
		t.Fatalf("rolled %v, %d points", d.Rolled, len(d.Ts))
	}
	for j := 1; j < len(d.Ts); j++ {
		sum := 0.0
		for _, f := range v.Frames {
			if f.T >= d.Ts[j] && f.T < d.Ts[j]+d.Step[j] {
				sum += f.Procs[0].CPU
			}
		}
		if g, want := d.Series["proc.g/p.cpu"].Mean[j], sum/d.N[j]; math.Abs(g-want) > 1e-9 {
			t.Errorf("rolled point %d: %v, want the frames' own mean %v", j, g, want)
		}
	}
	if slices.Contains(d.Held, true) {
		t.Fatalf("held in a rolled view: %v", d.Held)
	}
}

// The same as TestBackdateRatesToScanInterval through the local ring's reduced frames (addPre).
func TestBackdateLocalRing(t *testing.T) {
	v := backdateView()
	c := newLapCompactor()
	for i := range v.Frames {
		v.Frames[i] = c.compact(v.Frames[i])
	}
	v.Names = c.names
	checkBackdated(t, buildData(v, true))
}

// The scan of 120 (from 110) is delivered late, in frame 123; 120..122 carry copies of the 110 scan. After
// frame 123, 111..120 read 90, and 121..123 hold it.
func TestBackdateLateScan(t *testing.T) {
	v := ServerView{Frames: scanFrames(101, 125, scanRun{t: 100, from: 90, cpu: 10}, map[int64]scanRun{
		110: {t: 110, from: 100, cpu: 50}, 123: {t: 120, from: 110, cpu: 90}}, nil)}
	v.Frames = v.Frames[:23] // 101..123
	d := buildData(v, true)
	for ts := int64(101); ts <= 123; ts++ {
		want, held := 50.0, ts > 120
		if ts > 110 {
			want = 90
		}
		if g := valueAt(t, d, "proc.g/p.cpu", ts); g != want || d.Held[d.at(ts)] != held {
			t.Errorf("at %d: cpu %v held %v, want %v %v", ts, g, d.Held[d.at(ts)], want, held)
		}
	}
}

func shedSpan(t int64) bool { return t >= 105 && t <= 134 } // frames 5..34 of 100..139

func TestShedSpanLabelled(t *testing.T) {
	fs := scanFrames(100, 139, scanRun{t: 100, from: 99, cpu: 1}, nil, shedSpan)
	c := newLapCompactor()
	ring := make([]serverFrame, len(fs))
	for i := range fs {
		ring[i] = c.compact(fs[i])
	}
	for name, v := range map[string]ServerView{"addFrame": {Frames: fs}, "addPre": {Frames: ring, Names: c.names}} {
		d := buildData(v, true)
		if len(d.Shed) != 40 {
			t.Fatalf("%s: %d points", name, len(d.Shed))
		}
		for j, ts := range d.Ts {
			if d.Shed[j] != boolSeries(shedSpan(ts)) {
				t.Errorf("%s: shed %v at %d", name, d.Shed[j], ts)
			}
		}
	}
}

func TestShedSpanLabelledInBuckets(t *testing.T) {
	v := ServerView{Buckets: []serverBucket{{T: 600, Step: 60, Series: map[string]serverAgg{"self.shed": {Sum: 30, Count: 60, Max: 1}}},
		{T: 660, Step: 60, Series: map[string]serverAgg{"host.cpu.user": {Sum: 60, Count: 60, Max: 1, Min: 1}}}}}
	d := buildData(v, false)
	if len(d.Shed) != 2 || d.Shed[0] != 0.5 || d.Shed[1] != 0 || d.Held[0] {
		t.Fatalf("shed %v held %v", d.Shed, d.Held)
	}
	// rolled frames: a point's share is the mean of its frames'
	v.Frames = scanFrames(720, 779, scanRun{}, nil, func(t int64) bool { return t < 735 })
	d = buildData(v, false)
	if n := len(d.Ts); n != 3 || d.Shed[2] != 0.25 {
		t.Fatalf("points %d shed %v", n, d.Shed)
	}
}

// The shed band and the held hatching are drawn on the process-rate stacks only; their tips show under the pointer.
// Frames 0..299, a 10-s scan at every i%10 == 4 delivered on time, shed at 100..199 and 290..299: the newest 5 s
// (295..299) are a held run under shed.
// pinWall stops the views' clock for one test: a second ticking between hoverAt and the next draw shifts the axis by a
// second, and a pointer on the newest second then lands past the data.
func pinWall(t *testing.T) {
	old, at := wallNow, time.Now()
	t.Cleanup(func() { wallNow = old })
	wallNow = func() time.Time { return at }
}

func TestShedBandAndHatchDrawn(t *testing.T) {
	pinWall(t)
	u, s := lapUI(t, lapView(t, 300, func(f *serverFrame, i int) {
		f.Self.Shed = i >= 100 && i < 200 || i >= 290
		f.Self.ScanT = f.T - int64((i+6)%10)
		f.Self.ScanFromT = f.Self.ScanT - 10
	}), lvOverview)
	drawFrames(u, 2)
	io := drawnOf(s, ovIO)
	if io.shedPx == 0 || io.heldPx == 0 {
		t.Fatalf("I/O chart: band %d px, hatching %d px", io.shedPx, io.heldPx)
	}
	if g := drawnOf(s, ovLatency); g.shedPx != 0 || g.heldPx != 0 {
		t.Fatal("a line chart got the marks")
	}
	if g := drawnOf(s, ovMem); g.shedPx != 0 { // memory is a level
		t.Fatal("the memory stack got the band")
	}
	// the pointer on the band in the shed span: the plot's lowest row with a layer under it
	hoverAt(t, u, s, s.demo.Frames[150].T)
	if g := drawnOf(s, ovIO).label; g != shedTip {
		t.Fatalf("band tip %q", g)
	}
	s.hoverY -= 20 // above the band: the layer's own label
	drawFrames(u, 1)
	if g := drawnOf(s, ovIO).label; g == shedTip || g == "" {
		t.Fatalf("above the band: %q", g)
	}
	s.hoverX = s.axis.X(s.demo.Frames[299].T) - s.scroll // the newest second: held
	drawFrames(u, 1)
	if g := drawnOf(s, ovIO).label; !strings.HasSuffix(g, heldTip) {
		t.Fatalf("newest second: label %q", g)
	}
}

// hoverAt puts the pointer on the I/O chart at second ts, on the plot's lowest row with a layer under it, and draws.
func hoverAt(t *testing.T, u *ui, s *srvTab, ts int64) {
	t.Helper()
	x := s.axis.X(ts) - s.scroll
	s.hoverChart, s.hoverX, s.hoverY = ovIO, x, -1
	for y := 0; y < 1048; y++ {
		if s.hit[ovIO](x, y) != "" {
			s.hoverY = y
		}
	}
	if s.hoverY < 0 {
		t.Fatalf("no layer at %d", ts)
	}
	drawFrames(u, 1)
}

// A lone held second (the copy between two 2-s scans) is not hatched and has no tip; under shed, or in a held run
// of 2 s or more (a late scan), it is.
func TestHatchOnlyProvisional(t *testing.T) {
	pinWall(t)
	for _, c := range []struct {
		name  string
		mod   func(f *serverFrame, i int) // after the 2-s cadence: scans at even i, the newest (299) a lone copy
		hatch bool
	}{
		{"2-s cadence", nil, false},
		{"lone hold under shed", func(f *serverFrame, i int) { f.Self.Shed = i == 299 }, true},
		{"late scan", func(f *serverFrame, i int) { // the scan of 296 delivered at 298: 297..299 held
			if i >= 296 {
				f.Self.ScanT, f.Self.ScanFromT = f.T-int64(i-296), f.T-int64(i-296)-2
			}
		}, true},
	} {
		var last int64
		u, s := lapUI(t, lapView(t, 300, func(f *serverFrame, i int) {
			f.Self.ScanT = f.T - int64(i%2)
			f.Self.ScanFromT = f.Self.ScanT - 2
			if c.mod != nil {
				c.mod(f, i)
			}
			last = f.T
		}), lvOverview)
		s.rangeSec, s.demoKey = 300, [2]int64{300, 1} // several px a second: the pointer can sit on the newest one
		drawFrames(u, 2)
		if j := s.data.at(last); !s.data.heldAt(j) {
			t.Fatalf("%s: the newest second is not held", c.name)
		}
		if g := drawnOf(s, ovIO).heldPx; (g > 0) != c.hatch {
			t.Errorf("%s: hatching %d px, want hatched %v", c.name, g, c.hatch)
		}
		hoverAt(t, u, s, last)
		if j := s.data.at(s.axis.T(s.hoverX + s.scroll)); s.data.Ts[j] != last {
			t.Fatalf("%s: the pointer is on %d, not the newest second %d", c.name, s.data.Ts[j], last)
		}
		s.hoverY -= 20 // above the band (its own tip wins there)
		drawFrames(u, 1)
		if g := drawnOf(s, ovIO).label; strings.HasSuffix(g, heldTip) != c.hatch {
			t.Errorf("%s: label %q", c.name, g)
		}
	}
}

// reported: a finite, non-zero reading in any named series; NaN, zero and a missing series are absent.
func TestServerDataReported(t *testing.T) {
	d := &serverData{Series: map[string]*seriesCol{
		"nan":  {Mean: []float64{math.NaN(), math.NaN()}},
		"zero": {Mean: []float64{0, 0}},
		"one":  {Mean: []float64{math.NaN(), 0, 2}},
	}}
	for _, c := range []struct {
		names []string
		want  bool
	}{{[]string{"nan"}, false}, {[]string{"zero"}, false}, {[]string{"one"}, true}, {[]string{"missing"}, false},
		{[]string{"missing", "zero", "one"}, true}} {
		if got := d.reported(c.names...); got != c.want {
			t.Errorf("reported(%v) = %v, want %v", c.names, got, c.want)
		}
	}
}

// Bytes read are io minus io_write: never below 0, and in a bucket the peak is never above what the two maxima prove.
func TestReadIsIOMinusWrite(t *testing.T) {
	agg := func(lo, hi, mean float64) serverAgg { return serverAgg{Min: lo, Max: hi, Sum: 60 * mean, Count: 60} }
	d := buildData(ServerView{Buckets: []serverBucket{{T: 0, Step: 60, Series: map[string]serverAgg{"host.cpu.user": {Count: 60},
		"proc.g/both.exe.io": agg(0, 90, 50), "proc.g/both.exe.io_write": agg(0, 30, 20),
		"proc.g/writer.exe.io": agg(0, 100, 10), "proc.g/writer.exe.io_write": agg(0, 100, 10),
		"proc.g/rounded.exe.io": agg(4, 4, 4), "proc.g/rounded.exe.io_write": agg(5, 5, 5),
		"proc.g/half.exe.io": agg(8, 8, 8), "cg.app/g.io_read": agg(1, 1, 1)}}}}, false)
	for name, want := range map[string][2]float64{"both": {30, 60}, "writer": {0, 0}, "rounded": {0, 0}} {
		c := d.col("proc.g/" + name + ".exe.io_read")
		if c == nil || c.Mean[0] != want[0] || c.Max[0] != want[1] || c.Min[0] > c.Mean[0] {
			t.Errorf("%s: %+v, want mean %v and max %v", name, c, want[0], want[1])
		}
	}
	if d.col("proc.g/half.exe.io_read") != nil { // no io_write: the reads are unknown, not all of it
		t.Error("reads without io_write")
	}
	if d.col("cg.app/g.io_read") != d.Series["cg.app/g.io_read"] || d.col("cg.app/g.io_read") == nil {
		t.Error("a group's own io_read was replaced")
	}
	layers, _ := StackTopN(d, "proc.io_read", 6)
	if len(layers) != 3 || layers[0].Name != "g/both.exe" || layers[0].Mean[0] != 30 {
		t.Errorf("layers %+v", layers)
	}
	if len(d.Series) != 9 {
		t.Errorf("%d series, want the 9 of the bucket: nothing is stored", len(d.Series))
	}
}

// Row 31: a cgroup that starts late but leads the last tenth of the range takes the last named slot from one with a larger
// total; the slot count stays n, and the displaced one folds into "other".
func TestStackTopNRisingSlot(t *testing.T) {
	var fs []serverFrame
	for i := range 100 {
		f := serverFrame{T: 1000 + int64(i)}
		late := 0.0
		if i >= 92 {
			late = 80
		}
		for _, c := range []struct {
			n string
			v float64
		}{{"a", 60}, {"b", 50}, {"c", 20}, {"d", late}, {"e", 1}} {
			f.Cgroups = append(f.Cgroups, serverCgroup{Kind: "container", Name: c.n, CPU: c.v})
		}
		fs = append(fs, f)
	}
	d := buildData(ServerView{Frames: fs}, false)
	layers, other := StackTopN(d, "cg.cpu", 3)
	if got := names(layers); len(got) != 3 || got[0] != "container/a" || got[1] != "container/b" || got[2] != "container/d" {
		t.Fatalf("layers = %v, want a, b, then the riser d", got)
	}
	if other.Mean[0] != 20+1 {
		t.Fatalf("other at t0 = %v, want c+e = 21", other.Mean[0])
	}
}
