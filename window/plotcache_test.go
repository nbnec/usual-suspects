package main

import (
	"bytes"
	"image"
	"image/color"
	"testing"
	"time"

	"gioui.org/gpu/headless"
	"gioui.org/op"
)

// plotRecs is the number of plot parts recorded so far on both host tabs.
func plotRecs(u *ui) (n int) {
	for _, h := range u.hosts {
		for i := range h.tab.parts {
			for j := range h.tab.parts[i] {
				n += h.tab.parts[i][j].recs
			}
		}
	}
	return n
}

// dropParts makes every plot part of s record again on its next flush: into the same op list, after a Reset that bumps
// its version, so Gio cannot reuse what it prepared for the old recording.
func dropParts(s *srvTab) {
	for i := range s.parts {
		for j := range s.parts[i] {
			s.parts[i][j].ok = false
		}
	}
}

// TestPlotPartsReplay: an unchanged frame replays every chart's recorded fills and lines; a new sample, a moved clock,
// a resize, a range change, a text-size change, a palette change, a line-width change and a focus (dimming) change each
// record again, so a replayed part never shows stale data.
func TestPlotPartsReplay(t *testing.T) {
	u, now := localDemoUI(t)
	sv := u.hosts[1].tab
	size := image.Pt(1920, 1048)
	var ops op.Ops
	frame := func() int {
		before := plotRecs(u)
		ops.Reset()
		u.layout(shotContext(&ops, size))
		return plotRecs(u) - before
	}
	frame()
	frame()
	if n := frame(); n != 0 {
		t.Fatalf("an unchanged frame recorded %d parts", n)
	}
	sv.hoverX += 10 // the pointer alone: cursor and label are drawn over the parts
	if n := frame(); n != 0 {
		t.Fatalf("a pointer move recorded %d parts", n)
	}
	for _, c := range []struct {
		name   string
		change func()
	}{
		{"new data", func() { sv.demoKey = [2]int64{} }}, // demo data generated afresh, 2 s later
		{"clock past a bin", func() { *now = now.Add(time.Minute) }},
		{"resize", func() { size = image.Pt(1700, 1000) }},
		{"range", func() { sv.rangeSec = 900 }},
		{"text size", func() { u.settings.TextSize = 125 }},
		{"palette", func() {
			for i := range u.tok.Series {
				u.tok.Series[i].R ^= 0x10
			}
			u.tok.Overlay.R ^= 0x10
		}},
		{"line width", func() { u.settings.Lines = "normal" }},
		{"focus", func() {
			sv.hoverX = -1
			for _, l := range sv.legend[ovCPU] {
				if l.name != "" {
					sv.sticky, sv.stickyKind = l.name, l.kind
					break
				}
			}
			if sv.sticky == "" {
				t.Fatal("no focusable legend entry on the CPU chart")
			}
		}},
	} {
		if c.name == "new data" {
			*now = now.Add(2 * time.Second)
		}
		c.change()
		if n := frame(); n == 0 {
			t.Errorf("%s: no part recorded again", c.name)
		}
		frame()
		if n := frame(); n != 0 {
			t.Errorf("after %s: an unchanged frame recorded %d parts", c.name, n)
		}
	}
}

// TestPlotBatchKey: every input of a draw changes the batch's key, so no change can replay an old recording.
func TestPlotBatchKey(t *testing.T) {
	xs, ys, zs := []float32{0, 2, 4}, []float32{5, 6, 7}, []float32{5, 6, 7.5}
	c, d := color.NRGBA{1, 2, 3, 255}, color.NRGBA{1, 2, 3, 254}
	r := image.Rect(1, 2, 3, 4)
	sum := func(f func(b *plotBatch)) uint64 { b := newPlotBatch(); f(b); return b.h.Sum64() }
	base := sum(func(b *plotBatch) { b.rect(r, c); b.line(xs, ys, c, 1, 3, false); b.band(xs, ys, zs, c, 3) })
	for name, f := range map[string]func(b *plotBatch){
		"rect": func(b *plotBatch) {
			b.rect(r.Add(image.Pt(1, 0)), c)
			b.line(xs, ys, c, 1, 3, false)
			b.band(xs, ys, zs, c, 3)
		},
		"rect col": func(b *plotBatch) { b.rect(r, d); b.line(xs, ys, c, 1, 3, false); b.band(xs, ys, zs, c, 3) },
		"line y":   func(b *plotBatch) { b.rect(r, c); b.line(xs, zs, c, 1, 3, false); b.band(xs, ys, zs, c, 3) },
		"line col": func(b *plotBatch) { b.rect(r, c); b.line(xs, ys, d, 1, 3, false); b.band(xs, ys, zs, c, 3) },
		"width":    func(b *plotBatch) { b.rect(r, c); b.line(xs, ys, c, 1.5, 3, false); b.band(xs, ys, zs, c, 3) },
		"gap":      func(b *plotBatch) { b.rect(r, c); b.line(xs, ys, c, 1, 4, false); b.band(xs, ys, zs, c, 3) },
		"straight": func(b *plotBatch) { b.rect(r, c); b.line(xs, ys, c, 1, 3, true); b.band(xs, ys, zs, c, 3) },
		"band lo":  func(b *plotBatch) { b.rect(r, c); b.line(xs, ys, c, 1, 3, false); b.band(xs, zs, zs, c, 3) },
		"band x":   func(b *plotBatch) { b.rect(r, c); b.line(xs, ys, c, 1, 3, false); b.band(ys, ys, zs, c, 3) },
		"order":    func(b *plotBatch) { b.line(xs, ys, c, 1, 3, false); b.rect(r, c); b.band(xs, ys, zs, c, 3) },
	} {
		if sum(f) == base {
			t.Errorf("%s: same key", name)
		}
	}
}

