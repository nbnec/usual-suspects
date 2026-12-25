package main

import (
	"image"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"golang.org/x/image/math/fixed"

	"usualsuspects/ui/theme"
)

// menuCtl is a menu over a view that reads Esc, Up, Down and Enter after overlayKeys, as a host tab does, and a
// button under it that must stay unclickable while the menu is open. size is the window.
type menuCtl struct {
	*ctl
	size   image.Point
	keys   map[key.Name]int // presses that reached the view
	under  widget.Clickable
	clicks int        // the button's clicks
	reopen []menuItem // Shift+F10 on the focused button opens a menu of these, as a row will
}

func newMenuCtl(size image.Point) *menuCtl {
	return &menuCtl{ctl: newCtl(), size: size, keys: map[key.Name]int{}}
}

func (c *menuCtl) frame(gtx layout.Context) {
	c.u.overlayKeys(gtx) // as ui.layout
	for c.reopen != nil {
		ev, ok := gtx.Event(key.Filter{Focus: &c.under, Name: key.NameF10, Required: key.ModShift})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			c.u.openMenu(image.Pt(-1, 0), "again", c.reopen, &c.under)
		}
	}
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape}, key.Filter{Name: key.NameUpArrow},
			key.Filter{Name: key.NameDownArrow}, key.Filter{Name: key.NameReturn})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			c.keys[e.Name]++
		}
	}
	if c.under.Clicked(gtx) {
		c.clicks++
	}
	c.under.Layout(gtx, func(gtx layout.Context) layout.Dimensions { return layout.Dimensions{Size: image.Pt(100, 100)} })
	c.u.menuLayer(gtx)
}

func (c *menuCtl) draw() {
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(c.size), Source: c.r.Source()}
	c.frame(gtx)
	c.r.Frame(&ops)
}

// level is the open menu's level i panel in window coordinates.
func (c *menuCtl) level(t *testing.T, i int) image.Rectangle {
	t.Helper()
	if len(c.u.mn.levels) <= i {
		t.Fatalf("menu level %d is not open (%d open)", i, len(c.u.mn.levels))
	}
	return c.u.mn.levels[i].r
}

func center(r image.Rectangle) image.Point { return r.Min.Add(r.Size().Div(2)) }

func priorityItems(low *int) []menuItem {
	return []menuItem{
		{Label: "Priority", Sub: []menuItem{{Label: "Low", Do: func() { *low++ }}, {Label: "High", Do: func() {}}}},
		{Label: "Copy name", Do: func() {}},
	}
}

// The ›, the submenu indicator, exists in the bundled face: glyph ID 0 would be a box.
func TestMenuArrowRenders(t *testing.T) {
	th := newCtl().u.th
	th.Shaper.LayoutString(text.Parameters{Font: font.Font{Typeface: th.Face}, PxPerEm: fixed.I(14), MaxWidth: 1 << 20}, menuArrow)
	n := 0
	for g, ok := th.Shaper.NextGlyph(); ok; g, ok = th.Shaper.NextGlyph() {
		n++
		if uint32(g.ID) == 0 {
			t.Errorf("%q glyph %d is missing", menuArrow, n-1)
		}
	}
	if n == 0 {
		t.Fatalf("%q shaped no glyphs", menuArrow)
	}
}

