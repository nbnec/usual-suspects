package main

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"daybook/capctl"
	"daybook/flight"
	"daybook/sample"
	"daybook/store"
)

// fakeClock jumps forward on every After, so the loop runs as fast as the CPU allows.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.advance(d)
	ch := make(chan time.Time, 1)
	ch <- c.Now()
	return ch
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// overshootClock wakes its next After extra late (negative: early), once.
type overshootClock struct {
	fakeClock
	extra time.Duration // set on the tick goroutine, from out
}

func (c *overshootClock) After(d time.Duration) <-chan time.Time {
	d, c.extra = d+c.extra, 0
	return c.fakeClock.After(d)
}

var start = time.Unix(1_700_000_000, 300_000_000)

func fakeDeps() deps {
	return deps{
		host: func(time.Time) (sample.Host, uint64, error) { return sample.Host{}, 0, nil },
		cgroups: func(time.Time) ([]sample.Cgroup, error) {
			return []sample.Cgroup{{ID: "jellyfin.service", Name: "jellyfin", Kind: "service"}}, nil
		},
		procs: func(time.Time, uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
			p := []sample.Proc{{PID: 1, Comm: "init"}}
			return p, sample.ProcOther{Count: 3}, p, &sample.Recon{Raw: 9, Host: 10}, nil
		},
		cifs:         func() (uint64, error) { return 0, nil },
		pingInternet: func(context.Context) (float64, error) { return 8, nil },
		pingWatcher:  func(context.Context) (float64, error) { return 30, nil },
		peer:         func(time.Time) (float64, float64, bool, error) { return 1, 2, true, nil },
		mountLatency: func() (*float64, string) { v := 12.0; return &v, "ok" },
		mountSpace:   func() spaceResult { return spaceResult{aFree: 1, aTotal: 2, bFree: 3, bTotal: 4, at: 99, state: "ok"} },
		self:         func() (uint64, uint64, uint64, bool) { return 0, 0, 0, true },
		spawn:        func(f func()) { f() },
	}
}

