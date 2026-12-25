package main

import (
	"image"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"

	"usualsuspects/ui/theme"
)

// wheelAt queues one wheel event of dy (Gio's units: 120 a notch; down is positive) at at.
func (c *ctl) wheelAt(at image.Point, dy float32) {
	c.r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: f32.Pt(float32(at.X), float32(at.Y)), Scroll: f32.Pt(0, dy)})
}

// A wheel notch over a closed dropdown steps to the next item (down) or the previous (up), clamped at both ends, never
// opening the list; each step is a pick, as a click's. Fractional deltas add up to one step per notch.
func TestDropdownWheelSteps(t *testing.T) {
	c := newCtl()
	var d dropdown
	sel, picks := 0, 0
	w := func(gtx layout.Context) layout.Dimensions {
		dims, n := c.u.dropdown(gtx, &d, []string{"A", "B", "C"}, sel)
		if n != sel {
			picks++
		}
		sel = n
		return dims
	}
	c.draw(w)
	for i, s := range []struct {
		dy   []float32
		want int
	}{
		{[]float32{120}, 1}, {[]float32{120}, 2}, {[]float32{120}, 2}, // clamped at the end
		{[]float32{-120}, 1}, {[]float32{-120}, 0}, {[]float32{-120}, 0}, // and at the start
		{[]float32{40, 40}, 0}, {[]float32{40}, 1}, // a trackpad: three 40s are one notch
		{[]float32{60, -60}, 1}, // turned back half-way: no step either way
		{[]float32{240}, 2},     // two notches in one event
	} {
		for _, dy := range s.dy {
			c.wheelAt(image.Pt(5, 5), dy)
		}
		c.draw(w)
		if sel != s.want || d.open {
			t.Fatalf("step %d (%v): selection %d open %v, want %d and closed", i, s.dy, sel, d.open, s.want)
		}
	}
	if picks != 6 {
		t.Errorf("%d picks, want 6 (one per changed selection)", picks)
	}
}

// A disabled dropdown and an open one ignore the wheel.
func TestDropdownWheelIgnoredDisabledOrOpen(t *testing.T) {
	c := newCtl()
	var d dropdown
	sel := 0
	w := func(gtx layout.Context) layout.Dimensions {
		dims, n := c.u.dropdown(gtx, &d, []string{"A", "B"}, sel)
		sel = n
		return dims
	}
	d.disabled = true
	c.draw(w)
	c.wheelAt(image.Pt(5, 5), 120)
	c.draw(w)
	if sel != 0 {
		t.Fatalf("disabled: selection %d", sel)
	}
	d.disabled = false
	c.draw(w)
	c.click(image.Pt(5, 5))
	c.draw(w)
	if !d.open {
		t.Fatal("a click did not open it")
	}
	c.wheelAt(image.Pt(5, 5), 120)
	c.draw(w)
	if sel != 0 {
		t.Fatalf("open: selection %d after a wheel notch", sel)
	}
}

// In a list that scrolled within wheelPass the wheel over a dropdown scrolls the list and leaves the dropdown alone;
// once the list has been still that long, the wheel picks again and the list stays.
func TestDropdownWheelPassesToScrollingList(t *testing.T) {
	c := newCtl()
	var d dropdown
	var list layout.List
	sel := 0
	w := func(gtx layout.Context) layout.Dimensions {
		list.Axis = layout.Vertical
		gtx.Constraints = layout.Exact(image.Pt(300, 400))
		at := list.Position
		return list.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
			if p := list.Position; p.Offset != at.Offset || p.First != at.First { // as the Display panel and Settings do
				c.u.listScrolled = gtx.Now
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(layout.Spacer{Height: 300}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					dims, n := c.u.dropdown(gtx, &d, []string{"A", "B", "C"}, sel)
					sel = n
					return dims
				}),
				layout.Rigid(layout.Spacer{Height: 1000}.Layout))
		})
	}
	t0 := time.Now()
	c.drawAt(t0, w)
	c.wheelAt(image.Pt(5, 20), 30) // over the list, above the field: the list scrolls by 30 px
	c.drawAt(t0, w)
	if list.Position.Offset != 30 || c.u.listScrolled != t0 {
		t.Fatalf("list offset %d, scrolled at %v: the first wheel did not scroll the list", list.Position.Offset, c.u.listScrolled)
	}
	c.wheelAt(image.Pt(5, 300-30+5), 120) // the field moved under the pointer
	c.drawAt(t0.Add(100*time.Millisecond), w)
	c.drawAt(t0.Add(100*time.Millisecond), w)
	if sel != 0 || list.Position.Offset == 30 {
		t.Fatalf("mid-scroll: selection %d, list offset %d; want the list to take the wheel", sel, list.Position.Offset)
	}
	off := list.Position.Offset
	later := c.u.listScrolled.Add(wheelPass)
	c.drawAt(later, w) // registers the take-all filter
	c.wheelAt(image.Pt(5, 300-off+5), 120)
	c.drawAt(later, w)
	if sel != 1 || list.Position.Offset != off {
		t.Fatalf("still list: selection %d, list offset %d (was %d); want a pick and no scroll", sel, list.Position.Offset, off)
	}
}