func TestMenuKeyboard(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	low := 0
	c.u.openMenu(image.Pt(50, 50), "chrome (Google Chrome) · PID 4242", priorityItems(&low), nil)
	c.draw()
	c.press(key.NameDownArrow) // Priority
	c.press(key.NameRightArrow)
	c.draw()
	if len(c.u.mn.levels) != 2 || c.u.mn.levels[1].hi != 0 {
		t.Fatalf("Down, Right: %d levels open, want the submenu with its first item highlighted", len(c.u.mn.levels))
	}
	c.press(key.NameReturn)
	c.draw()
	c.draw()
	if low != 1 || c.u.mn.open {
		t.Fatalf("Enter on Low: Do ran %d times, menu open %v; want once and closed", low, c.u.mn.open)
	}
	if c.keys[key.NameDownArrow]+c.keys[key.NameReturn] != 0 {
		t.Fatalf("the menu's keys reached the view: %v", c.keys)
	}

	c.u.openMenu(image.Pt(50, 50), "chrome", priorityItems(&low), nil)
	c.draw()
	c.press(key.NameDownArrow)
	c.press(key.NameRightArrow)
	c.press(key.NameLeftArrow) // Left closes the submenu
	c.draw()
	if len(c.u.mn.levels) != 1 || !c.u.mn.open {
		t.Fatalf("Left: %d levels open, want the root only", len(c.u.mn.levels))
	}
	c.press(key.NameRightArrow)
	c.press(key.NameEscape) // Esc closes the innermost level only
	c.draw()
	if len(c.u.mn.levels) != 1 || !c.u.mn.open || c.keys[key.NameEscape] != 0 {
		t.Fatalf("Esc in the submenu: open %v, %d levels, view saw %d Esc; want the root open, 0",
			c.u.mn.open, len(c.u.mn.levels), c.keys[key.NameEscape])
	}
	stubKeys(t, key.NameEscape) // a held Esc closes the menu, then auto-repeats
	c.r.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	c.draw()
	for range 3 {
		c.r.Queue(key.Event{Name: key.NameEscape, State: key.Press})
		c.draw()
	}
	if c.u.mn.open || c.keys[key.NameEscape] != 0 {
		t.Fatalf("held Esc: open %v, view saw %d Esc; want closed, 0", c.u.mn.open, c.keys[key.NameEscape])
	}
	c.r.Queue(key.Event{Name: key.NameEscape, State: key.Release})
	stubKeys(t)
	c.draw()
	c.press(key.NameEscape) // closed: Esc is the view's again
	c.draw()
	if c.keys[key.NameEscape] != 1 {
		t.Fatalf("Esc after the menu closed reached the view %d times, want 1", c.keys[key.NameEscape])
	}
	if low != 1 {
		t.Fatalf("Do ran %d times in all, want 1", low)
	}
}

// Hover opens a submenu, a click on its item runs it once; a resting pointer does not undo keyboard moves.
func TestMenuPointer(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	low := 0
	c.u.openMenu(image.Pt(50, 50), "chrome", priorityItems(&low), nil)
	c.draw()
	at := center(c.u.mn.levels[0].rows[0].r) // Priority
	c.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(at.X), float32(at.Y))})
	c.draw()
	c.draw()
	if len(c.u.mn.levels) != 2 {
		t.Fatalf("hover on Priority: %d levels open, want its submenu", len(c.u.mn.levels))
	}
	c.press(key.NameDownArrow) // root's highlight moves to Copy name while the pointer rests on Priority...
	c.press(key.NameLeftArrow)
	c.press(key.NameDownArrow)
	c.draw()
	c.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(at.X), float32(at.Y+1))})
	c.draw()
	if hi := c.u.mn.levels[0].hi; hi != 1 { // ...and a move within the same item does not take it back
		t.Fatalf("a resting pointer reset the highlight to %d, want 1", hi)
	}
	c.u.openMenu(image.Pt(50, 50), "chrome", priorityItems(&low), nil)
	c.draw()
	at = center(c.u.mn.levels[0].rows[0].r)
	c.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(at.X)+1, float32(at.Y))})
	c.draw()
	c.draw()
	c.click(center(c.u.mn.levels[1].rows[0].r)) // Low
	c.draw()
	c.draw()
	if low != 1 || c.u.mn.open {
		t.Fatalf("click on Low: Do ran %d times, open %v; want once and closed", low, c.u.mn.open)
	}
}

// A click outside closes the menu and goes no further; a click on its header keeps it open.
func TestMenuClickOutside(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	c.draw()
	low := 0
	c.u.openMenu(image.Pt(300, 300), "chrome", priorityItems(&low), nil)
	c.draw()
	c.click(c.level(t, 0).Min.Add(image.Pt(20, 6))) // the header line
	c.draw()
	c.draw()
	if !c.u.mn.open {
		t.Fatal("a click on the header closed the menu")
	}
	c.click(image.Pt(50, 50)) // on the button under the menu's catcher
	c.draw()
	c.draw()
	if c.u.mn.open || c.clicks != 0 || low != 0 {
		t.Fatalf("outside click: open %v, button clicks %d, Do %d; want closed, 0, 0", c.u.mn.open, c.clicks, low)
	}
	c.click(image.Pt(50, 50)) // closed: the button is reachable again
	c.draw()
	if c.clicks != 1 {
		t.Fatalf("after the menu closed the button got %d clicks, want 1", c.clicks)
	}
}