func collect(t *testing.T, d deps, clk *fakeClock, n int) ([]sample.Frame, [][]sample.Proc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var frames []sample.Frame
	var fulls [][]sample.Proc
	err := run(ctx, clk, d, func(f sample.Frame, full []sample.Proc) {
		frames = append(frames, f)
		fulls = append(fulls, full)
		if len(frames) == n {
			cancel()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != n {
		t.Fatalf("got %d frames, want %d", len(frames), n)
	}
	return frames, fulls
}

func TestTicksAlignToSeconds(t *testing.T) {
	clk := &fakeClock{t: start}
	frames, _ := collect(t, fakeDeps(), clk, 5)
	for i, f := range frames {
		if want := start.Unix() + 1 + int64(i); f.T != want {
			t.Errorf("frame %d T=%d want %d", i, f.T, want)
		}
		if f.Seq != uint64(i+1) {
			t.Errorf("frame %d Seq=%d want %d", i, f.Seq, i+1)
		}
		if f.Self.Missed != 0 {
			t.Errorf("frame %d Missed=%d", i, f.Self.Missed)
		}
	}
}

// checkShedFrames checks every shed frame: procs at ProcScanSec 10, fresh scans 10 s after the previous scan (the last
// one before the shed counts) with their full list, and copies without full or Recon that carry the last scan's T.
// It returns the number of shed frames.
func checkShedFrames(t *testing.T, frames []sample.Frame, fulls [][]sample.Proc) int {
	t.Helper()
	var last int64
	shed := 0
	for i, f := range frames {
		s := f.Self
		if !s.Shed {
			if s.ScanMs != nil {
				last = f.T
			}
			continue
		}
		shed++
		if s.ProcScanSec != shedScanSec || len(f.Procs) == 0 || s.ScanT == 0 {
			t.Fatalf("shed frame %d: scanSec %d procs %d scanT %d", i, s.ProcScanSec, len(f.Procs), s.ScanT)
		}
		if s.ScanMs != nil {
			if f.T-last != shedScanSec || fulls[i] == nil || s.ScanT != f.T {
				t.Fatalf("shed scan at frame %d: T %d, %d s after the last scan, full %d, scanT %d", i, f.T, f.T-last, len(fulls[i]), s.ScanT)
			}
			last = f.T
		} else if fulls[i] != nil || f.Recon != nil || s.ScanT != last {
			t.Fatalf("shed copy at frame %d: full %d recon %v scanT %d, want the scan at %d", i, len(fulls[i]), f.Recon, s.ScanT, last)
		}
	}
	return shed
}

// A 1.1 s tick also skips one second (Missed), so the 30 s shed window ends one frame earlier than the frame count.
func TestSlowTickShedsProcScan(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	var thr time.Duration
	d.threadCPU = func() time.Duration { return thr }
	var scans []int64
	inner := d.procs
	d.procs = func(now time.Time, busy uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		if scans = append(scans, now.Unix()); len(scans) == 3 { // a busy tick: slow and over the tick CPU limit
			clk.advance(1100 * time.Millisecond)
			thr += 60 * time.Millisecond
		}
		return inner(now, busy)
	}
	frames, fulls := collect(t, d, clk, 35)
	if f := frames[2]; f.Self.Shed || len(f.Procs) == 0 || f.Self.TickMs < 1100 {
		t.Fatalf("slow tick itself: shed=%v procs=%d tickMs=%v", f.Self.Shed, len(f.Procs), f.Self.TickMs)
	}
	if n := checkShedFrames(t, frames, fulls); n != 29 {
		t.Fatalf("%d shed frames, want 29 (frames 3..31)", n)
	}
	if f := frames[32]; f.Self.Shed || f.Self.ScanMs == nil || len(fulls[32]) == 0 || f.Self.ProcScanSec != 1 {
		t.Fatalf("frame 32 should scan again: shed=%v scan=%v", f.Self.Shed, ptrStr(f.Self.ScanMs))
	}
	s0 := start.Unix()
	if want := []int64{s0 + 1, s0 + 2, s0 + 3, s0 + 13, s0 + 23, s0 + 33, s0 + 34, s0 + 35, s0 + 36}; !slices.Equal(scans, want) {
		t.Fatalf("scans at %v, want %v", scans, want)
	}
}

func TestTickUnderOneSecondDoesNotShed(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	calls := 0
	inner := d.procs
	d.procs = func(now time.Time, busy uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		if calls++; calls == 3 {
			clk.advance(900 * time.Millisecond)
		}
		return inner(now, busy)
	}
	frames, _ := collect(t, d, clk, 8)
	if f := frames[2]; f.Self.TickMs < 900 {
		t.Fatalf("slow tick not simulated: tickMs=%v", f.Self.TickMs)
	}
	for i := 2; i < len(frames); i++ {
		if f := frames[i]; f.Self.Shed || len(f.Procs) == 0 {
			t.Fatalf("frame %d: shed=%v procs=%d after a 900 ms tick", i, f.Self.Shed, len(f.Procs))
		}
	}
}

func TestProcScanEveryTwoSeconds(t *testing.T) {
	d := fakeDeps()
	d.procScanSec = 2
	var scans []int64
	d.procs = func(now time.Time, _ uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		scans = append(scans, now.Unix())
		p := []sample.Proc{{PID: int(now.Unix()), Comm: "x"}}
		return p, sample.ProcOther{Count: 1}, []sample.Proc{p[0], {PID: 2}}, &sample.Recon{Raw: 1, Host: 2}, nil
	}
	// start+1 is odd (1_700_000_001): the first frame scans anyway.
	frames, fulls := collect(t, d, &fakeClock{t: start}, 6)
	for i, f := range frames {
		if f.Self.ProcScanSec != 2 || fulls[i] == nil || len(f.Procs) != 1 || f.Recon == nil || f.Other.Count != 1 {
			t.Fatalf("frame %d: scanSec=%d full=%d procs=%d recon=%v", i, f.Self.ProcScanSec, len(fulls[i]), len(f.Procs), f.Recon)
		}
	}
	if want := []int64{start.Unix() + 1, start.Unix() + 2, start.Unix() + 4, start.Unix() + 6}; !slices.Equal(scans, want) {
		t.Fatalf("scan times %v, want %v", scans, want)
	}
	if frames[1].Procs[0].PID != int(start.Unix()+2) || frames[2].Procs[0].PID != int(start.Unix()+2) {
		t.Fatal("the odd frame should carry the previous scan")
	}
	frames[2].Procs[0].Comm, fulls[2][0].Comm, frames[2].Recon.Raw = "mutated", "mutated", 99
	if frames[1].Procs[0].Comm != "x" || fulls[1][0].Comm != "x" || frames[1].Recon.Raw != 1 || frames[3].Procs[0].Comm != "x" {
		t.Fatal("frames must own independent copies")
	}
}

// TestProcScanSheddingBeatsInterval: the shed's 10 s replaces procScanSec, and the first tick after it scans even on an odd T.
func TestProcScanSheddingBeatsInterval(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	d.procScanSec = 2
	var thr time.Duration
	d.threadCPU = func() time.Duration { return thr }
	calls := 0
	inner := d.procs
	d.procs = func(now time.Time, busy uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		if calls++; calls == 2 { // a busy tick at start+2
			clk.advance(1100 * time.Millisecond)
			thr += 60 * time.Millisecond
		}
		return inner(now, busy)
	}
	frames, fulls := collect(t, d, clk, 34)
	if n := checkShedFrames(t, frames, fulls); n != 29 {
		t.Fatalf("%d shed frames, want 29 (frames 2..30)", n)
	}
	if f := frames[31]; f.T%2 == 0 || f.Self.Shed || f.Self.ScanMs == nil || fulls[31] == nil || f.Self.ProcScanSec != 2 {
		t.Fatalf("first tick after shedding (T %d) should scan even on an odd T: shed=%v scan=%v", f.T, f.Self.Shed, ptrStr(f.Self.ScanMs))
	}
}

func TestMissedTicksCountedNotQueued(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	calls := 0
	d.host = func(time.Time) (sample.Host, uint64, error) {
		calls++
		if calls == 3 {
			clk.advance(2500 * time.Millisecond)
		}
		return sample.Host{}, 0, nil
	}
	frames, _ := collect(t, d, clk, 5)
	if frames[3].T != frames[2].T+3 || frames[3].Self.Missed != 2 || frames[4].Self.Missed != 2 {
		t.Fatalf("T %d->%d missed %d,%d", frames[2].T, frames[3].T, frames[3].Self.Missed, frames[4].Self.Missed)
	}
	if frames[3].Seq != frames[2].Seq+1 {
		t.Fatalf("seq gap: %d -> %d", frames[2].Seq, frames[3].Seq)
	}
}

func TestMediaEveryTenSeconds(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	calls := 0
	d.media = func(context.Context, time.Time) ([]sample.Session, map[string]string) {
		calls++
		return []sample.Session{{App: "jellyfin", User: "u"}}, map[string]string{"jellyfin": "ok"}
	}
	frames, _ := collect(t, d, clk, 35)
	if calls != 4 {
		t.Fatalf("media polls = %d, want 4", calls)
	}
	if len(frames[0].Media) != 0 || len(frames[1].Media) != 1 || len(frames[34].Media) != 1 {
		t.Fatalf("media: %d %d %d", len(frames[0].Media), len(frames[1].Media), len(frames[34].Media))
	}
	if frames[0].MediaStatus != nil || frames[34].MediaStatus["jellyfin"] != "ok" { // carried for the health file
		t.Fatalf("media status: %v %v", frames[0].MediaStatus, frames[34].MediaStatus)
	}
}

func TestContainerAppearEmitsEvent(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	tick := 0
	d.cgroups = func(time.Time) ([]sample.Cgroup, error) {
		tick++
		cg := []sample.Cgroup{{ID: "jellyfin.service", Name: "jellyfin", Kind: "service"}}
		if tick == 3 {
			cg = append(cg, sample.Cgroup{ID: "docker-abc.scope", Name: "botapi", Kind: "container"})
		}
		return cg, nil
	}
	frames, _ := collect(t, d, clk, 4)
	if len(frames[0].Events)+len(frames[1].Events) != 0 {
		t.Fatalf("boot events: %+v %+v", frames[0].Events, frames[1].Events)
	}
	want := []sample.Event{{T: frames[2].T, Kind: "container-start", Text: "botapi"}}
	if got := frames[2].Events; len(got) != 1 || got[0] != want[0] {
		t.Fatalf("start events: %+v", got)
	}
	if got := frames[3].Events; len(got) != 1 || got[0].Kind != "container-stop" || got[0].Text != "botapi" {
		t.Fatalf("stop events: %+v", got)
	}
}

func TestLatencyAppearsInOneFrame(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	d.media = func(context.Context, time.Time) ([]sample.Session, map[string]string) {
		return []sample.Session{{App: "jellyfin"}}, nil
	}
	frames, _ := collect(t, d, clk, 25)
	var with []int
	for i, f := range frames {
		if f.Probes.MountMs != nil {
			with = append(with, i)
		}
	}
	// media lands on frame 1, latency is started then and lands on frame 2, then every 10 s
	if len(with) != 3 || with[0] != 2 || with[1] != 12 || with[2] != 22 {
		t.Fatalf("MountMs in frames %v", with)
	}
	if frames[0].Probes.MountState != "idle" || frames[5].Probes.MountState != "ok" {
		t.Fatalf("mount state %q, %q", frames[0].Probes.MountState, frames[5].Probes.MountState)
	}
	if frames[0].Probes.InternetMs != nil || frames[1].Probes.InternetMs == nil {
		t.Fatal("internet ping should land one tick after it was started")
	}
	if p := frames[24].Probes; p.MountFree != 1 || p.SpaceTotal != 4 || p.SpaceAt != 99 || p.WatcherRx != 1 {
		t.Fatalf("persisted state lost: %+v", p)
	}
}

func TestMountIdleWithoutUse(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	calls := 0
	d.mountLatency = func() (*float64, string) { calls++; return nil, "ok" }
	frames, _ := collect(t, d, clk, 12)
	if calls != 0 || frames[11].Probes.MountState != "idle" {
		t.Fatalf("latency calls %d state %q", calls, frames[11].Probes.MountState)
	}
	d.cifs = func() (uint64, error) { return 0, errors.New("boom") }
	frames, _ = collect(t, d, &fakeClock{t: start}, 2)
	if frames[1].Probes.MountState != "cifs stats: boom" {
		t.Fatalf("state %q", frames[1].Probes.MountState)
	}
	var n uint64
	d.mountLatency = fakeDeps().mountLatency
	d.cifs = func() (uint64, error) { n += 100 << 10; return n, nil } // share moving
	frames, _ = collect(t, d, &fakeClock{t: start}, 3)
	if frames[2].Probes.MountMs == nil {
		t.Fatal("moving share should start the latency probe")
	}
}

func TestProbeStuckEventOnce(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	d.media = func(context.Context, time.Time) ([]sample.Session, map[string]string) {
		return []sample.Session{{App: "jellyfin"}}, nil
	}
	d.mountLatency = func() (*float64, string) { return nil, "stuck since 2026-10-31T00:00:00Z" }
	frames, _ := collect(t, d, clk, 30)
	n := 0
	for _, f := range frames {
		for _, e := range f.Events {
			if e.Kind == "probe-stuck" {
				n++
			}
		}
	}
	if n != 1 {
		t.Fatalf("probe-stuck events = %d", n)
	}
}

func TestPeerOfflineEvents(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	calls := 0
	d.peer = func(time.Time) (float64, float64, bool, error) {
		calls++
		switch calls {
		case 2:
			return 0, 0, false, nil
		case 3, 4:
			return 0, 0, false, errors.New("socket gone")
		}
		return 5, 6, true, nil
	}
	frames, _ := collect(t, d, clk, 27)
	var kinds []string
	for _, f := range frames {
		for _, e := range f.Events {
			kinds = append(kinds, e.Kind+":"+e.Text)
		}
	}
	got := strings.Join(kinds, ",")
	if got != "peer-offline:watcher,probe-error:peer: socket gone,peer-online:watcher" {
		t.Fatalf("events: %s", got)
	}
	if !frames[10].Probes.WatcherOffline || frames[1].Probes.WatcherOffline || frames[26].Probes.WatcherOffline {
		t.Fatal("WatcherOffline should follow the peer counter and survive its errors")
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	c, err := LoadConfig(filepath.Join(dir, "missing.conf"))
	if err != nil || !reflect.DeepEqual(c, defaultConfig()) || c.TopN != 20 || c.DiskFloorBytes != 2147483648 {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	p := filepath.Join(dir, "daybook.conf")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("# comment\n\ntop_n = 5\nwatcher_ip=100.1.2.3\n")
	if c, err = LoadConfig(p); err != nil || c.TopN != 5 || c.WatcherIP != "100.1.2.3" || c.DataDir != defaultConfig().DataDir {
		t.Fatalf("override: %+v %v", c, err)
	}
	for _, ok := range []string{"1", "2", "5"} {
		write("proc_scan_sec=" + ok + "\n")
		if c, err = LoadConfig(p); err != nil || fmt.Sprint(c.ProcScanSec) != ok {
			t.Errorf("proc_scan_sec=%s: %+v %v", ok, c, err)
		}
	}
	write("top_n=5\nproc_scan_sec=3\n")
	if _, err = LoadConfig(p); err == nil || !strings.Contains(err.Error(), ":2:") {
		t.Errorf("proc_scan_sec=3: want an error naming line 2, got %v", err)
	}
	for _, bad := range []string{"proc_scan_sec=0\n", "proc_scan_sec=x\n", "proc_scan_sec=3\n", "proc_scan_sec=10\n", "top_nn=5\n", "top_n=x\n", "noequals\n", "mount_port=0\n", "data_dir=\n",
		"top_n=5\ntop_n=6\n", "disk_floor_bytes=-1\n", "disk_floor_bytes=2GB\n", "start_seq=5\n"} {
		write(bad)
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestMediaCredPathDefault(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux defaults")
	}
	t.Setenv("CREDENTIALS_DIRECTORY", "/run/credentials/daybook.service")
	if got := defaultConfig().MediaCredPath; got != "/run/credentials/daybook.service/media" {
		t.Fatalf("got %q", got)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	if got := defaultConfig().MediaCredPath; got != "/etc/daybook/credentials" {
		t.Fatalf("got %q", got)
	}
}

func TestParseSelfStat(t *testing.T) {
	line := "4242 (host mon) S 1 4242 4242 0 -1 4194560 100 0 0 0 150 50 0 0 30 10 8 0 12345 700000000 2500 18446744073709551615"
	ticks, rss, err := parseSelfStat([]byte(line))
	if err != nil || ticks != 200 || rss != 2500*4096 {
		t.Fatalf("ticks=%d rss=%d err=%v", ticks, rss, err)
	}
	if _, _, err := parseSelfStat([]byte("garbage")); err == nil {
		t.Fatal("want error")
	}
}

func TestHungProbeNeverBlocksTick(t *testing.T) {
	for range 3 {
		clk := &fakeClock{t: start}
		d := fakeDeps()
		d.spawn = func(f func()) { go f() }
		block := make(chan struct{})
		defer close(block)
		d.mountSpace = func() spaceResult { <-block; return spaceResult{} }
		d.peer = func(time.Time) (float64, float64, bool, error) { <-block; return 0, 0, true, nil }
		ctx, cancel := context.WithCancel(context.Background())
		var ts []int64
		var cancelAt time.Time
		done := make(chan error, 1)
		go func() {
			done <- run(ctx, clk, d, func(f sample.Frame, _ []sample.Proc) {
				ts = append(ts, f.T)
				if len(ts) == 50 {
					cancelAt = time.Now()
					cancel()
				}
			})
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			if el := time.Since(cancelAt); el > 100*time.Millisecond {
				t.Fatalf("Run took %v to return after cancel", el)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Run blocked behind a hung probe")
		}
		for i := 1; i < len(ts); i++ {
			if ts[i] != ts[i-1]+1 {
				t.Fatalf("T not consecutive at %d: %d -> %d", i, ts[i-1], ts[i])
			}
		}
		cancel()
	}
}

func TestHungMountNotIdle(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	polls := 0
	d.media = func(context.Context, time.Time) ([]sample.Session, map[string]string) {
		polls++
		if polls == 1 {
			return []sample.Session{{App: "jellyfin"}}, nil
		}
		return nil, nil
	}
	calls := 0
	d.mountLatency = func() (*float64, string) {
		calls++
		switch calls {
		case 1:
			return nil, "timeout"
		case 2:
			return nil, "stuck since 2026-10-31T00:00:00Z"
		}
		v := 7.0
		return &v, "ok"
	}
	frames, _ := collect(t, d, clk, 25)
	if st := frames[11].Probes.MountState; st != "timeout" {
		t.Fatalf("frame 11 (no longer in use, last result timeout): %q", st)
	}
	if st := frames[15].Probes.MountState; !strings.HasPrefix(st, "stuck since") {
		t.Fatalf("frame 15: %q", st)
	}
	if st := frames[22].Probes.MountState; st != "idle" || frames[22].Probes.MountMs == nil {
		t.Fatalf("frame 22 after ok: %q", st)
	}
	if calls != 3 {
		t.Fatalf("latency calls %d, want 3 (kept probing while unhealthy, stopped after ok)", calls)
	}
}

func TestCIFSUnmountedIsIdle(t *testing.T) {
	for _, e := range []error{fmt.Errorf("open /proc/fs/cifs/Stats: %w", fs.ErrNotExist),
		fmt.Errorf("%w %q", sample.ErrNoCIFSShare, "boxuser-sub1")} {
		d := fakeDeps()
		d.cifs = func() (uint64, error) { return 0, e }
		frames, _ := collect(t, d, &fakeClock{t: start}, 3)
		if st := frames[2].Probes.MountState; st != "idle" || frames[2].Probes.MountMs != nil {
			t.Fatalf("%v: state %q", e, st)
		}
		d.media = func(context.Context, time.Time) ([]sample.Session, map[string]string) {
			return []sample.Session{{App: "jellyfin"}}, nil
		}
		frames, _ = collect(t, d, &fakeClock{t: start}, 3)
		if frames[2].Probes.MountMs == nil || frames[2].Probes.MountState != "ok" {
			t.Fatalf("%v: an open session must still gate the probe: %+v", e, frames[2].Probes)
		}
	}
}

func TestStartSeq(t *testing.T) {
	d := fakeDeps()
	d.startSeq = 500
	frames, _ := collect(t, d, &fakeClock{t: start}, 2)
	if frames[0].Seq != 500 || frames[1].Seq != 501 {
		t.Fatalf("seq %d %d", frames[0].Seq, frames[1].Seq)
	}
}

func TestClockStepBackEvent(t *testing.T) {
	clk := &fakeClock{t: start}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var frames []sample.Frame
	run(ctx, clk, fakeDeps(), func(f sample.Frame, _ []sample.Proc) {
		frames = append(frames, f)
		if len(frames) == 3 {
			clk.advance(-10 * time.Second)
		}
		if len(frames) == 5 {
			cancel()
		}
	})
	if frames[3].T != frames[2].T+1 || frames[3].Self.Missed != 0 {
		t.Fatalf("T %d -> %d missed %d", frames[2].T, frames[3].T, frames[3].Self.Missed)
	}
	want := sample.Event{T: frames[3].T, Kind: "clock-step", Text: "wall clock stepped back 10 s"}
	if ev := frames[3].Events; len(ev) != 1 || ev[0] != want {
		t.Fatalf("events %+v", ev)
	}
	if len(frames[4].Events) != 0 {
		t.Fatalf("repeat event %+v", frames[4].Events)
	}
}

func TestSelfReadFailureKeepsBaseline(t *testing.T) {
	d := fakeDeps()
	n := 0
	d.self = func() (uint64, uint64, uint64, bool) {
		n++
		switch n {
		case 1:
			return 100, 4096, 5000, true
		case 2:
			return 0, 0, 0, false
		}
		return 300, 8192, 9000, true
	}
	frames, _ := collect(t, d, &fakeClock{t: start}, 3)
	if s := frames[1].Self; s.CPU != 0 || s.RSS != 4096 || s.MemCommit != 5000 {
		t.Fatalf("failed read: %+v", s)
	}
	if s := frames[2].Self; s.CPU != 100 || s.RSS != 8192 || s.MemCommit != 9000 {
		t.Fatalf("after failure: %+v", s)
	}
}

func TestMediaDisabledReportsOnce(t *testing.T) {
	d := fakeDeps()
	d.mediaErr = errors.New("open /etc/daybook/credentials: no such file or directory")
	frames, _ := collect(t, d, &fakeClock{t: start}, 3)
	want := sample.Event{T: frames[0].T, Kind: "probe-error", Text: "media: config: open /etc/daybook/credentials: no such file or directory"}
	if ev := frames[0].Events; len(ev) != 1 || ev[0] != want {
		t.Fatalf("first frame events %+v", ev)
	}
	if len(frames[1].Events)+len(frames[2].Events) != 0 || frames[2].Media != nil {
		t.Fatal("media error must be reported once and polling stay off")
	}
}

func TestPingErrorsReported(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	n := 0
	d.pingInternet = func(context.Context) (float64, error) {
		n++
		switch {
		case n <= 3:
			return 0, errors.New("socket: permission denied")
		case n == 4:
			return 9, nil
		case n == 5:
			return 0, errors.New("socket: permission denied") // re-armed by the success
		default:
			return 0, fmt.Errorf("ping x: %w", context.DeadlineExceeded) // timeouts are no answer, not an error
		}
	}
	frames, _ := collect(t, d, clk, 10)
	var got []string
	for _, f := range frames {
		for _, e := range f.Events {
			if e.Kind == "probe-error" {
				got = append(got, e.Text)
			}
		}
	}
	want := []string{"ping internet: socket: permission denied", "ping internet: socket: permission denied"}
	if !slices.Equal(got, want) {
		t.Fatalf("probe-error events %q, want %q", got, want)
	}
	if frames[2].Recon == nil || frames[2].Recon.Host != 10 {
		t.Fatalf("recon not carried: %+v", frames[2].Recon)
	}
}

func kinds(frames []sample.Frame) []string {
	var k []string
	for _, f := range frames {
		for _, e := range f.Events {
			k = append(k, e.Kind)
		}
	}
	return k
}

func TestNilProbeDepsSkipped(t *testing.T) {
	d := fakeDeps()
	d.cifs, d.pingInternet, d.pingWatcher, d.peer, d.mountLatency, d.mountSpace = nil, nil, nil, nil, nil, nil
	d.media = func(context.Context, time.Time) ([]sample.Session, map[string]string) {
		return []sample.Session{{App: "jellyfin"}}, nil // an open session would gate the mount probe
	}
	frames, _ := collect(t, d, &fakeClock{t: start}, 20)
	for i, f := range frames {
		if p := f.Probes; p.InternetMs != nil || p.WatcherMs != nil || p.MountMs != nil || p.MountTotal != 0 || p.WatcherRx != 0 {
			t.Fatalf("frame %d: nil probes produced values: %+v", i, p)
		}
	}
	if k := kinds(frames); len(k) != 0 {
		t.Fatalf("events %v", k)
	}
}

func TestExtraFillersRun(t *testing.T) {
	d := fakeDeps()
	var order []string
	d.extra = []extraFill{
		{Name: "a", Fill: func(now time.Time, f *sample.Frame) {
			order = append(order, "a")
			if len(f.Procs) == 0 || f.Self.ProcScanSec == 0 {
				t.Error("filler ran before the frame was filled")
			}
			f.Win = &sample.Win{CPUMHz: float64(now.Unix() - start.Unix())}
		}},
		{Name: "b", Fill: func(_ time.Time, f *sample.Frame) { order = append(order, "b"); f.Win.OnAC = true }},
	}
	frames, _ := collect(t, d, &fakeClock{t: start}, 2)
	if w := frames[1].Win; w == nil || w.CPUMHz != 2 || !w.OnAC {
		t.Fatalf("win %+v", w)
	}
	if strings.Join(order, "") != "abab" {
		t.Fatalf("order %v", order)
	}
}

func TestGroupsAfterProcsOrder(t *testing.T) {
	for _, after := range []bool{false, true} {
		d := fakeDeps()
		d.groupsAfterProcs = after
		var order []string
		cg, ps := d.cgroups, d.procs
		d.cgroups = func(now time.Time) ([]sample.Cgroup, error) { order = append(order, "g"); return cg(now) }
		d.procs = func(now time.Time, b uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
			order = append(order, "p")
			return ps(now, b)
		}
		frames, _ := collect(t, d, &fakeClock{t: start}, 2)
		want := map[bool]string{false: "gpgp", true: "pgpg"}[after]
		if got := strings.Join(order, ""); got != want || len(frames[1].Cgroups) != 1 {
			t.Fatalf("groupsAfterProcs=%v: order %s want %s", after, got, want)
		}
	}
}

// intervalDeps returns deps whose intervals hook reports 1 s per call unless next is set for the coming call.
func intervalDeps(next *[2]time.Duration, resets *int) deps {
	d := fakeDeps()
	d.intervals = func() (time.Duration, time.Duration) {
		b, u := next[0], next[1]
		next[0], next[1] = time.Second, time.Second
		return b, u
	}
	d.resetRates = func() { *resets++ }
	return d
}

// jumpRun runs n frames. After frame i (1-based), jumps[i] = {wall, biased, unbiased}: the wall clock moves
// forward by wall, and the next intervals call returns biased and unbiased (next is nil when there is no hook).
func jumpRun(t *testing.T, d deps, next *[2]time.Duration, n int, jumps map[int][3]time.Duration) []sample.Frame {
	t.Helper()
	clk := &fakeClock{t: start}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var frames []sample.Frame
	run(ctx, clk, d, func(f sample.Frame, _ []sample.Proc) {
		frames = append(frames, f)
		if j, ok := jumps[len(frames)]; ok {
			clk.advance(j[0] - time.Second) // the loop's own wait adds the last second
			if next != nil {
				next[0], next[1] = j[1], j[2]
			}
		}
		if len(frames) == n {
			cancel()
		}
	})
	if len(frames) != n {
		t.Fatalf("got %d frames, want %d", len(frames), n)
	}
	return frames
}

func TestSleepIsEventNotMissed(t *testing.T) {
	next := &[2]time.Duration{time.Second, time.Second}
	resets := 0
	d := intervalDeps(next, &resets)
	frames := jumpRun(t, d, next, 5, map[int][3]time.Duration{3: {600 * time.Second, 600 * time.Second, time.Second}})
	f := frames[3]
	if f.T != frames[2].T+600 || f.Self.Missed != 0 {
		t.Fatalf("T %d -> %d missed %d", frames[2].T, f.T, f.Self.Missed)
	}
	want := sample.Event{T: f.T, Kind: "sleep-resume", Text: "slept 599 s"}
	if len(f.Events) != 1 || f.Events[0] != want {
		t.Fatalf("events %+v", f.Events)
	}
	if k := kinds(frames); len(k) != 1 {
		t.Fatalf("events %v", k)
	}
	if resets != 1 {
		t.Fatalf("resetRates calls %d", resets)
	}
	if f.Probes.InternetMs != nil || f.Probes.WatcherMs != nil { // kicked on frame 3, before the sleep
		t.Fatal("a slot result from before the sleep was used")
	}
	if frames[4].Probes.InternetMs == nil || frames[2].Probes.InternetMs == nil {
		t.Fatal("pings should land normally around the sleep")
	}
}

// A probe still running when the machine sleeps finishes after resume: its result is dropped too.
func TestSleepDropsInFlightResult(t *testing.T) {
	var s slot[int]
	var pending func()
	s.kick(func(f func()) { pending = f }, 1, 1, func() int { return 7 })
	s.drop()
	pending()
	if _, ok := s.take(); ok {
		t.Fatal("in-flight result survived drop")
	}
	s.kick(func(f func()) { f() }, 2, 1, func() int { return 8 })
	if v, ok := s.take(); !ok || v != 8 {
		t.Fatalf("slot unusable after drop: %d %v", v, ok)
	}
}

func TestStallStillCountsMissed(t *testing.T) {
	next := &[2]time.Duration{time.Second, time.Second}
	resets := 0
	d := intervalDeps(next, &resets)
	frames := jumpRun(t, d, next, 5, map[int][3]time.Duration{3: {7 * time.Second, 7 * time.Second, 7 * time.Second}})
	if frames[3].T != frames[2].T+7 || frames[3].Self.Missed != 6 || frames[4].Self.Missed != 6 {
		t.Fatalf("T %d -> %d missed %d", frames[2].T, frames[3].T, frames[3].Self.Missed)
	}
	if k := kinds(frames); len(k) != 0 || resets != 0 {
		t.Fatalf("events %v resets %d", k, resets)
	}
}

func TestSrvForwardJumpStillMissed(t *testing.T) {
	frames := jumpRun(t, fakeDeps(), nil, 5, map[int][3]time.Duration{3: {600 * time.Second}})
	if frames[3].T != frames[2].T+600 || frames[3].Self.Missed != 599 {
		t.Fatalf("T %d -> %d missed %d", frames[2].T, frames[3].T, frames[3].Self.Missed)
	}
	if k := kinds(frames); len(k) != 0 {
		t.Fatalf("events %v", k)
	}
}

func TestForwardClockStepIsNotSleep(t *testing.T) {
	next := &[2]time.Duration{time.Second, time.Second}
	resets := 0
	d := intervalDeps(next, &resets)
	step := [3]time.Duration{600 * time.Second, time.Second, time.Second}
	// steps after frames 3 and 4 (back to back), a normal frame 5, then a step after frame 6
	frames := jumpRun(t, d, next, 8, map[int][3]time.Duration{3: step, 4: step, 6: step})
	want := sample.Event{T: frames[3].T, Kind: "clock-step", Text: "wall clock stepped forward 599 s"}
	if ev := frames[3].Events; len(ev) != 1 || ev[0] != want {
		t.Fatalf("frame 3 events %+v", ev)
	}
	if len(frames[4].Events)+len(frames[5].Events) != 0 {
		t.Fatalf("repeat step event %+v %+v", frames[4].Events, frames[5].Events)
	}
	if ev := frames[6].Events; len(ev) != 1 || ev[0].Kind != "clock-step" {
		t.Fatalf("step after a normal tick: %+v", ev)
	}
	if slices.Contains(kinds(frames), "sleep-resume") || frames[7].Self.Missed != 0 || resets != 0 {
		t.Fatalf("events %v missed %d resets %d", kinds(frames), frames[7].Self.Missed, resets)
	}
}

// monoClock is fakeClock whose times carry a monotonic reading, as time.Now's do. A wall-clock step moves the wall time
// and not the monotonic reading, which on Windows is the same biased interrupt time intervals reports.
type monoClock struct {
	fakeClock
	mono time.Time     // time.Now when the clock was made
	step time.Duration // how far the wall clock was stepped
}

func (c *monoClock) Now() time.Time {
	w := c.fakeClock.Now()
	m := c.mono.Add(w.Sub(start) - c.step)
	// time.Time is {wall uint64, ext int64, loc}: with the monotonic bit set, wall holds the seconds since 1885 above
	// bit 30 and the nanoseconds below, and ext the monotonic reading. Keep m's ext, give it w's wall.
	type bits struct {
		wall uint64
		ext  int64
		loc  *time.Location
	}
	const since1885 = -int64((1884*365 + 1884/4 - 1884/100 + 1884/400) * 86400)
	const unixFromYear1 = int64((1969*365 + 1969/4 - 1969/100 + 1969/400) * 86400)
	b := (*bits)(unsafe.Pointer(&m))
	b.wall = 1<<63 | uint64(w.Unix()+unixFromYear1+since1885)<<30 | uint64(w.Nanosecond())
	return m
}

// TestForwardClockStepWithMonotonicTimes: the step check compares wall time, not time.Now's monotonic reading.
func TestForwardClockStepWithMonotonicTimes(t *testing.T) {
	clk := &monoClock{fakeClock: fakeClock{t: start}, mono: time.Now()}
	a := clk.Now()
	clk.step, clk.fakeClock.t = 600*time.Second, start.Add(600*time.Second)
	if b := clk.Now(); b.Sub(a) != 0 || b.Round(0).Sub(a.Round(0)) != 600*time.Second || !b.Round(0).Equal(clk.fakeClock.t) {
		t.Fatalf("monoClock broken (time.Time layout changed?): mono %v wall %v", b.Sub(a), b.Round(0).Sub(a.Round(0)))
	}
	clk.step, clk.fakeClock.t = 0, start

	next := &[2]time.Duration{time.Second, time.Second}
	resets := 0
	d := intervalDeps(next, &resets)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var frames []sample.Frame
	run(ctx, clk, d, func(f sample.Frame, _ []sample.Proc) {
		if frames = append(frames, f); len(frames) == 3 {
			clk.step += 599 * time.Second // with the loop's own second, the wall moves 600 s; the monotonic reading 1 s
			clk.fakeClock.advance(599 * time.Second)
		}
		if len(frames) == 5 {
			cancel()
		}
	})
	want := sample.Event{T: frames[3].T, Kind: "clock-step", Text: "wall clock stepped forward 599 s"}
	if ev := frames[3].Events; len(ev) != 1 || ev[0] != want || frames[3].Self.Missed != 0 {
		t.Fatalf("frame 3 events %+v missed %d", ev, frames[3].Self.Missed)
	}
}
func TestSrvEventKindsUnchanged(t *testing.T) {
	cgs := func() func(time.Time) ([]sample.Cgroup, error) {
		n := 0
		return func(time.Time) ([]sample.Cgroup, error) {
			n++
			cg := []sample.Cgroup{{ID: "jellyfin.service", Name: "jellyfin", Kind: "service"}}
			if n == 2 {
				cg = append(cg, sample.Cgroup{ID: "cron.service", Name: "cron", Kind: "service"},
					sample.Cgroup{ID: "docker-a.scope", Name: "botapi", Kind: "container"},
					sample.Cgroup{ID: "t1", Name: "Sample Bot", Kind: "task"},
					sample.Cgroup{ID: "user-1000.slice", Name: "alice (user)", Kind: "user"})
			}
			return cg, nil
		}
	}
	d := fakeDeps()
	d.cgroups = cgs()
	frames, _ := collect(t, d, &fakeClock{t: start}, 3)
	if got := strings.Join(kinds(frames), ","); got != "service-start,container-start,service-stop,container-stop" {
		t.Fatalf("default kinds: %s", got)
	}
	d.cgroups, d.eventKinds = cgs(), map[string]bool{"task": true}
	frames, _ = collect(t, d, &fakeClock{t: start}, 3)
	if got := strings.Join(kinds(frames), ","); got != "task-start,task-stop" {
		t.Fatalf("task kinds: %s", got)
	}
}

func TestCollectorStartEvent(t *testing.T) {
	d := fakeDeps()
	calls := 0
	d.startEvent = func() *sample.Event {
		calls++
		return &sample.Event{Kind: "collector-start", Text: "previous health 42 s old"}
	}
	frames, _ := collect(t, d, &fakeClock{t: start}, 3)
	want := sample.Event{T: frames[0].T, Kind: "collector-start", Text: "previous health 42 s old"}
	if ev := frames[0].Events; len(ev) != 1 || ev[0] != want {
		t.Fatalf("frame 1 events %+v", ev)
	}
	if len(frames[1].Events)+len(frames[2].Events) != 0 || calls != 1 {
		t.Fatalf("later events %+v %+v calls %d", frames[1].Events, frames[2].Events, calls)
	}
}

func TestSrvNoCollectorStart(t *testing.T) {
	frames, _ := collect(t, fakeDeps(), &fakeClock{t: start}, 3)
	if slices.Contains(kinds(frames), "collector-start") {
		t.Fatal("collector-start on Linux deps")
	}
}

func TestErrSkipLeavesNoEvents(t *testing.T) {
	d := fakeDeps()
	n := 0
	d.cgroups = func(time.Time) ([]sample.Cgroup, error) {
		if n++; n == 2 {
			return nil, sample.ErrSkip
		}
		return []sample.Cgroup{{ID: "jellyfin.service", Name: "jellyfin", Kind: "service"}}, nil
	}
	frames, _ := collect(t, d, &fakeClock{t: start}, 3)
	if k := kinds(frames); len(k) != 0 {
		t.Fatalf("events %v", k)
	}
	if len(frames[1].Cgroups) != 0 || len(frames[2].Cgroups) != 1 {
		t.Fatalf("cgroups %d %d", len(frames[1].Cgroups), len(frames[2].Cgroups))
	}
}

// winGroupDeps wires the Windows grouping hooks to a fake scan that publishes the same groups every time.
func winGroupDeps(scans *int, onScan func()) deps {
	sh := &sample.WinShared{}
	feed := &sample.GroupFeed{Shared: sh}
	d := fakeDeps()
	d.procScanSec = 2
	d.groupsAfterProcs = true
	d.eventKinds = map[string]bool{"task": true}
	d.cgroups = feed.Cgroups
	d.extra = []extraFill{{Name: "groupfeed", Fill: feed.Extra}}
	d.procs = func(time.Time, uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		*scans++
		if onScan != nil {
			onScan()
		}
		sh.SetScan(1, []sample.Cgroup{{ID: "task/q", Name: "q", Kind: "task", CPU: 1}, {ID: "app/a", Name: "a", Kind: "app", CPU: 2}}, nil, nil)
		p := []sample.Proc{{PID: 1, Comm: "init"}}
		return p, sample.ProcOther{}, p, nil, nil
	}
	return d
}

func TestGroupsStableBetweenScans(t *testing.T) {
	scans := 0
	frames, _ := collect(t, winGroupDeps(&scans, nil), &fakeClock{t: start}, 10)
	if scans < 5 || scans > 6 { // the first tick always scans
		t.Fatalf("%d scans in 10 ticks at 2 s", scans)
	}
	for i, f := range frames {
		if len(f.Cgroups) != 2 || f.Cgroups[0].Name != "q" {
			t.Fatalf("frame %d has cgroups %+v", i, f.Cgroups)
		}
	}
	if k := kinds(frames); len(k) != 0 {
		t.Fatalf("task events on constant processes: %v", k)
	}
}

// TestGroupsKeptOnShed: under shed the groups repeat the last good scan's on every tick, with no events of their own.
func TestGroupsKeptOnShed(t *testing.T) {
	clk := &fakeClock{t: start}
	scans := 0
	var thr time.Duration
	d := winGroupDeps(&scans, func() {
		if scans == 3 { // a busy tick: the next 30 s are shed
			clk.advance(1100 * time.Millisecond)
			thr += 60 * time.Millisecond
		}
	})
	d.threadCPU = func() time.Duration { return thr }
	frames, _ := collect(t, d, clk, 36)
	for i, f := range frames {
		if len(f.Cgroups) != 2 {
			t.Fatalf("frame %d (shed %v): cgroups %+v", i, f.Self.Shed, f.Cgroups)
		}
	}
	if n := shedFrames(frames); n < 20 {
		t.Fatalf("only %d shed frames", n)
	}
	if k := kinds(frames); !slices.Equal(k, []string{"shed"}) { // the shed's own event, no group start or stop
		t.Fatalf("a shed tick made events: %v", k)
	}
}

func TestTaskGroupStartStopEvents(t *testing.T) {
	scans := 0
	d := winGroupDeps(&scans, nil)
	sh := &sample.WinShared{}
	feed := &sample.GroupFeed{Shared: sh}
	d.cgroups = feed.Cgroups
	d.extra = nil
	d.procs = func(time.Time, uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		scans++
		gs := []sample.Cgroup{{ID: "app/a", Name: "a", Kind: "app"}}
		if scans == 2 || scans == 3 { // the task group exists for two scans
			gs = append(gs, sample.Cgroup{ID: "task/q", Name: "q", Kind: "task"})
		}
		sh.SetScan(1, gs, nil, nil)
		return nil, sample.ProcOther{}, nil, nil, nil
	}
	frames, _ := collect(t, d, &fakeClock{t: start}, 12)
	var got []sample.Event
	for _, f := range frames {
		got = append(got, f.Events...)
	}
	if len(got) != 2 || got[0].Kind != "task-start" || got[0].Text != "q" || got[1].Kind != "task-stop" || got[1].Text != "q" {
		t.Fatalf("events %+v", got)
	}
}

// waitSpawn runs f off the tick goroutine and waits up to 200 ms for it, so quick fakes finish within their tick
// while a hung one is left behind.
func waitSpawn(f func()) {
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
	}
}

// runFrames runs n frames, calling each(i, f) after frame i (1-based).
func runFrames(t *testing.T, d deps, n int, each func(i int, f sample.Frame)) []sample.Frame {
	t.Helper()
	clk := &fakeClock{t: start}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var frames []sample.Frame
	run(ctx, clk, d, func(f sample.Frame, _ []sample.Proc) {
		frames = append(frames, f)
		if each != nil {
			each(len(frames), f)
		}
		if len(frames) == n {
			cancel()
		}
	})
	if len(frames) != n {
		t.Fatalf("got %d frames, want %d", len(frames), n)
	}
	for i := 1; i < n; i++ {
		if frames[i].T != frames[i-1].T+1 {
			t.Fatalf("T not consecutive at %d", i)
		}
	}
	return frames
}

func stuckText(f sample.Frame) string {
	return "stuck since " + time.Unix(f.T, 0).UTC().Format(time.RFC3339)
}

func TestHungPDHShowsStuckNotStale(t *testing.T) {
	d := fakeDeps()
	d.spawn = waitSpawn
	block := make(chan struct{})
	var calls sync.Map
	n := 0
	d.win = func(now time.Time) (sample.Win, error) {
		n++
		calls.Store(n, now.Unix())
		if n == 3 {
			<-block // kicked on frame 3, hangs for 10 s
		}
		return sample.Win{DiskReadMs: 4, CommitLimit: 9, GPU: []sample.GPU{{Key: "intel", Util: 3}}}, nil
	}
	frames := runFrames(t, d, 20, func(i int, _ sample.Frame) {
		if i == 13 {
			close(block)
			time.Sleep(50 * time.Millisecond) // the hung call finishes before frame 14
		}
	})
	if w := frames[2].Win; w == nil || w.DiskReadMs != 4 || w.SatState != "ok" { // kicked on frame 2
		t.Fatalf("frame 3 %+v", w)
	}
	for i := 3; i < 14; i++ { // frames 4-14: no result, then the late one from frame 3 is dropped
		w := frames[i].Win
		if w.DiskReadMs != 0 || w.CommitLimit != 0 || w.GPU != nil {
			t.Fatalf("frame %d carries stale saturation values: %+v", i+1, w)
		}
	}
	want := "pdh: " + stuckText(frames[2])
	for i := 8; i < 13; i++ { // more than 5 s outstanding from frame 9 on
		if w := frames[i].Win; w.SatState != want || !strings.Contains(w.GPUState, want) {
			t.Fatalf("frame %d state %q / %q, want %q", i+1, w.SatState, w.GPUState, want)
		}
	}
	if w := frames[7].Win; strings.Contains(w.SatState, "stuck") {
		t.Fatalf("stuck after only 5 s: %q", w.SatState)
	}
	if w := frames[16].Win; w.DiskReadMs != 4 || w.SatState != "ok" {
		t.Fatalf("no recovery: %+v", w)
	}
	if k := kinds(frames); len(k) != 1 || k[0] != "probe-stuck" {
		t.Fatalf("events %v", k)
	}
}

// The first sat call opens the PDH query and may take up to 60 s; later calls are stuck after 5 s.
func TestFirstSatCallSlowIsNotStuck(t *testing.T) {
	d := fakeDeps()
	d.spawn = waitSpawn
	first, later := make(chan struct{}), make(chan struct{})
	n := 0
	d.win = func(time.Time) (sample.Win, error) {
		n++
		switch n {
		case 1:
			<-first // kicked on frame 1, returns on frame 9
		case 3:
			<-later // kicked after the first answered, returns 8 s later
		}
		return sample.Win{DiskReadMs: 4}, nil
	}
	var laterFrame int
	frames := runFrames(t, d, 30, func(i int, _ sample.Frame) {
		switch {
		case i == 8:
			close(first)
			time.Sleep(50 * time.Millisecond)
		case n == 3 && laterFrame == 0:
			laterFrame = i
		case laterFrame != 0 && i == laterFrame+8:
			close(later)
			time.Sleep(50 * time.Millisecond)
		}
	})
	if laterFrame == 0 {
		t.Fatal("the third call was never kicked")
	}
	for i, f := range frames[:laterFrame] {
		if strings.Contains(f.Win.SatState, "stuck") || slices.ContainsFunc(f.Events, func(e sample.Event) bool { return e.Kind == "probe-stuck" }) {
			t.Fatalf("frame %d: a slow first call shows as stuck: %q", i+1, f.Win.SatState)
		}
	}
	if w := frames[9].Win; w.SatState != "ok" || w.DiskReadMs != 4 {
		t.Fatalf("the first call's result was not used: %+v", w)
	}
	if k := kinds(frames); len(k) != 1 || k[0] != "probe-stuck" {
		t.Fatalf("events %v, want one probe-stuck for the later 8 s call", k)
	}
}

func TestHungNVMLLeavesRestLive(t *testing.T) {
	d := fakeDeps()
	d.spawn = waitSpawn
	block := make(chan struct{})
	defer close(block)
	d.win = func(now time.Time) (sample.Win, error) {
		return sample.Win{DiskReadMs: float64(now.Unix() - start.Unix())}, nil
	}
	d.nvml = func(time.Time, sample.NVMLGate) ([]sample.GPU, string) { <-block; return nil, "ok" }
	net := 0.0
	wf := &sample.WinFiller{Shared: &sample.WinShared{}, Net: func() ([]sample.NetProg, int64, error) {
		net++
		return []sample.NetProg{{Name: "firefox", Down: net}}, 1, nil
	}}
	d.extra = []extraFill{{Name: "winfill", Fill: wf.Extra}}
	frames := runFrames(t, d, 10, nil)
	for i := 2; i < 10; i++ {
		w, prev := frames[i].Win, frames[i-1].Win
		if w.DiskReadMs <= prev.DiskReadMs || w.Net[0].Down <= prev.Net[0].Down {
			t.Fatalf("frame %d not updating: %+v", i+1, w)
		}
	}
	if st := frames[9].Win.GPUState; st != "nvml: "+stuckText(frames[0]) {
		t.Fatalf("GPUState %q", st)
	}
}

func TestRunQueueReachesWin(t *testing.T) {
	d := fakeDeps()
	sh := &sample.WinShared{}
	sh.SetScan(3, nil, []sample.ProcID{{PID: 9}}, nil)
	d.win = func(time.Time) (sample.Win, error) { return sample.Win{}, nil }
	d.extra = []extraFill{{Name: "winfill", Fill: (&sample.WinFiller{Shared: sh}).Extra}}
	frames, _ := collect(t, d, &fakeClock{t: start}, 2)
	if w := frames[1].Win; w == nil || w.RunQueue != 3 {
		t.Fatalf("win %+v", w)
	}
	if _, _, n, _ := sh.Scan(); len(n) != 1 {
		t.Fatal("the Win filler consumed the scan's new identities")
	}
}

// The NVML gate reads the sat result taken this tick: a PDH change reaches NVML within 2 ticks.
func TestNVMLGateReadsPreviousSat(t *testing.T) {
	d := fakeDeps()
	n := 0
	d.win = func(time.Time) (sample.Win, error) {
		n++
		g := sample.GPU{Key: "nvidia"}
		if n >= 5 {
			g.DedicatedUsed = 400 << 20
		}
		return sample.Win{GPU: []sample.GPU{g}, OnAC: true}, nil
	}
	var gates []sample.NVMLGate
	d.nvml = func(_ time.Time, g sample.NVMLGate) ([]sample.GPU, string) {
		gates = append(gates, g)
		if g.Dedicated > 0 {
			v := 61.0
			return []sample.GPU{{Key: "nvidia", TempC: &v}}, "ok"
		}
		return nil, "nvidia: idle, not polled"
	}
	frames := runFrames(t, d, 9, nil)
	// sat call 5 runs on frame 5; NVML sees it on frame 6 and its result shows on frame 7.
	if !gates[5].Known || gates[5].Dedicated != 400<<20 || gates[4].Dedicated != 0 || !gates[5].OnAC {
		t.Fatalf("gates %+v", gates)
	}
	if w := frames[6].Win; w.GPU[0].TempC == nil || w.GPUState != "ok" {
		t.Fatalf("frame 7 %+v", w)
	}
	if w := frames[5].Win; w.GPU[0].TempC != nil || w.GPUState != "nvidia: idle, not polled" {
		t.Fatalf("frame 6 %+v", w)
	}
}

func TestSrvHasNoWin(t *testing.T) {
	frames, _ := collect(t, fakeDeps(), &fakeClock{t: start}, 3)
	for _, f := range frames {
		if f.Win != nil {
			t.Fatal("server frame has Win")
		}
	}
}

// A sat call in flight when the machine sleeps is not "stuck" for the time asleep, and its result is dropped.
func TestSleepIsNotStuck(t *testing.T) {
	next := &[2]time.Duration{time.Second, time.Second}
	resets := 0
	d := intervalDeps(next, &resets)
	d.spawn = waitSpawn
	block := make(chan struct{})
	n := 0
	d.win = func(time.Time) (sample.Win, error) {
		if n++; n == 3 {
			<-block
		}
		return sample.Win{DiskQueue: 1}, nil
	}
	clk := &fakeClock{t: start}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var frames []sample.Frame
	run(ctx, clk, d, func(f sample.Frame, _ []sample.Proc) {
		frames = append(frames, f)
		switch len(frames) {
		case 3:
			clk.advance(599 * time.Second)
			next[0], next[1] = 600*time.Second, time.Second
		case 4:
			close(block)
			time.Sleep(50 * time.Millisecond)
		case 7:
			cancel()
		}
	})
	for _, f := range frames[3:] {
		if strings.Contains(f.Win.SatState, "stuck") {
			t.Fatalf("stuck after sleep: %q", f.Win.SatState)
		}
	}
	if frames[4].Win.DiskQueue != 0 || frames[5].Win.DiskQueue != 1 {
		t.Fatalf("pre-sleep result used or no recovery: %+v %+v", frames[4].Win, frames[5].Win)
	}
}

func TestStartNotesAreProbeErrors(t *testing.T) {
	d := fakeDeps()
	d.startNotes = []string{"mask: /x:3: bad"}
	frames, _ := collect(t, d, &fakeClock{t: start}, 2)
	want := sample.Event{T: frames[0].T, Kind: "probe-error", Text: "mask: /x:3: bad"}
	if ev := frames[0].Events; len(ev) != 1 || ev[0] != want || len(frames[1].Events) != 0 {
		t.Fatalf("events %+v / %+v", frames[0].Events, frames[1].Events)
	}
}

const synthJellyfin = `[{"Id":"raw-id-aaa","UserName":"viewer-a","Client":"Synthetic Client","DeviceName":"device-a",
 "NowPlayingItem":{"Id":"i1","Name":"Synthetic Film","MediaSources":[{"Bitrate":8000000}]},"PlayState":{"PlayMethod":"DirectPlay"}}]`

func TestLocalMediaNeverStored(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, synthJellyfin) }))
	defer srv.Close()
	mp := sample.NewMediaPoller(sample.MediaConfig{JellyfinURL: srv.URL, JellyfinKey: "SYNTHETIC-KEY-0001"}, nil)
	mp.CountOnly = true
	d := fakeDeps()
	d.media = mp.Poll
	d.host = func(time.Time) (sample.Host, uint64, error) {
		return sample.Host{PSI: sample.PSI{CPUSome: 99}}, 0, nil // forces a flight recording
	}
	dir := t.TempDir()
	free := func() uint64 { return 100 << 30 }
	st, err := store.Open(dir, free)
	if err != nil {
		t.Fatal(err)
	}
	rec := flight.New(dir, 300, 50, 7)
	var sink bytes.Buffer // every frame as published
	pub := func(f sample.Frame, _ []sample.Proc) { b, _ := json.Marshal(f); sink.Write(b) }
	out := newOut(st, rec, pub, nil, "", nil)
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	err = run(ctx, &fakeClock{t: start}, d, func(f sample.Frame, full []sample.Proc) {
		out(f, full)
		if n++; n == 70 {
			cancel()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	rec.Close()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	all := sink.String()
	if !strings.Contains(all, `"bitrate":8000000`) {
		t.Fatal("bitrate missing from frames, the test would prove nothing")
	}
	st2, err := store.Open(dir, free) // read back what reached disk
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	from, to := start.Unix()-1, start.Unix()+200
	st2.FramesEach(from, to, 50, nil, func(fs []sample.Frame) bool { b, _ := json.Marshal(fs); all += string(b); return true }) // inflated tier 0
	for _, step := range []int64{60, 3600} {                                                                                    // inflated tier 1 and 2
		bs, _ := st2.Query(from, to, step)
		if len(bs) == 0 {
			t.Errorf("step %d: no buckets, the test would prove nothing", step)
		}
		b, _ := json.Marshal(bs)
		all += string(b)
	}
	flights, _ := filepath.Glob(filepath.Join(dir, "flight", "*.json.z"))
	if len(flights) == 0 {
		t.Fatal("no flight recording was saved")
	}
	for _, p := range flights {
		raw, _ := os.ReadFile(p)
		inflated, err := io.ReadAll(flate.NewReader(bytes.NewReader(raw)))
		if err != nil {
			t.Fatal(err)
		}
		all += string(inflated)
	}
	for _, secret := range []string{"Synthetic Film", "viewer-a", "device-a", "Synthetic Client", "raw-id-aaa", "SYNTHETIC-KEY-0001"} {
		if strings.Contains(all, secret) {
			t.Errorf("%q reached frames, the store or a flight recording", secret)
		}
	}
}

func TestMediaKeyNeverLeaks(t *testing.T) {
	const key = "SYNTHETIC-KEY-0001"
	var sawKey atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), key) {
			sawKey.Store(true)
		}
		http.Error(w, "boom "+key, 500) // a server that echoes the key must not get it into any status
	}))
	defer srv.Close()
	d := fakeDeps()
	d.media = sample.NewMediaPoller(sample.MediaConfig{JellyfinURL: srv.URL, JellyfinKey: key}, nil).Poll
	frames, _ := collect(t, d, &fakeClock{t: start}, 15)
	b, _ := json.Marshal(frames)
	hb, _ := json.Marshal(health{Media: frames[14].MediaStatus})
	if !sawKey.Load() {
		t.Fatal("the fake never saw the key, the test would prove nothing")
	}
	if frames[14].MediaStatus["jellyfin"] != "unavailable: HTTP 500" {
		t.Fatalf("media status %v", frames[14].MediaStatus)
	}
	if strings.Contains(string(b), key) || strings.Contains(string(hb), key) {
		t.Fatal("the API key leaked into frames, events, media status or health")
	}
}

func TestUnreadableMediaConfMessage(t *testing.T) {
	const path = `C:\ProgramData\usualsuspects\daybook\media.conf`
	d := fakeDeps()
	d.mediaErr = mediaConfHint(fs.ErrPermission, path)
	frames, _ := collect(t, d, &fakeClock{t: start}, 1)
	ev := frames[0].Events
	if len(ev) != 1 || ev[0].Kind != "probe-error" {
		t.Fatalf("events %+v", ev)
	}
	if strings.Contains(ev[0].Text, "Jellyfin") || !strings.Contains(ev[0].Text, path) || !strings.Contains(ev[0].Text, "elevated PowerShell 7") {
		t.Errorf("event text:\n%s", ev[0].Text)
	}
	restart := `Stop-ScheduledTask -TaskPath '\usualsuspects\' -TaskName 'daybook'; Start-ScheduledTask -TaskPath '\usualsuspects\' -TaskName 'daybook'`
	lines := strings.Split(ev[0].Text, "\n") // the command stands alone on the last line, so it pastes as is
	if n := len(lines); n < 2 || lines[n-1] != restart || !strings.HasSuffix(lines[n-2], "in an elevated PowerShell 7:") {
		t.Errorf("event text does not end with the restart step:\n%s", ev[0].Text)
	}
}

// No NVIDIA driver on the machine is a state, not a probe error; a broken install still is one.
func TestNVMLNoDriverIsNotAProbeError(t *testing.T) {
	probeErrors := func(state string) (errs []string, last string) {
		d := fakeDeps()
		d.win = func(time.Time) (sample.Win, error) { return sample.Win{OnAC: true}, nil }
		d.nvml = func(time.Time, sample.NVMLGate) ([]sample.GPU, string) { return nil, state }
		frames := runFrames(t, d, 6, nil)
		for _, f := range frames {
			for _, e := range f.Events {
				if e.Kind == "probe-error" {
					errs = append(errs, e.Text)
				}
			}
		}
		return errs, frames[len(frames)-1].Win.GPUState
	}
	if errs, st := probeErrors("nvidia: none"); len(errs) != 0 || st != "nvidia: none" {
		t.Fatalf("no driver: errors %q, state %q", errs, st)
	}
	if errs, _ := probeErrors("nvml: unavailable: boom"); len(errs) != 1 {
		t.Fatalf("broken install: errors %q", errs)
	}
}

// TestTickFiguresRecorded: the tick thread's CPU, the process CPU and the scan wall go into the frame; a tick without
// a scan has no scan figure, and the GC figures are always there.
func TestTickFiguresRecorded(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	d.procScanSec = 2
	var thr, prc time.Duration
	d.threadCPU = func() time.Duration { return thr }
	d.procCPU = func() time.Duration { return prc }
	inner := d.procs
	d.procs = func(now time.Time, busy uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		thr += 3 * time.Millisecond
		prc += 5 * time.Millisecond
		clk.advance(7 * time.Millisecond)
		return inner(now, busy)
	}
	frames, _ := collect(t, d, clk, 3) // start+1 scans (the first tick), start+2 scans (even), start+3 does not
	for i, f := range frames[:2] {
		s := f.Self
		if s.TickCPUMs == nil || *s.TickCPUMs != 3 || s.TickProcCPUMs == nil || *s.TickProcCPUMs != 5 || s.ScanMs == nil || *s.ScanMs != 7 {
			t.Fatalf("scan frame %d: tickCpu %v procCpu %v scan %v", i, ptrStr(s.TickCPUMs), ptrStr(s.TickProcCPUMs), ptrStr(s.ScanMs))
		}
	}
	s := frames[2].Self
	if s.ScanMs != nil || s.TickCPUMs == nil || *s.TickCPUMs != 0 {
		t.Fatalf("non-scan frame: scan %v tickCpu %v", ptrStr(s.ScanMs), ptrStr(s.TickCPUMs))
	}
	for i, f := range frames {
		if f.Self.GCPauseMs == nil || f.Self.GCCPUMs == nil || f.Self.GCCycles == nil {
			t.Fatalf("frame %d: GC figures missing: %+v", i, f.Self)
		}
	}
}

// TestTickFiguresUnavailable: no thread or process clock gives no figure (nil), never a 0 that reads as measured.
func TestTickFiguresUnavailable(t *testing.T) {
	failed := func() time.Duration { return -1 } // a failed read is the same as none
	for _, c := range []struct {
		name          string
		thread, procs func() time.Duration
	}{{"nil clocks", nil, nil}, {"failed reads", failed, failed}} {
		d := fakeDeps()
		d.threadCPU, d.procCPU = c.thread, c.procs
		frames, _ := collect(t, d, &fakeClock{t: start}, 2)
		for i, f := range frames {
			if f.Self.TickCPUMs != nil || f.Self.TickProcCPUMs != nil {
				t.Fatalf("%s, frame %d: tickCpu %v procCpu %v, want nil", c.name, i, ptrStr(f.Self.TickCPUMs), ptrStr(f.Self.TickProcCPUMs))
			}
		}
	}
}

// TestShedEventCarriesReason: a slow tick starts one shed, with one "shed" event that says why and with what figures.
func TestShedEventCarriesReason(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	calls := 0
	inner := d.procs
	d.procs = func(now time.Time, busy uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		if calls++; calls == 3 {
			clk.advance(1100 * time.Millisecond)
		}
		return inner(now, busy)
	}
	frames, _ := collect(t, d, clk, 35)
	var texts []string
	for _, f := range frames {
		for _, e := range f.Events {
			if e.Kind == "shed" {
				texts = append(texts, e.Text)
			}
		}
	}
	if len(texts) != 1 || !strings.HasPrefix(texts[0], "shed 30 s: reason=wall tickMs=") ||
		!strings.Contains(texts[0], " tickCpuMs=n/a ") || !strings.Contains(texts[0], " scanMs=1100.0 ") || !strings.Contains(texts[0], " gcPauseMs=") {
		t.Fatalf("shed events %q", texts)
	}
}

// shedTicks drives the shed rule with procScanSec 2. onTick runs on each host call (one per tick, numbered from 1, scan
// telling whether the tick scans); onScan runs in each scan. It returns the frames and the reasons of the shed events.
func shedTicks(t *testing.T, budget float64, thread bool, frames int, onTick func(clk *fakeClock, thr *time.Duration, call int, scan bool), onScan func(clk *fakeClock, thr *time.Duration, scan int)) ([]sample.Frame, []string) {
	t.Helper()
	clk := &fakeClock{t: start}
	d := fakeDeps()
	d.procScanSec, d.budgetPerSec = 2, budget
	var thr time.Duration
	if thread {
		d.threadCPU = func() time.Duration { return thr }
	}
	calls, scans := 0, 0
	d.host = func(now time.Time) (sample.Host, uint64, error) {
		calls++
		if onTick != nil {
			onTick(clk, &thr, calls, now.Unix()%2 == 0 || calls == 1)
		}
		return sample.Host{}, 0, nil
	}
	inner := d.procs
	d.procs = func(now time.Time, busy uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		scans++
		if onScan != nil {
			onScan(clk, &thr, scans)
		}
		return inner(now, busy)
	}
	fs, _ := collect(t, d, clk, frames)
	var reasons []string
	for _, f := range fs {
		for _, e := range f.Events {
			if e.Kind == "shed" {
				_, after, _ := strings.Cut(e.Text, "reason=")
				reason, _, _ := strings.Cut(after, " ")
				reasons = append(reasons, reason)
			}
		}
	}
	return fs, reasons
}

func shedFrames(fs []sample.Frame) int {
	n := 0
	for _, f := range fs {
		if f.Self.Shed {
			n++
		}
	}
	return n
}

// TestShedCPU: half the budget, within 20..69 ms; no budget known counts as 0.1.
func TestShedCPU(t *testing.T) {
	for _, c := range []struct{ budget, want float64 }{{0.0992, 49.6}, {0.1504, 69}, {0.05, 25}, {0.01, 20}, {0, 50}} {
		if got := shedCPUMs(c.budget); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("shedCPUMs(%v) = %v, want %v", c.budget, got, c.want)
		}
	}
}

