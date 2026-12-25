package main

import (
	"fmt"
	"image"
	"slices"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
)

// Range in the top bar (a dropdown): a pick changes the Network tab's windowSec and the host tab's rangeSec as the history
// and range buttons did, and saves them; a pick of the range shown still leaves a zoom (zoom_test.go).
func TestRangeDropdown(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u := testUI(t, newServerClientWith(noLaunch, ""), newServerClientWith(noLaunch, ""))
	u.tab, u.windowSec = tabNetwork, 300
	drawFrames(u, 1)
	if len(u.netRange.items) != len(histChoices) {
		t.Fatalf("Network: %d range items, want %d", len(u.netRange.items), len(histChoices))
	}
	u.netRange.items[2].Click()
	drawFrames(u, 1)
	if u.windowSec != histChoices[2].sec || u.settings.WindowSec != histChoices[2].sec {
		t.Fatalf("Network: windowSec %v saved %v, want %v", u.windowSec, u.settings.WindowSec, histChoices[2].sec)
	}

	lu, ls := lapUI(t, ServerView{}, lvOverview)
	drawFrames(lu, 1)
	j := slices.IndexFunc(ls.shownRanges(), func(i int) bool { return serverRanges[i].sec == 900 })
	ls.rangeDD.items[j].Click()
	drawFrames(lu, 1)
	if ls.rangeSec != 900 || lu.settings.LocalRange != 900 {
		t.Fatalf("local: range %d saved %d, want 900", ls.rangeSec, lu.settings.LocalRange)
	}
	su, ss := remoteViewUI(t, ServerView{}, lvOverview)
	drawFrames(su, 1)
	ss.rangeDD.items[0].Click()
	drawFrames(su, 1)
	if ss.rangeSec != serverRanges[0].sec || su.settings.RemoteRange != serverRanges[0].sec {
		t.Fatalf("remote: range %d saved %d", ss.rangeSec, su.settings.RemoteRange)
	}
}

// View in the top bar: a pick sets lview as the view buttons did (this computer's eight views; the remote's Charts,
// Processes, Commands and Events), and on the Network tab saves the sub-tab; Group by switches byProc. Esc closes
// an open list and reaches nothing under it (the pin stays).
func TestViewDropdown(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	stubKeys(t)
	lu, ls := lapUI(t, ServerView{}, lvOverview)
	r := new(input.Router)
	drawRouted(lu, r)
	if len(ls.viewDD.items) != len(viewNames) {
		t.Fatalf("local: %d views offered", len(ls.viewDD.items))
	}
	ls.viewDD.items[lvGPU].Click()
	drawRouted(lu, r)
	if ls.lview != lvGPU {
		t.Fatalf("local: view %d, want GPU", ls.lview)
	}
	ls.groupDD.items[1].Click()
	drawRouted(lu, r)
	if !ls.byProc {
		t.Fatal("Group by Process did not switch byProc")
	}
	ls.pinT = time.Now().Unix() - 30
	ls.viewDD.btn.Click()
	drawRouted(lu, r)
	drawRouted(lu, r)
	if !ls.viewDD.open {
		t.Fatal("the View list did not open")
	}
	pressKey(r, key.NameEscape, 0)
	drawRouted(lu, r)
	drawRouted(lu, r)
	if ls.viewDD.open || ls.pinT == 0 || ls.lview != lvGPU {
		t.Fatalf("Esc: list open %v, pin %d, view %d", ls.viewDD.open, ls.pinT, ls.lview)
	}

	su, ss := remoteViewUI(t, ServerView{}, lvOverview)
	drawFrames(su, 1)
	ss.viewDD.items[1].Click()
	drawFrames(su, 1)
	if ss.lview != lvProcs {
		t.Fatalf("remote: view %d, want Processes", ss.lview)
	}
	t.Cleanup(ss.proc.stopPoll)

	u := testUI(t, newServerClientWith(noLaunch, ""), newServerClientWith(noLaunch, ""))
	u.tab, u.settings.PipelineDir = tabNetwork, t.TempDir()
	drawFrames(u, 1)
	u.netViewDD.items[1].Click()
	drawFrames(u, 1)
	if u.settings.NetView != "media" || u.netView() != "media" {
		t.Fatalf("Network: view %q", u.settings.NetView)
	}
}