// A press on an item that is released elsewhere (dragged off) runs nothing; an empty submenu or menu is inert.
func TestMenuReleaseOffAndEmpty(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	ran := 0
	c.u.openMenu(image.Pt(300, 300), "chrome", []menuItem{{Label: "End process…", Do: func() { ran++ }}, {Label: "Empty", Sub: []menuItem{}}}, nil)
	c.draw()
	p, off := center(c.u.mn.levels[0].rows[0].r), image.Pt(700, 50)
	c.r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(float32(p.X), float32(p.Y))},
		pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(float32(off.X), float32(off.Y))},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(float32(off.X), float32(off.Y))})
	c.draw()
	c.draw()
	if ran != 0 || !c.u.mn.open {
		t.Fatalf("press on End, release outside: Do ran %d times, open %v; want 0 and open", ran, c.u.mn.open)
	}
	c.press(key.NameUpArrow) // Empty
	c.press(key.NameRightArrow)
	c.press(key.NameDownArrow)
	c.draw()
	if len(c.u.mn.levels) != 1 || c.u.mn.levels[0].hi != 0 {
		t.Fatalf("Right on an empty submenu: %d levels, highlight %d; want the root only, End", len(c.u.mn.levels), c.u.mn.levels[0].hi)
	}
	c.u.closeOverlays()
	c.u.openMenu(image.Pt(300, 300), "nothing", nil, nil)
	c.press(key.NameDownArrow)
	c.draw()
	if c.u.mn.open {
		t.Fatal("a menu with no items opened")
	}
}

// The menu stays inside the window: near the right and bottom edges it flips left and up; a submenu that does not
// fit right of its parent opens on the left.
func TestMenuClamped(t *testing.T) {
	stubKeys(t)
	win := image.Pt(800, 600)
	c := newMenuCtl(win)
	low := 0
	inside := func(what string, r image.Rectangle) {
		t.Helper()
		if !r.In(image.Rectangle{Max: win}) || r.Empty() {
			t.Fatalf("%s %v is not inside the %v window", what, r, win)
		}
	}
	c.u.openMenu(image.Pt(790, 590), "chrome", priorityItems(&low), nil)
	c.draw()
	c.press(key.NameDownArrow)
	c.press(key.NameRightArrow)
	c.draw()
	root, sub := c.level(t, 0), c.level(t, 1)
	inside("root", root)
	inside("submenu", sub)
	if root.Max != image.Pt(790, 590) {
		t.Fatalf("root %v: want it flipped left and up to end at the pointer (790,590)", root)
	}
	if sub.Max.X > root.Min.X {
		t.Fatalf("submenu %v overlaps root %v: want it on the root's left", sub, root)
	}
	c.u.openMenu(image.Pt(10, 20), "chrome", priorityItems(&low), nil) // room everywhere: at the pointer, submenu right
	c.draw()
	c.press(key.NameDownArrow)
	c.press(key.NameRightArrow)
	c.draw()
	if root, sub = c.level(t, 0), c.level(t, 1); root.Min != image.Pt(10, 20) || sub.Min.X < root.Max.X {
		t.Fatalf("root %v sub %v: want root at (10,20) and the submenu on its right", root, sub)
	}
	c.u.openMenu(image.Pt(-1, 0), "chrome", priorityItems(&low), nil) // a keyboard open: centred, a third down
	c.draw()
	if root = c.level(t, 0); root.Min != image.Pt((win.X-root.Dx())/2, win.Y/3) {
		t.Fatalf("keyboard open: root at %v, want centred at the top third (%d,%d)", root.Min, (win.X-root.Dx())/2, win.Y/3)
	}
	c.size = image.Pt(120, 90) // a window smaller than the menu: pinned to its top-left corner
	c.u.openMenu(image.Pt(60, 45), "chrome", priorityItems(&low), nil)
	c.draw()
	if root = c.level(t, 0); root.Min != (image.Point{}) {
		t.Fatalf("in a too-small window the root is at %v, want (0,0)", root.Min)
	}
}

// secondaryPress gives a right press on its tag, in the tag's coordinates; a left click still reaches a Clickable
// inside the tag's area. The menu opened from it sits at the press in window coordinates.
func TestSecondaryPress(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	var tag, btn = new(int), new(widget.Clickable)
	var got []image.Point
	clicks := 0
	w := func(gtx layout.Context) {
		c.u.overlayKeys(gtx)
		func() {
			defer op.Offset(image.Pt(100, 200)).Push(gtx.Ops).Pop()
			if at, ok := secondaryPress(gtx, tag); ok {
				got = append(got, at)
				c.u.openMenu(at, "row", []menuItem{{Label: "Copy name", Do: func() {}}}, nil)
			}
			if btn.Clicked(gtx) {
				clicks++
			}
			defer clip.Rect{Max: image.Pt(200, 40)}.Push(gtx.Ops).Pop()
			event.Op(gtx.Ops, tag)
			btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions { return layout.Dimensions{Size: image.Pt(200, 40)} })
		}()
		c.u.menuLayer(gtx)
	}
	draw := func() {
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(c.size), Source: c.r.Source()}
		w(gtx)
		c.r.Frame(&ops)
	}
	draw()
	c.click(image.Pt(110, 210))
	draw()
	if clicks != 1 || len(got) != 0 {
		t.Fatalf("left click: button %d clicks, secondary presses %v; want 1 and none", clicks, got)
	}
	rightClickAt(c.r, image.Pt(130, 215))
	draw()
	draw()
	if len(got) != 1 || got[0] != image.Pt(30, 15) || clicks != 1 {
		t.Fatalf("right click: presses %v button clicks %d; want [(30,15)] in the tag's coordinates and 1", got, clicks)
	}
	if !c.u.mn.open || c.level(t, 0).Min != image.Pt(130, 215) {
		t.Fatalf("menu open %v at %v, want open at the press in window coordinates (130,215)", c.u.mn.open, c.level(t, 0))
	}
}