// TestPausedTickDoesNotShed: a second-long pause on a tick without a scan, with almost no CPU, keeps the process data.
func TestPausedTickDoesNotShed(t *testing.T) {
	fs, reasons := shedTicks(t, 0.0992, true, 10, func(clk *fakeClock, thr *time.Duration, call int, scan bool) {
		if call == 3 {
			if scan {
				t.Fatal("tick 3 should be a copy tick")
			}
			clk.advance(1100 * time.Millisecond)
			*thr += time.Millisecond
		}
	}, nil)
	if fs[2].Self.TickMs < 1100 || fs[2].Self.ScanMs != nil {
		t.Fatalf("pause not simulated on a copy tick: tickMs %v scan %v", fs[2].Self.TickMs, ptrStr(fs[2].Self.ScanMs))
	}
	if n := shedFrames(fs); n != 0 || len(reasons) != 0 {
		t.Fatalf("%d shed frames, reasons %v", n, reasons)
	}
}

// TestPausedScanTickDoesNotShed: the pause falls outside a fast scan on a scan tick.
func TestPausedScanTickDoesNotShed(t *testing.T) {
	fs, reasons := shedTicks(t, 0.0992, true, 10, func(clk *fakeClock, thr *time.Duration, call int, scan bool) {
		if call == 2 {
			if !scan {
				t.Fatal("tick 2 should scan")
			}
			clk.advance(1100 * time.Millisecond)
			*thr += 2 * time.Millisecond
		}
	}, func(clk *fakeClock, _ *time.Duration, _ int) { clk.advance(5 * time.Millisecond) })
	if s := fs[1].Self; s.TickMs < 1100 || s.ScanMs == nil || *s.ScanMs != 5 {
		t.Fatalf("pause not simulated: tickMs %v scan %v", s.TickMs, ptrStr(s.ScanMs))
	}
	if n := shedFrames(fs); n != 0 || len(reasons) != 0 {
		t.Fatalf("%d shed frames, reasons %v", n, reasons)
	}
}