// wheelScan queues one wheel notch down at each point of row y from the left, drawing after each, until done says
// it found its control; restore undoes what a notch did to another control on the way.
func wheelScan(t *testing.T, r *input.Router, draw func(), y int, done func() bool, restore func()) f32.Point {
	t.Helper()
	for x := 2; x < 1920; x += 8 {
		at := f32.Pt(float32(x), float32(y))
		r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: at, Scroll: f32.Pt(0, wheelNotch)})
		draw()
		if done() {
			return at
		}
		restore()
		draw()
	}
	t.Fatalf("no wheel notch along y=%d reached the control", y)
	return f32.Point{}
}

// The host tab's Range is a dropdown: wheel notches over it show each step at once and apply the last
// one, saved, as one switch once the wheel has rested rangeWheelIdle; the list never opens.
func TestRangeWheelAppliesAndSaves(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u, s := lapUI(t, ServerView{}, lvOverview)
	r := new(input.Router)
	drawRouted(u, r)
	drawRouted(u, r)
	if s.rangeSec != 3600 {
		t.Fatalf("range %d, want the default 1 h", s.rangeSec)
	}
	view, byProc := s.lview, s.byProc
	at := wheelScan(t, r, func() { drawRouted(u, r) }, 16, func() bool { return s.rangeDD.pending }, func() { s.lview, s.byProc = view, byProc })
	seen := map[int64]bool{}
	for range 2 { // two more notches: 3 h, 6 h, 12 h
		r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: at, Scroll: f32.Pt(0, wheelNotch)})
		drawRouted(u, r)
		seen[s.rangeSec] = true
	}
	if s.rangeSec != 3600 || s.rangeDD.pend != 12*3600 || s.rangeDD.open || len(seen) != 1 {
		t.Fatalf("while wheeling: range %d (seen %v), shown %d, open %v; want 1 h kept and 12 h shown", s.rangeSec, seen, s.rangeDD.pend, s.rangeDD.open)
	}
	time.Sleep(rangeWheelIdle + 20*time.Millisecond)
	drawRouted(u, r)
	if s.rangeSec != 12*3600 || u.settings.LocalRange != 12*3600 || s.rangeDD.pending {
		t.Fatalf("after the rest: range %d saved %d pending %v, want 12 h saved once", s.rangeSec, u.settings.LocalRange, s.rangeDD.pending)
	}
}

// The travel toward a notch is dropped when the pointer leaves the field or the wheel rests wheelPass.
func TestDropdownWheelTravelResets(t *testing.T) {
	c := newCtl()
	var d dropdown
	sel := 0
	w := func(gtx layout.Context) layout.Dimensions {
		dims, n := c.u.dropdown(gtx, &d, []string{"A", "B", "C"}, sel)
		sel = n
		return dims
	}
	t0 := time.Now()
	c.drawAt(t0, w)
	c.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(5, 5)})
	c.wheelAt(image.Pt(5, 5), 80)
	c.drawAt(t0, w)
	c.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(5, 300)}) // leaves the field
	c.drawAt(t0, w)
	c.wheelAt(image.Pt(5, 5), 80)
	c.drawAt(t0, w)
	if sel != 0 || d.acc != 80 {
		t.Fatalf("after leaving: selection %d travel %v, want 0 and 80 (the first 80 dropped)", sel, d.acc)
	}
	c.wheelAt(image.Pt(5, 5), 80)
	c.drawAt(t0.Add(wheelPass), w) // rested: the 80 is dropped again
	if sel != 0 || d.acc != 80 {
		t.Fatalf("after a rest: selection %d travel %v, want 0 and 80", sel, d.acc)
	}
}

// A list at its end takes no more wheel, yet a gesture that started on it and goes on over a dropdown must still not
// change the dropdown. The Settings body marks every wheel it gets, moved or not.
func TestSettingsWheelAtEndMarks(t *testing.T) {
	u, r := settingsUI(t)
	s := &u.stg
	body := f32.Pt(float32(s.view.Min.X+20), float32(s.view.Min.Y+40))
	for i := 0; i < 400; i++ { // to the end
		off := s.list.Position.Offset
		r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: body, Scroll: f32.Pt(0, wheelNotch)})
		drawRouted(u, r)
		if s.list.Position.Offset == off && i > 0 {
			break
		}
	}
	off := s.list.Position.Offset
	u.listScrolled = time.Time{}
	r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: body, Scroll: f32.Pt(0, wheelNotch)})
	drawRouted(u, r)
	if s.list.Position.Offset != off || time.Since(u.listScrolled) > time.Second {
		t.Fatalf("at the end (offset %d, was %d): the wheel was not marked (%v)", s.list.Position.Offset, off, u.listScrolled)
	}
}

