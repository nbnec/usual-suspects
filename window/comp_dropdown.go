package main

import (
	"image"
	"math"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// dropdown is a field that opens a glass list below it, or above it when room says the list does not fit. Open,
// it holds the keyboard: Up/Down move, Enter or Space picks, Esc closes with no change. A click outside or focus
// leaving closes it. Closed, a wheel notch over the field picks the next item (down) or the previous (up), clamped at
// the ends, as a click pick would; inside a list that scrolled within wheelPass the wheel scrolls the list instead.
type dropdown struct {
	btn      widget.Clickable
	items    []widget.Clickable
	open     bool
	hi       int         // the highlighted item while open
	listSize image.Point // the open list's laid-out size (tests read it)
	size     image.Point // the closed field's laid-out size (tests read it)
	room     int         // set by the caller each frame: px from the field's top to the window's bottom; 0 opens downward
	laid     bool        // laid out this frame; dropUnlaid reads and clears it
	disabled bool        // ignores clicks, keys and the wheel, takes no focus and draws dimmed, as a disabled segmented
	picked   bool        // an item was picked this frame, the shown one too (a Range pick leaves a zoom)
	byWheel  bool        // this frame's pick came from the wheel
	acc      float32     // the wheel's travel toward the next notch; its address is the wheel's event tag
	wheelAt  time.Time   // the last wheel event over the field: the travel is dropped after wheelPass without one
	took     bool        // the field's last registered scroll filter took the wheel: the events now read were routed so
}

const (
	// wheelNotch is one wheel notch in Gio's scroll units: Gio's Windows backend passes WM_MOUSEWHEEL's delta as it is,
	// 120 (WHEEL_DELTA) a notch, so a trackpad's fractional deltas add up to one step per 120.
	wheelNotch = 120
	// wheelPass: a wheel event over a closed dropdown in a list that took a wheel event this recently (scrolled, or
	// at its end) scrolls the list, so a gesture that started on the list never changes a dropdown passing under the
	// pointer.
	wheelPass = 400 * time.Millisecond
)

// wheel applies this frame's wheel notches over d's closed field to sel, among n items, and registers the field's
// scroll filter for the next events: all of the travel while d takes the wheel, none (it passes on) otherwise.
func (u *ui) wheel(gtx layout.Context, d *dropdown, sel, n int) int {
	take := !d.disabled && !d.open && gtx.Now.Sub(u.listScrolled) >= wheelPass
	rng := pointer.ScrollRange{}
	if take {
		rng = pointer.ScrollRange{Min: math.MinInt32, Max: math.MaxInt32}
	}
	took := d.took // the filter these events were routed by: a switch-over frame keeps the wheel it took
	d.took = take
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &d.acc, Kinds: pointer.Scroll | pointer.Leave, ScrollY: rng})
		if !ok {
			break
		}
		e, ok := ev.(pointer.Event)
		if ok && e.Kind == pointer.Leave {
			d.acc = 0
		}
		if !ok || e.Kind != pointer.Scroll || e.Scroll.Y == 0 || !took || d.disabled || d.open {
			continue
		}
		if e.Scroll.Y*d.acc < 0 || gtx.Now.Sub(d.wheelAt) >= wheelPass { // turned back, or idle: start the notch afresh
			d.acc = 0
		}
		d.acc, d.wheelAt = d.acc+e.Scroll.Y, gtx.Now // down is positive
		for ; d.acc >= wheelNotch; d.acc -= wheelNotch {
			if sel < n-1 {
				sel, d.picked, d.byWheel = sel+1, true, true
			}
		}
		for ; d.acc <= -wheelNotch; d.acc += wheelNotch {
			if sel > 0 {
				sel, d.picked, d.byWheel = sel-1, true, true
			}
		}
	}
	return sel
}

// ddLabel is the field's text: the selection and the ▾ indicator.
func ddLabel(s string) string { return s + "  ▾" }