// TestBusyTickSheds: 60 ms of the tick thread's own CPU passes 49.6 ms (half of 0.0992) and sheds at once.
func TestBusyTickSheds(t *testing.T) {
	fs, reasons := shedTicks(t, 0.0992, true, 6, func(_ *fakeClock, thr *time.Duration, call int, _ bool) {
		if call == 3 {
			*thr += 60 * time.Millisecond
		}
	}, nil)
	if fs[2].Self.Shed || !fs[3].Self.Shed || !fs[5].Self.Shed || !slices.Equal(reasons, []string{"cpu"}) {
		t.Fatalf("shed %v %v %v, reasons %v", fs[2].Self.Shed, fs[3].Self.Shed, fs[5].Self.Shed, reasons)
	}
}

// TestBlockingScanShedsWithScanEvery2s: scans that block for over a second with little CPU shed on the second in a row.
func TestBlockingScanShedsWithScanEvery2s(t *testing.T) {
	fs, reasons := shedTicks(t, 0.0992, true, 8, nil, func(clk *fakeClock, thr *time.Duration, _ int) {
		clk.advance(1100 * time.Millisecond)
		*thr += 2 * time.Millisecond
	})
	second := -1
	for i, n := 0, 0; i < len(fs); i++ {
		if fs[i].Self.ScanMs != nil {
			if n++; n == 2 {
				second = i
				break
			}
		}
	}
	if second < 0 || fs[second].Self.Shed || shedFrames(fs[:second]) != 0 || !fs[second+1].Self.Shed {
		t.Fatalf("second scan at frame %d; shed frames %d", second, shedFrames(fs))
	}
	if !slices.Equal(reasons, []string{"scan-wall"}) {
		t.Fatalf("reasons %v", reasons)
	}
}

