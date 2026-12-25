package main

import (
	"image"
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

// modal is a confirmation dialog over a scrim. While open it takes every key (overlayKeys) and the clicks under
// the scrim.
type modal struct {
	open, done           bool
	title                string
	body                 layout.Widget
	list                 widget.List // the body scrolls when the window is too short for it
	view                 int         // the body's shown height last frame: PageUp and PageDown scroll by it
	labels               []string
	btns                 []widget.Clickable
	cancel, primary, res int
	// openedAt is the first modal frame's gtx.Now. Enter, Space and a click whose press came sooner than
	// modalGuard after it do nothing: the second click of the double-click (or a key) that opened the modal
	// must not answer it.
	openedAt time.Time
	// enterOK: an Enter Press counts. Windows auto-repeat sends Presses with no Release
	// (gioui.org/app/os_windows.go:291-302) and key.Event has no time, so a held Enter (from the field that
	// opened the modal) must not confirm. It is set when Enter was up at open, on an Enter Release, or on
	// another key's Press if Enter is physically up at that moment (keyDown, one query per such key event).
	enterOK bool
}

const modalGuard = 300 * time.Millisecond

// openModal is openModalW with a text body and no primary button.
func (u *ui) openModal(m *modal, title, body string, buttons []string, cancel int) {
	u.openModalW(m, title, func(gtx layout.Context) layout.Dimensions {
		l := material.Body2(u.mth, body)
		l.Color = u.tok.Text2
		return l.Layout(gtx)
	}, buttons, cancel, -1)
}

// openModalW shows the dialog with focus on buttons[cancel]; Esc also means cancel. buttons[primary] is drawn as
// the default (styling only: focus stays on cancel); -1 draws none. A nil body is no body. Open dropdowns close
// first, and another open modal is cancelled (only u.mdl is drawn).
func (u *ui) openModalW(m *modal, title string, body layout.Widget, buttons []string, cancel, primary int) {
	u.closeOverlays()
	if o := u.mdl; o != nil && o != m && o.open {
		o.finish(o.cancel)
	}
	if body == nil {
		body = func(layout.Context) layout.Dimensions { return layout.Dimensions{} }
	}
	*m = modal{open: true, title: title, body: body, list: widget.List{List: layout.List{Axis: layout.Vertical}},
		labels: buttons, btns: make([]widget.Clickable, len(buttons)), cancel: cancel, primary: primary,
		enterOK: !keyDown(key.NameReturn)}
	u.mdl = m
	if u.invalidate != nil { // opened mid-frame, a dropdown laid out earlier still drew its list this frame
		u.invalidate()
	}
}

// age is how long the modal has been up; its first frame starts the clock.
func (m *modal) age(gtx layout.Context) time.Duration {
	if m.openedAt.IsZero() {
		m.openedAt = gtx.Now
	}
	return gtx.Now.Sub(m.openedAt)
}

// pressedLate reports whether button i's last completed press came modalGuard or more after open.
func (m *modal) pressedLate(i int) bool {
	h := m.btns[i].History()
	for j := len(h) - 1; j >= 0; j-- {
		if !h[j].End.IsZero() && !h[j].Cancelled {
			return h[j].Start.Sub(m.openedAt) >= modalGuard
		}
	}
	return false
}

// modalResult reports the button that answered the dialog, once.
func (u *ui) modalResult(m *modal) (btn int, done bool) {
	if !m.done {
		return 0, false
	}
	m.done = false
	return m.res, true
}

func (m *modal) finish(i int) { m.open, m.done, m.res = false, true, i }

// focused is the focused button, or cancel when none is.
func (m *modal) focused(gtx layout.Context) int {
	for i := range m.btns {
		if gtx.Focused(&m.btns[i]) {
			return i
		}
	}
	return m.cancel
}

const anyMod = key.ModCtrl | key.ModCommand | key.ModShift | key.ModAlt | key.ModSuper

// overlayKeys runs first in ui.layout, so key isolation does not depend on call order (Gio gives a key event
// to the first gtx.Event whose filter matches). While a modal is open it takes every key, then an open menu does; after an overlay
// closed on Esc it swallows that Esc's auto-repeat until the key is up.
func (u *ui) overlayKeys(gtx layout.Context) {
	if u.escHeld && !keyDown(key.NameEscape) {
		u.escHeld = false
	}
	for m := u.mdl; m != nil && m.open; {
		// age stamps openedAt on the first frame, keys or not
		ripe := m.age(gtx) >= modalGuard
		ev, ok := gtx.Event(key.Filter{Optional: anyMod}, key.Filter{Name: key.NameTab, Optional: anyMod}) // Tab must be named
		if !ok {
			break
		}
		e, ok := ev.(key.Event)
		if !ok {
			continue
		}
		if e.State != key.Press {
			m.enterOK = m.enterOK || e.Name == key.NameReturn
			continue
		}
		switch e.Name {
		case key.NameReturn:
			if m.enterOK && ripe {
				m.finish(m.focused(gtx))
			}
		case key.NameSpace:
			if ripe {
				m.finish(m.focused(gtx))
			}
		case key.NameEscape:
			m.finish(m.cancel)
			u.escHeld = true
		case key.NamePageDown: // the body is one list item: scroll by pixels, never past its end
			m.list.Position.Offset += min(m.view, max(-m.list.Position.OffsetLast, 0))
		case key.NamePageUp:
			m.list.Position.Offset = max(m.list.Position.Offset-m.view, 0)
		case key.NameTab: // focus cycles within the dialog
			step := 1
			if e.Modifiers.Contain(key.ModShift) {
				step = len(m.btns) - 1
			}
			gtx.Execute(key.FocusCmd{Tag: &m.btns[(m.focused(gtx)+step)%len(m.btns)]})
		}
		if !m.enterOK && e.Name != key.NameReturn {
			m.enterOK = !keyDown(key.NameReturn)
		}
	}
	if u.mdl == nil || !u.mdl.open { // then an open menu takes every key
		u.menuKeys(gtx)
	}
	for u.escHeld {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape, Optional: anyMod})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Release {
			u.escHeld = false
		}
	}
}

