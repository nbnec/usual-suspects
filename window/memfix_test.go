package main

import (
	"maps"
	"runtime"
	"slices"
	"testing"
	"time"
	"weak"
)

func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return int64(ms.HeapAlloc)
}

// builtRefs lists the built-data references a hidden host tab must not hold (named, for the failure message).
func builtRefs(s *srvTab) map[string]bool {
	r := map[string]bool{"data": s.data != nil, "builder": s.builder != nil, "envs": s.envs != nil, "stacks": s.stacks != nil,
		"view": s.view != nil, "shown.Frames": s.shown.Frames != nil, "evHover": s.evHover != nil, "yHold": s.yHold != [nCharts]yHold{}}
	for i := range s.hit {
		r["hit"] = r["hit"] || s.hit[i] != nil
	}
	return r
}

func assertDropped(t *testing.T, name string, s *srvTab) {
	t.Helper()
	for k, held := range builtRefs(s) {
		if held {
			t.Errorf("hidden %s tab still holds %s", name, k)
		}
	}
}

// A hidden host tab drops the chart data built from its client's ring (the 8-h profile: ~160 MB per tab) and rebuilds it
// on show; the clients keep their rings.
// warmTabs is a ui whose clients hold an hour of realistic frames each (through handle), after a first local draw and
// hide: that loads the fonts' glyph tables (~18 MiB of text shaper cache, kept for the run), so a measure taken after it
// counts the built data alone.
func warmTabs(t *testing.T) (u *ui, srvTab, lapTab *srvTab, srv, lap *ServerClient) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	srv, lap = newServerClientWith(noLaunch, ""), newLocalClientAt("unused")
	u = newUI(newStore())
	u.hosts[0].client, u.hosts[1].client = srv, lap
	t.Cleanup(func() { srv.Stop(); lap.Stop() })
	u.hosts[0].tab, u.hosts[1].tab = newSrvTab(3600), newSrvTab(3600)
	end := time.Now().Unix()
	for _, c := range []*ServerClient{srv, lap} {
		c.mu.Lock()
		c.offsets = []float64{0}
		c.mu.Unlock()
	}
	var ns, nl int
	soakFeed(t, srv, &ns, serverRingMax, end, 1, true)
	soakFeed(t, lap, &nl, serverRingMax, end, 1, false)
	for _, tab := range []string{tabNetwork, tabLocal, tabNetwork} {
		u.tab = tab
		drawFrames(u, 2)
	}
	return u, u.hosts[0].tab, u.hosts[1].tab, srv, lap
}

// rollTab is a ui showing a local tab on the 6-h range whose client holds 360 one-minute buckets ending where its 3,600
// one-second frames begin (so needsRefill is false); now is the newest frame's T.
func rollTab(t *testing.T) (u *ui, tab *srvTab, c *ServerClient, now int64) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	c = newServerClientWith(noLaunch, "")
	c.lap = newLapCompactor()
	u = newUI(newStore())
	u.hosts[0].client, u.hosts[1].client = newServerClientWith(noLaunch, ""), c
	t.Cleanup(func() { u.hosts[0].client.Stop(); c.Stop() })
	tab = newLocalSrvTab(21600)
	u.hosts[1].tab = tab
	now = time.Now().Unix()
	first := now - 3599
	c.mu.Lock()
	c.offsets = []float64{0}
	for i := range 360 {
		c.buckets = append(c.buckets, serverBucket{T: first - int64(360-i)*60, Step: 60, Series: map[string]serverAgg{
			"host.cpu.user": {Min: 1, Max: 3, Sum: 120, Count: 60}, "host.mem.used": {Min: 5 << 30, Max: 5 << 30, Sum: 300 * (5 << 30), Count: 60}}})
	}
	c.bucketVer++
	c.mu.Unlock()
	var n int
	soakFeed(t, c, &n, 3600, now, 1, false)
	if v := c.Snapshot(); len(v.Buckets) != 360 || len(v.Frames) != 3600 || needsRefill(v) {
		t.Fatalf("fixture: %d buckets, %d frames, needsRefill %v", len(v.Buckets), len(v.Frames), needsRefill(v))
	}
	return u, tab, c, now
}

// A rebuild drops the old data before it builds the new: at the hook neither the data nor a column is reachable, and the
// tab still has data once the frame is drawn.
func TestRebuildHoldsOneCopy(t *testing.T) {
	for _, name := range []string{"60min", "6h"} {
		t.Run(name, func(t *testing.T) {
			var u *ui
			var tab *srvTab
			var c *ServerClient
			if name == "60min" {
				var lap *ServerClient
				u, _, tab, _, lap = warmTabs(t)
				c = lap
			} else {
				u, tab, c, _ = rollTab(t)
			}
			u.tab = tabLocal
			drawFrames(u, 2)
			if tab.data == nil {
				t.Fatal("local tab built no data")
			}
			w1, w2 := weak.Make(tab.data), weak.Make(&tab.data.Series["host.cpu.user"].Mean[0])
			ran := 0
			rebuildHook = func() {
				ran++
				runtime.GC()
				runtime.GC()
				if w1.Value() != nil || w2.Value() != nil {
					t.Error("the old data is still held while the new one builds")
				}
			}
			t.Cleanup(func() { rebuildHook = nil })
			c.mu.Lock()
			c.bucketVer++
			c.mu.Unlock()
			drawFrames(u, 1)
			if ran != 1 || tab.data == nil {
				t.Fatalf("hook ran %d times, data %v", ran, tab.data != nil)
			}
		})
	}
}