// TestStillBlockingScanKeepsShed: a shed does not reset the slow-scan run, so each 10 s scan of the shed, still slow,
// extends it; the "shed" event is only on entry, and the process data never stops.
func TestStillBlockingScanKeepsShed(t *testing.T) {
	fs, reasons := shedTicks(t, 0.0992, true, 40, nil, func(clk *fakeClock, _ *time.Duration, _ int) {
		clk.advance(1100 * time.Millisecond)
	})
	if !slices.Equal(reasons, []string{"scan-wall"}) {
		t.Fatalf("reasons %v", reasons)
	}
	first := slices.IndexFunc(fs, func(f sample.Frame) bool { return f.Self.Shed })
	if first < 0 || shedFrames(fs) != len(fs)-first {
		t.Fatalf("shed from frame %d, %d shed frames of %d: the shed should never end", first, shedFrames(fs), len(fs))
	}
	last := int64(0)
	for i, f := range fs {
		if len(f.Procs) == 0 {
			t.Fatalf("frame %d has no procs", i)
		}
		if f.Self.Shed && f.Self.ScanMs != nil {
			if last != 0 && f.T-last != shedScanSec {
				t.Fatalf("shed scans at %d and %d", last, f.T)
			}
			last = f.T
		}
	}
	if last == 0 {
		t.Fatal("no scan during the shed")
	}
}

// TestOneSlowScanDoesNotShed: one blocking scan between normal ones is noise.
func TestOneSlowScanDoesNotShed(t *testing.T) {
	fs, reasons := shedTicks(t, 0.0992, true, 10, nil, func(clk *fakeClock, _ *time.Duration, scan int) {
		if scan == 2 {
			clk.advance(1100 * time.Millisecond)
		}
	})
	if n := shedFrames(fs); n != 0 || len(reasons) != 0 {
		t.Fatalf("%d shed frames, reasons %v", n, reasons)
	}
}

// TestShedFallsBackToWallWhenNoThreadCPU: without a thread CPU figure a slow tick sheds, as before the rule.
func TestShedFallsBackToWallWhenNoThreadCPU(t *testing.T) {
	fs, reasons := shedTicks(t, 0.0992, false, 6, func(clk *fakeClock, _ *time.Duration, call int, _ bool) {
		if call == 3 {
			clk.advance(1100 * time.Millisecond)
		}
	}, nil)
	if fs[2].Self.Shed || !fs[3].Self.Shed || !slices.Equal(reasons, []string{"wall"}) {
		t.Fatalf("shed %v %v, reasons %v", fs[2].Self.Shed, fs[3].Self.Shed, reasons)
	}
}

// TestSleepInsideTickDoesNotShed: 30 s of wall inside one tick, with 1 ms of CPU, is a wait, not work.
func TestSleepInsideTickDoesNotShed(t *testing.T) {
	fs, reasons := shedTicks(t, 0.0992, true, 6, func(clk *fakeClock, thr *time.Duration, call int, _ bool) {
		if call == 3 {
			clk.advance(30 * time.Second)
			*thr += time.Millisecond
		}
	}, nil)
	if fs[2].Self.TickMs < 30000 {
		t.Fatalf("sleep not simulated: tickMs %v", fs[2].Self.TickMs)
	}
	if n := shedFrames(fs); n != 0 || len(reasons) != 0 {
		t.Fatalf("%d shed frames, reasons %v", n, reasons)
	}
}

// TestServerBudget: a 0.05 CPU-s per s budget (a 5 % quota) makes the limit 25 ms: 30 ms sheds, 20 ms does not.
func TestServerBudget(t *testing.T) {
	for _, c := range []struct {
		cpu  time.Duration
		shed bool
	}{{30 * time.Millisecond, true}, {20 * time.Millisecond, false}} {
		fs, reasons := shedTicks(t, 0.05, true, 6, func(_ *fakeClock, thr *time.Duration, call int, _ bool) {
			if call == 3 {
				*thr += c.cpu
			}
		}, nil)
		if got := shedFrames(fs) > 0; got != c.shed || (c.shed && !slices.Equal(reasons, []string{"cpu"})) {
			t.Fatalf("tick CPU %v: shed %v (want %v), reasons %v", c.cpu, got, c.shed, reasons)
		}
	}
}

// TestGCPauseUpperBound: the pause figure is Σ new count × bucket upper bound; an unbounded last bucket counts at its
// lower bound, so the figure stays finite (a +Inf would make the frame unencodable).
func TestGCPauseUpperBound(t *testing.T) {
	b := []float64{0, 0.001, 0.01, math.Inf(1)}
	prev := &metrics.Float64Histogram{Counts: []uint64{1, 0, 0}, Buckets: b}
	cur := &metrics.Float64Histogram{Counts: []uint64{3, 1, 2}, Buckets: b}
	if got := pauseMs(prev, cur); got != 2*1+1*10+2*10 {
		t.Fatalf("pauseMs = %v, want 32", got)
	}
}

func ptrStr[T any](p *T) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

// TestBoostThreadCalledOnTickThread: the boost runs once, before the first tick, on the OS thread that then runs every tick.
func TestBoostThreadCalledOnTickThread(t *testing.T) {
	d := fakeDeps()
	var boosts int
	var boostTID, hostTID uint64
	hostBefore := false
	host := d.host
	d.boostThread = func() string {
		boosts++
		boostTID = osThreadID()
		return ""
	}
	d.host = func(now time.Time) (sample.Host, uint64, error) {
		if hostTID == 0 {
			hostTID = osThreadID()
			hostBefore = boosts == 0
		}
		return host(now)
	}
	frames, _ := collect(t, d, &fakeClock{t: start}, 3)
	if boosts != 1 || hostBefore || boostTID == 0 || boostTID != hostTID {
		t.Fatalf("boosts %d, host ran before the boost %v, boost thread %d, tick thread %d", boosts, hostBefore, boostTID, hostTID)
	}
	for i, f := range frames {
		if len(f.Events) != 0 {
			t.Fatalf("frame %d: events %+v after a successful boost", i, f.Events)
		}
	}
}

func TestBoostThreadFailureNoted(t *testing.T) {
	d := fakeDeps()
	d.boostThread = func() string { return "thread priority unchanged: access denied" }
	frames, _ := collect(t, d, &fakeClock{t: start}, 2)
	want := sample.Event{T: frames[0].T, Kind: "probe-error", Text: "thread priority unchanged: access denied"}
	if ev := frames[0].Events; len(ev) != 1 || ev[0] != want || len(frames[1].Events) != 0 {
		t.Fatalf("events %+v / %+v", frames[0].Events, frames[1].Events)
	}
}

// capDeps returns fake deps for the cap controller: host busy busy %, run queue rq in every frame's Win, and a process
// clock that runs 20 ms per tick (self60 2 %). calls records each setCap rate; failFrom fails every call to that rate.
func capDeps(busy, rq float64, ctl *capctl.Ctl, calls *[]uint32, fail func(uint32) bool) deps {
	d := fakeDeps()
	d.host = func(time.Time) (sample.Host, uint64, error) {
		return sample.Host{CPU: sample.CPUPct{User: busy, Idle: 100 - busy}}, 0, nil
	}
	d.extra = append(d.extra, extraFill{Name: "runqueue", Fill: func(_ time.Time, f *sample.Frame) { f.Win = &sample.Win{RunQueue: rq} }})
	var cpu time.Duration
	d.procCPU = func() time.Duration { cpu += 10 * time.Millisecond; return cpu } // read twice per tick
	d.cap = ctl
	d.setCap = func(r uint32) error {
		*calls = append(*calls, r)
		if fail != nil && fail(r) {
			return errors.New("access denied")
		}
		return nil
	}
	return d
}

// TestAcceptedIsReported: a step down from 313 that the job refuses is retried once at the floor, then reported once as
// stuck; capRate keeps the last accepted rate and the controller stops adjusting.
func TestAcceptedIsReported(t *testing.T) {
	ctl := capctl.New(94, 313)
	ctl.Accepted(313)
	var calls []uint32
	frames, _ := collect(t, capDeps(85, 0, ctl, &calls, func(r uint32) bool { return r == 94 }), &fakeClock{t: start}, 5)
	if !slices.Equal(calls, []uint32{94, 94}) {
		t.Fatalf("setCap calls %v, want the step down and one retry at the floor", calls)
	}
	stuck := 0
	for i, f := range frames {
		if f.Self.CapRate != 313 {
			t.Errorf("frame %d: capRate %d, want 313", i, f.Self.CapRate)
		}
		for _, e := range f.Events {
			if e.Kind == "probe-error" && strings.HasPrefix(e.Text, "cap: stuck at 313: ") {
				stuck++
			}
		}
	}
	if stuck != 1 {
		t.Fatalf("%d stuck events, want 1: %v", stuck, kinds(frames))
	}
	if ctl.AtCeiling() || ctl.PaceRate() != 94 {
		t.Fatalf("stuck: AtCeiling %v, PaceRate %d, want false and the floor 94", ctl.AtCeiling(), ctl.PaceRate())
	}
}

// TestNoJobNoController: no setCap (no job, or Linux) means no capRate and no controller steps.
func TestNoJobNoController(t *testing.T) {
	ctl := capctl.New(94, 313)
	var calls []uint32
	d := capDeps(20, 0, ctl, &calls, nil)
	d.setCap = nil
	frames, _ := collect(t, d, &fakeClock{t: start}, 70)
	for i, f := range frames {
		if f.Self.CapRate != 0 {
			t.Fatalf("frame %d: capRate %d, want 0", i, f.Self.CapRate)
		}
	}
	if ctl.Eligible() || ctl.Current() != 94 {
		t.Fatalf("the controller stepped: eligible %v, current %d", ctl.Eligible(), ctl.Current())
	}
}

// TestCapRateTiming: capRate in frame T is the rate in force during second T; a change decided at the end of tick T
// shows from frame T+1. A busy host drops the ceiling at once.
func TestCapRateTiming(t *testing.T) {
	ctl := capctl.New(94, 313)
	ctl.Accepted(313)
	var calls []uint32
	frames, _ := collect(t, capDeps(85, 0, ctl, &calls, nil), &fakeClock{t: start}, 3)
	if got := []uint32{frames[0].Self.CapRate, frames[1].Self.CapRate, frames[2].Self.CapRate}; !slices.Equal(got, []uint32{313, 94, 94}) {
		t.Fatalf("capRate %v, want 313 then 94 from the next frame", got)
	}
	if !slices.Equal(calls, []uint32{94}) {
		t.Fatalf("setCap calls %v", calls)
	}
}

// TestCapFailedHostReadDrops: a failed host read leaves an all-zero CPU, which reads as 100 % busy: the floor, on purpose
// (an unreadable machine is no reason to give the collector more CPU).
func TestCapFailedHostReadDrops(t *testing.T) {
	ctl := capctl.New(94, 313)
	ctl.Accepted(313)
	var calls []uint32
	d := capDeps(20, 0, ctl, &calls, nil)
	d.host = func(time.Time) (sample.Host, uint64, error) { return sample.Host{}, 0, errors.New("read failed") }
	collect(t, d, &fakeClock{t: start}, 2)
	if ctl.Current() != 94 {
		t.Fatalf("current %d after a failed host read, want the floor", ctl.Current())
	}
}

// TestCapRisesOnQuietMachine: after the 60-s self60 warm-up, three quiet seconds reach the ceiling. A run queue of 10 holds
// the floor while its scan is fresh; with every scan failing (lastScanOK never set) it is ignored and the rate rises.
func TestCapRisesOnQuietMachine(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rq       float64
		scanFail bool
		want     uint32
	}{{"quiet", 0, false, 313}, {"fresh run queue 10", 10, false, 94}, {"stale run queue 10", 10, true, 313}} {
		ctl := capctl.New(94, 313)
		var calls []uint32
		d := capDeps(20, tc.rq, ctl, &calls, nil)
		if tc.scanFail {
			d.procs = func(time.Time, uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
				return nil, sample.ProcOther{}, nil, nil, errors.New("scan failed")
			}
		}
		frames, _ := collect(t, d, &fakeClock{t: start}, 65)
		if got := frames[64].Self.CapRate; got != tc.want {
			t.Errorf("%s: capRate %d after 65 s, want %d (calls %v)", tc.name, got, tc.want, calls)
		}
	}
}

// TestCapResetOnSleepResume: a sleep-resume restarts the self60 warm-up, so the ceiling waits another 60 s.
func TestCapResetOnSleepResume(t *testing.T) {
	ctl := capctl.New(94, 313)
	var calls []uint32
	next := &[2]time.Duration{time.Second, time.Second}
	resets := 0
	d := intervalDeps(next, &resets)
	c := capDeps(20, 0, ctl, &calls, nil)
	d.host, d.extra, d.procCPU, d.cap, d.setCap = c.host, c.extra, c.procCPU, c.cap, c.setCap
	frames := jumpRun(t, d, next, 70, map[int][3]time.Duration{30: {600 * time.Second, 600 * time.Second, time.Second}})
	if got := frames[69].Self.CapRate; got != 94 || len(calls) != 0 {
		t.Fatalf("capRate %d (calls %v) 40 s after a sleep-resume, want the floor and no change", got, calls)
	}
}

// TestCapResetAtCeilingDrops: a sleep-resume or a forward wall-clock step taken at the ceiling restarts the self60 window
// and drops to the floor on that frame's step, with a quiet host (busy 20 %).
func TestCapResetAtCeilingDrops(t *testing.T) {
	for _, tc := range []struct {
		name string
		jump [3]time.Duration // wall, biased, unbiased
	}{{"sleep-resume", [3]time.Duration{600 * time.Second, 600 * time.Second, time.Second}},
		{"clock step forward", [3]time.Duration{30 * time.Second, time.Second, time.Second}}} {
		ctl := capctl.New(94, 313)
		var calls []uint32
		next := &[2]time.Duration{time.Second, time.Second}
		resets := 0
		d := intervalDeps(next, &resets)
		c := capDeps(20, 0, ctl, &calls, nil)
		d.host, d.extra, d.procCPU, d.cap, d.setCap = c.host, c.extra, c.procCPU, c.cap, c.setCap
		frames := jumpRun(t, d, next, 67, map[int][3]time.Duration{65: tc.jump})
		if !slices.Equal(calls, []uint32{313, 94}) || frames[64].Self.CapRate != 313 || frames[65].Self.CapRate != 313 || frames[66].Self.CapRate != 94 {
			t.Errorf("%s: calls %v, capRate %d %d %d, want the ceiling before and the floor from the frame after the jump's",
				tc.name, calls, frames[64].Self.CapRate, frames[65].Self.CapRate, frames[66].Self.CapRate)
		}
	}
}

// TestCapRefusedRiseNotedOnce: a ceiling the job refuses falls back to the floor (accepted), is noted once, and is
// retried only after 3 more quiet seconds, not on every tick.
func TestCapRefusedRiseNotedOnce(t *testing.T) {
	ctl := capctl.New(94, 313)
	var calls []uint32
	frames, _ := collect(t, capDeps(20, 0, ctl, &calls, func(r uint32) bool { return r == 313 }), &fakeClock{t: start}, 72)
	if !slices.Equal(calls, []uint32{313, 94, 313, 94, 313, 94, 313, 94}) {
		t.Fatalf("setCap calls %v, want a try every 3 quiet seconds from second 63", calls)
	}
	var notes []string
	for _, f := range frames {
		for _, e := range f.Events {
			if strings.HasPrefix(e.Text, "cap: ") {
				notes = append(notes, e.Text)
			}
		}
	}
	if len(notes) != 1 || notes[0] != "cap: rate 313 refused, at the floor 94: access denied" {
		t.Fatalf("cap events %q, want one refusal note", notes)
	}
}

// expensiveDeps makes every scan cost 60 ms of tick-thread CPU, over the 49.6 ms limit: each one sheds or extends the
// shed. Its processes carry a GPU each, built afresh per scan.
func expensiveDeps(thr *time.Duration) deps {
	d := fakeDeps()
	d.budgetPerSec = 0.0992
	d.threadCPU = func() time.Duration { return *thr }
	d.procs = func(now time.Time, _ uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		*thr += 60 * time.Millisecond
		p := []sample.Proc{{PID: 1, Comm: "init", GPUs: []sample.ProcGPU{{Key: "nvidia", Util: 5}}}}
		full := []sample.Proc{{PID: 1, Comm: "init", GPUs: []sample.ProcGPU{{Key: "nvidia", Util: 5}}}, {PID: 2}}
		return p, sample.ProcOther{Count: 1}, full, &sample.Recon{Raw: 1, Host: 2}, nil
	}
	return d
}