// TestPlotReplayPixels: a replayed frame on the same GPU window (Gio reusing its prepared paths) is the recorded frame,
// pixel for pixel.
func TestPlotReplayPixels(t *testing.T) {
	u, _ := localDemoUI(t)
	size := image.Pt(1920, 1048)
	w, err := headless.NewWindow(size.X, size.Y)
	if err != nil {
		t.Skipf("no headless renderer: %v", err)
	}
	defer w.Release()
	var ops op.Ops
	shot := func() *image.RGBA {
		ops.Reset()
		u.layout(shotContext(&ops, size))
		if err := w.Frame(&ops); err != nil {
			t.Fatal(err)
		}
		img := image.NewRGBA(image.Rectangle{Max: size})
		if err := w.Screenshot(img); err != nil {
			t.Fatal(err)
		}
		return img
	}
	shot() // settles the gutter
	a := shot()
	before := plotRecs(u)
	b := shot()
	if plotRecs(u) != before {
		t.Fatal("the second frame recorded again; nothing was replayed")
	}
	if !bytes.Equal(a.Pix, b.Pix) {
		t.Fatal("the replayed frame differs from the recorded one")
	}
}

// TestPlotReplayAllViews: on every host view of both tabs, and with smooth scrolling moving the picture, an unchanged
// frame records nothing and its replayed picture equals one drawn with every part recorded afresh (two charts sharing a
// part, or an input that changes every frame, would show here).
func TestPlotReplayAllViews(t *testing.T) {
	u, now := localDemoUI(t)
	size := image.Pt(1920, 1048)
	w, err := headless.NewWindow(size.X, size.Y)
	if err != nil {
		t.Skipf("no headless renderer: %v", err)
	}
	defer w.Release()
	var ops op.Ops
	shot := func() []byte {
		ops.Reset()
		u.layout(shotContext(&ops, size))
		if err := w.Frame(&ops); err != nil {
			t.Fatal(err)
		}
		img := image.NewRGBA(image.Rectangle{Max: size})
		if err := w.Screenshot(img); err != nil {
			t.Fatal(err)
		}
		return img.Pix
	}
	check := func(name string) {
		shot()
		shot()
		before := plotRecs(u)
		replayed := shot()
		if n := plotRecs(u) - before; n != 0 {
			t.Errorf("%s: an unchanged frame recorded %d parts", name, n)
		}
		for _, h := range u.hosts {
			dropParts(h.tab)
		}
		if !bytes.Equal(replayed, shot()) {
			t.Errorf("%s: the replayed frame differs from a fresh one", name)
		}
	}
	for _, tab := range []string{tabLocal, tabRemote} {
		u.tab = tab
		for _, v := range viewNames {
			pickView(u.hosts[0].tab, u.hosts[1].tab, v)
			check(tab + " " + v)
		}
	}
	u.tab = tabLocal
	pickView(u.hosts[0].tab, u.hosts[1].tab, "overview")
	u.hosts[1].tab.rangeSec = 300 // 5 min: wide slots, a whole-pixel offset inside a slot
	u.setDisplay(func(st *settings) { st.SmoothScroll = true })
	check("smooth scroll")
	*now = now.Add(time.Second)
	check("smooth scroll, 1 s on")
	if u.frameScroll == 0 && u.scrollG.Load() == nil {
		t.Error("smooth scrolling did not engage")
	}
}
