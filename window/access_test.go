package main

import (
	"fmt"
	"image"
	"image/color"
	"strings"
	"testing"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
)

// frameAt lays u out in a window of size at time now.
func frameAt(u *ui, r *input.Router, size image.Point, now time.Time) {
	var ops op.Ops
	u.layout(layout.Context{Ops: &ops, Now: now, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(size), Source: r.Source()})
	r.Frame(&ops)
}

// A tip shows for a control the keyboard focused, after the hover's delay, and goes with the focus; a focus from a
// press shows none, and the next one from the keyboard does again.
func TestTipOnKeyboardFocus(t *testing.T) {
	stubKeys(t)
	u, _ := lapUI(t, ServerView{}, lvOverview)
	r, now := new(input.Router), time.Now()
	var btn widget.Clickable
	var tip tipArea
	var other int
	draw := func(after time.Duration) {
		now = now.Add(after)
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: now, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Constraints{Max: image.Pt(400, 200)}, Source: r.Source()}
		gtx.Event(key.FocusFilter{Target: &other})
		event.Op(gtx.Ops, &other)
		u.tip(gtx, &tip, &btn, "what it does", func(gtx layout.Context) layout.Dimensions { return u.btnFace(gtx, &btn, "Go", u.tok.Surface2) })
		r.Frame(&ops)
	}
	focus := func(tag event.Tag) { r.Source().Execute(key.FocusCmd{Tag: tag}); draw(0); draw(0) }
	draw(0)
	draw(0)
	focus(&btn)
	draw(tipDelay - time.Millisecond)
	if tip.Visible() {
		t.Fatal("the tip shows before the delay")
	}
	draw(time.Millisecond)
	draw(time.Second)
	if !tip.Visible() {
		t.Fatal("no tip for a control the keyboard focused")
	}
	focus(&other)
	draw(time.Second)
	if tip.Visible() {
		t.Fatal("the tip stays after the focus left")
	}
	p := pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary}
	p.Position.X, p.Position.Y = 10, 10
	r.Queue(p)
	draw(0)
	p.Kind, p.Buttons = pointer.Release, 0
	r.Queue(p)
	draw(0)
	focus(&btn) // as a dropdown's click does
	if tip.focused {
		t.Fatal("a press counts as keyboard focus")
	}
	focus(&other)
	focus(&btn)
	if !tip.focused {
		t.Fatal("the keyboard's focus after a press shows no tip")
	}
}

// The side panel's divider is a Tab stop: Left widens the panel by 10 dp, Right narrows it, within the drag's limits.
func TestSidePanelDividerKeys(t *testing.T) {
	stubKeys(t)
	u, s, r := sideEvUI(t)
	drawRouted(u, r)
	r.Source().Execute(key.FocusCmd{Tag: &s.side.divider})
	drawRouted(u, r)
	if !r.Source().Focused(&s.side.divider) {
		t.Fatal("the divider takes no focus")
	}
	from := s.side.px
	press := func(n key.Name, times int) {
		for range times {
			pressKey(r, n, 0)
		}
		drawRouted(u, r)
		drawRouted(u, r)
	}
	press(key.NameLeftArrow, 1)
	if s.side.px != from+10 || u.settings.SidePanelDp != from+10 {
		t.Fatalf("Left: %d px (saved %d), want %d", s.side.px, u.settings.SidePanelDp, from+10)
	}
	press(key.NameLeftArrow, 3) // in one frame: they add up
	if s.side.px != from+40 {
		t.Fatalf("three presses in one frame: %d px, want %d", s.side.px, from+40)
	}
	press(key.NameRightArrow, 2)
	if s.side.px != from+20 {
		t.Fatalf("Right: %d px, want %d", s.side.px, from+20)
	}
	press(key.NameRightArrow, 60)
	if s.side.px != sidePanelMinDp {
		t.Fatalf("held Right: %d px, want the minimum %d", s.side.px, sidePanelMinDp)
	}
}

// withRemoteTab shows the remote tab too: the bar at its widest.
func withRemoteTab(t *testing.T) {
	old := remoteCfg
	t.Cleanup(func() { remoteCfg = old })
	remoteCfg = remoteConf{Name: "server", Address: "192.0.2.10"}
}