// TestExpensiveScanStillProducesData: when every scan is over the CPU limit, the shed never ends but every frame still
// carries procs, from a fresh scan every 10 s.
func TestExpensiveScanStillProducesData(t *testing.T) {
	var thr time.Duration
	frames, fulls := collect(t, expensiveDeps(&thr), &fakeClock{t: start}, 120)
	for i, f := range frames {
		if len(f.Procs) == 0 {
			t.Fatalf("frame %d has no procs", i)
		}
	}
	if n := checkShedFrames(t, frames, fulls); n != 119 {
		t.Fatalf("%d shed frames, want 119", n)
	}
	if k := kinds(frames); !slices.Equal(k, []string{"shed"}) {
		t.Fatalf("events %v, want one shed", k)
	}
}

// TestShedCopiesAreIndependent: changing one frame's process (its GPUs included) changes no other frame.
func TestShedCopiesAreIndependent(t *testing.T) {
	var thr time.Duration
	frames, _ := collect(t, expensiveDeps(&thr), &fakeClock{t: start}, 25)
	for i := range frames {
		frames[i].Procs[0].Comm = fmt.Sprint("m", i)
		frames[i].Procs[0].GPUs[0].Util = float64(1000 + i)
	}
	for i, f := range frames {
		if f.Procs[0].Comm != fmt.Sprint("m", i) || f.Procs[0].GPUs[0].Util != float64(1000+i) {
			t.Fatalf("frame %d shares its procs with another frame: %q %v", i, f.Procs[0].Comm, f.Procs[0].GPUs[0].Util)
		}
	}
}

// TestScanFromTIsPreviousScan: a scan's rates cover the interval since the previous successful scan; the first scan,
// and the first after a sleep-resume, have no such start.
func TestScanFromTIsPreviousScan(t *testing.T) {
	var thr time.Duration
	frames, _ := collect(t, expensiveDeps(&thr), &fakeClock{t: start}, 25)
	s0 := start.Unix()
	for i, f := range frames {
		var scanT, from int64
		switch {
		case f.T < s0+11:
			scanT = s0 + 1
		case f.T < s0+21:
			scanT, from = s0+11, s0+1
		default:
			scanT, from = s0+21, s0+11
		}
		if f.Self.ScanT != scanT || f.Self.ScanFromT != from {
			t.Fatalf("frame %d (T %d): scanT %d scanFromT %d, want %d %d", i, f.T, f.Self.ScanT, f.Self.ScanFromT, scanT, from)
		}
	}

	next := &[2]time.Duration{time.Second, time.Second}
	resets := 0
	d := intervalDeps(next, &resets)
	sd := expensiveDeps(&thr)
	d.procs, d.threadCPU, d.budgetPerSec = sd.procs, sd.threadCPU, sd.budgetPerSec
	// a sleep after the third frame (T start+3): frames[3] is T start+10, the scan at start+11 is frames[4]
	frames = jumpRun(t, d, next, 14, map[int][3]time.Duration{3: {7 * time.Second, 7 * time.Second, time.Second}})
	if resets != 1 || frames[3].T != s0+10 || frames[4].T != s0+11 {
		t.Fatalf("sleep not simulated: resets %d, T %d %d", resets, frames[3].T, frames[4].T)
	}
	if f := frames[4]; f.Self.ScanMs == nil || f.Self.ScanT != s0+11 || f.Self.ScanFromT != 0 {
		t.Fatalf("first scan after the sleep: scan %v scanT %d scanFromT %d, want start+11 and 0", ptrStr(f.Self.ScanMs), f.Self.ScanT, f.Self.ScanFromT)
	}
}

// TestScanFromTAcrossFailedScan: a failed scan does not move the rate baseline: the scan after it covers the interval
// since the last successful one (ok at +1, failed at +11, ok at +21: scanFromT +1, not +11).
func TestScanFromTAcrossFailedScan(t *testing.T) {
	var thr time.Duration
	d := expensiveDeps(&thr)
	ok := d.procs
	calls := 0
	d.procs = func(now time.Time, busy uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		if calls++; calls == 2 {
			return nil, sample.ProcOther{}, nil, nil, errors.New("scan failed")
		}
		return ok(now, busy)
	}
	frames, _ := collect(t, d, &fakeClock{t: start}, 25)
	s0 := start.Unix()
	seen := map[int64]int64{}
	for _, f := range frames {
		if f.Self.ScanT != 0 && f.Self.ScanT > f.T-1 { // a frame carrying its own scan
			seen[f.Self.ScanT] = f.Self.ScanFromT
		}
	}
	if len(seen) != 2 || seen[s0+1] != 0 || seen[s0+21] != s0+1 {
		t.Fatalf("scanT -> scanFromT %v, want {%d: 0, %d: %d}", seen, s0+1, s0+21, s0+1)
	}
}

// TestScanTimerNeverAboveBudget: the wait is anchored to the second by wall time, so a backward step between the
// tick's start and the timer must not ask for more than scanBudget.
func TestScanTimerNeverAboveBudget(t *testing.T) {
	g := newScanRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := 0
	clk := &stepBackClock{fakeClock: g.clk}
	host := g.d.host
	g.d.host = func(now time.Time) (sample.Host, uint64, error) { clk.armed.Store(true); return host(now) } // the tick's only later Now is the scan wait's
	run(ctx, clk, g.d, func(sample.Frame, []sample.Proc) {
		if n++; n == 12 {
			cancel()
		}
	})
	asked := 0
	for tt := start.Unix() - 10; tt < start.Unix()+60; tt++ {
		for _, d := range g.askedAt(tt) {
			asked++
			if d > g.d.scanBudget {
				t.Fatalf("timer asked for %v at T %d, budget %v", d, tt, g.d.scanBudget)
			}
		}
	}
	if asked == 0 {
		t.Fatal("no timer was asked for")
	}
}

// stepBackClock reads 3 s early on the first Now call after arm: the wall clock stepping back inside a tick.
type stepBackClock struct {
	*fakeClock
	armed atomic.Bool
}

func (c *stepBackClock) Now() time.Time {
	if c.armed.CompareAndSwap(true, false) {
		return c.fakeClock.Now().Add(-3 * time.Second)
	}
	return c.fakeClock.Now()
}

// TestSleepResumeDropsCopies: the first frame after a sleep-resume in a shed has a fresh scan or no procs, never a
// copy from before the sleep.
func TestSleepResumeDropsCopies(t *testing.T) {
	var thr time.Duration
	next := &[2]time.Duration{time.Second, time.Second}
	resets := 0
	d := intervalDeps(next, &resets)
	sd := expensiveDeps(&thr)
	d.procs, d.threadCPU, d.budgetPerSec = sd.procs, sd.threadCPU, sd.budgetPerSec
	frames := jumpRun(t, d, next, 6, map[int][3]time.Duration{3: {7 * time.Second, 7 * time.Second, time.Second}})
	if !frames[2].Self.Shed || frames[2].Self.ScanT != start.Unix()+1 {
		t.Fatalf("no shed copy before the sleep: shed %v scanT %d", frames[2].Self.Shed, frames[2].Self.ScanT)
	}
	f := frames[3]
	if !slices.Contains(kinds(frames[3:4]), "sleep-resume") || !f.Self.Shed {
		t.Fatalf("frame 3: events %v shed %v", kinds(frames[3:4]), f.Self.Shed)
	}
	if f.Self.ScanMs == nil && (len(f.Procs) != 0 || f.Self.ScanT != 0) {
		t.Fatalf("frame after the sleep carries a copy: procs %d scanT %d", len(f.Procs), f.Self.ScanT)
	}
	if f.Self.ScanT != 0 && f.Self.ScanT < f.T-1 {
		t.Fatalf("pre-sleep scanT %d on frame T %d", f.Self.ScanT, f.T)
	}
}

// TestFailedScanUnderShedRetriesEvery10s: a failing scan during a shed is retried every 10 s, not on every tick.
func TestFailedScanUnderShedRetriesEvery10s(t *testing.T) {
	var thr time.Duration
	d := expensiveDeps(&thr)
	ok := d.procs
	var calls []int64
	d.procs = func(now time.Time, busy uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		if calls = append(calls, now.Unix()); len(calls) == 1 {
			return ok(now, busy)
		}
		return nil, sample.ProcOther{}, nil, nil, errors.New("snapshot failed")
	}
	frames, _ := collect(t, d, &fakeClock{t: start}, 25)
	s0 := start.Unix()
	if want := []int64{s0 + 1, s0 + 11, s0 + 21}; !slices.Equal(calls, want) {
		t.Fatalf("scans at %v, want %v", calls, want)
	}
	for i, f := range frames {
		if copyOK := f.T < s0+11; copyOK != (len(f.Procs) > 0) || copyOK != (f.Self.ScanT == s0+1) || (!copyOK && f.Self.ScanT != 0) {
			t.Fatalf("frame %d (T %d): procs %d scanT %d", i, f.T, len(f.Procs), f.Self.ScanT)
		}
	}
}

// TestMissedSecondStillScansWithin11s: when the second due for the shed scan is missed, the next tick scans.
func TestMissedSecondStillScansWithin11s(t *testing.T) {
	var thr time.Duration
	clk := &fakeClock{t: start}
	d := expensiveDeps(&thr)
	s0 := start.Unix()
	d.host = func(now time.Time) (sample.Host, uint64, error) {
		if now.Unix() == s0+10 { // a paused tick (no CPU) that runs past start+11
			clk.advance(1100 * time.Millisecond)
		}
		return sample.Host{}, 0, nil
	}
	frames, _ := collect(t, d, clk, 15)
	var scans []int64
	for _, f := range frames {
		if f.Self.ScanMs != nil {
			scans = append(scans, f.T)
		}
	}
	if !slices.Contains(scans, s0+12) || slices.ContainsFunc(frames, func(f sample.Frame) bool { return f.T == s0+11 }) {
		t.Fatalf("scans at %v (start %d): want one at start+12, after the missed start+11", scans, s0)
	}
	if scans[1] != s0+12 {
		t.Fatalf("second scan at %d, want start+12", scans[1]-s0)
	}
}

// scanRig drives the scan worker: a per-thread CPU clock, so the scan's CPU lands on the
// worker's thread and the wall arm is off; a scan timer that fires only on the ticks marked "miss" and is never ready
// otherwise; one signal per scan the worker has handed over (scanSent); and gates that hold chosen scans.
type scanRig struct {
	t         *testing.T
	clk       *fakeClock
	d         deps
	miss      map[int64]bool // tick T whose deadline wait times out
	missAll   bool
	onScan    func(n int, now time.Time) // inside procs, on the worker, before any gate; scan n counts from 1
	afterScan func(n int)                // inside procs, after the gate
	scans     atomic.Int32
	mu        sync.Mutex
	cpu       map[uint64]time.Duration
	sig       map[int]chan struct{}
	sent      int
	in        map[int]chan struct{} // closed when scan n enters procs
	gates     map[int]chan struct{}
	asked     map[int64][]time.Duration // the timer durations asked for, by tick T
	scanTIDs  []uint64
	exited    chan struct{}
	exitOnce  sync.Once
}

func newScanRig(t *testing.T) *scanRig {
	g := &scanRig{t: t, clk: &fakeClock{t: start}, miss: map[int64]bool{}, cpu: map[uint64]time.Duration{},
		sig: map[int]chan struct{}{}, in: map[int]chan struct{}{}, gates: map[int]chan struct{}{}, asked: map[int64][]time.Duration{}, exited: make(chan struct{})}
	d := fakeDeps()
	d.scanBudget, d.procScanSec = 500*time.Millisecond, 2
	d.threadCPU = func() time.Duration {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.cpu[osThreadID()]
	}
	d.scanTimer = func(dd time.Duration) <-chan time.Time {
		tt := g.clk.Now().Unix()
		g.mu.Lock()
		g.asked[tt] = append(g.asked[tt], dd)
		m := g.missAll || g.miss[tt]
		g.mu.Unlock()
		if !m {
			return nil // never ready
		}
		ch := make(chan time.Time, 1)
		ch <- time.Time{}
		return ch
	}
	d.scanSent = func() {
		g.mu.Lock()
		g.sent++
		ch := g.chanLocked(g.sig, g.sent)
		g.mu.Unlock()
		close(ch)
	}
	d.scanExit = func() { g.exitOnce.Do(func() { close(g.exited) }) }
	d.procs = func(now time.Time, _ uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		n := int(g.scans.Add(1))
		g.mu.Lock()
		g.scanTIDs = append(g.scanTIDs, osThreadID())
		gate := g.gates[n]
		in := g.chanLocked(g.in, n)
		g.mu.Unlock()
		if g.onScan != nil {
			g.onScan(n, now)
		}
		close(in)
		if gate != nil {
			<-gate
		}
		if g.afterScan != nil {
			g.afterScan(n)
		}
		p := []sample.Proc{{PID: 1, Comm: fmt.Sprint(now.Unix())}}
		return p, sample.ProcOther{Count: 3}, cloneProcs(p), &sample.Recon{Raw: 9, Host: 10}, nil
	}
	g.d = d
	return g
}

func (g *scanRig) chanLocked(m map[int]chan struct{}, n int) chan struct{} {
	if m[n] == nil {
		m[n] = make(chan struct{})
	}
	return m[n]
}

// waitSent waits (2 s at most) until the worker has handed over scan n.
func (g *scanRig) waitSent(n int) { g.t.Helper(); g.wait(g.sig, n, "handed over") }

// waitIn waits (2 s at most) until scan n has entered procs (past onScan).
func (g *scanRig) waitIn(n int) { g.t.Helper(); g.wait(g.in, n, "started") }

func (g *scanRig) wait(m map[int]chan struct{}, n int, what string) {
	g.t.Helper()
	g.mu.Lock()
	ch := g.chanLocked(m, n)
	g.mu.Unlock()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		g.t.Fatalf("scan %d was never %s", n, what)
	}
}

// hold makes scan n block until the returned release runs (at the latest at cleanup).
func (g *scanRig) hold(n int) (release func()) {
	ch := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(ch) }) }
	g.t.Cleanup(release)
	g.mu.Lock()
	g.gates[n] = ch
	g.mu.Unlock()
	return release
}

// burn spends d of the calling thread's fake CPU.
func (g *scanRig) burn(d time.Duration) {
	g.mu.Lock()
	g.cpu[osThreadID()] += d
	g.mu.Unlock()
}

func (g *scanRig) askedAt(tt int64) []time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asked[tt])
}

// run runs n frames, calling each(i, f) after frame i (1-based).
func (g *scanRig) run(n int, each func(i int, f sample.Frame)) ([]sample.Frame, [][]sample.Proc) {
	g.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var frames []sample.Frame
	var fulls [][]sample.Proc
	run(ctx, g.clk, g.d, func(f sample.Frame, full []sample.Proc) {
		frames = append(frames, f)
		fulls = append(fulls, full)
		if each != nil {
			each(len(frames), f)
		}
		if len(frames) == n {
			cancel()
		}
	})
	if len(frames) != n {
		g.t.Fatalf("got %d frames, want %d", len(frames), n)
	}
	return frames, fulls
}

func eventsOf(frames []sample.Frame, kind string) []sample.Event {
	var out []sample.Event
	for _, f := range frames {
		for _, e := range f.Events {
			if e.Kind == kind {
				out = append(out, e)
			}
		}
	}
	return out
}

// TestInlineWhenNoBudget: with no budget the scan runs on the tick's own thread, with no worker.
func TestInlineWhenNoBudget(t *testing.T) {
	g := newScanRig(t)
	g.d.scanBudget = 0
	var hostTID atomic.Uint64
	host := g.d.host
	g.d.host = func(now time.Time) (sample.Host, uint64, error) { hostTID.Store(osThreadID()); return host(now) }
	frames, _ := g.run(8, nil)
	for _, tid := range g.scanTIDs {
		if tid != hostTID.Load() {
			t.Fatalf("scan on thread %d, tick on %d", tid, hostTID.Load())
		}
	}
	for i, f := range frames {
		scan := i == 0 || f.T%2 == 0
		if f.Self.ScanCPUMs != nil || (f.Self.ScanMs != nil) != scan || (scan && f.Self.ScanT != f.T) || (!scan && f.Self.ScanT != f.T-1) {
			t.Fatalf("frame %d (T %d): scanMs %v scanCpuMs %v scanT %d", i, f.T, ptrStr(f.Self.ScanMs), ptrStr(f.Self.ScanCPUMs), f.Self.ScanT)
		}
	}
}

// TestScanRunsOnBoostedWorker: the scan runs on its own thread, boosted like the tick's, both before the first tick; a
// failed worker boost is one probe-error in the first frame.
func TestScanRunsOnBoostedWorker(t *testing.T) {
	g := newScanRig(t)
	var mu sync.Mutex
	var boosts []uint64
	hostSeen, boostedLate := false, false
	g.d.boostThread = func() string {
		mu.Lock()
		defer mu.Unlock()
		boosts = append(boosts, osThreadID())
		boostedLate = boostedLate || hostSeen
		return ""
	}
	var hostTID uint64
	host := g.d.host
	g.d.host = func(now time.Time) (sample.Host, uint64, error) {
		mu.Lock()
		hostSeen, hostTID = true, osThreadID()
		mu.Unlock()
		return host(now)
	}
	frames, _ := g.run(4, nil)
	if len(boosts) != 2 || boostedLate || boosts[0] != hostTID || boosts[1] == hostTID {
		t.Fatalf("boosts on %v (late %v), tick thread %d", boosts, boostedLate, hostTID)
	}
	for _, tid := range g.scanTIDs {
		if tid != boosts[1] {
			t.Fatalf("scan on thread %d, worker boosted %d", tid, boosts[1])
		}
	}
	if k := kinds(frames); len(k) != 0 {
		t.Fatalf("events %v after successful boosts", k)
	}

	g = newScanRig(t)
	calls := 0
	g.d.boostThread = func() string {
		if calls++; calls == 2 {
			return "thread priority unchanged: access denied"
		}
		return ""
	}
	frames, _ = g.run(2, nil)
	want := sample.Event{T: frames[0].T, Kind: "probe-error", Text: "scan thread: thread priority unchanged: access denied"}
	if ev := frames[0].Events; len(ev) != 1 || ev[0] != want || len(frames[1].Events) != 0 {
		t.Fatalf("events %+v / %+v", frames[0].Events, frames[1].Events)
	}
}