func TestHiddenTabDropsBuiltData(t *testing.T) {
	u, srvTab, lapTab, srv, lap := warmTabs(t)
	heap0 := liveHeap()
	u.tab = tabLocal
	drawFrames(u, 2)
	if lapTab.data == nil {
		t.Fatal("local tab built no data")
	}
	names := slices.Sorted(maps.Keys(lapTab.data.Series))
	heap1 := liveHeap()
	built := heap1 - heap0

	u.tab = tabNetwork
	drawFrames(u, 1)
	assertDropped(t, tabLocal, lapTab)
	heap2 := liveHeap()
	t.Logf("heap: before %.1f MiB, local built %.1f MiB (+%.1f), hidden %.1f MiB (dropped %.1f)",
		mib(heap0), mib(heap1), mib(built), mib(heap2), mib(heap1-heap2))
	if built < 10<<20 {
		t.Fatalf("an hour of local frames built only %.1f MiB: the measure is broken", mib(built))
	}
	if heap1-heap2 < built*8/10 {
		t.Errorf("hiding dropped %.1f MiB of the %.1f MiB built (want >= 80 %%)", mib(heap1-heap2), mib(built))
	}
	if n := lap.ringLen(); n != serverRingMax {
		t.Errorf("local ring %d frames after hide, want %d kept", n, serverRingMax)
	}

	u.tab = tabRemote
	drawFrames(u, 2)
	if srvTab.data == nil || len(srvTab.data.Series) == 0 {
		t.Fatal("remote tab built no data")
	}
	assertDropped(t, tabLocal, lapTab)

	u.tab = tabLocal
	start := time.Now()
	drawFrames(u, 1)
	t.Logf("first local frame after show: %v", time.Since(start))
	assertDropped(t, tabRemote, srvTab)
	if n := srv.ringLen(); n != serverRingMax {
		t.Errorf("remote ring %d frames after hide, want %d kept", n, serverRingMax)
	}
	if lapTab.data == nil {
		t.Fatal("local data not rebuilt on show")
	}
	if got := slices.Sorted(maps.Keys(lapTab.data.Series)); !slices.Equal(got, names) {
		t.Errorf("rebuilt local series differ: %d names, was %d", len(got), len(names))
	}
}

// A fetch zoom builds its own data, so the live builder waits it out (no second copy of the built data) and is
// rebuilt on zoomOff, as on show.
func TestFetchZoomDropsLiveBuilder(t *testing.T) {
	u, _, lapTab, _, lap := warmTabs(t)
	heap0 := liveHeap()
	u.tab = tabLocal
	drawFrames(u, 2)
	if lapTab.data == nil || lapTab.builder == nil {
		t.Fatal("local tab built no data")
	}
	names := slices.Sorted(maps.Keys(lapTab.data.Series))
	liveB := lapTab.builder
	heap1 := liveHeap()
	built := heap1 - heap0

	now := hostNow(lap.Status())
	lapTab.zoomTo(lap, now-3*3600, now-3*3600+600, now) // older than the ring: fetched
	if lapTab.fetching() == nil {
		t.Fatal("not a fetch zoom")
	}
	drawFrames(u, 2)
	if lapTab.builder != nil {
		t.Error("a fetch zoom keeps the live builder")
	}
	for i, h := range lapTab.yHold {
		if h.key.b == liveB {
			t.Errorf("yHold[%d] keeps the live builder", i)
		}
	}
	if lapTab.fetching().builder == nil || lapTab.data != lapTab.fetching().builder.d {
		t.Error("the zoom does not draw its own data")
	}
	heap2 := liveHeap()
	t.Logf("heap: before %.1f MiB, local built %.1f MiB (+%.1f), fetch zoom open %.1f MiB (dropped %.1f)",
		mib(heap0), mib(heap1), mib(built), mib(heap2), mib(heap1-heap2))
	if heap1-heap2 < built*8/10 {
		t.Errorf("the fetch zoom dropped %.1f MiB of the %.1f MiB built (want >= 80 %%)", mib(heap1-heap2), mib(built))
	}

	lapTab.zoomOff()
	drawFrames(u, 1)
	if lapTab.builder == nil || lapTab.data == nil {
		t.Fatal("live data not rebuilt after the zoom")
	}
	if got := slices.Sorted(maps.Keys(lapTab.data.Series)); !slices.Equal(got, names) {
		t.Errorf("rebuilt local series differ: %d names, was %d", len(got), len(names))
	}
}

func mib(b int64) float64 { return float64(b) / (1 << 20) }

// The live window sets the Go soft memory limit; a -shot run does not.
func TestMemoryLimitSet(t *testing.T) {
	var got []int64
	old := setMemoryLimit
	setMemoryLimit = func(n int64) int64 { got = append(got, n); return 0 }
	t.Cleanup(func() { setMemoryLimit = old })
	memLimitMaybe(true)
	if len(got) != 0 {
		t.Fatalf("-shot set a limit: %v", got)
	}
	memLimitMaybe(false)
	if !slices.Equal(got, []int64{640 << 20}) {
		t.Fatalf("live window set %v, want [%d]", got, 640<<20)
	}
}
