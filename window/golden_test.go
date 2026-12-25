package main

import (
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gioui.org/gpu/headless"
	"gioui.org/op"
)

var updateGoldens = flag.Bool("update-goldens", false, "rewrite testdata/golden from this machine's render")

// goldenNow is the goldens' clock, shown in UTC: the demo data, the time axes and the selection all follow it.
var goldenNow = time.Date(2026, 11, 16, 14, 0, 0, 0, time.UTC)

const (
	goldenTol   = 16 // per channel, outside the golden's 3×3 neighbourhood range
	goldenTile  = 16 // px
	goldenTileN = 4  // bad pixels a tile may hold
)

func toRGBA(img image.Image) *image.RGBA {
	if r, ok := img.(*image.RGBA); ok {
		return r
	}
	r := image.NewRGBA(img.Bounds())
	draw.Draw(r, r.Rect, img, img.Bounds().Min, draw.Src)
	return r
}

// half is img at half size, each pixel the mean of a 2×2 block: the goldens are stored so (a quarter of the bytes), and
// the mean also evens out antialiasing.
func half(img *image.RGBA) *image.RGBA {
	sz := img.Rect.Size().Div(2)
	out := image.NewRGBA(image.Rectangle{Max: sz})
	for y := range sz.Y {
		for x := range sz.X {
			var sum [4]int
			for _, d := range []image.Point{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
				c := img.RGBAAt(img.Rect.Min.X+2*x+d.X, img.Rect.Min.Y+2*y+d.Y)
				sum[0], sum[1], sum[2], sum[3] = sum[0]+int(c.R), sum[1]+int(c.G), sum[2]+int(c.B), sum[3]+int(c.A)
			}
			out.SetRGBA(x, y, color.RGBA{uint8(sum[0] / 4), uint8(sum[1] / 4), uint8(sum[2] / 4), uint8(sum[3] / 4)})
		}
	}
	return out
}

// outside: a's pixel at (x, y) has a channel more than goldenTol outside the range of b's 3×3 neighbourhood there.
func outside(a, b *image.RGBA, x, y int) bool {
	lo, hi := [3]int{255, 255, 255}, [3]int{}
	for dy := -1; dy <= 1; dy++ {
		for dx := -1; dx <= 1; dx++ {
			if p := (image.Point{x + dx, y + dy}); p.In(b.Rect) {
				c := b.RGBAAt(p.X, p.Y)
				for i, v := range [3]uint8{c.R, c.G, c.B} {
					lo[i], hi[i] = min(lo[i], int(v)), max(hi[i], int(v))
				}
			}
		}
	}
	c := a.RGBAAt(x, y)
	for i, v := range [3]uint8{c.R, c.G, c.B} {
		if int(v) < lo[i]-goldenTol || int(v) > hi[i]+goldenTol {
			return true
		}
	}
	return false
}

// goldenDiff is "" when got matches want within the tolerance, else how it does not. A pixel is bad when either image's
// pixel lies outside the other's 3×3 neighbourhood range (both ways: a thin line that vanished leaves background, which
// is inside the golden's range there), so antialiasing and a 1-px glyph shift pass; a tile with more than goldenTileN
// bad pixels fails, so noise spread thin passes and a moved or missing control fails.
func goldenDiff(want, got image.Image) string {
	w, g := toRGBA(want), toRGBA(got)
	if w.Rect != g.Rect {
		return fmt.Sprintf("bounds %v, want %v", g.Rect, w.Rect)
	}
	sz := w.Rect.Size()
	tiles, first := 0, image.Point{}
	for ty := 0; ty < sz.Y; ty += goldenTile {
		for tx := 0; tx < sz.X; tx += goldenTile {
			bad := 0
			for y := ty; y < min(ty+goldenTile, sz.Y); y++ {
				for x := tx; x < min(tx+goldenTile, sz.X); x++ {
					if outside(g, w, x, y) || outside(w, g, x, y) {
						bad++
					}
				}
			}
			if bad > goldenTileN {
				if tiles == 0 {
					first = image.Pt(tx, ty)
				}
				tiles++
			}
		}
	}
	if tiles > 0 {
		return fmt.Sprintf("%d tiles of %d px differ, the first at %v", tiles, goldenTile, first)
	}
	return ""
}