// TestScanInTimeIsFresh: an instant scan is delivered in its own frame; copy frames name the previous second's scan.
func TestScanInTimeIsFresh(t *testing.T) {
	g := newScanRig(t)
	frames, _ := g.run(10, nil)
	for i, f := range frames {
		scan := i == 0 || f.T%2 == 0
		s := f.Self
		if scan && (s.ScanT != f.T || s.ScanMs == nil || s.ScanCPUMs == nil || f.Procs[0].Comm != fmt.Sprint(f.T)) {
			t.Fatalf("scan frame %d (T %d): scanT %d scanMs %v scanCpuMs %v", i, f.T, s.ScanT, ptrStr(s.ScanMs), ptrStr(s.ScanCPUMs))
		}
		if !scan && (s.ScanT != f.T-1 || s.ScanMs != nil || len(f.Procs) == 0) {
			t.Fatalf("copy frame %d (T %d): scanT %d scanMs %v", i, f.T, s.ScanT, ptrStr(s.ScanMs))
		}
	}
}

// TestScanDeadlineFrameOnTime: a scan past the deadline leaves its frame on time, with the previous scan's procs.
func TestScanDeadlineFrameOnTime(t *testing.T) {
	g := newScanRig(t)
	s0 := start.Unix()
	g.hold(3) // the scan kicked at start+4
	g.miss[s0+4] = true
	frames, _ := g.run(5, nil)
	f := frames[3]
	if f.T != s0+4 || f.Self.ScanT != s0+2 || f.Self.ScanMs != nil || f.Self.TickMs >= 1000 || f.Self.Missed != 0 || f.Procs[0].Comm != fmt.Sprint(s0+2) {
		t.Fatalf("frame T %d: scanT %d scanMs %v tickMs %v missed %d", f.T, f.Self.ScanT, ptrStr(f.Self.ScanMs), f.Self.TickMs, f.Self.Missed)
	}
	if a := g.askedAt(s0 + 4); len(a) != 1 || a[0] != 500*time.Millisecond {
		t.Fatalf("timer asked %v at the deadline tick", a)
	}
}

// TestScanDeadlineAnchoredToSecond: a tick that woke 600 ms into its second does not wait for its scan at all, so the
// next boundary is not crossed.
func TestScanDeadlineAnchoredToSecond(t *testing.T) {
	g := newScanRig(t)
	s0 := start.Unix()
	host := g.d.host
	g.d.host = func(now time.Time) (sample.Host, uint64, error) {
		if now.Unix() == s0+4 {
			g.clk.advance(600 * time.Millisecond)
		}
		return host(now)
	}
	var mu sync.Mutex
	asked := map[int64][]time.Duration{}
	g.d.scanTimer = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		asked[g.clk.Now().Unix()] = append(asked[g.clk.Now().Unix()], d)
		mu.Unlock()
		if d > 0 {
			g.clk.advance(d) // real time passing: an unanchored wait would cross the boundary
		}
		ch := make(chan time.Time, 1)
		ch <- g.clk.Now()
		return ch
	}
	frames, _ := g.run(6, nil)
	for _, d := range asked[s0+4] {
		if d > 0 {
			t.Fatalf("the late tick asked the timer for %v", d)
		}
	}
	for i, f := range frames {
		if f.Self.Missed != 0 {
			t.Fatalf("frame %d (T %d): missed %d", i, f.T, f.Self.Missed)
		}
	}
}

// TestFinishedScanBeatsTimer: a scan handed over just as the timer fires is delivered, not counted a miss.
func TestFinishedScanBeatsTimer(t *testing.T) {
	g := newScanRig(t)
	g.d.procScanSec = 1
	k := 0
	g.d.scanTimer = func(time.Duration) <-chan time.Time {
		k++
		g.waitSent(k) // both select cases are ready from here
		ch := make(chan time.Time, 1)
		ch <- time.Time{}
		return ch
	}
	frames, _ := g.run(50, nil)
	for i, f := range frames {
		if f.Self.ScanT != f.T || f.Self.ScanMs == nil {
			t.Fatalf("frame %d (T %d): scanT %d scanMs %v: a finished scan lost to the timer", i, f.T, f.Self.ScanT, ptrStr(f.Self.ScanMs))
		}
	}
}

// TestLateScanDeliveredWithItsTime: a late scan arrives in the next frame, dated by its kick.
func TestLateScanDeliveredWithItsTime(t *testing.T) {
	g := newScanRig(t)
	s0 := start.Unix()
	release := g.hold(3)
	g.miss[s0+4] = true
	frames, _ := g.run(5, func(i int, _ sample.Frame) {
		if i == 4 {
			release()
			g.waitSent(3)
		}
	})
	f := frames[4]
	if f.T != s0+5 || f.Self.ScanT != s0+4 || f.Self.ScanFromT != s0+2 || f.Self.ScanMs == nil || f.Procs[0].Comm != fmt.Sprint(s0+4) {
		t.Fatalf("frame T %d: scanT %d scanFromT %d scanMs %v procs %+v", f.T, f.Self.ScanT, f.Self.ScanFromT, ptrStr(f.Self.ScanMs), f.Procs)
	}
}

// TestOneScanInFlight: a blocked scan is never started twice, raises one probe-stuck, and the flag clears on delivery.
func TestOneScanInFlight(t *testing.T) {
	g := newScanRig(t)
	s0 := start.Unix()
	release := g.hold(3)
	g.hold(4)
	g.miss[s0+4] = true
	frames, _ := g.run(19, func(i int, _ sample.Frame) {
		if i == 11 {
			g.waitIn(3)
			if n := g.scans.Load(); n != 3 {
				t.Fatalf("%d scans started while one was blocked, want 3", n)
			}
			release()
			g.waitSent(3)
		}
	})
	stuck := eventsOf(frames, "probe-stuck")
	want := []sample.Event{
		{T: s0 + 10, Kind: "probe-stuck", Text: "procs: stuck since " + time.Unix(s0+4, 0).UTC().Format(time.RFC3339)},
		{T: s0 + 18, Kind: "probe-stuck", Text: "procs: stuck since " + time.Unix(s0+12, 0).UTC().Format(time.RFC3339)},
	}
	if !slices.Equal(stuck, want) {
		t.Fatalf("stuck events %+v, want %+v", stuck, want)
	}
	for _, f := range frames[3:11] {
		if f.Self.ScanT != s0+2 || f.Self.ScanMs != nil {
			t.Fatalf("frame T %d: scanT %d scanMs %v, want copies of start+2", f.T, f.Self.ScanT, ptrStr(f.Self.ScanMs))
		}
	}
	if f := frames[11]; f.Self.ScanT != s0+4 || f.Self.ScanMs == nil {
		t.Fatalf("frame T %d: scanT %d, want the released scan", f.T, f.Self.ScanT)
	}
}

// TestCopiesStopAtMaxAge: copies stop after scanMaxAge; the scan that finally arrives still shows, with its old T.
func TestCopiesStopAtMaxAge(t *testing.T) {
	g := newScanRig(t)
	s0 := start.Unix()
	release := g.hold(3)
	g.miss[s0+4] = true
	frames, fulls := g.run(24, func(i int, _ sample.Frame) {
		if i == 23 {
			release()
			g.waitSent(3)
		}
	})
	for i, f := range frames[3:23] {
		old := f.T-(s0+2) > scanMaxAge
		if old != (len(f.Procs) == 0) || old != (f.Self.ScanT == 0) || (old && fulls[i+3] != nil) {
			t.Fatalf("frame T %d: procs %d scanT %d full %d", f.T, len(f.Procs), f.Self.ScanT, len(fulls[i+3]))
		}
	}
	if f := frames[23]; f.Self.ScanT != s0+4 || f.Self.ScanMs == nil || len(f.Procs) == 0 {
		t.Fatalf("delivering frame T %d: scanT %d procs %d", f.T, f.Self.ScanT, len(f.Procs))
	}
}

// lateRun runs n frames; after every frame for which kicked is true it waits for the worker to hand that scan over,
// so every kicked scan is delivered on the next frame. It returns the frames and the number of kicks.
func lateRun(g *scanRig, n int, kicked func(i int, f sample.Frame) bool) ([]sample.Frame, int) {
	kicks := 0
	frames, _ := g.run(n, func(i int, f sample.Frame) {
		if kicked(i, f) {
			kicks++
			g.waitSent(kicks)
		}
	})
	return frames, kicks
}

func deliveries(frames []sample.Frame) int {
	n := 0
	for _, f := range frames {
		if f.Self.ScanMs != nil {
			n++
		}
	}
	return n
}

// TestDeadlineMissAloneDoesNotShed: 700-ms scans, all late, shed nothing (real sleeps, about 4.2 s).
func TestDeadlineMissAloneDoesNotShed(t *testing.T) {
	g := newScanRig(t)
	g.missAll = true
	g.onScan = func(int, time.Time) { time.Sleep(700 * time.Millisecond) }
	frames, kicks := lateRun(g, 11, func(i int, f sample.Frame) bool { return i == 1 || f.T%2 == 0 })
	if d := deliveries(frames); kicks != 6 || d != kicks || int(g.scans.Load()) != kicks {
		t.Fatalf("kicks %d deliveries %d scans %d", kicks, d, g.scans.Load())
	}
	for i, f := range frames {
		if f.Self.ScanMs != nil && (*f.Self.ScanMs < 700 || f.Self.ScanT != f.T-1) {
			t.Fatalf("frame %d (T %d): scanMs %v scanT %d, want a late delivery", i, f.T, *f.Self.ScanMs, f.Self.ScanT)
		}
	}
	if n := shedFrames(frames); n != 0 || len(eventsOf(frames, "shed")) != 0 {
		t.Fatalf("%d shed frames, events %v", n, kinds(frames))
	}
}

// TestLateSlowScansShedOnce: two late scans over a second each shed once, when the second is delivered (about 2.2 s).
func TestLateSlowScansShedOnce(t *testing.T) {
	g := newScanRig(t)
	g.missAll = true
	g.onScan = func(n int, _ time.Time) {
		if n <= 2 {
			time.Sleep(1100 * time.Millisecond)
		}
	}
	frames, kicks := lateRun(g, 4, func(i int, _ sample.Frame) bool { return i <= 2 })
	if d := deliveries(frames); kicks != 2 || d != 2 || g.scans.Load() != 2 {
		t.Fatalf("kicks %d deliveries %d scans %d", kicks, d, g.scans.Load())
	}
	shed := eventsOf(frames, "shed")
	// the reason fires on frame 3, which delivers the second scan; its event goes out with frame 4, the first shed frame
	if len(shed) != 1 || shed[0].T != frames[3].T || !strings.Contains(shed[0].Text, "reason=scan-wall") || frames[2].Self.Shed || !frames[3].Self.Shed {
		t.Fatalf("shed events %+v, frame 4 shed %v", shed, frames[3].Self.Shed)
	}
}

// TestOneDeliveryPerFrame: a frame that delivers a late scan never waits for another. At 2 s it kicks the due scan
// without waiting, and that scan arrives on the next frame. At 1 s it skips the kick, so the next tick starts with
// nothing in flight, waits, and the frames are fresh again (ScanT == T) within 2 frames.
func TestOneDeliveryPerFrame(t *testing.T) {
	s0 := start.Unix()
	t.Run("2 s", func(t *testing.T) {
		g := newScanRig(t)
		release := g.hold(2) // kicked at start+2, delivered at start+4, a due tick
		g.miss[s0+2] = true
		frames, _ := g.run(5, func(i int, _ sample.Frame) {
			switch i {
			case 3:
				release()
				g.waitSent(2)
			case 4:
				g.waitSent(3)
			}
		})
		if f := frames[3]; f.Self.ScanT != s0+2 || f.Self.ScanMs == nil || f.Procs[0].Comm != fmt.Sprint(s0+2) {
			t.Fatalf("frame 4: scanT %d scanMs %v", f.Self.ScanT, ptrStr(f.Self.ScanMs))
		}
		if a := g.askedAt(s0 + 4); len(a) != 0 {
			t.Fatalf("the delivering frame waited for its own kick: timer asked %v", a)
		}
		if f := frames[4]; f.Self.ScanT != s0+4 || f.Self.ScanMs == nil {
			t.Fatalf("frame 5: scanT %d scanMs %v", f.Self.ScanT, ptrStr(f.Self.ScanMs))
		}
	})
	t.Run("1 s", func(t *testing.T) {
		g := newScanRig(t)
		g.d.procScanSec = 1
		release := g.hold(1)
		g.miss[s0+1] = true
		frames, _ := g.run(6, func(i int, _ sample.Frame) {
			if i == 1 {
				release()
				g.waitSent(1)
			}
		})
		if f := frames[1]; f.Self.ScanT != s0+1 || f.Self.ScanMs == nil || f.Procs[0].Comm != fmt.Sprint(s0+1) {
			t.Fatalf("frame 2: scanT %d scanMs %v", f.Self.ScanT, ptrStr(f.Self.ScanMs))
		}
		if a := g.askedAt(s0 + 2); len(a) != 0 {
			t.Fatalf("the delivering frame waited for a kick: timer asked %v", a)
		}
		if f := frames[2]; f.Self.ScanT != f.T || f.Self.ScanFromT != s0+1 {
			t.Fatalf("frame 3: scanT %d scanFromT %d, want fresh again with the skipped second in its interval", f.Self.ScanT, f.Self.ScanFromT)
		}
		for i, f := range frames[2:] {
			if f.Self.ScanT != f.T || f.Self.ScanMs == nil {
				t.Fatalf("frame %d (T %d): scanT %d, want fresh", i+3, f.T, f.Self.ScanT)
			}
		}
		if n := g.scans.Load(); n != 5 { // start+1, then start+3..6: start+2 was skipped
			t.Fatalf("%d scans, want 5", n)
		}
	})
}

