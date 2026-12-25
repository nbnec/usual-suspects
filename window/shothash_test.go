package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"image"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"gioui.org/gpu/headless"
	"gioui.org/op"
)

var (
	shotHashes       = flag.String("shot-hashes", "", "the manifest of SHA256 hashes of every tab's headless render; without it TestShotHashes is skipped")
	updateShotHashes = flag.Bool("update-shot-hashes", false, "write the manifest from this render instead of comparing")
)

// seedNetStore fills the Network tab's store with the 30 minutes before now, one sample a second, from a fixed seed: the
// NIC, the Tailscale, Firefox and other groups, and the two ping series, so every pair, the latency chart, binned and
// polyline draw. The collector counts as live at now.
func seedNetStore(st *store, now time.Time) {
	rng := rand.New(rand.NewPCG(7, 11))
	st.mu.Lock()
	defer st.mu.Unlock()
	st.lastPacket, st.router, st.ping2 = now, "192.0.2.1", "192.0.2.2"
	wave := func(i int, period, amp float64) float64 { return 1 + amp*float64(i%int(period))/period }
	for i := -1800; i < 0; i++ {
		t := float64(now.Unix() + int64(i))
		j := i + 1800
		st.nic.add(t, 2e6*wave(j, 90, 3)+rng.Float64()*1e6, 12e6*wave(j, 240, 2)+rng.Float64()*4e6)
		st.groups["Tailscale tunnel"].add(t, 3e5+rng.Float64()*2e5, 1e6+rng.Float64()*5e5)
		st.groups["Firefox"].add(t, 8e5*wave(j, 150, 2)+rng.Float64()*3e5, 6e6*wave(j, 60, 2)+rng.Float64()*2e6)
		st.groups[other].add(t, 1e5+rng.Float64()*4e5, 5e5+rng.Float64()*1e6)
		st.lat.add(t, 4+rng.Float64()*10+float64(j%300)/30, 28+rng.Float64()*16)
	}
}

// readManifest parses "<case>-<scale> <sha256>" lines.
func readManifest(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
			m[k] = v
		}
	}
	return m, nil
}

// TestShotHashes renders every tab and view headlessly at 100, 125 and 150 % on the goldens' fixed clock and compares the
// SHA256 of each image's pixels (exact, no tolerance) with the local manifest, so a refactor of the drawing code is proven
// pixel-identical. The hashes hold only on this machine and GPU driver: the manifest is never committed.
//
//	go test -count=1 -run TestShotHashes . -args -shot-hashes <file> [-update-shot-hashes]
func TestShotHashes(t *testing.T) {
	if *shotHashes == "" {
		t.Skip("no -shot-hashes manifest")
	}
	t.Setenv("LOCALAPPDATA", t.TempDir()) // default settings, never the user's
	oldNow, oldLoc, oldScale := wallNow, time.Local, shotScale
	t.Cleanup(func() { wallNow, time.Local, shotScale = oldNow, oldLoc, oldScale })
	wallNow, time.Local = func() time.Time { return goldenNow }, time.UTC
	size := image.Pt(1920, 1048)
	w, err := headless.NewWindow(size.X, size.Y)
	if err != nil {
		t.Fatalf("no headless renderer: %v", err) // a skip would pass a refactor unchecked
	}
	defer w.Release()
	var want map[string]string
	if !*updateShotHashes {
		if want, err = readManifest(*shotHashes); err != nil {
			t.Fatal(err)
		}
	}
	type shotCase struct {
		name, tab, view string
		display, menu   bool
	}
	var cases = []shotCase{{name: "settings", tab: tabSettings}, {name: "network-traffic", tab: tabNetwork},
		{name: "local-display", tab: tabLocal, display: true}, {name: "local-rowmenu", tab: tabLocal, view: "processes", menu: true}}
	for _, v := range viewNames {
		cases = append(cases, shotCase{name: "local-" + strings.ToLower(v), tab: tabLocal, view: v})
	}
	for _, v := range []string{"overview", "processes", "events", "commands"} {
		cases = append(cases, shotCase{name: "remote-" + v, tab: tabRemote, view: v})
	}
	got := map[string]string{}
	for _, scale := range []float32{1, 1.25, 1.5} {
		for _, c := range cases {
			key := fmt.Sprintf("%s-%d", c.name, int(scale*100))
			t.Run(key, func(t *testing.T) {
				shotScale = scale
				u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
				seedNetStore(u.st, goldenNow)
				u.settings.Net.Ping2 = "server"
				for _, h := range u.hosts {
					demoHost(h, goldenNow.Unix())
				}
				u.tab = c.tab
				srv, lap := u.hosts[0].tab, u.hosts[1].tab
				pickView(srv, lap, c.view)
				if c.view == "processes" {
					for _, s := range []*srvTab{srv, lap} {
						blockPoll(t, s)
					}
					setList(lap, demoProcs(true, goldenNow.Unix()).Rows)
					setList(srv, demoProcs(false, goldenNow.Unix()).Rows)
				}
				if c.view == "events" { // as the goldens: flag events on the injected clock
					t0 := goldenNow.Unix()
					lap.flagLog.start = goldenNow.Add(-40 * time.Minute) // this computer's only: the remote tab has none
					for _, e := range []serverEvent{{T: t0 - 1500, Kind: "flag-warning", Text: "commit 84 % of limit"},
						{T: t0 - 900, Kind: "flag-critical", Text: "disk D: 2 % free"}, {T: t0 - 300, Kind: "flag-clear", Text: "recovered: commit 84 % of limit"}} {
						lap.flagLog.add(e)
					}
				}
				if c.display {
					u.openDisplay()
					var ops op.Ops
					u.layout(shotContext(&ops, size))
				}
				if c.menu {
					var ops op.Ops
					u.layout(shotContext(&ops, size))
					u.layout(shotContext(&ops, size))
					u.openRowMenuShot()
				}
				img, err := renderShot(w, u, size)
				if err != nil {
					t.Fatal(err)
				}
				sum := sha256.Sum256(img.Pix)
				got[key] = hex.EncodeToString(sum[:])
				if want == nil {
					return
				}
				switch h, ok := want[key]; {
				case !ok:
					t.Errorf("%s: not in the manifest %s", key, *shotHashes)
				case h != got[key]:
					t.Errorf("%s: pixels changed: sha256 %s, manifest %s", key, got[key], h)
				}
			})
		}
	}
	if want != nil {
		for k := range want {
			if _, ok := got[k]; !ok {
				t.Errorf("%s is in the manifest but was not rendered", k)
			}
		}
		return
	}
	var lines []string
	for k, h := range got {
		lines = append(lines, k+" "+h)
	}
	sort.Strings(lines)
	if err := os.WriteFile(*shotHashes, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