// A disabled item stays reachable; highlighted (by key or hover) it shows its reason, and Enter or a click does nothing.
func TestMenuDisabledReason(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	ran := 0
	const why = "merged row: ungroup to act"
	c.u.openMenu(image.Pt(50, 50), "chrome", []menuItem{
		{Label: "Copy name", Do: func() {}},
		{Label: "End process…", Disabled: why, Do: func() { ran++ }},
	}, nil)
	c.draw()
	if c.u.mn.reason != "" {
		t.Fatalf("reason %q shown with nothing highlighted", c.u.mn.reason)
	}
	c.press(key.NameDownArrow)
	c.press(key.NameDownArrow)
	c.draw()
	if c.u.mn.reason != why {
		t.Fatalf("End highlighted by key: reason %q, want %q", c.u.mn.reason, why)
	}
	c.press(key.NameReturn)
	c.draw()
	c.click(center(c.u.mn.levels[0].rows[1].r))
	c.draw()
	c.draw()
	if ran != 0 || !c.u.mn.open {
		t.Fatalf("Enter and click on a disabled item: Do ran %d times, open %v; want 0 and open", ran, c.u.mn.open)
	}
	c.press(key.NameUpArrow)
	c.draw()
	if c.u.mn.reason != "" {
		t.Fatalf("Copy name highlighted: reason %q, want none", c.u.mn.reason)
	}
	for _, i := range []int{0, 1} { // the pointer rests on End since the click: leave it, come back
		at := center(c.u.mn.levels[0].rows[i].r)
		c.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(at.X), float32(at.Y))})
		c.draw()
	}
	c.draw()
	c.draw()
	if c.u.mn.reason != why {
		t.Fatalf("End hovered: reason %q, want %q", c.u.mn.reason, why)
	}
}

// One overlay at a time. A menu closes the dropdown, the Display panel and the previous menu; a modal
// closes the menu; nothing opens a menu over a modal.
func TestOneOverlayAtATime(t *testing.T) {
	stubKeys(t)
	c := newCtl()
	var d dropdown
	w := func(gtx layout.Context) layout.Dimensions {
		c.u.overlayKeys(gtx)
		dims, _ := c.u.dropdown(gtx, &d, []string{"A", "B"}, 0)
		c.u.menuLayer(gtx)
		return dims
	}
	c.draw(w)
	c.click(image.Pt(5, 5))
	c.draw(w)
	if !d.open {
		t.Fatal("a click did not open the dropdown")
	}
	c.u.openMenu(image.Pt(5, 5), "first", []menuItem{{Label: "a"}}, nil)
	c.draw(w)
	if d.open || !c.u.mn.open {
		t.Fatalf("menu over dropdown: dropdown open %v, menu open %v", d.open, c.u.mn.open)
	}
	c.u.openMenu(image.Pt(5, 5), "second", []menuItem{{Label: "b"}}, nil)
	c.draw(w)
	if c.u.mn.header != "second" || len(c.u.mn.levels) != 1 || c.u.mn.levels[0].items[0].Label != "b" {
		t.Fatalf("a second menu: header %q, want it to replace the first", c.u.mn.header)
	}
	var m modal
	c.u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
	if c.u.mn.open {
		t.Fatal("the menu stayed open under a modal")
	}
	c.u.openMenu(image.Pt(5, 5), "third", []menuItem{{Label: "c"}}, nil)
	if c.u.mn.open {
		t.Fatal("a menu opened over a modal")
	}

	u, _, r := panelUI(t)
	u.openMenu(image.Pt(400, 300), "chrome", []menuItem{{Label: "a"}}, nil)
	drawRouted(u, r)
	drawRouted(u, r)
	if u.dp.open || !u.mn.open {
		t.Fatalf("menu over the Display panel: panel open %v, menu open %v", u.dp.open, u.mn.open)
	}
}