// TestDiscardResetsAgain: a stale job that enters procs only after the resume uses up the resume's rate reset; the
// discard asks for another, so the first post-resume scan still starts from no baseline.
func TestDiscardResetsAgain(t *testing.T) {
	g := newScanRig(t)
	s0 := start.Unix()
	release := g.hold(3) // the gate stands for the worker not having reached procs yet
	g.miss[s0+4] = true
	next := [2]time.Duration{time.Second, time.Second}
	g.d.intervals = func() (time.Duration, time.Duration) {
		b, u := next[0], next[1]
		next = [2]time.Duration{time.Second, time.Second}
		return b, u
	}
	var pending atomic.Bool
	var mu sync.Mutex
	var resets []int
	g.d.resetRates = func() { pending.Store(true) }
	g.d.scanReset = func() { pending.Store(true) }
	g.afterScan = func(n int) { // the reset check, after the gate: the stale job reaches it after the resume
		if pending.Swap(false) {
			mu.Lock()
			resets = append(resets, n)
			mu.Unlock()
		}
	}
	frames, _ := g.run(6, func(i int, _ sample.Frame) {
		switch i {
		case 4:
			g.clk.advance(6 * time.Second)
			next = [2]time.Duration{7 * time.Second, time.Second}
		case 5:
			release()
			g.waitSent(3)
		}
	})
	if len(eventsOf(frames, "sleep-resume")) != 1 {
		t.Fatalf("no sleep-resume: events %v", kinds(frames))
	}
	f := frames[5]
	if f.Self.ScanMs == nil || f.Self.ScanT != f.T || f.Self.ScanFromT != 0 {
		t.Fatalf("first scan after the resume: scanMs %v scanT %d (T %d) scanFromT %d", ptrStr(f.Self.ScanMs), f.Self.ScanT, f.T, f.Self.ScanFromT)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(resets, []int{3, 4}) {
		t.Fatalf("resets in scans %v, want [3 4]: the first post-resume scan must reset", resets)
	}
}

// TestScanCPUCountsForCPUArm: the worker's scan CPU counts with the tick's for the CPU arm.
func TestScanCPUCountsForCPUArm(t *testing.T) {
	g := newScanRig(t)
	g.d.budgetPerSec = 0.0992
	g.onScan = func(int, time.Time) { g.burn(60 * time.Millisecond) }
	host := g.d.host
	g.d.host = func(now time.Time) (sample.Host, uint64, error) { g.burn(time.Millisecond); return host(now) }
	frames, _ := g.run(3, nil)
	s := frames[0].Self
	if s.ScanCPUMs == nil || *s.ScanCPUMs != 60 || s.TickCPUMs == nil || *s.TickCPUMs != 1 {
		t.Fatalf("scanCpuMs %v tickCpuMs %v", ptrStr(s.ScanCPUMs), ptrStr(s.TickCPUMs))
	}
	shed := eventsOf(frames[:2], "shed") // the reason fires on frame 1; its event goes out with frame 2
	if len(shed) != 1 || !strings.Contains(shed[0].Text, "reason=cpu") || !strings.Contains(shed[0].Text, " scanCpuMs=60.0") || !frames[1].Self.Shed {
		t.Fatalf("shed events %+v, frame 2 shed %v", shed, frames[1].Self.Shed)
	}
}

// TestSleepResumeDiscardsInFlightScan: a scan in flight across a sleep never shows, its time asleep is not stuck time,
// and the samplers' rate reset runs on the worker before the next scan.
func TestSleepResumeDiscardsInFlightScan(t *testing.T) {
	for _, c := range []struct {
		name    string
		resumes []int // frames after which the machine sleeps 7 s
		release int   // frame after which the stale scan returns
	}{{"one resume", []int{4}, 7}, {"two resumes", []int{4, 6}, 8}} {
		t.Run(c.name, func(t *testing.T) {
			g := newScanRig(t)
			s0 := start.Unix()
			release := g.hold(3)
			g.miss[s0+4] = true
			next := [2]time.Duration{time.Second, time.Second}
			g.d.intervals = func() (time.Duration, time.Duration) {
				b, u := next[0], next[1]
				next = [2]time.Duration{time.Second, time.Second}
				return b, u
			}
			var pending, inProcs atomic.Bool
			type reset struct {
				tid    uint64
				scan   int
				during bool
			}
			var mu sync.Mutex
			var resets []reset
			g.d.resetRates = func() { pending.Store(true) }
			g.onScan = func(n int, _ time.Time) {
				if pending.Swap(false) {
					mu.Lock()
					resets = append(resets, reset{osThreadID(), n, inProcs.Load()})
					mu.Unlock()
				}
				inProcs.Store(true)
			}
			g.afterScan = func(int) { inProcs.Store(false) }
			n := c.release + 1
			frames, _ := g.run(n, func(i int, _ sample.Frame) {
				if i == 4 {
					g.waitIn(3) // the stale scan is past its reset check before the machine sleeps
				}
				if slices.Contains(c.resumes, i) {
					g.clk.advance(6 * time.Second)
					next = [2]time.Duration{7 * time.Second, time.Second}
				}
				if i == c.release {
					release()
					g.waitSent(3)
				}
			})
			if r := eventsOf(frames, "sleep-resume"); len(r) != len(c.resumes) {
				t.Fatalf("sleep-resume events %+v", r)
			}
			lastResume := int64(0)
			for _, f := range frames[4:] {
				if len(eventsOf([]sample.Frame{f}, "sleep-resume")) > 0 {
					lastResume = f.T
				}
				stale := slices.ContainsFunc(f.Procs, func(p sample.Proc) bool { return p.Comm == fmt.Sprint(s0+4) })
				if (f.Self.ScanT != 0 && f.Self.ScanT < lastResume) || stale {
					t.Fatalf("frame T %d: scanT %d procs %+v: a pre-sleep scan after the resume at %d", f.T, f.Self.ScanT, f.Procs, lastResume)
				}
			}
			if k := eventsOf(frames, "probe-stuck"); len(k) != 0 {
				t.Fatalf("stuck events %+v: time asleep counted as stuck", k)
			}
			f := frames[n-1]
			if f.Self.ScanMs == nil || f.Self.ScanT != f.T || f.Self.ScanFromT != 0 {
				t.Fatalf("first scan after the resume: scanMs %v scanT %d (T %d) scanFromT %d", ptrStr(f.Self.ScanMs), f.Self.ScanT, f.T, f.Self.ScanFromT)
			}
			mu.Lock()
			defer mu.Unlock()
			g.mu.Lock()
			defer g.mu.Unlock()
			if len(resets) != 1 || resets[0].scan != 4 || resets[0].during || resets[0].tid != g.scanTIDs[3] || g.scanTIDs[3] != g.scanTIDs[0] {
				t.Fatalf("rate resets %+v, scan threads %v", resets, g.scanTIDs)
			}
		})
	}
}

// TestShutdownWithScanInFlight: cancelling ends run within a tick, even while the tick waits on a blocked scan, and
// the worker exits once the scan returns.
func TestShutdownWithScanInFlight(t *testing.T) {
	t.Run("between ticks", func(t *testing.T) {
		g := newScanRig(t)
		release := g.hold(3)
		g.miss[start.Unix()+4] = true
		g.run(5, nil)
		release()
		select {
		case <-g.exited:
		case <-time.After(2 * time.Second):
			t.Fatal("the worker did not exit")
		}
	})
	t.Run("tick waiting", func(t *testing.T) {
		g := newScanRig(t)
		release := g.hold(1)
		entered := make(chan struct{})
		g.onScan = func(int, time.Time) { close(entered) }
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		var frames atomic.Int32
		go func() {
			run(ctx, g.clk, g.d, func(sample.Frame, []sample.Proc) { frames.Add(1) })
			close(done)
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("the scan never started")
		}
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("run did not return while its tick waited on a blocked scan")
		}
		if n := frames.Load(); n > 1 {
			t.Fatalf("%d frames after the cancel", n)
		}
		release()
		select {
		case <-g.exited:
		case <-time.After(2 * time.Second):
			t.Fatal("the worker did not exit")
		}
	})
}

// TestScanWorkerThreadAffinity: the scan always runs on the worker's thread, everything else on the tick's.
func TestScanWorkerThreadAffinity(t *testing.T) {
	g := newScanRig(t)
	var mu sync.Mutex
	var boosts []uint64
	g.d.boostThread = func() string {
		mu.Lock()
		boosts = append(boosts, osThreadID())
		mu.Unlock()
		return ""
	}
	var bad atomic.Int32
	on := func(what string, i int) {
		mu.Lock()
		want := boosts[i]
		mu.Unlock()
		if got := osThreadID(); got != want && bad.Add(1) <= 3 {
			t.Errorf("%s on thread %d, want %d", what, got, want)
		}
	}
	host, cgroups, self := g.d.host, g.d.cgroups, g.d.self
	g.d.host = func(now time.Time) (sample.Host, uint64, error) { on("host", 0); return host(now) }
	g.d.cgroups = func(now time.Time) ([]sample.Cgroup, error) { on("cgroups", 0); return cgroups(now) }
	g.d.self = func() (uint64, uint64, uint64, bool) { on("self", 0); return self() }
	g.d.extra = []extraFill{{Name: "thread", Fill: func(time.Time, *sample.Frame) { on("extra", 0) }}}
	g.onScan = func(int, time.Time) { on("procs", 1) }
	g.run(200, nil)
	if g.scans.Load() < 100 {
		t.Fatalf("%d scans in 200 frames", g.scans.Load())
	}
}

// A cgroups dep that returns groups together with an error (one unreadable slice): the frame keeps the groups
// and the error is reported once.
func TestCgroupPartialKeepsGroups(t *testing.T) {
	d := fakeDeps()
	n := 0
	d.cgroups = func(time.Time) ([]sample.Cgroup, error) {
		n++
		cg := []sample.Cgroup{{ID: "a.service", Name: "a", Kind: "service"}}
		if n >= 3 { // appears after the boot ticks
			cg = append(cg, sample.Cgroup{ID: "b.service", Name: "b", Kind: "service"})
		}
		return cg, errors.New("user.slice: boom")
	}
	frames, _ := collect(t, d, &fakeClock{t: start}, 4)
	errs, starts := 0, 0
	for _, f := range frames {
		if len(f.Cgroups) == 0 {
			t.Fatalf("cgroups %+v", f.Cgroups)
		}
		for _, e := range f.Events {
			if e.Kind == "probe-error" && strings.Contains(e.Text, "cgroups: user.slice: boom") {
				errs++
			}
			if e.Kind == "service-start" {
				starts++
			}
		}
	}
	if errs != 1 || starts != 1 {
		t.Errorf("error reported %d times, service-start %d times; want once each", errs, starts)
	}
}

// runClock runs n frames on clk; each sees frame i (1-based) from inside out.
func runClock(t *testing.T, clk Clock, d deps, n int, each func(i int)) []sample.Frame {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var frames []sample.Frame
	run(ctx, clk, d, func(f sample.Frame, _ []sample.Proc) {
		frames = append(frames, f)
		if each != nil {
			each(len(frames))
		}
		if len(frames) == n {
			cancel()
		}
	})
	if len(frames) != n {
		t.Fatalf("got %d frames, want %d", len(frames), n)
	}
	return frames
}

// slowHost makes the host read of tick i (1-based) take delays[i-1].
func slowHost(d *deps, clk *fakeClock, delays ...time.Duration) {
	host, i := d.host, 0
	d.host = func(now time.Time) (sample.Host, uint64, error) {
		if i < len(delays) {
			clk.advance(delays[i])
		}
		i++
		return host(now)
	}
}

func stageKeys(m map[string]float64) []string { return slices.Sorted(maps.Keys(m)) }

func TestStagesOnSlowTick(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	slowHost(&d, clk, 2*time.Second)
	s := runClock(t, clk, d, 1, nil)[0].Self.Stages
	if want := []string{"groups", "host", "pre", "rest", "scan", "self", "slots"}; !slices.Equal(stageKeys(s), want) {
		t.Fatalf("stages %v, want the keys %v", s, want)
	}
	for k, v := range s {
		if k == "host" && (v < 2000 || v > 2010) || k != "host" && v >= 10 {
			t.Errorf("stage %s = %v ms", k, v)
		}
	}
}

func slowProcs(d *deps, wait func()) {
	procs := d.procs
	d.procs = func(now time.Time, busy uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
		wait()
		return procs(now, busy)
	}
}

// Each injected delay is billed to its own stage (the sum alone would match however it was billed).
func TestStagesSumToTick(t *testing.T) {
	for _, c := range []struct {
		stage string
		slow  func(d *deps, wait func())
	}{
		{"slots", func(d *deps, wait func()) { d.cifs = func() (uint64, error) { wait(); return 0, nil } }},
		{"pre", func(d *deps, wait func()) {
			d.intervals = func() (time.Duration, time.Duration) { wait(); return time.Second, time.Second }
		}},
		{"self", func(d *deps, wait func()) {
			d.self = func() (uint64, uint64, uint64, bool) { wait(); return 0, 0, 0, true }
		}},
		{"scan", slowProcs}, // the inline scan
		{"scan", func(d *deps, wait func()) { // the scan worker: the tick waits for it
			slowProcs(d, wait)
			// The budget leaves a wait whether or not the worker has moved the clock yet; the timer never fires.
			d.scanBudget, d.scanTimer = 2*time.Second, func(time.Duration) <-chan time.Time { return nil }
		}},
	} {
		clk := &fakeClock{t: start}
		d := fakeDeps()
		c.slow(&d, func() { clk.advance(500 * time.Millisecond) })
		s := runClock(t, clk, d, 1, nil)[0].Self
		sum := 0.0
		for _, v := range s.Stages {
			sum += v
		}
		if s.Stages[c.stage] < 500 || s.Stages["rest"] >= 1 || math.Abs(sum-s.TickMs) > 0.001 {
			t.Errorf("%s: stages %v, tickMs %v", c.stage, s.Stages, s.TickMs)
		}
	}
}

// groups runs before the scan or after it; its time goes to neither neighbour.
func TestStagesGroupsAfterProcs(t *testing.T) {
	for _, after := range []bool{true, false} {
		clk := &fakeClock{t: start}
		d := fakeDeps()
		d.groupsAfterProcs = after
		cg := d.cgroups
		d.cgroups = func(now time.Time) ([]sample.Cgroup, error) { clk.advance(300 * time.Millisecond); return cg(now) }
		self := runClock(t, clk, d, 1, nil)[0].Self
		s, sum := self.Stages, 0.0
		for _, v := range s {
			sum += v
		}
		if s["groups"] < 300 || s["scan"] >= 10 || s["self"] >= 10 || s["rest"] >= 1 || math.Abs(sum-self.TickMs) > 0.001 {
			t.Errorf("groupsAfterProcs %v: stages %v, tickMs %v", after, s, self.TickMs)
		}
	}
}

func TestStagesWin(t *testing.T) {
	for _, win := range []bool{true, false} {
		clk := &fakeClock{t: start}
		d := fakeDeps()
		slowHost(&d, clk, 200*time.Millisecond)
		if win {
			d.win = func(time.Time) (sample.Win, error) { clk.advance(300 * time.Millisecond); return sample.Win{}, nil }
		}
		s := runClock(t, clk, d, 1, nil)[0].Self.Stages
		if v, ok := s["win"]; s == nil || ok != win || win && v < 300 || s["rest"] >= 1 {
			t.Errorf("win dep %v: stages %v", win, s)
		}
	}
}

// The sleep falls inside the wait, so the wake is 599 s past its boundary; only a sleep or a forward step hides it.
func TestWakeMsNilAfterSleep(t *testing.T) {
	for _, c := range []struct {
		name string
		next [2]time.Duration // biased, unbiased of the tick after the late wake
		want string
	}{
		{"sleep", [2]time.Duration{600 * time.Second, time.Second}, "nil"},
		{"late wake", [2]time.Duration{600 * time.Second, 600 * time.Second}, "599000"},
		{"clock step forward", [2]time.Duration{time.Second, time.Second}, "nil"},
	} {
		next := &[2]time.Duration{time.Second, time.Second}
		resets := 0
		clk := &overshootClock{fakeClock: fakeClock{t: start}}
		f := runClock(t, clk, intervalDeps(next, &resets), 4, func(i int) {
			if i == 3 {
				clk.extra, *next = 599*time.Second, c.next
			}
		})[3]
		got := "nil"
		if w := f.Self.WakeMs; w != nil {
			got = fmt.Sprintf("%.0f", *w)
		}
		if got != c.want {
			t.Errorf("%s: wakeMs %s, want %s", c.name, got, c.want)
		}
	}
}

func TestTailMsNilAfterSleep(t *testing.T) {
	next := &[2]time.Duration{time.Second, time.Second}
	resets := 0
	clk := &overshootClock{fakeClock: fakeClock{t: start}}
	frames := runClock(t, clk, intervalDeps(next, &resets), 5, func(i int) {
		if i == 3 {
			clk.advance(200 * time.Millisecond)
			clk.extra, *next = 599*time.Second, [2]time.Duration{600 * time.Second, time.Second}
		}
	})
	for _, f := range frames[3:] {
		if f.Self.TailMs != nil {
			t.Errorf("tailMs %v after a sleep", *f.Self.TailMs)
		}
	}
}

func TestNoStagesOnFastTick(t *testing.T) {
	frames, _ := collect(t, fakeDeps(), &fakeClock{t: start}, 3)
	for i, f := range frames {
		if s := f.Self; s.Stages != nil || s.WakeMs != nil || s.TailMs != nil {
			t.Errorf("frame %d: stages %v wakeMs %s tailMs %s", i, s.Stages, ptrStr(s.WakeMs), ptrStr(s.TailMs))
		}
	}
}

func TestStagesNameExtraFill(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	d.extra = []extraFill{{Name: "slow", Fill: func(time.Time, *sample.Frame) { clk.advance(300 * time.Millisecond) }}}
	s := runClock(t, clk, d, 1, nil)[0].Self.Stages
	if s["extra.slow"] < 300 || s["rest"] >= 1 {
		t.Fatalf("stages %v", s)
	}
}

func TestWakeMsCountsWholeSeconds(t *testing.T) {
	clk := &overshootClock{fakeClock: fakeClock{t: start}}
	frames := runClock(t, clk, fakeDeps(), 2, func(i int) {
		if i == 1 {
			clk.extra = 3040 * time.Millisecond
		}
	})
	s := frames[1].Self
	if s.WakeMs == nil || *s.WakeMs != 3040 || s.Missed-frames[0].Self.Missed != 3 {
		t.Fatalf("wakeMs %s missed %d", ptrStr(s.WakeMs), s.Missed)
	}
}

// Each frame keeps its own tail figure and stage map: the store and the stream read them after later ticks.
func TestTailMsSet(t *testing.T) {
	clk := &fakeClock{t: start}
	d := fakeDeps()
	slowHost(&d, clk, 0, 200*time.Millisecond, 400*time.Millisecond)
	frames := runClock(t, clk, d, 5, func(i int) {
		if i == 2 || i == 3 {
			clk.advance(time.Duration(i-1) * 200 * time.Millisecond)
		}
	})
	a, b := frames[2].Self.TailMs, frames[3].Self.TailMs
	if a == nil || b == nil || *a < 200 || *a > 210 || *b < 400 || *b > 410 || frames[4].Self.TailMs != nil {
		t.Fatalf("tailMs %s %s %s", ptrStr(a), ptrStr(b), ptrStr(frames[4].Self.TailMs))
	}
	if x, y := frames[1].Self.Stages["host"], frames[2].Self.Stages["host"]; x != 200 || y != 400 {
		t.Fatalf("host stages %v %v, want 200 400", x, y)
	}
}

// A wake before the boundary takes the loop's continue: the tail taken before it stays, without the second wait.
func TestTailMsNotAcrossEarlyWake(t *testing.T) {
	clk := &overshootClock{fakeClock: fakeClock{t: start}}
	frames := runClock(t, clk, fakeDeps(), 3, func(i int) {
		if i == 2 {
			clk.advance(200 * time.Millisecond)
			clk.extra = -500 * time.Millisecond
		}
	})
	if v := frames[2].Self.TailMs; v == nil || *v < 200 || *v > 210 {
		t.Fatalf("tailMs %s, want 200", ptrStr(v))
	}
}