// dropdown returns the new selection.
//
// Esc layering is call order: Gio gives a key event to the first gtx.Event in the frame whose filter matches,
// so a view's own Esc filter must be read after its dropdowns are laid out. The host tab reads it before
// (pointerEvents, at the top of the tab's layout); a view that hosts a dropdown must move or gate that read.
func (u *ui) dropdown(gtx layout.Context, d *dropdown, items []string, sel int) (layout.Dimensions, int) {
	d.laid, d.picked, d.byWheel = true, false, false
	if len(d.items) != len(items) {
		d.items = make([]widget.Clickable, len(items))
	}
	if d.disabled {
		d.open = false
		gtx = gtx.Disabled()
	}
	if d.open && !gtx.Focused(&d.btn) {
		d.open = false
	}
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: d, Kinds: pointer.Press})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok && e.Kind == pointer.Press {
			d.open = false // a press outside the list
		}
	}
	for i := range d.items {
		if d.items[i].Clicked(gtx) {
			sel, d.open, d.picked = i, false, true
		}
	}
	sel = u.wheel(gtx, d, sel, len(items))
	sel = u.ddKeys(gtx, d, sel, len(items)) // before the field's Clickable, which would take Enter and Space
	if d.btn.Clicked(gtx) {                 // only when closed: open, Enter and Space go to keys and the catcher takes clicks
		d.open, d.hi, u.dd = true, sel, d
		gtx.Execute(key.FocusCmd{Tag: &d.btn})
		u.ddKeys(gtx, d, sel, len(items)) // registers the open filters this frame, or the next key would be dropped
	}
	dims := d.btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		dims := u.ctlFrame(gtx, u.tok.Surface2, gtx.Focused(&d.btn), func(gtx layout.Context) layout.Dimensions {
			col := u.tok.Text1
			if d.disabled {
				col = u.tok.Text3
			}
			return u.ctlText(gtx, ddLabel(items[sel]), col)
		})
		defer clip.Rect{Max: dims.Size}.Push(gtx.Ops).Pop()
		defer pointer.PassOp{}.Push(gtx.Ops).Pop() // clicks and hovers go on to the field and what holds it
		event.Op(gtx.Ops, &d.acc)
		return dims
	})
	d.size = dims.Size
	if d.open {
		m := op.Record(gtx.Ops)
		// The outside-click catcher: anything not on the list closes it, and that click goes no further.
		area := clip.Rect(image.Rect(-1<<20, -1<<20, 1<<20, 1<<20)).Push(gtx.Ops)
		event.Op(gtx.Ops, d)
		area.Pop()
		gtx.Constraints.Min = image.Pt(dims.Size.X, 0)
		call, list := u.glassPanel(gtx, func(gtx layout.Context) layout.Dimensions {
			rows := make([]layout.FlexChild, len(items))
			for i := range items {
				rows[i] = layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return d.items[i].Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						rm := op.Record(gtx.Ops)
						row := layout.Inset{Left: 12, Right: 12, Top: 6, Bottom: 6}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							if colSink != nil {
								colSink(items[i], u.tok.Text1)
							}
							lb := material.Label(u.mth, u.isp(bodySp), items[i]) // the open list is a menu: the Interface setting styles it
							lb.Color, lb.MaxLines = u.tok.Text1, 1
							return lb.Layout(gtx)
						})
						text := rm.Stop()
						if i == d.hi {
							paint.FillShape(gtx.Ops, u.tok.Violet, clip.Rect{Max: row.Size}.Op())
						}
						text.Add(gtx.Ops)
						return row
					})
				})
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
		})
		d.listSize = list.Size
		y := dims.Size.Y
		if d.room > 0 && dims.Size.Y+list.Size.Y > d.room { // no room below: open upward
			y = -list.Size.Y
		}
		op.Offset(image.Pt(0, y)).Add(gtx.Ops)
		call.Add(gtx.Ops)
		op.Defer(gtx.Ops, m.Stop())
	}
	return dims, sel
}

// closeOverlays closes the open dropdown, whose op.Defer list would draw over a modal opened after it, and the menu.
// The Display panel stays: a modal may sit over it (openMenu closes it itself).
func (u *ui) closeOverlays() {
	u.mn.close()
	if u.dd != nil {
		u.dd.open, u.dd = false, nil
	}
}

// dropUnlaid, at the end of a frame, closes the open dropdown the frame did not lay out (its view changed), so it stops
// taking Esc and the overlay logic.
func (u *ui) dropUnlaid() {
	if d := u.dd; d != nil {
		if d.open && !d.laid {
			d.open, u.dd = false, nil
		}
		d.laid = false
	}
}

// ddKeys handles the open dropdown's keys and returns the selection.
func (u *ui) ddKeys(gtx layout.Context, d *dropdown, sel, n int) int {
	for d.open {
		ev, ok := gtx.Event(
			key.Filter{Focus: &d.btn, Name: key.NameUpArrow}, key.Filter{Focus: &d.btn, Name: key.NameDownArrow},
			key.Filter{Focus: &d.btn, Name: key.NameReturn}, key.Filter{Focus: &d.btn, Name: key.NameSpace},
			key.Filter{Focus: &d.btn, Name: key.NameEscape})
		if !ok {
			break
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press {
			continue
		}
		switch e.Name {
		case key.NameUpArrow:
			d.hi = max(d.hi-1, 0)
		case key.NameDownArrow:
			d.hi = min(d.hi+1, n-1)
		case key.NameEscape:
			d.open, u.escHeld = false, true
		default:
			sel, d.open, d.picked = d.hi, false, true
		}
	}
	return sel
}
