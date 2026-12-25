package main

import (
	"image"
	"slices"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/x/component"
	"golang.org/x/image/math/fixed"
)

// The ▾ the dropdown draws exists in the bundled face (or its fallback): glyph ID 0 would be a box.
func TestDropdownArrowRenders(t *testing.T) {
	th := newCtl().u.th
	s := ddLabel("Dark")
	th.Shaper.LayoutString(text.Parameters{Font: font.Font{Typeface: th.Face}, PxPerEm: fixed.I(14), MaxWidth: 1 << 20}, s)
	n := 0
	for g, ok := th.Shaper.NextGlyph(); ok; g, ok = th.Shaper.NextGlyph() {
		n++
		if uint32(g.ID) == 0 { // glyph in the low 32 bits (gioui.org/text/shaper.go:603-631)
			t.Errorf("%q glyph %d is missing", s, n-1)
		}
	}
	if n == 0 {
		t.Fatalf("%q shaped no glyphs", s)
	}
}

func TestDropdownPicks(t *testing.T) {
	stubKeys(t) // no key physically down: the Esc that closed the list is not held
	c := newCtl()
	var d dropdown
	sel, viewEsc, h := 0, 0, 0
	w := func(gtx layout.Context) layout.Dimensions {
		c.u.overlayKeys(gtx) // as ui.layout
		dims, n := c.u.dropdown(gtx, &d, []string{"A", "B", "C"}, sel)
		sel, h = n, dims.Size.Y
		// The view's own Esc, read after its controls are laid out (the contract in comp_dropdown.go).
		for {
			ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
			if !ok {
				break
			}
			if e, ok := ev.(key.Event); ok && e.State == key.Press {
				viewEsc++
			}
		}
		return dims
	}
	open := func() {
		c.click(image.Pt(5, 5))
		c.draw(w)
		if !d.open {
			t.Fatal("a click did not open the dropdown")
		}
	}
	c.draw(w)
	open()
	c.press(key.NameDownArrow)
	c.draw(w)
	c.press(key.NameReturn)
	c.draw(w)
	if sel != 1 || d.open {
		t.Fatalf("Down, Enter: selection %d open %v, want 1 and closed", sel, d.open)
	}

	open()
	c.press(key.NameDownArrow)
	c.press(key.NameEscape)
	c.draw(w)
	if sel != 1 || d.open || viewEsc != 0 {
		t.Fatalf("Esc: selection %d open %v view saw %d Esc, want 1, closed, 0", sel, d.open, viewEsc)
	}
	c.press(key.NameEscape) // closed: Esc is the view's again
	c.draw(w)
	if viewEsc != 1 {
		t.Fatalf("Esc on a closed dropdown reached the view %d times, want 1", viewEsc)
	}

	open()
	stubKeys(t, key.NameEscape) // a held Esc closes the list, then auto-repeats
	c.r.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	c.draw(w)
	c.r.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	c.draw(w)
	if d.open || viewEsc != 1 {
		t.Fatalf("held Esc: open %v, view saw %d Esc, want closed and still 1", d.open, viewEsc)
	}
	c.r.Queue(key.Event{Name: key.NameEscape, State: key.Release})
	stubKeys(t)
	c.draw(w)

	open()
	c.click(image.Pt(5, h+4)) // the first item
	c.draw(w)
	c.draw(w)
	if sel != 0 || d.open {
		t.Fatalf("item click: selection %d open %v, want 0 and closed", sel, d.open)
	}

	open()
	c.click(image.Pt(290, 390)) // outside the list
	c.draw(w)
	if sel != 0 || d.open {
		t.Fatalf("outside click: selection %d open %v, want 0 and closed", sel, d.open)
	}

	open()
	c.r.Source().Execute(key.FocusCmd{}) // focus leaves (Tab, or another control took it)
	c.draw(w)
	if d.open {
		t.Fatal("the dropdown stayed open without focus")
	}
}