// The comparison as the goldens run it (both halved) passes noise and a 1-px shift, and fails a control that is missing
// or moved by 4 px.
func TestGoldenDiff(t *testing.T) {
	bg, fg := color.RGBA{21, 23, 28, 255}, color.RGBA{200, 202, 210, 255}
	fill := func(r *image.RGBA, x0, y0, x1, y1 int) {
		draw.Draw(r, image.Rect(x0, y0, x1, y1), image.NewUniform(fg), image.Point{}, draw.Src)
	}
	// at: a solid 20×12 control (x < 0: none); box: a 1-px outlined 40×24 box at (60, 10); text: 1-px strokes, like glyphs.
	img := func(at image.Point, noise int, box, text bool) *image.RGBA {
		r := image.NewRGBA(image.Rect(0, 0, 120, 80))
		draw.Draw(r, r.Rect, image.NewUniform(bg), image.Point{}, draw.Src)
		if at.X >= 0 {
			fill(r, at.X, at.Y, at.X+20, at.Y+12)
		}
		if box {
			fill(r, 60, 10, 100, 11)
			fill(r, 60, 33, 100, 34)
			fill(r, 60, 10, 61, 34)
			fill(r, 99, 10, 100, 34)
		}
		for x := 10; text && x < 40; x += 3 {
			fill(r, x, 60, x+1, 70)
		}
		rng := rand.New(rand.NewPCG(1, 2))
		for i := 0; noise > 0 && i < len(r.Pix); i++ {
			if i%4 != 3 {
				r.Pix[i] = uint8(max(0, min(255, int(r.Pix[i])+rng.IntN(2*noise+1)-noise)))
			}
		}
		return r
	}
	at := image.Pt(40, 30)
	want := img(at, 0, true, true)
	for name, c := range map[string]struct {
		got  *image.RGBA
		pass bool
	}{
		"same": {want, true}, "noise ±6": {img(at, 6, true, true), true}, "shift 1 px": {img(image.Pt(41, 30), 0, true, true), true},
		"missing": {img(image.Pt(-1, 0), 0, true, true), false}, "moved 4 px": {img(image.Pt(44, 30), 0, true, true), false},
		"outline missing": {img(at, 0, false, true), false}, "text missing": {img(at, 0, true, false), false},
	} {
		if d := goldenDiff(half(want), half(c.got)); (d == "") != c.pass {
			t.Errorf("%s: diff %q, want pass %v", name, d, c.pass)
		}
	}
}