// While a menu is open its keys never reach the view under it (a stand-in for the table), nor a host tab's Esc;
// typed text does not reach a focused editor.
func TestMenuKeysDoNotLeak(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	c.u.openMenu(image.Pt(50, 50), "chrome", []menuItem{{Label: "a", Do: func() {}}, {Label: "b", Do: func() {}}}, nil)
	c.draw()
	for _, k := range []key.Name{key.NameDownArrow, key.NameUpArrow, key.NameDownArrow, key.NameTab} {
		c.press(k)
	}
	c.draw()
	if len(c.keys) != 0 || !c.u.mn.open {
		t.Fatalf("keys reached the view under an open menu: %v (menu open %v)", c.keys, c.u.mn.open)
	}
	c.u.closeOverlays()
	c.draw()
	c.press(key.NameDownArrow)
	c.press(key.NameUpArrow)
	c.draw()
	if c.keys[key.NameDownArrow] != 1 || c.keys[key.NameUpArrow] != 1 {
		t.Fatalf("closed: the view saw %v, want one Down and one Up", c.keys)
	}

	u, s := lapUI(t, ServerView{}, lvProcs)
	t.Cleanup(s.proc.stopPoll)
	var r input.Router
	drawRouted(u, &r)
	r.Source().Execute(key.FocusCmd{Tag: &s.proc.filter})
	drawRouted(u, &r)
	s.pinT, s.helpKept = 1234, "kept"
	u.openMenu(image.Pt(400, 300), "chrome", []menuItem{{Label: "a", Do: func() {}}}, nil)
	drawRouted(u, &r)
	for range 3 { // the tab does not take the focus back, frame after frame
		drawRouted(u, &r)
		if !r.Source().Focused(&u.mn.catch) {
			t.Fatal("the menu lost the keyboard focus on the Processes view")
		}
	}
	r.Queue(key.EditEvent{Text: "x"})
	pressKey(&r, key.NameDownArrow, 0)
	drawRouted(u, &r)
	r.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	drawRouted(u, &r)
	drawRouted(u, &r)
	if s.pinT != 1234 || s.helpKept != "kept" {
		t.Errorf("Esc on the menu ran the tab's Esc: pin %v help %q", s.pinT, s.helpKept)
	}
	if u.mn.open || s.proc.filter.Text() != "" {
		t.Fatalf("menu open %v, filter %q; want closed and the typed text not in the filter", u.mn.open, s.proc.filter.Text())
	}
}

// An open menu requests no frames of its own: a still window with a menu up is as idle as one without.
func TestMenuNoIdleWakeup(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	idle := func(what string) {
		t.Helper()
		c.draw() // settle: the frames an open or a key asks for (focus moving to the menu) are not idle
		c.draw()
		for range 3 {
			c.draw()
			if at, ok := c.r.WakeupTime(); ok {
				t.Fatalf("%s: a wakeup at %v", what, at)
			}
		}
	}
	idle("closed")
	invalidated := 0
	c.u.invalidate = func() { invalidated++ }
	c.u.openMenu(image.Pt(50, 50), "chrome", priorityItems(new(int)), nil)
	if invalidated != 1 {
		t.Fatalf("openMenu requested %d redraws, want 1", invalidated)
	}
	idle("open")
	c.press(key.NameDownArrow)
	c.press(key.NameRightArrow)
	idle("submenu open")
}

// A pointer resting on a disabled item of a menu anchored at the window's bottom: the panel's size does not follow
// the highlight, so the rows stay put, the highlight stays, and no frames are asked for.
func TestMenuCaptionStable(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	c.u.openMenu(image.Pt(50, 590), "chrome", []menuItem{
		{Label: "Copy name", Do: func() {}},
		{Label: "End process…", Disabled: "checking…", Do: func() {}},
		{Label: "Search the web", Do: func() {}},
	}, nil)
	c.draw()
	before := c.level(t, 0)
	r := c.u.mn.levels[0].rows[1].r
	at := r.Min.Add(image.Pt(20, r.Dy()/2))
	c.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(at.X), float32(at.Y))})
	c.draw()
	c.draw()
	for f := range 6 {
		c.draw()
		if hi := c.u.mn.levels[0].hi; hi != 1 || c.u.mn.reason != "checking…" {
			t.Fatalf("frame %d: highlight %d reason %q, want End and its reason", f, hi, c.u.mn.reason)
		}
		if _, ok := c.r.WakeupTime(); ok {
			t.Fatalf("frame %d: a wakeup with the pointer at rest", f)
		}
	}
	if after := c.level(t, 0); after != before {
		t.Fatalf("the panel moved from %v to %v when End was highlighted", before, after)
	}
}

