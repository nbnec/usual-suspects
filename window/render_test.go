package main

import (
	"flag"
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gioui.org/gpu/headless"
	"gioui.org/op"
)

var renderDir = flag.String("render-dir", "", "write full-size PNGs of the owner-review screens here; without it TestRenderScreens is skipped")

// TestRenderScreens writes the screens a reviewer judges the palette on, at 100 %, on the goldens' setup (temp settings,
// the injected clock in UTC, demo data, the seeded Network store):
//
//	go test -count=1 -run TestRenderScreens . -args -render-dir <dir>
func TestRenderScreens(t *testing.T) {
	if *renderDir == "" {
		t.Skip("no -render-dir")
	}
	if err := os.MkdirAll(*renderDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	oldNow, oldLoc, oldScale := wallNow, time.Local, shotScale
	t.Cleanup(func() { wallNow, time.Local, shotScale = oldNow, oldLoc, oldScale })
	wallNow, time.Local, shotScale = func() time.Time { return goldenNow }, time.UTC, 1
	size := image.Pt(1920, 1048)
	w, err := headless.NewWindow(size.X, size.Y)
	if err != nil {
		t.Fatalf("no headless renderer: %v", err)
	}
	defer w.Release()
	for _, c := range []struct {
		name, tab, view string
		display         bool
		flags           bool
	}{{"local-overview", tabLocal, "overview", false, false}, {"local-gpu", tabLocal, "gpu", false, false}, {"local-processes", tabLocal, "processes", false, false},
		{"remote-overview", tabRemote, "overview", false, false}, {"network-traffic", tabNetwork, "", false, false}, {"settings", tabSettings, "", false, false},
		{"local-display", tabLocal, "overview", true, false}, {"local-flags", tabLocal, "overview", false, true}} {
		t.Run(c.name, func(t *testing.T) {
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
				blockPoll(t, lap)
				setList(lap, demoProcs(true, goldenNow.Unix()).Rows)
			}
			if c.flags {
				u.hosts[1].flags.Store(&[]redFlag{{ID: "commit", Level: flagWarn, What: "commit 84 % of limit"}, {ID: "disk.D", Level: flagCrit, What: "disk D: 2 % free"}})
			}
			if c.display {
				u.openDisplay()
				var ops op.Ops
				u.layout(shotContext(&ops, size))
			}
			img, err := renderShot(w, u, size)
			if err != nil {
				t.Fatal(err)
			}
			if err := savePNG(filepath.Join(*renderDir, c.name+".png"), img); err != nil {
				t.Fatal(err)
			}
		})
	}
}