// Tab walks the top bar in order: the tabs, View, Range, Group by, then ◐ Display. The flag line is
// text until its chips and takes no stop.
func TestTopBarKeyboard(t *testing.T) {
	stubKeys(t)
	for _, narrow := range []bool{false, true} { // and short of room (1000 dp, 125 % text): captions as tooltips
		u, s := lapUI(t, ServerView{}, lvOverview)
		r := new(input.Router)
		draw := func() { drawRouted(u, r) }
		if narrow {
			u.settings.TextSize = 125
			draw = func() { drawScaled(u, r, image.Pt(1500, 1048), 1.5) } // 1280 dp fits since Range became a dropdown
		}
		draw()
		draw()
		draw()
		if u.barBare != narrow {
			t.Fatalf("narrow %v: captions dropped %v", narrow, u.barBare)
		}
		var want []any
		for i := range tabNames {
			if tabShown(tabNames[i]) {
				want = append(want, &u.tabBtn[i])
			}
		}
		want = append(want, &s.viewDD.btn)
		want = append(want, &s.rangeDD.btn, &s.groupDD.btn, &u.dp.btn)
		r.Source().Execute(key.FocusCmd{Tag: want[0]})
		draw()
		for i := 1; i < len(want); i++ {
			r.WakeupTime() // as app.Window: a Tab no filter takes moves the focus
			r.Queue(input.SystemEvent{Event: key.Event{Name: key.NameTab, State: key.Press}})
			if _, handled := r.WakeupTime(); !handled {
				r.MoveFocus(key.FocusForward)
			}
			draw()
			if !r.Source().Focused(want[i]) {
				got := slices.IndexFunc(want, func(w any) bool { return r.Source().Focused(w) })
				t.Fatalf("narrow %v, Tab %d: stop %d of the bar focused (-1: none of it), want %d", narrow, i, got, i)
			}
		}
	}
}

// The top bar fits 1280 dp (a 1280-px window at 100 %, 1920 px at 150 %), also with 125 % text: Group by, its last
// control, is laid out as wide as in a window with room for everything (so nothing before it is cut either), and ◐
// Display is at the right edge; on this computer and on the remote with its eight ranges. Short of room, the captions
// go first (they become tooltips); this computer at 100 % text keeps them. The remote at 100 % with 125 % text is the
// Regression: a squeezed Group by shrank to 0 and gave its room to the flag line, so the captions stayed.
func TestTopBarFits1280(t *testing.T) {
	stubKeys(t)
	for _, c := range []struct {
		host  string
		scale float32
		text  int
	}{{tabLocal, 1, 0}, {tabRemote, 1, 0}, {tabLocal, 1, 125}, {tabRemote, 1, 125}, {tabLocal, 1.5, 0}, {tabLocal, 1.5, 125}, {tabRemote, 1.5, 125}} {
		var u *ui
		var s *srvTab
		if c.host == tabLocal {
			u, s = lapUI(t, ServerView{}, lvOverview)
		} else {
			u, s = remoteViewUI(t, ServerView{}, lvOverview)
		}
		u.settings.TextSize = c.text
		name := fmt.Sprintf("%s at %v with text %d", c.host, c.scale, c.text)
		w := int(1280 * c.scale)
		r := new(input.Router)
		draw := func(w int) { drawScaled(u, r, image.Pt(w, 1048), c.scale) }
		hits := func(w int, b interface{ History() []widget.Press }, at image.Point) bool {
			draw(w)
			draw(w)
			n := len(b.History())
			clickAt(r, at)
			draw(w)
			u.closeOverlays() // a hit on a field opens its list
			u.dp.open = false
			return len(b.History()) > n
		}
		y := -1
		for yy := 2; yy < 80 && y < 0; yy += 2 {
			if hits(w, &u.dp.btn, image.Pt(w-10, yy)) {
				y = yy
			}
		}
		if y < 0 {
			t.Fatalf("%s: no ◐ Display at the right edge", name)
		}
		span := func(w int) (int, int) { // Group by's first and last pixel on the row, scanning from the right
			l, rt := -1, -1
			for x := w - 1; x > 0; x -= 4 {
				if hits(w, &s.groupDD.btn, image.Pt(x, y)) {
					if rt < 0 {
						rt = x
					}
					l = x
				} else if rt >= 0 {
					break
				}
			}
			return l, rt
		}
		l, rt := span(w)
		bare := u.barBare
		wl, wr := span(4000)
		if l < 0 || wl < 0 || rt-l < wr-wl-4 {
			t.Fatalf("%s: Group by spans %d..%d, %d..%d with room for everything: cut", name, l, rt, wl, wr)
		}
		if c.host == tabLocal && c.text == 0 && bare {
			t.Errorf("%s: captions dropped with room for them", name)
		}
		t.Logf("%s: captions dropped %v", name, bare)
	}
}

