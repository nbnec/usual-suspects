package main

import (
	"fmt"
	"image"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"

	"usualsuspects/ui/chart"
)

// drawAt lays u out once at size with both metrics at scale.
func drawAt(u *ui, size image.Point, scale float32) {
	var ops op.Ops
	u.layout(layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale},
		Constraints: layout.Exact(size)})
}

// The text size multiplies every Sp, not the Dp: at scale 1 and 125 %, 12 sp is 15 px; the legend row grows with it.
func TestTextSizeScalesSp(t *testing.T) {
	s, n := loadQuiet(t, `{"text_size":125}`)
	if s.TextSize != 125 || n != 0 {
		t.Fatalf("text_size 125: kept %d, %d notes", s.TextSize, n)
	}
	gtx := layout.Context{Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
	gtx.Metric.PxPerSp *= s.textScale()
	if gtx.Sp(12) != 15 || gtx.Dp(12) != 12 {
		t.Fatalf("Sp(12) %d, Dp(12) %d", gtx.Sp(12), gtx.Dp(12))
	}
	for _, c := range []struct{ size, rowH int }{{0, 15}, {100, 15}, {125, 19}} {
		u, st := lapUI(t, lapView(t, 300, nil), lvOverview)
		u.settings.TextSize = c.size
		drawAt(u, image.Pt(1920, 1048), 1)
		drawAt(u, image.Pt(1920, 1048), 1)
		if len(st.legend[ovCPU]) == 0 || st.legend[ovCPU][0].r.Dy() != c.rowH {
			t.Fatalf("text size %d: legend rects %v, want row height %d", c.size, st.legend[ovCPU], c.rowH)
		}
	}
}

// Body text (the host header line here) is 13 sp at every scale; it was 12.
func TestBodyTextSize(t *testing.T) {
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	for _, scale := range []float32{1, 1.25, 1.5} {
		gtx := layout.Context{Ops: new(op.Ops), Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale},
			Constraints: layout.Constraints{Max: image.Pt(4000, 4000)}}
		at := func(sp unit.Sp) image.Point { return label(u.th, gtx, "View", darkTok.Text2, sp).Size }
		if at(12) == at(13) {
			t.Fatalf("scale %v: 12 and 13 sp measure alike (%v)", scale, at(12))
		}
		if d := (layout.Flex{}).Layout(gtx, u.hdrTxt("View", darkTok.Text1)); d.Size != at(13) {
			t.Errorf("scale %v: header text %v, want a 13-sp label's %v (12 sp: %v)", scale, d.Size, at(13), at(12))
		}
		if w := natural(u, gtx, hdrItem{"View", darkTok.Text1}); w != at(13).X {
			t.Errorf("scale %v: header item %d px wide, want a 13-sp label's %d (12 sp: %d)", scale, w, at(13).X, at(12).X)
		}
	}
}

func TestTextSizeBadValue(t *testing.T) {
	for _, v := range []string{"1", "120", "-5", "200"} {
		if s, n := loadQuiet(t, `{"text_size":`+v+`}`); n != 1 || s.TextSize != 0 || s.textScale() != 1 {
			t.Fatalf("text_size %s: %d notes, kept %d", v, n, s.TextSize)
		}
	}
	for _, v := range []string{"90", "100", "110", "125"} {
		if s, n := loadQuiet(t, `{"text_size":`+v+`}`); n != 0 || s.TextSize == 0 {
			t.Fatalf("text_size %s: %d notes, kept %d", v, n, s.TextSize)
		}
	}
}

// At 125 % on a 1366x768 laptop at 150 % scaling, text-holding boxes grow with the text: a table row, the legend row and
// the time labels under the events lane hold their text; the side panel draws; a row menu and the widest dialog's
// buttons stay inside the window. Each text height is measured on its own, unconstrained.
func TestTextSizeFits(t *testing.T) {
	for _, pct := range []int{100, 125} {
		t.Run(fmt.Sprint(pct), func(t *testing.T) { textSizeFits(t, pct) })
	}
}