// A pointer pick runs Do after the page was laid out, so it asks for a redraw; a Do that opens another menu leaves
// that menu open.
func TestMenuPickRedraws(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	redraws := 0
	c.u.invalidate = func() { redraws++ }
	c.u.openMenu(image.Pt(300, 300), "first", []menuItem{{Label: "More…", Do: func() {
		c.u.openMenu(image.Pt(300, 300), "second", []menuItem{{Label: "a", Do: func() {}}, {Label: "b", Do: func() {}}}, nil)
	}}}, nil)
	c.draw()
	redraws = 0
	c.click(center(c.u.mn.levels[0].rows[0].r))
	c.draw()
	if redraws < 1 || !c.u.mn.open || c.u.mn.header != "second" || len(c.u.mn.levels[0].items) != 2 {
		t.Fatalf("pick: %d redraws, open %v header %q; want a redraw and the second menu open", redraws, c.u.mn.open, c.u.mn.header)
	}
	c.draw()
	redraws = 0
	c.click(center(c.u.mn.levels[0].rows[1].r))
	c.draw()
	if redraws != 1 || c.u.mn.open {
		t.Fatalf("pick on b: %d redraws, open %v; want 1 and closed", redraws, c.u.mn.open)
	}
}

// Closing by Esc, an outside click or a pick gives the focus back to the opener's tag, so Shift+F10 reopens.
func TestMenuFocusBack(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	c.reopen = []menuItem{{Label: "Copy name", Do: func() {}}}
	shiftF10 := func() {
		c.r.Queue(key.Event{Name: key.NameF10, State: key.Press, Modifiers: key.ModShift},
			key.Event{Name: key.NameF10, State: key.Release, Modifiers: key.ModShift})
		c.draw()
		c.draw()
	}
	c.draw()
	c.r.Source().Execute(key.FocusCmd{Tag: &c.under})
	c.draw()
	shiftF10()
	if !c.u.mn.open || c.u.mn.header != "again" {
		t.Fatal("Shift+F10 on the focused button did not open the menu")
	}
	for _, close := range []struct {
		name string
		do   func()
	}{
		{"Esc", func() { c.press(key.NameEscape) }},
		{"outside click", func() { c.click(image.Pt(780, 10)) }},
		{"pick", func() { c.press(key.NameDownArrow); c.press(key.NameReturn) }},
	} {
		close.do()
		c.draw()
		c.draw()
		if c.u.mn.open || !c.r.Source().Focused(&c.under) {
			t.Fatalf("%s: open %v, opener focused %v; want closed and focused", close.name, c.u.mn.open, c.r.Source().Focused(&c.under))
		}
		shiftF10()
		if !c.u.mn.open {
			t.Fatalf("Shift+F10 after closing by %s did not reopen the menu", close.name)
		}
	}
}

// A held Enter runs nothing: neither the Enter that opened the menu, nor the auto-repeat of the Enter that opened
// a submenu (whose first item is highlighted).
func TestMenuHeldEnter(t *testing.T) {
	stubKeys(t, key.NameReturn) // Enter is down at open
	c := newMenuCtl(image.Pt(800, 600))
	low, copied := 0, 0
	items := priorityItems(&low)
	items[1].Do = func() { copied++ }
	c.u.openMenu(image.Pt(50, 50), "chrome", items, nil)
	c.draw()
	c.press(key.NameUpArrow) // Copy name; Enter is still down, so this does not arm Enter
	c.r.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	c.draw()
	if copied != 0 || !c.u.mn.open {
		t.Fatalf("held Enter from the opener: Copy ran %d times, open %v; want 0 and open", copied, c.u.mn.open)
	}
	stubKeys(t)
	c.r.Queue(key.Event{Name: key.NameReturn, State: key.Release})
	c.press(key.NameUpArrow) // Priority
	stubKeys(t, key.NameReturn)
	c.r.Queue(key.Event{Name: key.NameReturn, State: key.Press}) // opens the submenu, Low highlighted
	c.draw()
	for range 3 { // auto-repeat
		c.r.Queue(key.Event{Name: key.NameReturn, State: key.Press})
		c.draw()
	}
	if len(c.u.mn.levels) != 2 || low != 0 {
		t.Fatalf("held Enter on Priority: %d levels, Low ran %d times; want the submenu open, 0", len(c.u.mn.levels), low)
	}
	stubKeys(t)
	c.r.Queue(key.Event{Name: key.NameReturn, State: key.Release})
	c.press(key.NameReturn)
	c.draw()
	if low != 1 || c.u.mn.open {
		t.Fatalf("a fresh Enter on Low: ran %d times, open %v; want 1 and closed", low, c.u.mn.open)
	}

	// Opened with nothing highlighted (Shift+F10) and Enter up: an Enter Press on no item still disarms Enter, so
	// Down while it is held, then its auto-repeat, runs nothing.
	c.u.openMenu(image.Pt(-1, 0), "chrome", items, nil)
	c.draw()
	stubKeys(t, key.NameReturn)
	c.r.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	c.press(key.NameDownArrow)
	c.r.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	c.draw()
	if low != 1 || len(c.u.mn.levels) != 1 {
		t.Fatalf("held Enter from no highlight, then Down: %d levels (Low ran %d times); want the root only", len(c.u.mn.levels), low)
	}
}

