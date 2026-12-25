package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

func noLaunch(context.Context) (io.WriteCloser, io.Reader, func() error, error) {
	return nil, nil, nil, errors.New("must not launch")
}

// testUI is a window whose two host clients never reach the server or the real collector.
func testUI(t *testing.T, remote, local *ServerClient) *ui {
	u := newUI(newStore())
	u.hosts[0].client, u.hosts[1].client = remote, local
	t.Cleanup(func() { remote.Stop(); local.Stop() })
	return u
}

func drawFrames(u *ui, n int) {
	for i := 0; i < n; i++ { // the first layout starts the client; the next ones draw its view
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1920, 1048))}
		u.layout(gtx)
	}
}

// Opening the remote tab before the first frame arrives crashed the window: every series was missing,
// env returned an empty slice, and the stack chart indexed it per pixel.
func TestServerTabDrawsWithNoData(t *testing.T) {
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newLocalClientAt(filepath.Join(t.TempDir(), "x.sock")))
	u.tab = tabRemote
	for _, rng := range []int64{300, 3600, 7 * 86400} {
		u.hosts[0].tab = newSrvTab(rng)
		drawFrames(u, 2)
	}
}

// The local tab with zero frames, with buckets but no frames, and with one frame right after a sleep gap.
func TestLocalTabEmptyData(t *testing.T) {
	now := time.Now().Unix()
	backfill := func(rng, step int64) string {
		var bs []string
		for ts := (now - rng) / step * step; ts < now; ts += step {
			bs = append(bs, fmt.Sprintf(`{"t":%d,"step":%d,"series":{"host.cpu.busy_core":{"min":1,"max":3,"sum":2,"count":1}}}`, ts, step))
		}
		return `{"kind":"backfill","buckets":[` + strings.Join(bs, ",") + `]}`
	}
	sleepFrame := fmt.Sprintf(`{"kind":"frame","frame":{"seq":9,"t":%d,"host":{"ncpu":16},"win":{"satState":"ok","gpuState":"ok"},"events":[{"t":%d,"kind":"sleep-resume","text":"slept 3600 s"}]}}`, now-2, now-2)
	for _, rng := range []int64{300, 3600, 7 * 86400} {
		for name, lines := range map[string][]string{"zero frames": nil, "buckets only": {backfill(rng, 3600)}, "sleep gap": {sleepFrame}} {
			for view := range viewSlots {
				t.Run(fmt.Sprintf("%d/%s/view%d", rng, name, view), func(t *testing.T) {
					lc := newServerClientWith(noLaunch, "")
					lc.backoff = []time.Duration{time.Hour}
					for _, l := range lines {
						lc.handle([]byte(l), time.Now().UnixMilli())
					}
					u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), lc)
					u.hosts[1].tab = newLocalSrvTab(rng)
					u.hosts[1].tab.lview = view
					u.hosts[1].tab.hoverX, u.hosts[1].tab.hoverY, u.hosts[1].tab.hoverChart = 900, 20, viewSlots[view][0]
					u.tab = tabLocal
					drawFrames(u, 3)
				})
			}
		}
	}
}

// streamLaunch is the stream's launch among a tab opening's two (the stream and the band fetch, in either order).
func streamLaunch(t *testing.T, ch chan fakeSrv) fakeSrv {
	t.Helper()
	for i := 0; i < 2; i++ {
		if h := next(t, ch); readReq(t, h).Series == nil {
			return h
		}
	}
	t.Fatal("no stream launch")
	return fakeSrv{}
}

// Only the visible host streams, except this computer, which stays on: the other host's client is stopped, and u.sv/u.srv point at the visible one.
func TestHiddenHostClientStopped(t *testing.T) {
	sl, sch := fakeLauncher(t, nil)
	ll, lch := fakeLauncher(t, nil)
	u := testUI(t, testClient(t, sl), newServerClientWith(ll, ""))
	u.tab = tabRemote
	drawFrames(u, 1)
	sh := streamLaunch(t, sch)
	if u.srv != u.hosts[0].client || u.sv != u.hosts[0].tab || u.cur != u.hosts[0] {
		t.Fatal("remote tab: u.srv/u.sv/u.cur not the remote host")
	}
	u.tab = tabLocal
	drawFrames(u, 1)
	closed(t, sh.Cancelled, "Server stream cancelled when the Laptop tab shows")
	streamLaunch(t, lch)
	if u.srv != u.hosts[1].client || u.sv != u.hosts[1].tab || u.cur != u.hosts[1] {
		t.Fatal("local tab: u.srv/u.sv/u.cur not the local host")
	}
	if st := u.hosts[0].client.Status().State; st != "stopped" {
		t.Fatalf("hidden remote client state %q", st)
	}
	u.tab = tabNetwork
	drawFrames(u, 1)
	if st := u.hosts[0].client.Status().State; st != "stopped" { // this computer keeps streaming for its flags (TestLocalStreamStaysOnWhenHidden)
		t.Fatalf("Network tab: remote client state %q", st)
	}
}

// The normal band follows the host: the server's three series stay, the local fetch asks for its own three.
func TestLocalBandNames(t *testing.T) {
	ll, lch := fakeLauncher(t, nil)
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(ll, ""))
	if !slices.Equal(u.hosts[0].bands, []string{"host.psi.cpu.some", "probe.internet_ms", "probe.watcher_rx"}) {
		t.Fatalf("remote bands %v", u.hosts[0].bands)
	}
	want := []string{"host.cpu.busy_core", "win.disk.read_ms", "win.hard_faults"}
	if !slices.Equal(u.hosts[1].bands, want) {
		t.Fatalf("local bands %v", u.hosts[1].bands)
	}
	u.tab = tabLocal
	drawFrames(u, 1)
	var series [][]string
	for i := 0; i < 2; i++ { // the stream and the band fetch, in either order
		series = append(series, readReq(t, next(t, lch)).Series)
	}
	if !slices.ContainsFunc(series, func(s []string) bool { return slices.Equal(s, want) }) {
		t.Fatalf("local requests' series %v, want one with %v", series, want)
	}
}