// Near the bottom of a short window the list opens upward, so it stays on screen.
func TestDropdownOpensUpward(t *testing.T) {
	c := newCtl()
	var d dropdown
	sel := 0
	w := func(gtx layout.Context) layout.Dimensions {
		defer op.Offset(image.Pt(0, 360)).Push(gtx.Ops).Pop()
		d.room = 40 // the field's top is 40 px above the window's bottom edge
		dims, n := c.u.dropdown(gtx, &d, []string{"A", "B", "C"}, sel)
		sel = n
		return dims
	}
	c.draw(w)
	c.click(image.Pt(5, 365))
	c.draw(w)
	if !d.open {
		t.Fatal("a click did not open the dropdown")
	}
	c.click(image.Pt(5, 355)) // just above the field: the last item when the list opens upward
	c.draw(w)
	c.draw(w)
	if sel != 2 || d.open {
		t.Fatalf("click above the field: selection %d open %v, want 2 and closed", sel, d.open)
	}
}

// stubKeys makes keyDown report the named keys as physically down.
func stubKeys(t *testing.T, down ...key.Name) {
	saved := keyDown
	t.Cleanup(func() { keyDown = saved })
	keyDown = func(n key.Name) bool { return slices.Contains(down, n) }
}

// modalCtl is a modal over a button that must stay unclickable while the modal is up, and over a view that
// reads Esc first thing, as pointerEvents does; viewEsc counts the Esc presses that reached it.
func modalCtl(m *modal) (c *ctl, w layout.Widget, under *bool, viewEsc *int) {
	c = newCtl()
	var b widget.Clickable
	under, viewEsc = new(bool), new(int)
	w = func(gtx layout.Context) layout.Dimensions {
		c.u.overlayKeys(gtx) // as ui.layout
		for {
			ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
			if !ok {
				break
			}
			if e, ok := ev.(key.Event); ok && e.State == key.Press {
				*viewEsc++
			}
		}
		d, k := c.u.button(gtx, &b, "under", false)
		*under = *under || k
		c.u.modalLayer(gtx, m)
		return d
	}
	return c, w, under, viewEsc
}

func TestModalEnterGuard(t *testing.T) {
	stubKeys(t, key.NameReturn) // Enter is down at open: the field's commit opened the modal
	var m modal
	c, w, _, _ := modalCtl(&m)
	c.u.openModal(&m, "End process?", "It will stop at once.", []string{"End", "Cancel"}, 1)
	t0 := time.Now()
	c.drawAt(t0, w)
	if !c.r.Source().Focused(&m.btns[1]) {
		t.Fatal("focus did not open on cancel")
	}
	// A held Enter (from the field that opened the modal): Windows repeats Press with no Release.
	for ms := 0; ms <= 600; ms += 100 {
		c.r.Queue(key.Event{Name: key.NameReturn, State: key.Press})
		c.drawAt(t0.Add(time.Duration(ms)*time.Millisecond), w)
		if _, done := c.u.modalResult(&m); done {
			t.Fatalf("an auto-repeated Enter at %d ms answered the modal", ms)
		}
	}
	c.r.Queue(key.Event{Name: key.NameReturn, State: key.Release})
	c.drawAt(t0.Add(700*time.Millisecond), w)
	if _, done := c.u.modalResult(&m); done {
		t.Fatal("the held Enter's Release answered the modal")
	}
	c.r.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	c.drawAt(t0.Add(800*time.Millisecond), w)
	if btn, done := c.u.modalResult(&m); !done || btn != 1 {
		t.Fatalf("a fresh Enter: (%d, %v), want (1, true)", btn, done)
	}
	if _, done := c.u.modalResult(&m); done {
		t.Fatal("the result was reported twice")
	}

	c.u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
	c.draw(w)
	c.press(key.NameEscape)
	c.draw(w)
	if btn, done := c.u.modalResult(&m); !done || btn != 1 {
		t.Fatalf("Esc: (%d, %v), want (1, true)", btn, done)
	}
}