func textSizeFits(t *testing.T, pct int) {
	size, scale := image.Pt(1366, 768), float32(1.5)
	now := time.Now().Unix()
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	u.settings.TextSize = pct
	for _, h := range u.hosts {
		demoHost(h, now)
	}
	u.tab = tabLocal
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale * float32(pct) / 100},
		Constraints: layout.Constraints{Max: image.Pt(4000, 4000)}}
	textH := func(sp unit.Sp) int { return label(u.th, gtx, "Ágy 12:00", darkTok.Text1, sp).Size.Y }

	drawAt(u, size, scale)
	drawAt(u, size, scale)
	s := u.hosts[1].tab
	if len(s.legend[ovCPU]) == 0 || s.legend[ovCPU][1].r.Dy() < textH(11) { // the 12-sp title overhangs its 15-dp row by 1 px at 100 % too
		t.Errorf("legend row %v under its 11-sp text (%d px)", s.legend[ovCPU], textH(11))
	}
	if ev, h := s.plot[chEvents], eventLaneH(gtx); ev.Dy() <= 4 || h-ev.Max.Y < gtx.Dp(1)+textH(10) { // s.plot is in the lane's coordinates
		t.Errorf("events plot %v in a %d px lane: no room for the 10-sp time labels (%d px)", ev, h, textH(10))
	}
	if len(s.sideLines) == 0 {
		t.Error("the side panel drew nothing")
	}

	tbl := newTable("t", []string{"Name", "CPU"}, []int{200, 60}, 0, true)
	g := gtx
	g.Constraints = layout.Constraints{Max: image.Pt(1000, 1000)}
	tbl.layout(g, u.th, [][]cell{{{text: "firefox"}, {text: "12"}}})
	if rowH := tbl.list.Position.Length; rowH < textH(11) { // one row: the list is one row long
		t.Errorf("table row %d px under its 11-sp text (%d px)", rowH, textH(11))
	}

	win := image.Rectangle{Max: size}
	s.lview = lvProcs
	blockPoll(t, s)
	setList(s, demoProcs(true, now).Rows)
	drawAt(u, size, scale)
	drawAt(u, size, scale)
	u.openRowMenuShot()
	drawAt(u, size, scale)
	if len(u.mn.levels) == 0 || !u.mn.levels[0].r.In(win) {
		t.Errorf("row menu %v outside the %v window", u.mn.levels, win)
	}

	// the widest button row (the End dialog's) inside the dialog's content width
	w := 0
	var b widget.Clickable
	for _, l := range []string{"Cancel", askLabel, forceLabel} {
		d, _ := u.button(g, &b, l, false)
		w += gtx.Dp(8) + d.Size.X // each button follows an 8-dp spacer
	}
	if room := min(size.X-gtx.Dp(32), gtx.Dp(420)) - 2*gtx.Dp(16); w > room {
		t.Errorf("dialog buttons %d px wide in a %d px dialog", w, room)
	}
}

// The Display panel's Text size picks a size live; 100 % is shown for the default.
func TestTextSizeControl(t *testing.T) {
	u, _, r := panelUI(t)
	drawRouted(u, r)
	if len(u.dp.size.items) != 4 {
		t.Fatalf("Text size has %d options, want 4", len(u.dp.size.items))
	}
	u.dp.size.items[3].Click() // 125 %
	drawRouted(u, r)
	if u.settings.TextSize != 125 {
		t.Fatalf("TextSize %d after 125 %%", u.settings.TextSize)
	}
	u.dp.size.items[1].Click() // 100 %
	drawRouted(u, r)
	if u.settings.TextSize != 100 {
		t.Fatalf("TextSize %d after 100 %%", u.settings.TextSize)
	}
}