// A real pointer click on an open list's item picks it: the list is drawn over the window, so the click reaches the
// item, not the chart under it (no pin, no selection, no press).
func TestTopBarListByPointer(t *testing.T) {
	stubKeys(t)
	u, s := lapUI(t, lapView(t, 300, nil), lvOverview)
	r := new(input.Router)
	drawRouted(u, r)
	drawRouted(u, r)
	field := func(b *widget.Clickable, x0, x1 int) image.Point { // the field's first point, left of x1 (no tab: it switches)
		for y := 4; y < 50; y += 4 {
			for x := x0; x < x1; x += 6 {
				n := len(b.History())
				clickAt(r, image.Pt(x, y))
				drawRouted(u, r)
				if len(b.History()) > n {
					return image.Pt(x, y)
				}
			}
		}
		t.Fatal("no field found")
		return image.Point{}
	}
	at := field(&s.viewDD.btn, 440, 700) // the click that found it opened the list
	if !s.viewDD.open {
		t.Fatal("the View list did not open")
	}
	clickAt(r, at.Add(image.Pt(0, 130))) // a few rows down the list: over the CPU chart
	drawRouted(u, r)
	drawRouted(u, r)
	if s.lview == lvOverview || s.viewDD.open || s.pinT != 0 || s.selA != 0 || s.selB != 0 || s.pressing {
		t.Fatalf("view %d, list open %v, pin %d, selection %d..%d, pressing %v", s.lview, s.viewDD.open, s.pinT, s.selA, s.selB, s.pressing)
	}
	s.lview = lvOverview
	drawRouted(u, r)
	at = field(&s.groupDD.btn, 600, 1300)
	clickAt(r, at.Add(image.Pt(0, 85))) // the list's second item: Process
	drawRouted(u, r)
	drawRouted(u, r)
	if !s.byProc || s.groupDD.open || s.pinT != 0 || s.pressing {
		t.Fatalf("by process %v, list open %v, pin %d, pressing %v", s.byProc, s.groupDD.open, s.pinT, s.pressing)
	}
}

// The flag line in the top bar with a Warning and a Critical flag, at 1920 px, at 1280 dp (1920 px at 150 %) and at
// 1280 dp with 125 % text, where it gets little or no room: it draws (cut with "…") or is left out, never grows the
// bar past two text lines, and a zero-width remainder draws nothing and does not fail.
func TestFlagLineInBarNarrow(t *testing.T) {
	stubKeys(t)
	u, s := lapUI(t, lapView(t, 300, nil), lvOverview)
	lap := u.hosts[1]
	flags := &[]redFlag{{ID: "commit", Level: flagWarn, What: "commit 84 % of limit"}, {ID: "disk.d", Level: flagCrit, What: "disk D: 4 % free"}}
	for _, c := range []struct {
		scale float32
		text  int
	}{{1, 0}, {1.5, 0}, {1.5, 125}} {
		u.settings.TextSize = c.text
		r := new(input.Router)
		bar := func() int {
			drawScaled(u, r, image.Pt(1920, 1048), c.scale)
			drawScaled(u, r, image.Pt(1920, 1048), c.scale)
			gtx := layout.Context{Ops: new(op.Ops), Now: time.Now(), Metric: unit.Metric{PxPerDp: c.scale, PxPerSp: c.scale * u.settings.textScale()},
				Constraints: layout.Constraints{Max: image.Pt(1920, 1048)}}
			return u.tabBar(gtx).Size.Y
		}
		lap.flags.Store(&[]redFlag{})
		none := bar()
		lap.flags.Store(flags)
		with := bar()
		if line := int(2 * 18 * c.scale * u.settings.textScale()); with > max(none, line+int(8*c.scale)) {
			t.Errorf("scale %v text %d: bar %d px with flags, %d without", c.scale, c.text, with, none)
		}
		if len(s.drawn) == 0 {
			t.Errorf("scale %v text %d: no chart drawn", c.scale, c.text)
		}
	}
	gtx := layout.Context{Ops: new(op.Ops), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
	if d := u.truncRow(gtx, []hdrItem{{"▲ Warning commit 84 % of limit", u.tok.Warn}, {"   ·   ◆ Critical disk D: 4 % free", u.tok.Crit}}); d.Size.X != 0 && d.Size.Y > 40 {
		t.Fatalf("zero width: %v", d.Size)
	}
}