// Answers other than cancel, and a modal opened with Enter up (by mouse) answering the first Enter. Every frame
// after the first runs 400 ms or more after open (a simulated, monotonic clock), so the 300 ms guard is past and
// the key-state rule alone decides.
func TestModalAnswers(t *testing.T) {
	stubKeys(t, key.NameReturn)
	var m modal
	c, w, _, _ := modalCtl(&m)
	now := time.Now()
	open := func() { // the first frame, then the clock jumps past the guard
		c.u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
		c.drawAt(now, w)
		now = now.Add(400 * time.Millisecond)
	}
	tick := func() { now = now.Add(time.Millisecond); c.drawAt(now, w) }
	open()
	c.r.Queue(key.Event{Name: key.NameReturn, State: key.Press}) // held
	c.press(key.NameTab)                                         // another key while Enter is still down: not armed
	tick()
	if _, done := c.u.modalResult(&m); done || !c.r.Source().Focused(&m.btns[0]) {
		t.Fatalf("held Enter then Tab: done %v, End focused %v; want open, End focused", done, c.r.Source().Focused(&m.btns[0]))
	}
	for range 3 { // auto-repeat resuming on the still-held Enter
		c.r.Queue(key.Event{Name: key.NameReturn, State: key.Press})
		tick()
		if _, done := c.u.modalResult(&m); done {
			t.Fatal("a held Enter answered the modal after Tab")
		}
	}
	stubKeys(t) // Enter up; the Release went elsewhere
	c.press(key.NameTab)
	c.press(key.NameTab) // back on End, and this Press arms Enter
	tick()
	c.r.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	tick()
	if btn, done := c.u.modalResult(&m); !done || btn != 0 {
		t.Fatalf("Enter on End: (%d, %v), want (0, true)", btn, done)
	}

	open()
	c.press(key.NameTab)
	c.press(key.NameSpace)
	tick()
	if btn, done := c.u.modalResult(&m); !done || btn != 0 {
		t.Fatalf("Space on End: (%d, %v), want (0, true)", btn, done)
	}

	stubKeys(t) // opened by mouse: Enter is up
	open()
	c.r.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	tick()
	if btn, done := c.u.modalResult(&m); !done || btn != 1 {
		t.Fatalf("first Enter after a mouse open: (%d, %v), want (1, true)", btn, done)
	}
}

// After an overlay closes on Esc, the held Esc's repeats are swallowed until its Release.
func TestHeldEscSwallowed(t *testing.T) {
	stubKeys(t, key.NameEscape)
	var m modal
	c, w, _, viewEsc := modalCtl(&m)
	c.u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
	c.draw(w)
	c.r.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	c.draw(w)
	if btn, done := c.u.modalResult(&m); !done || btn != 1 || *viewEsc != 0 {
		t.Fatalf("Esc: (%d, %v), view saw %d; want (1, true), 0", btn, done, *viewEsc)
	}
	for range 3 {
		c.r.Queue(key.Event{Name: key.NameEscape, State: key.Press}) // auto-repeat
		c.draw(w)
	}
	if *viewEsc != 0 {
		t.Fatalf("the held Esc's repeats reached the view %d times", *viewEsc)
	}
	c.r.Queue(key.Event{Name: key.NameEscape, State: key.Release})
	c.draw(w)
	c.r.Queue(key.Event{Name: key.NameEscape, State: key.Press}) // a fresh Esc, still reported down
	c.draw(w)
	if *viewEsc != 1 {
		t.Fatalf("a fresh Esc after the Release reached the view %d times, want 1", *viewEsc)
	}
}