// The focus goes back once, on the close of an open menu: a later closeOverlays (a modal opening) on the closed
// menu does not send it to the old opener again.
func TestMenuFocusBackOnce(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	other := new(widget.Clickable)
	c.draw()
	c.u.openMenu(image.Pt(50, 50), "chrome", []menuItem{{Label: "a", Do: func() {}}}, &c.under)
	c.draw()
	c.press(key.NameEscape)
	c.draw()
	c.r.Source().Execute(key.FocusCmd{Tag: other})
	c.u.closeOverlays() // as openModal does, with the menu already closed
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(c.size), Source: c.r.Source()}
	c.frame(gtx)
	other.Layout(gtx, func(gtx layout.Context) layout.Dimensions { return layout.Dimensions{Size: image.Pt(10, 10)} })
	c.r.Frame(&ops)
	if c.r.Source().Focused(&c.under) {
		t.Fatal("closeOverlays on a closed menu sent the focus back to its old opener")
	}
}

// menuTextSize is s laid out in th at size sp, at scale 1.
func menuTextSize(th *material.Theme, size unit.Sp, s string) image.Point {
	return menuTextAt(th, size, s, 1)
}

// menuTextAt is menuTextSize at a scale.
func menuTextAt(th *material.Theme, size unit.Sp, s string, scale float32) image.Point {
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale}, Constraints: layout.Constraints{Max: image.Pt(1e6, 1e6)}}
	return material.Label(th, size, s).Layout(gtx).Size
}

// A menu font other than the body's gets its own shaper, and the menu's labels are shaped by it at the menu size; a
// menu face equal to the body's shares the body's shaper.
func TestMenuUsesMenuTheme(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	c.u.setDisplay(func(st *settings) { st.MenuFont = string(theme.Roboto) })
	if c.u.mth.Shaper == c.u.th.Shaper {
		t.Fatal("menu font Roboto under body Plex Sans: the menu shares the body's shaper")
	}
	const long = "Search the web for this program and its company"
	c.u.openMenu(image.Pt(10, 10), "chrome", []menuItem{{Label: long, Do: func() {}}}, nil)
	c.draw()
	want, body := menuTextSize(c.u.mth, 13, long).X+2*10, menuTextSize(c.u.th, 13, long).X+2*10
	if got := c.level(t, 0).Dx(); got != want || want == body {
		t.Fatalf("menu %d px wide, want %d (Roboto 13 sp + 2×10 dp; Plex would be %d)", got, want, body)
	}
	c.u.setDisplay(func(st *settings) { st.MenuFont, st.MenuWeight = string(theme.PlexSans), "regular" }) // the body's, spelt out
	if c.u.mth.Shaper != c.u.th.Shaper || c.u.mth.Face != c.u.th.Face {
		t.Fatal("menu face equal to the body's: the menu has its own shaper")
	}
}

// A menu row is its text's height plus 3 dp above and below, at every menu size and at 150 %.
func TestMenuRowHeight(t *testing.T) {
	stubKeys(t)
	c := newMenuCtl(image.Pt(800, 600))
	for _, size := range []int{0, 11, 14} {
		c.u.setDisplay(func(st *settings) { st.MenuSize = size }) // as the panel does: it sets the Interface theme's size
		c.u.openMenu(image.Pt(10, 10), "chrome", []menuItem{{Label: "Copy name", Do: func() {}}}, nil)
		c.draw()
		sp := unit.Sp(size)
		if size == 0 {
			sp = 13
		}
		if got, want := c.u.mn.levels[0].rows[0].r.Dy(), menuTextSize(c.u.mth, sp, "Copy name").Y+6; got != want {
			t.Errorf("menu_size %d: row %d px high, want %d", size, got, want)
		}
	}
	c.u.setDisplay(func(st *settings) { st.MenuSize = 0 }) // at 150 %: 3 dp is 5 px (4.5 rounded) above and below
	c.u.openMenu(image.Pt(10, 10), "chrome", []menuItem{{Label: "Copy name", Do: func() {}}}, nil)
	var ops op.Ops
	c.frame(layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1.5, PxPerSp: 1.5}, Constraints: layout.Exact(c.size), Source: c.r.Source()})
	c.r.Frame(&ops)
	if got, want := c.u.mn.levels[0].rows[0].r.Dy(), menuTextAt(c.u.mth, 13, "Copy name", 1.5).Y+2*5; got != want {
		t.Errorf("at 150 %%: row %d px high, want %d", got, want)
	}
}