// The Display panel's "All settings →" sits at its bottom, outside the scrolling rows: in a 1920×1048 window it is
// there to click at 150 %, at 125 % with 125 % text and at 150 % with 125 % text. The rows fit without scrolling in
// the first two.
func TestDisplayPanelFits(t *testing.T) {
	for _, c := range []struct {
		scale float32
		text  int
		fit   bool
	}{{1.5, 0, true}, {1.25, 125, true}, {1.5, 125, false}} {
		u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
		for _, h := range u.hosts { // as the goldens: the demo header's lines push the panel down
			demoHost(h, time.Now().Unix())
		}
		u.settings.TextSize, u.tab = c.text, tabLocal
		u.openDisplay()
		size := image.Pt(1920, 1048)
		r := new(input.Router)
		draw := func() {
			var ops op.Ops
			u.layout(layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: c.scale, PxPerSp: c.scale},
				Constraints: layout.Exact(size), Source: r.Source()})
			r.Frame(&ops)
		}
		draw()
		draw()
		p := &u.dp
		if !slices.Contains(p.tags, event.Tag(&p.all)) || p.tags[len(p.tags)-1] != event.Tag(&p.all) {
			t.Fatalf("scale %v text %d: All settings is not the last Tab stop", c.scale, c.text)
		}
		if off := p.list.Position.OffsetLast; c.fit && (off < 0 || p.list.Position.Offset != 0) { // the rows and their bottom inset
			t.Errorf("scale %v text %d: the panel's rows run %d px past the button", c.scale, c.text, -off)
		}
		dp := func(v float32) int { return int(v*c.scale + 0.5) }
		// just inside the button's bottom-left: the panel's 4 dp margin, its 12 dp inset, a little more
		clickAt(r, image.Pt(size.X-dp(4)-dp(displayPanelDp)+dp(12)+dp(20), size.Y-dp(4)-dp(12)-dp(6)))
		draw()
		draw()
		if u.tab != tabSettings {
			t.Errorf("scale %v text %d: no All settings button at the panel's bottom", c.scale, c.text)
		}
	}
}

// At 150 % with 125 % text the y-axis labels (Sp(14) boxes) never overlap in any line or stack chart of the remote and
// Local tabs, the shortest included: a short chart gets fewer ticks, and one too short for two keeps the top label.
func TestYAxisLabelsFitShortCharts(t *testing.T) {
	scale := float32(1.5)
	for _, tab := range []string{tabRemote, tabLocal} {
		u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
		for _, h := range u.hosts {
			demoHost(h, time.Now().Unix())
		}
		u.settings.TextSize, u.tab = 125, tab
		size := image.Pt(1920, 1048)
		drawAt(u, size, scale)
		drawAt(u, size, scale)
		s, gap := u.sv, int(14*scale*1.25+0.5) // Sp(14)
		check := func(what string, ymax float64, h int) {
			ys := chart.YTicks(0, ymax, h, gap)
			if len(ys) == 0 {
				t.Errorf("%s %s: no y label (%v over %d px)", tab, what, ymax, h)
			}
			for k := 1; k < len(ys); k++ {
				if px := float64(h) * (ys[k-1] - ys[k]) / ymax; px < float64(gap) {
					t.Errorf("%s %s: labels %v and %v are %.1f px apart over %d px (a label is %d px)", tab, what, ys[k-1], ys[k], px, h, gap)
				}
			}
		}
		short := 0
		for _, d := range s.drawn { // the line and stack charts: they draw a y axis and record its top
			if h := s.plot[d.idx].Dy(); d.ymax > 0 && h > 0 {
				check(fmt.Sprint("chart ", d.idx), d.ymax, h)
				if short == 0 || h < short {
					short = h
				}
			}
		}
		if short == 0 {
			t.Fatalf("%s: no chart drawn", tab)
		}
		for _, span := range []float64{1, 2.5, 7, 10, 50, 100, 1234} {
			check(fmt.Sprint("shortest over ", span), span, short)
		}
	}
}

// A fractional step reaches the bottom of a 0-based axis exactly: its label reads "0", not "0.00".
func TestYTicksZeroIsZero(t *testing.T) {
	for _, ymax := range []float64{0.3, 0.6, 0.15, 0.06} {
		ys := chart.YTicks(0, ymax, 300, 14)
		if got := chart.FmtNum(ys[len(ys)-1]); got != "0" {
			t.Errorf("ymax %v: ticks %v, bottom label %q", ymax, ys, got)
		}
	}
}