// A modal over a host tab: Esc cancels it and does not run the tab's Esc (pin, selection, help, zoom).
func TestModalOverHostTab(t *testing.T) {
	stubKeys(t)
	u, s := lapUI(t, ServerView{}, lvProcs)
	t.Cleanup(s.proc.stopPoll)
	var r input.Router
	drawRouted(u, &r)
	s.pinT, s.helpKept = 1234, "kept"
	var m modal
	u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
	drawRouted(u, &r)
	r.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	drawRouted(u, &r)
	if s.pinT != 1234 || s.helpKept != "kept" { // checked first: it fails on its own if the tab's Esc ran
		t.Errorf("Esc under the modal ran the tab's Esc: pin %v help %q", s.pinT, s.helpKept)
	}
	if btn, done := u.modalResult(&m); !done || btn != 1 {
		t.Fatalf("Esc: (%d, %v), want (1, true)", btn, done)
	}
}

func TestModalTraps(t *testing.T) {
	var m modal
	c, w, under, _ := modalCtl(&m)
	c.draw(w)
	c.u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
	c.draw(w)
	c.click(image.Pt(5, 5)) // on the button under the scrim
	c.draw(w)
	c.draw(w)
	if *under {
		t.Fatal("a click went through the scrim")
	}
	c.press(key.NameTab)
	c.draw(w)
	if !c.r.Source().Focused(&m.btns[0]) {
		t.Fatal("Tab from Cancel did not cycle to End")
	}
	c.r.Queue(key.Event{Name: key.NameTab, State: key.Press, Modifiers: key.ModShift})
	c.draw(w)
	if !c.r.Source().Focused(&m.btns[1]) {
		t.Fatal("Shift+Tab from End did not cycle to Cancel")
	}
	c.press(key.NameSpace)                   // Space answers with the focused button
	c.drawAt(time.Now().Add(time.Second), w) // past the 300 ms guard
	if btn, done := c.u.modalResult(&m); !done || btn != 1 || m.open {
		t.Fatalf("Space on Cancel: (%d, %v) open %v, want (1, true) closed", btn, done, m.open)
	}
}

func TestToastWakeups(t *testing.T) {
	saved := reducedMotion
	t.Cleanup(func() { reducedMotion = saved })
	_ = saved() // the real system read runs (a wrong proc name would panic here, not at the first toast)
	for _, reduced := range []bool{false, true} {
		reducedMotion = func() bool { return reduced }
		c := newCtl()
		w := func(gtx layout.Context) layout.Dimensions { c.u.toastLayer(gtx); return layout.Dimensions{} }
		t0 := time.Now()
		at := func(d time.Duration) (time.Time, bool) { c.drawAt(t0.Add(d), w); return c.r.WakeupTime() }
		if _, ok := at(0); ok {
			t.Fatalf("reduced %v: a wakeup with no toast", reduced)
		}
		c.u.toast("Copied: details, 412 characters")
		for _, d := range []time.Duration{0, 2900 * time.Millisecond} {
			if got, ok := at(d); !ok || !got.Equal(t0.Add(3*time.Second)) {
				t.Fatalf("reduced %v at %v: wakeup (%v, %v), want the 3 s mark", reduced, d, got.Sub(t0), ok)
			}
		}
		end := 3300 * time.Millisecond
		if reduced {
			end = 3 * time.Second
		} else {
			for _, d := range []time.Duration{3 * time.Second, 3299 * time.Millisecond} {
				if _, ok := at(d); !ok {
					t.Fatalf("no frame requested during the fade at %v", d)
				}
			}
		}
		for _, d := range []time.Duration{end, end + time.Second} {
			if _, ok := at(d); ok {
				t.Fatalf("reduced %v: a wakeup at %v, after the toast is gone", reduced, d)
			}
		}
		if c.u.tst.text != "" {
			t.Fatalf("reduced %v: the toast is still up after %v", reduced, end)
		}
	}
}

