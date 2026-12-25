package main

// The Network tab's Traffic / Media pipeline sub-tabs, the window title, and the network settings that replace
// the user's adapter name, router address and second ping target. Every fixture is synthetic.

import (
	"image"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gioui.org/op"
	"golang.org/x/sys/windows"
)

func TestNetViewDefaultTraffic(t *testing.T) {
	for _, v := range []string{"", "bogus", "traffic", "Media "} {
		u := &ui{settings: &settings{NetView: v, PipelineDir: "x"}}
		if got := u.netView(); got != "traffic" {
			t.Errorf("net_view %q: %q, want traffic", v, got)
		}
	}
	if got := (&ui{settings: &settings{NetView: "media"}}).netView(); got != "traffic" { // no pipeline folder: no media view
		t.Errorf("media without pipeline_dir: %q", got)
	}
	if got := (&ui{settings: &settings{NetView: "media", PipelineDir: "x"}}).netView(); got != "media" {
		t.Errorf("media with pipeline_dir: %q", got)
	}
}

func countingPipelineLines(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	old := pipelineLines
	pipelineLines = func(p pipeline, media, sent float64, tf string) []string { n.Add(1); return old(p, media, sent, tf) }
	t.Cleanup(func() { pipelineLines = old })
	return &n
}

func layoutOnce(u *ui) {
	var ops op.Ops
	u.layout(shotContext(&ops, image.Pt(1920, 1048)))
}

func TestTrafficHasNoPipelinePanels(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	n := countingPipelineLines(t)
	u := newUI(newStore())
	u.settings.PipelineDir = t.TempDir() // the sub-tab exists, but Traffic is selected
	layoutOnce(u)
	if n.Load() != 0 {
		t.Fatalf("Traffic laid out the pipeline status panel %d times", n.Load())
	}
	u.settings.NetView = "media"
	layoutOnce(u)
	if n.Load() == 0 {
		t.Fatal("the Media pipeline view did not lay out the status panel")
	}
}

func TestTitleIsUsualSuspects(t *testing.T) {
	if WindowTitle != "Usual Suspects" {
		t.Fatalf("WindowTitle %q", WindowTitle)
	}
	b, err := os.ReadFile(filepath.Join("tools", "capture-window.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "$title = 'Usual Suspects'") {
		t.Fatal("capture-window.ps1 lacks $title = 'Usual Suspects'")
	}
}

// A user with no settings file: Traffic, no pipeline, no second latency series, quiet stderr.
func TestFreshUserDefaults(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir()) // absent file: an empty one would fail json.Unmarshal and be moved to .bad
	var starts atomic.Int32
	old := runSlowFn
	runSlowFn = func(*store, <-chan struct{}) { starts.Add(1) }
	t.Cleanup(func() { runSlowFn = old })
	n := countingPipelineLines(t)

	errf, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	oldErr := os.Stderr
	os.Stderr = errf
	st := newStore()
	u := newUI(st)
	st.setNet(u.settings.Net)
	st.startPipeline(u.settings.PipelineDir)
	layoutOnce(u)
	os.Stderr = oldErr
	b, _ := os.ReadFile(errf.Name())
	errf.Close()

	if u.netView() != "traffic" || n.Load() != 0 {
		t.Errorf("view %q, pipeline panels %d", u.netView(), n.Load())
	}
	if u.hasMediaTab() {
		t.Error("a [Media pipeline] button without pipeline_dir")
	}
	if st.ping2 != "" || u.settings.Net.ping2Label() != "" {
		t.Errorf("second latency series: %q / %q", st.ping2, u.settings.Net.ping2Label())
	}
	time.Sleep(20 * time.Millisecond)
	if starts.Load() != 0 {
		t.Error("runSlow started")
	}
	if len(b) != 0 {
		t.Errorf("stderr: %q", b)
	}
	if u.settings.AlertsDir != "" || u.notify.dir != "" {
		t.Errorf("alerts_dir %q: no alert files are written by default", u.settings.AlertsDir)
	}
}

func TestDefaultRouteLive(t *testing.T) {
	alias, gw, ok := defaultRoute()
	if !ok {
		t.Skip("this machine has no default route")
	}
	t.Logf("defaultRoute: alias %q gateway %q", alias, gw)
	if alias == "" || gw == "" {
		t.Fatalf("ok with empty alias %q or gateway %q", alias, gw)
	}
}

