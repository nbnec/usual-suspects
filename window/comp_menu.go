package main

import (
	"image"
	"image/color"
	"slices"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget/material"
)

// menuItem is one entry of a context menu. A non-empty Disabled disables it and is the reason shown while it is
// highlighted; an item with Sub opens that submenu instead of running Do. Preview, if set, is called once the item
// has been highlighted for menuPreviewDelay, and the start of its text shows beside the item.
type menuItem struct {
	Label, Disabled string
	Sub             []menuItem
	Do              func()
	Preview         func() string
}

const (
	menuPreviewDelay = 600 * time.Millisecond
	menuPreviewRunes = 300
)

// menuArrow marks an item that opens a submenu.
const menuArrow = "›"

// menu is the one context menu, drawn at window level by menuLayer (after the page, under a modal). While open it
// has the keyboard focus and takes every key (overlayKeys), and a catcher takes every click outside it.
type menu struct {
	open    bool
	fresh   bool // opened this frame: a secondary press seen by the tracker re-anchors it (see menuLayer)
	header  string
	at      image.Point  // the root's anchor, window coordinates
	levels  []*menuLevel // the root, then each open submenu
	reason  string       // the disabled reason drawn in the last frame, if any (tests)
	back    event.Tag    // focused again when the menu closes; nil for none
	refocus event.Tag    // set by close: menuLayer gives the focus back to it
	// enterOK: an Enter Press counts. A held Enter auto-repeats Presses with no Release, so after one Enter acts
	// the next counts only after a Release (or another key's Press with Enter up), as the modal's enterOK.
	enterOK bool
	// The innermost level's highlight, since when, and its Preview's text once built ("" before).
	hiKey   [2]int
	hiAt    time.Time
	preview string
	// Tags: track sees every press in window coordinates (pass-through); catch is the outside-click catcher and
	// the focus holder.
	track, catch int
}

// menuLevel is one panel: the root or a submenu.
type menuLevel struct {
	items []menuItem
	hi    int             // the highlighted item, -1 for none
	from  int             // the parent item this submenu belongs to
	rows  []menuRow       // one per item; their addresses are the rows' pointer tags
	r     image.Rectangle // the panel in window coordinates, last frame
	panel int             // the panel's pointer tag: a press on the header or padding is not outside
}

type menuRow struct {
	r       image.Rectangle // window coordinates, last frame
	pressed bool            // a press started on this row; its release activates it
}

func newMenuLevel(items []menuItem, from, hi int) *menuLevel {
	return &menuLevel{items: items, hi: hi, from: from, rows: make([]menuRow, len(items))}
}

// secondaryPress reports a secondary-button (right) press on tag's area, in tag's coordinates. gesture.Click, and
// so widget.Clickable, drops non-primary presses. It drains every Press on tag, so give it a tag of its own whose
// area encloses the Clickable, never the Clickable itself.
func secondaryPress(gtx layout.Context, tag event.Tag) (image.Point, bool) {
	var at image.Point
	got := false
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: tag, Kinds: pointer.Press})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok && e.Kind == pointer.Press && e.Buttons.Contain(pointer.ButtonSecondary) {
			at, got = image.Pt(int(e.Position.X), int(e.Position.Y)), true
		}
	}
	return at, got
}

// menuOpener makes tag a Tab stop whose right press, or Shift+F10 while it has the focus, calls open (at.X < 0 from the
// keyboard).
func menuOpener(gtx layout.Context, tag event.Tag, open func(at image.Point)) {
	if at, ok := secondaryPress(gtx, tag); ok {
		open(at)
	}
	for {
		ev, ok := gtx.Event(key.FocusFilter{Target: tag}, key.Filter{Focus: tag, Name: key.NameF10, Required: key.ModShift})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press && e.Name == key.NameF10 {
			open(image.Point{X: -1})
		}
	}
}

// openMenu opens the menu with its top-left at at, in window coordinates. When a secondary press arrives in the
// frame it is opened (secondaryPress gives the caller's coordinates), menuLayer anchors it at that press instead.
// at.X < 0 is a keyboard open: the menu is centred, its top a third down the window. back (nil allowed) gets the
// keyboard focus when the menu closes, whichever way.
// It replaces any open menu and closes the dropdown and the Display panel; under an open modal, or with no items, it
// does nothing.
func (u *ui) openMenu(at image.Point, header string, items []menuItem, back event.Tag) {
	if (u.mdl != nil && u.mdl.open) || len(items) == 0 {
		return
	}
	u.closeOverlays()
	u.dp.open, u.dp.layers.had = false, false // closeDisplay without gtx: the menu takes the focus
	m := &u.mn
	m.open, m.fresh, m.header, m.at, m.reason = true, true, header, at, ""
	m.back, m.refocus, m.enterOK = back, nil, !keyDown(key.NameReturn)
	m.levels = []*menuLevel{newMenuLevel(items, -1, -1)}
	m.hiKey, m.preview = [2]int{0, -1}, ""
	if u.invalidate != nil { // opened mid-frame, a dropdown laid out earlier still drew its list this frame
		u.invalidate()
	}
}