func TestTipDelay(t *testing.T) {
	c := newCtl()
	var ta component.TipArea
	w := func(gtx layout.Context) layout.Dimensions {
		return c.u.tip(gtx, &ta, "raw: 0x1042", func(gtx layout.Context) layout.Dimensions {
			return layout.Dimensions{Size: image.Pt(100, 20)}
		})
	}
	t0 := time.Now()
	c.drawAt(t0, w)
	c.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(10, 10)})
	c.drawAt(t0, w)
	c.drawAt(t0.Add(599*time.Millisecond), w)
	if ta.Visible() {
		t.Fatal("the tip showed before 600 ms of hover")
	}
	c.drawAt(t0.Add(600*time.Millisecond), w)
	if !ta.Visible() {
		t.Fatal("no tip after 600 ms of hover")
	}
}

// Enter and Space count only from 300 ms after the modal's first frame; a key queued before that frame too.
func TestModalGuard300ms(t *testing.T) {
	stubKeys(t, key.NameReturn) // Enter is down at open
	var m modal
	c, w, _, _ := modalCtl(&m)
	c.u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
	t0 := time.Now()
	c.drawAt(t0, w)
	enter := func(ms int) {
		c.r.Queue(key.Event{Name: key.NameReturn, State: key.Release}, key.Event{Name: key.NameReturn, State: key.Press})
		c.drawAt(t0.Add(time.Duration(ms)*time.Millisecond), w)
	}
	enter(100)
	if _, done := c.u.modalResult(&m); done {
		t.Fatal("a fresh Enter at 100 ms answered the modal")
	}
	enter(350)
	if btn, done := c.u.modalResult(&m); !done || btn != 1 {
		t.Fatalf("a fresh Enter at 350 ms: (%d, %v), want (1, true)", btn, done)
	}

	stubKeys(t)
	c.u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
	c.press(key.NameSpace) // queued before the first frame
	c.drawAt(t0, w)
	if _, done := c.u.modalResult(&m); done {
		t.Fatal("a Space queued before the first frame answered the modal")
	}
	c.press(key.NameTab) // focus on End
	c.press(key.NameSpace)
	c.drawAt(t0.Add(100*time.Millisecond), w)
	if _, done := c.u.modalResult(&m); done {
		t.Fatal("Space at 100 ms answered the modal")
	}
	c.press(key.NameSpace)
	c.drawAt(t0.Add(350*time.Millisecond), w)
	if btn, done := c.u.modalResult(&m); !done || btn != 0 {
		t.Fatalf("Space at 350 ms: (%d, %v), want the focused End (0, true)", btn, done)
	}
}

// sweepClick clicks up the columns xs from y = h-1, press and release in separate frames from t0+400 ms on, until
// the modal answers; it returns the point and the answer.
func sweepClick(t *testing.T, c *ctl, frame func(time.Time), m *modal, xs []int, h int, t0 time.Time) (image.Point, int) {
	t.Helper()
	at := t0.Add(400 * time.Millisecond)
	for _, x := range xs {
		for y := h - 1; y >= 0; y -= 3 {
			p := f32.Pt(float32(x), float32(y))
			c.r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p})
			frame(at)
			c.r.Queue(pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: p})
			frame(at)
			at = at.Add(time.Millisecond)
			if btn, done := c.u.modalResult(m); done {
				return image.Pt(x, y), btn
			}
		}
	}
	t.Fatal("no click inside the window answered the modal")
	return image.Point{}, 0
}

// A click answers only if its press came 300 ms or more after open: the second click of the double-click that
// opened the modal does nothing.
func TestModalDoubleClickIgnored(t *testing.T) {
	stubKeys(t)
	var m modal
	c, w, _, _ := modalCtl(&m)
	frame := func(at time.Time) { c.drawAt(at, w) }
	c.u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
	t0 := time.Now()
	frame(t0)
	pt, _ := sweepClick(t, c, frame, &m, []int{260}, 400, t0)

	c.u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
	t0 = t0.Add(time.Hour)
	frame(t0)
	p := f32.Pt(float32(pt.X), float32(pt.Y))
	click := func(press, release int) {
		c.r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p})
		frame(t0.Add(time.Duration(press) * time.Millisecond))
		c.r.Queue(pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: p})
		frame(t0.Add(time.Duration(release) * time.Millisecond))
	}
	click(50, 120)
	if _, done := c.u.modalResult(&m); done {
		t.Fatal("a click pressed at 50 ms answered the modal")
	}
	click(250, 350)
	if _, done := c.u.modalResult(&m); done {
		t.Fatal("a click pressed at 250 ms and released at 350 ms answered the modal")
	}
	click(400, 450)
	if _, done := c.u.modalResult(&m); !done {
		t.Fatal("a click pressed at 400 ms did not answer the modal")
	}
}