// The -shot goldens: the Settings tab, and the local tab with the Display panel open, and with a row menu open, at 100, 125 and 150 %,
// and the remote tab (plain: without storage, watcher and session data, 100 % only), on -demo data at a fixed clock in
// UTC with default settings, stored at half size. -update-goldens rewrites them from this machine; each image is a
// subtest, so -run 'TestGoldens/^remote-100$' rewrites one.
func TestGoldens(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir()) // default settings, never the user's
	oldNow, oldLoc, oldScale := wallNow, time.Local, shotScale
	t.Cleanup(func() { wallNow, time.Local, shotScale = oldNow, oldLoc, oldScale })
	wallNow, time.Local = func() time.Time { return goldenNow }, time.UTC
	size := image.Pt(1920, 1048)
	w, err := headless.NewWindow(size.X, size.Y)
	if err != nil {
		t.Skipf("no headless renderer: %v", err)
	}
	defer w.Release()
	compare := func(t *testing.T, path string, got *image.RGBA) {
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("%v (go test -run '^TestGoldens$/^%s$' -update-goldens writes it)", err, strings.TrimSuffix(filepath.Base(path), ".png"))
		}
		want, err := png.Decode(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if d := goldenDiff(want, got); d != "" {
			out := filepath.Join(os.TempDir(), "usualsuspects-"+filepath.Base(path)) // kept after the test, to look at
			writeGolden(out, got)
			t.Errorf("%s: %s; this render: %s", path, d, out)
		}
	}
	for _, scale := range []float32{1, 1.25, 1.5} {
		for _, c := range []struct {
			name, tab string
			display   bool
			rowMenu   bool
			text      int  // the text size; 0: 100 %
			events    bool // the Events view, flag events seeded on the injected clock
			flags     bool // one Warning and one Critical flag raised: the chips in the top bar (no sweep: none is fed)
			collapsed bool // the events panel folded to its strip (100 % only)
			shed      bool // a 10-min shed span and a late scan held at the right edge (100 % only)
			plain     bool // the remote without its storage, watcher and session data (100 % only)
		}{{"settings", tabSettings, false, false, 0, false, false, false, false, false}, {"local-display", tabLocal, true, false, 0, false, false, false, false, false},
			{"local-rowmenu", tabLocal, false, true, 0, false, false, false, false, false}, {"local-display-text125", tabLocal, true, false, 125, false, false, false, false, false},
			{"local-events", tabLocal, false, false, 0, true, false, false, false, false}, {"local-flags", tabLocal, false, false, 0, false, true, false, false, false},
			{"local-collapsed", tabLocal, false, false, 0, false, false, true, false, false}, {"local-shed", tabLocal, false, false, 0, false, false, false, true, false},
			{"remote", tabRemote, false, false, 0, false, false, false, false, false}, {"remote-plain", tabRemote, false, false, 0, false, false, false, false, true}} {
			if (c.collapsed || c.shed || c.plain) && scale != 1 {
				continue
			}
			t.Run(fmt.Sprintf("%s-%d", c.name, int(scale*100)), func(t *testing.T) { // a subtest per image: -run narrows -update-goldens to it
				shotScale = scale
				u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
				for _, h := range u.hosts {
					demoHost(h, goldenNow.Unix())
				}
				u.settings.TextSize = c.text
				u.settings.SidePanelCollapsed = c.collapsed
				u.tab = c.tab
				if c.display { // as main does for -display: the panel sits under the header, measured by a first layout
					u.openDisplay()
					var ops op.Ops
					u.layout(shotContext(&ops, size))
				}
				if c.shed {
					shedDemo(u, size)
				}
				if c.plain { // two layouts settle the demo's step (as renderShot's do), so the stripped data is the one drawn
					var ops op.Ops
					u.layout(shotContext(&ops, size))
					u.layout(shotContext(&ops, size))
					plainRemote(u.hosts[0].tab)
				}
				if c.flags {
					u.hosts[1].flags.Store(&[]redFlag{{ID: "commit", Level: flagWarn, What: "commit 84 % of limit"}, {ID: "disk.D", Level: flagCrit, What: "disk D: 2 % free"}})
				}
				if c.events {
					s := u.hosts[1].tab
					s.lview = lvEvents
					s.flagLog.start = goldenNow.Add(-40 * time.Minute) // after T0: the "Flag events since" note shows
					t0 := goldenNow.Unix()
					for _, e := range []serverEvent{{T: t0 - 1500, Kind: "flag-warning", Text: "commit 84 % of limit"},
						{T: t0 - 900, Kind: "flag-critical", Text: "disk D: 2 % free"}, {T: t0 - 300, Kind: "flag-clear", Text: "recovered: commit 84 % of limit"}} {
						s.flagLog.add(e)
					}
				}
				if c.rowMenu { // as main does for -menu row: the Processes view over the demo list, the first row's menu open
					s := u.hosts[1].tab
					s.lview = lvProcs
					blockPoll(t, s)
					setList(s, demoProcs(true, goldenNow.Unix()).Rows)
					var ops op.Ops
					u.layout(shotContext(&ops, size))
					u.layout(shotContext(&ops, size))
					u.openRowMenuShot()
				}
				full, err := renderShot(w, u, size)
				if err != nil {
					t.Fatal(err)
				}
				if c.display && drawnOf(u.hosts[1].tab, ovCPU).label == "" { // demoHost's pointer must land on a layer at every scale
					t.Errorf("%s at %v: no hover label on the CPU chart", c.name, scale)
				}
				if s := u.hosts[0].tab; c.plain { // before any write: a bad frame must never become the golden
					lat := legendOf(s, chLatency)
					if drawnOf(s, chLatency).idx < 0 || drawnOf(s, chStorage).idx >= 0 || drawnOf(s, chNet).idx >= 0 || drawnOf(s, chSessions).idx >= 0 ||
						strings.Contains(lat, "watcher") || strings.Contains(lat, "mount") {
						t.Fatalf("%s: not the plain remote overview (a rebuild brought the data back?): latency %q", c.name, lat)
					}
				}
				got := half(full)
				path := filepath.Join("testdata", "golden", fmt.Sprintf("%s-%d.png", c.name, int(scale*100)))
				if *updateGoldens {
					if err := writeGolden(path, got); err != nil {
						t.Fatal(err)
					}
					return
				}
				if c.name == "settings" && scale == 1 { // the tolerance on real pixels: the "Grouping" label or its dropdown
					// painted over with the body's colour must fail (half-size coordinates: a layout change moves them)
					for _, r := range []image.Rectangle{image.Rect(92, 307, 126, 317), image.Rect(414, 304, 455, 321)} {
						cut := image.NewRGBA(got.Rect)
						copy(cut.Pix, got.Pix)
						draw.Draw(cut, r, image.NewUniform(got.RGBAAt(r.Max.X+8, r.Min.Y)), image.Point{}, draw.Src)
						if goldenDiff(got, cut) == "" {
							t.Errorf("%v painted over passes the comparison", r)
						}
					}
				}
				compare(t, path, got)
			})
		}
	}

	// A 1280x800 window at 100 %: the local overview, whose top bar must fit without cutting a control.
	t.Run("local-1280x800-100", func(t *testing.T) {
		small := image.Pt(1280, 800)
		w2, err := headless.NewWindow(small.X, small.Y)
		if err != nil {
			t.Fatalf("headless 1280x800: %v", err)
		}
		defer w2.Release()
		shotScale = 1
		u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
		for _, h := range u.hosts {
			demoHost(h, goldenNow.Unix())
		}
		u.tab = tabLocal
		full, err := renderShot(w2, u, small)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join("testdata", "golden", "local-1280x800-100.png")
		if *updateGoldens {
			if err := writeGolden(path, half(full)); err != nil {
				t.Fatal(err)
			}
			return
		}
		compare(t, path, half(full))
	})
}

// shedDemo turns the local demo's frames from 30 to 20 min ago into a shed span (a 10-s scan, copied in between) and
// its newest 6 s into the hold of a scan delivered late: the band under the process-rate stacks and the hatching.
func shedDemo(u *ui, size image.Point) {
	var ops op.Ops
	u.layout(shotContext(&ops, size)) // the demo view exists after a layout
	s := u.hosts[1].tab
	fs, now := s.demo.Frames, goldenNow.Unix()
	at := map[int64]int{}
	for i := range fs {
		at[fs[i].T] = i
	}
	scan := func(f *serverFrame, st int64) {
		if k, ok := at[st]; ok {
			f.Procs, f.Other = fs[k].Procs, fs[k].Other
		}
		f.Self.ScanT, f.Self.ScanFromT = st, st-10
	}
	for i := range fs {
		f := &fs[i]
		switch {
		case f.T >= now-1800 && f.T < now-1200:
			f.Self.Shed, f.Self.ProcScanSec = true, 10
			scan(f, f.T-f.T%10)
		case f.T > now-6:
			scan(f, now-6)
		}
	}
	s.demoGen++
	s.demo.BucketVer = s.demoGen // a fresh build
}

func writeGolden(path string, img image.Image) error {
	os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(f, img)
}