// The Display panel's rows fit, so its list never moves: a wheel on the panel off any dropdown, then going on over
// the Reduce motion dropdown, leaves it unchanged; after a rest a wheel over it steps it and saves.
func TestDisplayPanelWheelPassesDropdown(t *testing.T) {
	u, _, r := panelUI(t)
	p := &u.dp
	sp := slices.Index(p.tags, any(&p.motion.btn))
	if sp < 0 {
		t.Fatal("no Reduce motion dropdown drawn")
	}
	left := 1920 - 4 - displayPanelDp + 12
	motion := func() string {
		if m := u.settings.ReduceMotion; m != nil {
			return *m
		}
		return ""
	}
	// find the field: a wheel notch down its column until Reduce motion steps, then put it back
	var at f32.Point
	for y := 0; y < 1048 && at == (f32.Point{}); y += 6 {
		u.listScrolled = time.Time{}
		drawRouted(u, r) // registers the take-all filter: the last notch on the panel marked the list
		pt := f32.Pt(float32(left+p.spans[sp].Max.X-15), float32(y))
		r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: pt, Scroll: f32.Pt(0, wheelNotch)})
		drawRouted(u, r)
		if motion() != "" {
			at = pt
		}
	}
	if at == (f32.Point{}) {
		t.Fatal("no wheel reached the Reduce motion dropdown")
	}
	u.settings.set(func(st *settings) { st.ReduceMotion = nil })
	drawRouted(u, r)
	title := f32.Pt(float32(left+20), float32(at.Y-60)) // a row above: no control at its left
	r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: title, Scroll: f32.Pt(0, wheelNotch)})
	drawRouted(u, r)
	for range 3 {
		r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: at, Scroll: f32.Pt(0, wheelNotch)})
		drawRouted(u, r)
	}
	if m := motion(); m != "" {
		t.Fatalf("the gesture from the panel changed Reduce motion to %q", m)
	}
	u.listScrolled = time.Now().Add(-wheelPass) // a rest
	drawRouted(u, r)
	r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: at, Scroll: f32.Pt(0, wheelNotch)})
	drawRouted(u, r)
	if m := motion(); m != "on" {
		t.Fatalf("after a rest: Reduce motion %q, want on (the next item)", m)
	}
}

// A wheel notch over a priority dropdown picks a value as a click does: it opens the confirmation dialog and runs
// nothing until Confirm.
func TestPriorityWheelOpensDialog(t *testing.T) {
	f := newFake()
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	actReady(t, u, row)
	r := new(input.Router)
	draw := func() { drawActAt(u, r, row, time.Now()) }
	draw()
	a := &s.proc.act
	wheelScan(t, r, draw, 12, func() bool { return a.conf != nil }, func() {})
	if c := a.conf; c == nil || (c.req.Kind != "cpu" && c.req.Kind != "io" && c.req.Kind != "mem") || !a.dlg.open {
		t.Fatalf("confirmation %+v dialog %v, want a priority's dialog", c, a.dlg.open)
	}
	if slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "set") }) {
		t.Fatalf("set a priority before Confirm: %v", f.calls)
	}
}

// The open list is a menu: its text follows the Menu setting (face and size), the closed field keeps the body text.
func TestDropdownListFollowsMenuSetting(t *testing.T) {
	c := newCtl()
	var d dropdown
	const long = "An entry of some length, and a bit more"
	w := func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Max.X = 900 // wide room, a field of its own width: the list is as wide as its text
		return layout.Flex{}.Layout(gtx, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			dims, _ := c.u.dropdown(gtx, &d, []string{long, "B"}, 1)
			return dims
		}))
	}
	list := func() image.Point {
		c.draw(w)
		return d.listSize
	}
	c.draw(w)
	c.click(image.Pt(5, 5))
	c.draw(w)
	if !d.open {
		t.Fatal("a click did not open it")
	}
	c.u.setDisplay(func(st *settings) { st.MenuSize = 11 })
	small := list()
	c.u.setDisplay(func(st *settings) { st.MenuSize = 14 })
	big := list()
	if big.X <= small.X || big.Y <= small.Y {
		t.Fatalf("list %v at menu size 14, %v at 11: it ignores the menu size", big, small)
	}
	want := menuTextSize(c.u.mth, 14, long).X + 24 // the text plus the rows' 12 + 12 side insets
	if big.X != want {
		t.Errorf("list %d px wide at 14, want %d (menu face)", big.X, want)
	}
	c.u.setDisplay(func(st *settings) { st.MenuFont = string(theme.Roboto) })
	if rob := list(); rob.X == big.X {
		t.Errorf("list still %d px wide under another menu font", rob.X)
	}
	c.u.setDisplay(func(st *settings) { st.MenuFont, st.MenuWeight = "", "" }) // "As text"
	if txt := list(); txt.X != menuTextSize(c.u.th, 14, long).X+24 {
		t.Errorf("As text: list %d px wide, want the body face's %d", txt.X, menuTextSize(c.u.th, 14, long).X+24)
	}
}