// close closes an open menu and gives the focus back once; on a closed menu it does nothing.
func (m *menu) close() {
	if m.open {
		m.open, m.levels, m.refocus = false, nil, m.back
	}
}

// activate picks item i of level l: a submenu opens (hi is its highlight), a disabled item does nothing, any other
// closes the menu and then runs, so its Do may open a modal or another menu.
func (m *menu) activate(l, i, hi int) {
	it := m.levels[l].items[i]
	switch {
	case it.Disabled != "":
	case len(it.Sub) > 0:
		m.levels = append(m.levels[:l+1], newMenuLevel(it.Sub, i, hi))
	default:
		m.close()
		if it.Do != nil {
			it.Do()
		}
	}
}

// menuKeys is overlayKeys' part for an open menu: it takes every key. Up/Down move in the innermost level, Right
// or Enter opens a submenu, Left or Esc closes the innermost level; Esc on the root closes the menu.
func (u *ui) menuKeys(gtx layout.Context) {
	m := &u.mn
	for m.open {
		ev, ok := gtx.Event(key.Filter{Optional: anyMod}, key.Filter{Name: key.NameTab, Optional: anyMod})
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
		if e.Name != key.NameReturn && !m.enterOK {
			m.enterOK = !keyDown(key.NameReturn)
		}
		l := len(m.levels) - 1
		lv := m.levels[l]
		n := len(lv.items)
		switch e.Name {
		case key.NameDownArrow:
			lv.hi = (lv.hi + 1) % n
		case key.NameUpArrow:
			lv.hi = (max(lv.hi, 0) + n - 1) % n
		case key.NameRightArrow:
			if lv.hi >= 0 && len(lv.items[lv.hi].Sub) > 0 {
				m.activate(l, lv.hi, 0)
			}
		case key.NameReturn:
			ok := lv.hi >= 0 && m.enterOK
			m.enterOK = false // acted or not, its auto-repeat must not run an item (a submenu's first, or one Down reached)
			if ok {
				m.activate(l, lv.hi, 0)
			}
		case key.NameLeftArrow:
			if l > 0 {
				m.levels = m.levels[:l]
			}
		case key.NameEscape:
			if l > 0 {
				m.levels = m.levels[:l]
			} else {
				m.close()
				u.escHeld = true
			}
		}
	}
}

// menuLayer draws the open menu over the whole of gtx's area; call it at window level, after the page and before
// the modal. It always lays a pass-through tracker over the window, so a menu opened from a secondary press is
// placed at that press in window coordinates, whatever transform the caller's area had.
func (u *ui) menuLayer(gtx layout.Context) {
	m := &u.mn
	win := gtx.Constraints.Max
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &m.track, Kinds: pointer.Press})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok && m.fresh && e.Buttons.Contain(pointer.ButtonSecondary) {
			m.at = image.Pt(int(e.Position.X), int(e.Position.Y))
		}
	}
	m.fresh = false
	pass := pointer.PassOp{}.Push(gtx.Ops)
	area := clip.Rect{Max: win}.Push(gtx.Ops)
	event.Op(gtx.Ops, &m.track)
	area.Pop()
	pass.Pop()

	for m.open {
		ev, ok := gtx.Event(key.FocusFilter{Target: &m.catch}, pointer.Filter{Target: &m.catch, Kinds: pointer.Press})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok && e.Kind == pointer.Press {
			m.close() // a press outside the menu; it goes no further
		}
	}
	for l := 0; m.open && l < len(m.levels); l++ {
		u.menuPointer(gtx, l)
	}
	m.reason = ""
	if !m.open {
		if m.refocus != nil {
			gtx.Execute(key.FocusCmd{Tag: m.refocus})
			m.refocus = nil
		}
		return
	}
	area = clip.Rect{Max: win}.Push(gtx.Ops)
	event.Op(gtx.Ops, &m.catch)
	area.Pop()
	if !gtx.Focused(&m.catch) {
		gtx.Execute(key.FocusCmd{Tag: &m.catch}) // typed text must not reach the editor focused before
	}
	for l := range m.levels {
		u.menuPanel(gtx, l, win)
	}
	u.menuPreview(gtx, win)
}