func TestDefaultRoutePicks(t *testing.T) {
	wifi := adapterInfo{Alias: "Net-A", Desc: "Synthetic Wireless Card", IfType: windows.IF_TYPE_IEEE80211, Up: true, Gateway: "10.0.0.1", Metric: 40}
	list := []adapterInfo{
		{Alias: "v6only", Desc: "Synthetic Ethernet", IfType: windows.IF_TYPE_ETHERNET_CSMACD, Up: true, Gateway: "", Metric: 1},
		{Alias: "down", Desc: "Synthetic Ethernet", IfType: windows.IF_TYPE_ETHERNET_CSMACD, Up: false, Gateway: "10.0.1.1", Metric: 2},
		{Alias: "vpn0", Desc: "TAP-Windows Adapter V9", IfType: windows.IF_TYPE_ETHERNET_CSMACD, Up: true, Gateway: "10.0.2.1", Metric: 3},
		{Alias: "wg", Desc: "WireGuard Tunnel Wintun", IfType: windows.IF_TYPE_ETHERNET_CSMACD, Up: true, Gateway: "10.0.3.1", Metric: 4},
		{Alias: "tun", Desc: "Synthetic Tunnel", IfType: 131, Up: true, Gateway: "10.0.4.1", Metric: 5},
		{Alias: "loop", Desc: "Loopback", IfType: 24, Up: true, Gateway: "127.0.0.1", Metric: 1},
		wifi,
		{Alias: "Net-B", Desc: "Synthetic Ethernet", IfType: windows.IF_TYPE_ETHERNET_CSMACD, Up: true, Gateway: "10.0.5.1", Metric: 60},
	}
	if a, g, ok := pickRoute(list, ""); !ok || a != "Net-A" || g != "10.0.0.1" {
		t.Fatalf("got %q %q %v", a, g, ok)
	}
	if _, _, ok := pickRoute(list[:6], ""); ok {
		t.Fatal("a route was found among adapters that are all excluded")
	}
	if a, g, ok := pickRoute(list, "net-b"); !ok || a != "Net-B" || g != "10.0.5.1" { // a named adapter: its own gateway
		t.Fatalf("named: %q %q %v", a, g, ok)
	}
}

// A window started before the network was up detects the adapter and router on a later try; a pinned adapter is kept.
func TestRetryNetFillsLater(t *testing.T) {
	calls := 0
	old := routeFn
	routeFn = func(string) (string, string, bool) {
		calls++
		if calls == 1 {
			return "", "", false
		}
		return "Net-A", "10.0.0.1", true
	}
	t.Cleanup(func() { routeFn = old })
	st := newStore()
	st.setNet(netSettings{})
	if st.nicName != "" || st.router != "" {
		t.Fatalf("first detection failed but set %q %q", st.nicName, st.router)
	}
	st.retryNet()
	if st.nicName != "Net-A" || st.router != "10.0.0.1" {
		t.Fatalf("after the retry: %q %q", st.nicName, st.router)
	}
	st.retryNet()
	if calls != 2 {
		t.Fatalf("detection ran %d times; nothing is empty after the second", calls)
	}

	calls = 0
	st = newStore()
	st.setNet(netSettings{Adapter: "Pinned"})
	st.retryNet()
	if st.nicName != "Pinned" || st.router != "10.0.0.1" {
		t.Fatalf("pinned adapter: %q %q", st.nicName, st.router)
	}
}

func TestNetSettingsOverride(t *testing.T) {
	route := func(alias string) (string, string, bool) { return "Detected", "10.9.9.1", true }
	if a, r := resolveNet(netSettings{}, route); a != "Detected" || r != "10.9.9.1" {
		t.Errorf("detection: %q %q", a, r)
	}
	if a, r := resolveNet(netSettings{Adapter: "Mine", Router: "10.1.1.1"}, route); a != "Mine" || r != "10.1.1.1" {
		t.Errorf("override: %q %q", a, r)
	}
	if a, r := resolveNet(netSettings{Router: "10.1.1.1"}, route); a != "Detected" || r != "10.1.1.1" {
		t.Errorf("router only: %q %q", a, r)
	}
	if a, r := resolveNet(netSettings{}, func(string) (string, string, bool) { return "", "", false }); a != "" || r != "" {
		t.Errorf("no route: %q %q", a, r)
	}
	if l := (netSettings{Ping2: "10.2.2.2"}).ping2Label(); l != "10.2.2.2" {
		t.Errorf("label %q", l)
	}
	if l := (netSettings{Ping2: "10.2.2.2", Ping2Name: "box"}).ping2Label(); l != "box" {
		t.Errorf("label %q", l)
	}
}

func TestNoPersonalNetConstants(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for _, bad := range []string{"192.168.1.1", `nicAlias = "Wi-Fi"`} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s contains %q", f, bad)
			}
		}
	}
}

func TestHealthLine(t *testing.T) {
	if got := healthLine(map[string]any{"late": 3.0}); got != "collector: 3 late events" {
		t.Error(got)
	}
	if got := healthLine(map[string]any{"late": 0.0}); got != "collector: 0 late events" {
		t.Error(got)
	}
	if got := healthLine(nil); got != "collector health: not available" {
		t.Error(got)
	}
}