// modalLayer draws an open modal over the whole of gtx's area; call it last, at window level. Its keys are
// overlayKeys', read at the top of the frame.
func (u *ui) modalLayer(gtx layout.Context, m *modal) {
	if !m.open {
		return
	}
	for {
		if _, ok := gtx.Event(pointer.Filter{Target: m, Kinds: pointer.Press | pointer.Release}); !ok {
			break
		}
	}
	if !m.open {
		return
	}
	m.age(gtx)
	win := gtx.Constraints.Max
	scrim := u.tok.Bg
	scrim.A = 160
	paint.FillShape(gtx.Ops, scrim, clip.Rect{Max: win}.Op())
	area := clip.Rect{Max: win}.Push(gtx.Ops)
	event.Op(gtx.Ops, m) // the scrim takes the clicks meant for the view underneath
	area.Pop()

	gtx.Constraints = layout.Exact(image.Pt(min(win.X-gtx.Dp(32), gtx.Dp(420)), 0))
	gtx.Constraints.Max.Y = max(win.Y-gtx.Dp(32), 0)
	call, dims := u.glassPanel(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.UniformInset(16).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			title := material.Subtitle1(u.mth, m.title)
			title.Color = u.tok.Text1
			btns := make([]layout.FlexChild, 0, 2*len(m.btns))
			for i := range m.btns {
				btns = append(btns, layout.Rigid(layout.Spacer{Width: 8}.Layout), layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					d, clicked := u.button(gtx, &m.btns[i], m.labels[i], i == m.primary)
					if clicked && m.pressedLate(i) { // Layout ran: History holds this click's press
						m.finish(i)
					}
					return d
				}))
			}
			// Rigid children are laid out first, so the body (the one Flexed) gets what the title and buttons leave.
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(title.Layout),
				layout.Rigid(layout.Spacer{Height: 8}.Layout),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					gtx.Constraints.Min.Y = 0 // a short body keeps its own height
					d := material.List(u.th, &m.list).Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
						return m.body(gtx)
					})
					m.view = d.Size.Y
					return d
				}),
				layout.Rigid(layout.Spacer{Height: 16}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X // buttons sit at the right
					return layout.Flex{Spacing: layout.SpaceStart}.Layout(gtx, btns...)
				}))
		})
	})
	defer op.Offset(image.Pt((win.X-dims.Size.X)/2, (win.Y-dims.Size.Y)/2)).Push(gtx.Ops).Pop()
	call.Add(gtx.Ops)
	if m.open && !gtx.Focused(&m.btns[m.focused(gtx)]) {
		gtx.Execute(key.FocusCmd{Tag: &m.btns[m.cancel]}) // on open, and whenever focus got out
	}
}