// menuPreview draws the innermost highlighted item's Preview beside it, once it has been highlighted for
// menuPreviewDelay: the text is built then, once, and cut at menuPreviewRunes. Until then it asks for one frame at
// the delay's end, and none for an item without a Preview.
func (u *ui) menuPreview(gtx layout.Context, win image.Point) {
	m := &u.mn
	l := len(m.levels) - 1
	lv := m.levels[l]
	if k := [2]int{l, lv.hi}; k != m.hiKey {
		m.hiKey, m.hiAt, m.preview = k, gtx.Now, ""
	}
	if lv.hi < 0 || lv.items[lv.hi].Preview == nil {
		return
	}
	if due := m.hiAt.Add(menuPreviewDelay); gtx.Now.Before(due) {
		gtx.Execute(op.InvalidateCmd{At: due})
		return
	}
	if m.preview == "" {
		m.preview = lv.items[lv.hi].Preview()
		if r := []rune(m.preview); len(r) > menuPreviewRunes {
			m.preview = string(r[:menuPreviewRunes]) + "…"
		}
	}
	gtx.Constraints = layout.Constraints{Max: image.Pt(min(gtx.Dp(360), win.X), win.Y)}
	call, dims := u.glassPanel(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.UniformInset(8).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			lb := material.Label(u.mth, u.isp(bodySp), m.preview)
			lb.Color = u.tok.Text1
			return lb.Layout(gtx)
		})
	})
	row := lv.rows[lv.hi].r
	at := image.Pt(lv.r.Max.X, row.Min.Y)
	if at.X+dims.Size.X > win.X {
		at.X = lv.r.Min.X - dims.Size.X
	}
	at.X = max(min(at.X, win.X-dims.Size.X), 0)
	at.Y = max(min(at.Y, win.Y-dims.Size.Y), 0)
	defer op.Offset(at).Push(gtx.Ops).Pop()
	call.Add(gtx.Ops)
}

// menuPointer handles level l's pointer events: entering an item highlights it and opens or closes submenus; a
// press and release on the same item activates it.
func (u *ui) menuPointer(gtx layout.Context, l int) {
	m := &u.mn
	lv := m.levels[l]
	for {
		if _, ok := gtx.Event(pointer.Filter{Target: &lv.panel, Kinds: pointer.Press}); !ok {
			break
		}
	}
	for i := range lv.rows {
		for m.open && l < len(m.levels) && m.levels[l] == lv { // a Do that reopened the menu made lv stale
			ev, ok := gtx.Event(pointer.Filter{Target: &lv.rows[i], Kinds: pointer.Enter | pointer.Press | pointer.Release | pointer.Cancel})
			if !ok {
				break
			}
			e, ok := ev.(pointer.Event)
			if !ok {
				continue
			}
			switch e.Kind {
			case pointer.Enter: // not Move: a resting pointer must not undo keyboard moves
				lv.hi = i
				m.levels = m.levels[:l+1]
				if it := lv.items[i]; len(it.Sub) > 0 && it.Disabled == "" {
					m.activate(l, i, -1)
				}
			case pointer.Press:
				lv.rows[i].pressed = e.Buttons.Contain(pointer.ButtonPrimary)
			case pointer.Release:
				at := image.Pt(int(e.Position.X), int(e.Position.Y)) // the press's handlers get the release wherever it is
				if lv.rows[i].pressed && at.In(image.Rectangle{Max: lv.rows[i].r.Size()}) {
					lv.rows[i].pressed = false
					m.activate(l, i, -1)
					if u.invalidate != nil { // Do ran after the page was laid out: show what it changed
						u.invalidate()
					}
				}
				lv.rows[i].pressed = false
			case pointer.Cancel:
				lv.rows[i].pressed = false
			}
		}
	}
}