// Down to half a 1920-px screen at 150 % scaling (640 dp), or at 125 % (768 dp) with 125 % text, no control of the host
// bar is cut: what the bar shows fits, folded into "⋯" if it must, and the layout settles.
func TestTopBarNarrow(t *testing.T) {
	stubKeys(t)
	for _, host := range []string{tabLocal, tabRemote} {
		for _, text := range []int{100, 125} {
			u, s := lapUI(t, ServerView{}, lvOverview)
			if host == tabRemote {
				u, s = remoteViewUI(t, ServerView{}, lvOverview)
			}
			withRemoteTab(t) // newUI set it from the settings
			u.settings.TextSize = text
			folded := 0
			floor := map[int]int{100: 640, 125: 768}[text]
			for w := 1920; w >= floor; w -= 16 {
				r := new(input.Router)
				now := time.Now()
				for range 4 {
					frameAt(u, r, image.Pt(w, 1000), now)
				}
				bare, fold := u.barBare, u.barFold
				frameAt(u, r, image.Pt(w, 1000), now)
				if u.barBare != bare || u.barFold != fold {
					t.Fatalf("%s, %d %%, %d dp: the bar flips", host, text, w)
				}
				if fold {
					folded = max(folded, w)
				}
				used := u.tabsW + 8 + s.viewDD.size.X
				if fold {
					used = u.moreX + 40 // "⋯" with its padding
				} else {
					used += 16 + s.rangeDD.size.X + s.groupDD.size.X
				}
				if used > u.barW {
					t.Errorf("%s, %d %%, %d dp: the controls take %d px of %d: cut", host, text, w, used, u.barW)
				}
			}
			t.Logf("%s, text %d %%: folds from %d dp down", host, text, folded)
			if folded == 0 || folded > 1000 {
				t.Errorf("%s, %d %%: folds from %d dp", host, text, folded)
			}
		}
	}
}

// "⋯" by keyboard: Enter opens the menu, Range › a range applies it, Group by › Process applies, and the focus is back
// on "⋯".
func TestTopBarFoldedMenu(t *testing.T) {
	stubKeys(t)
	u, s := lapUI(t, ServerView{}, lvOverview)
	withRemoteTab(t)
	u.settings.TextSize = 125
	r, size := new(input.Router), image.Pt(768, 1000)
	draw := func() { frameAt(u, r, size, time.Now()) }
	for range 4 {
		draw()
	}
	if !u.barFold {
		t.Fatal("768 dp with 125 % text does not fold")
	}
	open := func() {
		r.Source().Execute(key.FocusCmd{Tag: &u.barMore})
		draw()
		pressKey(r, key.NameReturn, 0)
		draw()
		draw()
		if !u.mn.open {
			t.Fatal("Enter on ⋯ opened no menu")
		}
	}
	keys := func(ns ...key.Name) {
		for _, n := range ns {
			pressKey(r, n, 0)
			draw()
		}
		draw()
	}
	open()
	if x := u.mn.at.X; x < u.tabsW || x > size.X-40 || u.mn.at.Y != u.dp.top {
		t.Errorf("the menu opens at %v, not under ⋯", u.mn.at)
	}
	var labels []string
	for _, it := range u.mn.levels[0].items {
		for _, sub := range it.Sub {
			labels = append(labels, it.Label+"/"+sub.Label)
		}
	}
	all := strings.Join(labels, " ")
	if !strings.Contains(all, "Range/✓ 1 h") || !strings.Contains(all, "Group by/✓ Program group") {
		t.Fatalf("the menu's current choices are not ticked: %s", all)
	}
	keys(key.NameDownArrow, key.NameRightArrow, key.NameReturn) // Range, its first range
	if want := serverRanges[s.shownRanges()[0]].sec; s.rangeSec != want || u.settings.LocalRange != want {
		t.Fatalf("Range: %d (saved %d), want %d", s.rangeSec, u.settings.LocalRange, want)
	}
	if u.mn.open || !r.Source().Focused(&u.barMore) {
		t.Fatalf("after a pick: menu open %v, focus back on ⋯ %v", u.mn.open, r.Source().Focused(&u.barMore))
	}
	open()
	keys(key.NameDownArrow, key.NameDownArrow, key.NameRightArrow, key.NameDownArrow, key.NameReturn)
	if !s.byProc {
		t.Fatal("Group by › Process did not apply")
	}
}

// In Whole window an event's kind is Text1 beside a swatch of its colour; in the other modes it keeps the colour.
func TestCardLabelModes(t *testing.T) {
	for _, m := range glassModes {
		u := glassUI(t, m.key)
		col := u.tok.Series[1]
		var got []string
		colSink = func(s string, c color.NRGBA) { got = append(got, fmt.Sprint(s, c == col, c == u.tok.Text1)) }
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Constraints{Max: image.Pt(200, 40)}}
		d := u.cardLabel(gtx, "peer-online", col, bodySp)
		plain := label(u.th, gtx, "peer-online", col, bodySp)
		colSink = nil
		whole := m.key == glassWhole
		if want := fmt.Sprint("peer-online", !whole, whole); got[0] != want {
			t.Errorf("%s: drawn as %q, want %q", m.name, got[0], want)
		}
		if extra := d.Size.X - plain.Size.X; (extra == u.swatchWidth(gtx)) != whole || !whole && extra != 0 {
			t.Errorf("%s: %d px wider than the text", m.name, extra)
		}
	}
}