// The charts' left edge is the widest y label drawn in the view plus a margin, not a fixed 56 dp. A chart
// whose top grows past 4 digits widens it, with one wakeup for the frame that sees it; an unchanged label asks for none.
func TestGutterFitsWidestLabel(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	gtx := layout.Context{Ops: new(op.Ops), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Constraints{Max: image.Pt(4000, 4000)}}
	widest := func() int {
		w := 0
		for _, d := range s.drawn {
			if h := s.plot[d.idx].Dy(); d.ymax > 0 && h > 0 {
				for _, y := range chart.YTicks(0, d.ymax, h, gtx.Sp(14)) {
					w = max(w, label(u.th, gtx, chart.FmtNum(y), darkTok.Text2, 10).Size.X)
				}
			}
		}
		return w
	}
	w0 := widest()
	if x0 := s.axis.X0; x0 < w0+gtx.Dp(6) || x0 > w0+gtx.Dp(10) {
		t.Fatalf("X0 %d px, widest label %d px: want the label plus 6-10 dp", x0, w0)
	}
	idleFrames(t, u, r, "unchanged labels")

	x0 := s.axis.X0
	snapshot := func(mod func(f *serverFrame, i int)) {
		v := lapView(t, 300, mod)
		v.BucketVer = s.demo.BucketVer + 1 // a new snapshot: the charts rebuild
		s.demo = &v
	}
	snapshot(nil) // the control: a rebuild with labels as wide asks for no frame
	drawRouted(u, r)
	if at, ok := r.WakeupTime(); ok {
		t.Fatalf("a rebuild with the same labels: a wakeup at %v", at)
	}
	snapshot(func(f *serverFrame, i int) { f.Win.DiskReadMs = 54000 }) // disk latency: 5-digit labels
	w1 := s.gut.w
	drawRouted(u, r)
	if at, ok := r.WakeupTime(); !ok || !at.IsZero() || s.gut.w <= w1 {
		t.Fatalf("a wider label: wakeup (%v, %v), gutter label %d px (was %d); want one now and a wider gutter", at, ok, s.gut.w, w1)
	}
	drawRouted(u, r)
	wide := s.axis.X0
	if w := widest(); wide <= x0 || wide < w+gtx.Dp(6) || wide > w+gtx.Dp(10) {
		t.Fatalf("after a 5-digit top: X0 %d px (was %d), widest label %d px", wide, x0, w)
	}
	idleFrames(t, u, r, "the wider labels, unchanged")

	snapshot(nil) // the top falls back to 4 digits in the same view: the gutter does not shrink
	idleFrames(t, u, r, "narrower labels in the same view")
	if s.axis.X0 != wide {
		t.Fatalf("same view, narrower labels: X0 %d px, want it kept at %d", s.axis.X0, wide)
	}

	s.lview = lvGPU // a view switch measures afresh: the gutter shrinks, with exactly one wakeup
	drawRouted(u, r)
	if at, ok := r.WakeupTime(); !ok || !at.IsZero() {
		t.Fatalf("view switch: wakeup (%v, %v), want one now", at, ok)
	}
	idleFrames(t, u, r, "the switched view")
	if s.axis.X0 >= wide || s.axis.X0 != s.gut.x0(gtx) {
		t.Fatalf("view switch: X0 %d px, want under %d (the GPU view's own gutter %d)", s.axis.X0, wide, s.gut.x0(gtx))
	}

	n := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	nr := new(input.Router) // the Network tab: its own gutter, by the same rule
	drawRouted(n, nr)
	if _, ok := nr.WakeupTime(); !ok || n.netGut.w == 0 {
		t.Fatalf("Network: first frame wakeup %v, gutter label %d px", ok, n.netGut.w)
	}
	idleFrames(t, n, nr, "the Network tab")
	if x := n.netGut.x0(gtx); x != n.netGut.w+gtx.Dp(8) || x >= gtx.Dp(56) {
		t.Fatalf("Network: X0 %d px for a %d-px label", x, n.netGut.w)
	}
}