// Opening a modal closes an open dropdown, whose deferred list would otherwise draw over the modal.
func TestModalClosesDropdown(t *testing.T) {
	stubKeys(t)
	c := newCtl()
	var d dropdown
	var m modal
	w := func(gtx layout.Context) layout.Dimensions {
		c.u.overlayKeys(gtx)
		dims, _ := c.u.dropdown(gtx, &d, []string{"A", "B"}, 0)
		c.u.modalLayer(gtx, &m)
		return dims
	}
	c.draw(w)
	c.click(image.Pt(5, 5))
	c.draw(w)
	if !d.open {
		t.Fatal("a click did not open the dropdown")
	}
	c.u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
	c.draw(w)
	if d.open {
		t.Fatal("the dropdown stayed open under the modal")
	}
}

// A body taller than a 768 px window at 1.5x scrolls: the buttons stay inside the window, and a click answers.
func TestModalRichBodyScrolls(t *testing.T) {
	stubKeys(t)
	c := newCtl()
	var m modal
	win := image.Pt(1366, 768)
	frame := func(at time.Time) {
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: at, Metric: unit.Metric{PxPerDp: 1.5, PxPerSp: 1.5},
			Constraints: layout.Exact(win), Source: c.r.Source()}
		c.u.overlayKeys(gtx)
		c.u.modalLayer(gtx, &m)
		c.r.Frame(&ops)
	}
	tall := func(gtx layout.Context) layout.Dimensions {
		return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 2000)}
	}
	c.u.openModalW(&m, "End process tree?", tall, []string{"Force end now", "Cancel"}, 1, -1)
	t0 := time.Now()
	frame(t0)
	mid := f32.Pt(float32(win.X/2), float32(win.Y/2)) // on the body
	c.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: mid},
		pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: mid, Scroll: f32.Pt(0, 200)})
	frame(t0)
	frame(t0)
	if m.list.Position.Offset <= 0 {
		t.Fatalf("the wheel did not scroll the body: offset %d", m.list.Position.Offset)
	}
	// The buttons sit at the panel's right edge: x 940 is on Cancel when the 630 px panel is centred.
	if _, btn := sweepClick(t, c, frame, &m, []int{940}, win.Y, t0); btn != 1 {
		t.Fatalf("the click answered %d, want Cancel (1)", btn)
	}
}

// A modal opened mid-frame, after an open dropdown was laid out, asks for a redraw; the next frame has no list.
func TestModalOpenedMidFrameRedraws(t *testing.T) {
	stubKeys(t)
	c := newCtl()
	var d dropdown
	var m modal
	wakes, openNow := 0, false
	c.u.invalidate = func() { wakes++ }
	w := func(gtx layout.Context) layout.Dimensions {
		c.u.overlayKeys(gtx)
		dims, _ := c.u.dropdown(gtx, &d, []string{"A", "B"}, 0)
		if openNow { // as a view's click handler would, after the dropdown drew its deferred list
			openNow = false
			c.u.openModal(&m, "End process?", "", []string{"End", "Cancel"}, 1)
		}
		c.u.modalLayer(gtx, &m)
		return dims
	}
	c.draw(w)
	c.click(image.Pt(5, 5))
	c.draw(w)
	if !d.open {
		t.Fatal("a click did not open the dropdown")
	}
	openNow = true
	c.draw(w)
	if wakes == 0 {
		t.Fatal("opening the modal asked for no redraw")
	}
	c.draw(w) // the next frame
	if d.open {
		t.Fatal("the dropdown was open on the frame after the modal opened")
	}
}