// The local range buttons stop at 7 d and the choice is saved apart from the remote range.
func TestLocalRange(t *testing.T) {
	if s := newLocalSrvTab(30 * 86400); s.rangeSec != 3600 {
		t.Fatalf("30 d on the local tab: range %d", s.rangeSec)
	}
	if s := newLocalSrvTab(7 * 86400); s.rangeSec != 7*86400 {
		t.Fatalf("7 d on the local tab: range %d", s.rangeSec)
	}
	st := &settings{}
	if err := json.Unmarshal([]byte(`{"remote_range":2592000,"local_range":604800}`), st); err != nil || st.RemoteRange != 30*86400 || st.LocalRange != 7*86400 {
		t.Fatalf("settings %+v, %v", st, err)
	}
}

// The tab order.
func TestTabNames(t *testing.T) {
	if tabNames[0] != tabNetwork || tabNames[1] != tabRemote || tabNames[2] != tabLocal {
		t.Fatalf("tabs %v", tabNames)
	}
}

// The local header: local clock, scan interval, a failed cap from the newest collector start only, a GPU problem.
func TestLocalHeaderStates(t *testing.T) {
	failed := serverEvent{Kind: "probe-error", Text: "limits: failed: SetInformationJobObject: Access is denied."}
	start := serverEvent{Kind: "collector-start", Text: "previous health 5 s old"}
	v := ServerView{State: "live", AgeSec: 1, Frames: []serverFrame{
		{T: 1, Events: []serverEvent{start, failed}},
		{T: 2, Self: serverSelf{ProcScanSec: 2}, Win: &serverWin{GPUState: "nvml: stuck since 10:00"}},
	}}
	join := func(v ServerView) string {
		var s []string
		for _, it := range headerItems(tabLocal, v, "0.4 %", false) {
			s = append(s, it.text)
		}
		return strings.Join(s, "")
	}
	got := join(v)
	for _, w := range []string{"daybook data 1 s old   ·   clock: local   ·   ● live", "collector CPU 0.4 %", "process scan 2 s",
		failed.Text, "GPU nvml: stuck since 10:00"} {
		if !strings.Contains(got, w) {
			t.Fatalf("header %q lacks %q", got, w)
		}
	}
	if strings.Contains(got, "clock offset") || strings.Contains(got, localStartCmd) {
		t.Fatalf("header %q", got)
	}
	v.Frames = append(v.Frames, serverFrame{T: 3, Events: []serverEvent{start}}, serverFrame{T: 4, Win: &serverWin{GPUState: "ok"}})
	if got := join(v); strings.Contains(got, "limits") || strings.Contains(got, "GPU") {
		t.Fatalf("after a clean restart: header %q", got)
	}
}

// The cap state rides in every frame. A failed cap shows on a 60-min range 2 h after the start (no start frame in
// the ring, no buckets); "limits: ok" shows nothing, even with an older failure event in view.
func TestLocalLimitsFromFrame(t *testing.T) {
	failed := "limits: failed: SetInformationJobObject: Access is denied."
	start := time.Now().Unix() - 2*3600
	v := ServerView{State: "live", AgeSec: 1}
	for ts := start + 2*3600 - 3599; ts <= start+2*3600; ts++ {
		v.Frames = append(v.Frames, serverFrame{T: ts, Self: serverSelf{Limits: failed}})
	}
	join := func(v ServerView) string {
		var s []string
		for _, it := range headerItems(tabLocal, v, "–", false) {
			s = append(s, it.text)
		}
		return strings.Join(s, "")
	}
	if got := join(v); !strings.Contains(got, failed) {
		t.Fatalf("header %q lacks the failed cap", got)
	}
	v.Frames = []serverFrame{
		{T: start, Events: []serverEvent{{Kind: "probe-error", Text: failed}}},
		{T: start + 1, Self: serverSelf{Limits: "limits: ok cpu_rate 31 mem 200 MiB"}},
	}
	if got := join(v); strings.Contains(got, "limits") {
		t.Fatalf("ok cap: header %q", got)
	}
	var f serverFrame
	if err := json.Unmarshal([]byte(`{"self":{"limits":"`+failed+`"}}`), &f); err != nil || f.Self.Limits != failed {
		t.Fatalf("wire: %q, %v", f.Self.Limits, err)
	}
}

// A machine with no NVIDIA driver shows one neutral "no NVIDIA GPU" in the header, no warning and no nvml text.
func TestLocalHeaderNoNVIDIA(t *testing.T) {
	v := ServerView{State: "live", AgeSec: 1, Frames: []serverFrame{{T: 1, Win: &serverWin{GPUState: "nvidia: none"}}}}
	var all string
	for _, it := range headerItems(tabLocal, v, "0.4 %", false) {
		all += it.text
		if strings.Contains(it.text, "no NVIDIA GPU") && (it.col == darkTok.Warn || it.col == darkTok.Crit) {
			t.Errorf("%q is in the warning colour", it.text)
		}
	}
	if strings.Count(all, "no NVIDIA GPU") != 1 || strings.Contains(all, "nvml") || strings.Contains(all, "nvidia: none") {
		t.Fatalf("header %q", all)
	}
	if st := latestGPUState(v); st != "" {
		t.Fatalf("the GPU chart legend would repeat it: %q", st)
	}
}