// The menu's symbols (the submenu › and a picked ✓) exist in every menu font: glyph ID 0 would be a box.
func TestMenuSymbolsRender(t *testing.T) {
	c := newCtl()
	for _, f := range []theme.Family{theme.PlexSans, theme.NotoSans, theme.Roboto, theme.System} {
		c.u.setDisplay(func(st *settings) { st.MenuFont = string(f) })
		if _, face := theme.Shaper(f, theme.Regular); c.u.mth.Face != face {
			t.Fatalf("menu font %s: face %q, want %q", f, c.u.mth.Face, face)
		}
		sh := c.u.mth.Shaper
		sh.LayoutString(text.Parameters{Font: font.Font{Typeface: c.u.mth.Face}, PxPerEm: fixed.I(13), MaxWidth: 1 << 20}, menuArrow+"✓")
		n := 0
		for g, ok := sh.NextGlyph(); ok; g, ok = sh.NextGlyph() {
			if n++; uint32(g.ID) == 0 {
				t.Errorf("menu font %s: glyph %d is missing", f, n-1)
			}
		}
		if n == 0 {
			t.Errorf("menu font %s: no glyphs", f)
		}
	}
}

// Bad menu font settings reset to their defaults with one note each; good ones load.
func TestMenuSettingsBadValues(t *testing.T) {
	if s, n := loadQuiet(t, `{"menu_font":"Comic Sans","menu_weight":"bold","menu_size":15}`); n != 3 || s.MenuFont != "" || s.MenuWeight != "" || s.MenuSize != 0 {
		t.Fatalf("bad values: %d notes, kept %q %q %d", n, s.MenuFont, s.MenuWeight, s.MenuSize)
	}
	if s, n := loadQuiet(t, `{"menu_font":"Roboto","menu_weight":"light","menu_size":11}`); n != 0 || s.MenuFont != "Roboto" || s.MenuWeight != "light" || s.MenuSize != 11 {
		t.Fatalf("good values: %d notes, kept %q %q %d", n, s.MenuFont, s.MenuWeight, s.MenuSize)
	}
}

// menuTheme, the one rule for newUI and setDisplay: the menu shares the body's shaper while their faces are equal
// (System's one weight included), builds its own at start for a saved menu font, and keeps it across a body change.
func TestMenuThemeRule(t *testing.T) {
	newTh := func(s *settings) (*material.Theme, *material.Theme) {
		th := material.NewTheme()
		th.Shaper, th.Face = theme.Shaper(s.face())
		mth := *th
		menuTheme(s, th, &mth, [2]string{}) // as newUI
		return th, &mth
	}
	s := &settings{MenuFont: string(theme.Roboto)} // a saved menu font, at start
	th, mth := newTh(s)
	if _, face := theme.Shaper(theme.Roboto, theme.Regular); mth.Shaper == th.Shaper || mth.Face != face {
		t.Fatalf("saved menu_font Roboto: shares %v, face %q", mth.Shaper == th.Shaper, mth.Face)
	}
	own := mth.Shaper
	s.Font = string(theme.NotoSans) // a body change, as setDisplay: the menu face did not change
	th.Shaper, th.Face = theme.Shaper(s.face())
	menuTheme(s, th, mth, [2]string{string(theme.Roboto), string(theme.Regular)})
	if mth.Shaper != own {
		t.Fatal("a body font change rebuilt the menu's own shaper")
	}
	s = &settings{Font: string(theme.System), Weight: "light", MenuWeight: "regular"} // System has one weight
	if th, mth = newTh(s); mth.Shaper != th.Shaper || mth.Face != th.Face {
		t.Fatal("System light body, System regular menu: a second shaper for the same face")
	}
	s = &settings{Font: string(theme.System), MenuWeight: "light"}
	if th, mth = newTh(s); mth.Shaper != th.Shaper || mth.Face != th.Face {
		t.Fatal("System body, menu weight light: a second shaper for the same face")
	}
}