// Focus opens on Cancel even when another button is the primary (default-styled) one; a nil body is no body.
func TestModalPrimaryNotFocused(t *testing.T) {
	stubKeys(t)
	var m modal
	c, w, _, _ := modalCtl(&m)
	c.u.openModalW(&m, "Stop service?", nil, []string{"Stop service", "Cancel"}, 1, 0)
	c.draw(w)
	if !c.r.Source().Focused(&m.btns[1]) || c.r.Source().Focused(&m.btns[0]) {
		t.Fatal("focus did not open on Cancel with the primary at 0")
	}
	c.press(key.NameEscape)
	c.draw(w)
	if btn, done := c.u.modalResult(&m); !done || btn != 1 {
		t.Fatalf("Esc: (%d, %v), want (1, true)", btn, done)
	}
}

// A modal opened over another open one cancels it, so no modal is left open and undrawn.
func TestModalReplacedCancels(t *testing.T) {
	stubKeys(t)
	c := newCtl()
	var a, b modal
	c.u.openModal(&a, "Search the web", "", []string{"Cancel", "Search"}, 0)
	c.u.openModal(&b, "End process?", "", []string{"End", "Cancel"}, 1)
	if btn, done := c.u.modalResult(&a); a.open || !done || btn != 0 || c.u.mdl != &b || !b.open {
		t.Fatalf("first open %v, answered %v with %d; current is the second %v, open %v", a.open, done, btn, c.u.mdl == &b, b.open)
	}
	c.u.openModal(&b, "End process?", "", []string{"End", "Cancel"}, 1) // reopening the same modal answers nothing
	if _, done := c.u.modalResult(&b); done || !b.open {
		t.Fatalf("reopened: answered %v, open %v", done, b.open)
	}
}

// A tall body reads by keyboard too: PageDown scrolls it a page, stops at its end, PageUp goes back to the top; the
// buttons still answer.
func TestModalPageKeysScroll(t *testing.T) {
	stubKeys(t)
	c := newCtl()
	var m modal
	win := image.Pt(1366, 768)
	t0 := time.Now()
	frame := func(at time.Time) {
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: at, Metric: unit.Metric{PxPerDp: 1.5, PxPerSp: 1.5},
			Constraints: layout.Exact(win), Source: c.r.Source()}
		c.u.overlayKeys(gtx)
		c.u.modalLayer(gtx, &m)
		c.r.Frame(&ops)
	}
	tall := func(gtx layout.Context) layout.Dimensions {
		return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 3000)}
	}
	c.u.openModalW(&m, "End process tree?", tall, []string{"Force end now", "Cancel"}, 1, -1)
	frame(t0)
	page := func(k key.Name, n int) int {
		for range n {
			c.press(k)
			frame(t0)
		}
		frame(t0)
		return m.list.Position.Offset
	}
	one := page(key.NamePageDown, 1)
	if one <= 0 || one > 3000 {
		t.Fatalf("PageDown: offset %d", one)
	}
	end := page(key.NamePageDown, 20)
	if end <= one || m.list.Position.OffsetLast != 0 || page(key.NamePageDown, 1) != end {
		t.Fatalf("PageDown to the end: offset %d then %d, last %d", one, end, m.list.Position.OffsetLast)
	}
	if top := page(key.NamePageUp, 20); top != 0 || !m.open {
		t.Fatalf("PageUp to the top: offset %d, open %v", top, m.open)
	}
	if _, btn := sweepClick(t, c, frame, &m, []int{940}, win.Y, t0); btn != 1 {
		t.Fatalf("the click answered %d, want Cancel (1)", btn)
	}
}