// menuPanel lays out and draws level l: on the root, the header line; then the items; then the highlighted
// item's disabled reason. The root sits at the anchor, a submenu beside its parent item; each flips left or up
// when it would leave the window, and is then clamped inside it.
func (u *ui) menuPanel(gtx layout.Context, l int, win image.Point) {
	m := &u.mn
	lv := m.levels[l]
	gtx.Constraints = layout.Constraints{Max: win}
	pad := gtx.Dp(10)
	sp := u.isp(bodySp)
	txt := func(gtx layout.Context, s string, col color.NRGBA) layout.Dimensions { // one line in the menu theme
		lb := material.Label(u.mth, sp, s)
		lb.Color, lb.MaxLines = col, 1
		return lb.Layout(gtx)
	}
	// The width: the widest label, header or disabled reason (so a reason never widens the panel when highlighted),
	// measured into a discarded recording.
	rec := op.Record(gtx.Ops)
	arrowW := txt(gtx, menuArrow, u.tok.Text2).Size.X + pad
	w := 0
	for _, it := range lv.items {
		extra := 0
		if len(it.Sub) > 0 {
			extra = arrowW
		}
		w = max(w, txt(gtx, it.Label, u.tok.Text1).Size.X+extra)
		if it.Disabled != "" {
			w = max(w, material.Label(u.mth, u.isp(bodySp-1), it.Disabled).Layout(gtx).Size.X)
		}
	}
	if l == 0 {
		w = max(w, txt(gtx, m.header, u.tok.Text2).Size.X)
	}
	rec.Stop()
	w = min(max(w+2*pad, gtx.Dp(160)), win.X)

	gtx.Constraints = layout.Exact(image.Pt(w, 0))
	gtx.Constraints.Max.Y = win.Y
	rowsAt := make([]image.Rectangle, len(lv.items)) // panel coordinates
	call, dims := u.glassPanel(gtx, func(gtx layout.Context) layout.Dimensions {
		y := 0
		place := func(w layout.Widget) layout.Dimensions {
			st := op.Offset(image.Pt(0, y)).Push(gtx.Ops)
			d := w(gtx)
			st.Pop()
			y += d.Size.Y
			return d
		}
		inset := layout.Inset{Left: 10, Right: 10, Top: 3, Bottom: 3}
		if l == 0 {
			place(func(gtx layout.Context) layout.Dimensions {
				return inset.Layout(gtx, func(gtx layout.Context) layout.Dimensions { return txt(gtx, m.header, u.tok.Text2) })
			})
			paint.FillShape(gtx.Ops, u.tok.Border, clip.Rect(image.Rect(0, y, w, y+max(gtx.Dp(1), 1))).Op())
			y += max(gtx.Dp(1), 1)
		}
		for i, it := range lv.items {
			top := y
			d := place(func(gtx layout.Context) layout.Dimensions {
				col := u.tok.Text1
				if it.Disabled != "" {
					col = u.tok.Text2
				}
				rm := op.Record(gtx.Ops)
				d := inset.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions { return txt(gtx, it.Label, col) }),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							if len(it.Sub) == 0 {
								return layout.Dimensions{}
							}
							return txt(gtx, menuArrow, col)
						}))
				})
				text := rm.Stop()
				if i == lv.hi {
					fill := u.tok.Violet
					if it.Disabled != "" {
						fill = u.tok.Border // Text2 on Violet is too faint
					}
					paint.FillShape(gtx.Ops, fill, clip.Rect{Max: d.Size}.Op())
				}
				text.Add(gtx.Ops)
				a := clip.Rect{Max: d.Size}.Push(gtx.Ops)
				event.Op(gtx.Ops, &lv.rows[i])
				a.Pop()
				return d
			})
			rowsAt[i] = image.Rect(0, top, d.Size.X, top+d.Size.Y)
		}
		// The reason line is there whenever an item can be disabled, so the panel's size never follows the
		// highlight (a panel that grew under a resting pointer would move its rows and re-highlight every frame).
		if slices.ContainsFunc(lv.items, func(it menuItem) bool { return it.Disabled != "" }) {
			reason := " "
			if lv.hi >= 0 && lv.items[lv.hi].Disabled != "" {
				reason, m.reason = lv.items[lv.hi].Disabled, lv.items[lv.hi].Disabled
			}
			place(func(gtx layout.Context) layout.Dimensions {
				return inset.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					lb := material.Label(u.mth, u.isp(bodySp-1), reason)
					lb.Color, lb.MaxLines = u.tok.Text2, 1
					return lb.Layout(gtx)
				})
			})
		}
		return layout.Dimensions{Size: image.Pt(w, y)}
	})
	size := dims.Size
	var at image.Point
	if l == 0 && m.at.X < 0 {
		// shortcut: keyboard-opened menus are not placed next to their target, upgrade when callers can record window origins
		at = image.Pt((win.X-size.X)/2, win.Y/3)
	} else if l == 0 {
		at = m.at
		if at.X+size.X > win.X {
			at.X -= size.X
		}
		if at.Y+size.Y > win.Y {
			at.Y -= size.Y
		}
	} else {
		parent := m.levels[l-1]
		at = image.Pt(parent.r.Max.X, parent.rows[lv.from].r.Min.Y)
		if at.X+size.X > win.X {
			at.X = parent.r.Min.X - size.X
		}
	}
	at.X = max(min(at.X, win.X-size.X), 0)
	at.Y = max(min(at.Y, win.Y-size.Y), 0)
	lv.r = image.Rectangle{Min: at, Max: at.Add(size)}
	for i := range rowsAt {
		lv.rows[i].r = rowsAt[i].Add(at)
	}
	defer op.Offset(at).Push(gtx.Ops).Pop()
	a := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, &lv.panel)
	call.Add(gtx.Ops)
	a.Pop()
}
