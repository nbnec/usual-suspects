// The Display panel ◐: a live glass panel over the right of a host tab that edits the display settings.
// Every pick saves and redraws the charts behind it at once; there is no Apply.
package main

import (
	"image"
	"image/color"
	"math"
	"slices"
	"strconv"
	"strings"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"usualsuspects/ui/theme"
)

const displayPanelDp = 300

// displayPanel is the panel's state. Open, it takes every pointer and scroll event over its rectangle, holds the
// keyboard focus, and keeps Tab and Esc to itself.
type displayPanel struct {
	open                        bool
	focus                       bool // take the keyboard focus on the next layout
	top                         int  // the panel's top in the host tab's body (under the top bar)
	btn, close, all             widget.Clickable
	list                        layout.List
	layers                      numberField
	cross, smooth               widget.Bool
	stacks, units, clock, lines segmented
	size, motion                dropdown // the text size; Reduce motion
	menuFont, menuSize, glass   dropdown // menuFont, font: face and weight in one
	names, font                 dropdown
	glassTip, smoothTip         tipArea
	tags                        []event.Tag       // the focusable controls of the last layout, top to bottom
	spans                       []image.Rectangle // each tag's row in the rows' coordinates
	reasonW                     int               // the layers field's refusal reason as laid out (tests)
	drawn                       []string          // the texts of the last layout (tests)
	monitors                    []string          // the attached monitors' names, read once when the panel opens
}

// The font dropdowns hold face and weight in one entry; the first, "As text", is the Interface row's alone. The key is the
// family, then "|light" for the light weight.
var (
	fontNames = [...]string{"As text", "IBM Plex Sans", "IBM Plex Sans Light", "Noto Sans", "Noto Sans Light", "Roboto", "Roboto Light", "System font"}
	fontKeys  = [...]string{"", "plex", "plex|light", "noto", "noto|light", "roboto", "roboto|light", "system"}
	dpFonts   = [...]theme.Family{theme.PlexSans, theme.NotoSans, theme.Roboto, theme.System}
)

// faceKey is the fontKeys entry for a family and weight.
func faceKey(f theme.Family, w theme.Weight) string {
	i := slices.Index(dpFonts[:], f)
	if i < 0 {
		i = 0
	}
	k := fontKeys[1+2*i]
	if f == theme.System {
		return k
	}
	if w == theme.Light {
		k += "|light"
	}
	return k
}

// setFace stores a fontKeys entry as the text's font and weight, or the menu's. "System font" keeps the stored weight
// (it has no effect there); the menu's "As text" clears both.
func (st *settings) setFace(key string, menu bool) {
	f, w := &st.Font, &st.Weight
	if menu {
		f, w = &st.MenuFont, &st.MenuWeight
	}
	if key == "" {
		*f, *w = "", ""
		return
	}
	fam, light := strings.CutSuffix(key, "|light")
	*f = string(dpFonts[slices.Index(fontKeys[1:], fam)/2])
	if *f == string(theme.System) {
		return
	}
	*w = map[bool]string{false: "regular", true: "light"}[light]
}

// openDisplay opens the panel with its controls seeded from the settings; they are not re-seeded while it is open.
func (u *ui) openDisplay() {
	p := &u.dp
	p.open, p.focus = true, true
	p.layers.min, p.layers.max, p.layers.whole = 1, 8, true
	p.layers.set(float64(u.layers()))
	p.cross.Value = u.crosshair()
	p.smooth.Value = u.settings.SmoothScroll
	p.monitors = p.monitors[:0]
	for _, m := range listMonitors() {
		p.monitors = append(p.monitors, m.label())
	}
}

// closeDisplay closes the panel; an unsaved edit in the layers field is dropped, whichever way it closes.
func (u *ui) closeDisplay(gtx layout.Context) {
	u.dp.open, u.dp.layers.had = false, false
	gtx.Execute(key.FocusCmd{}) // the keyboard leaves with the panel
}

// displayBtnRow lays the top bar's row out with the ◐ button at its right end. The button is measured first and the row is
// clipped to what is left, so on a narrow window the row loses its end, never the button.
func (u *ui) displayBtnRow(gtx layout.Context, ch []layout.FlexChild) layout.Dimensions {
	if u.dp.btn.Clicked(gtx) { // before its Layout, which would drain the click; the panel lays out later this frame
		if u.dp.open {
			u.closeDisplay(gtx)
		} else {
			u.openDisplay()
		}
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			u.barW = gtx.Constraints.Max.X
			m := op.Record(gtx.Ops)
			d := layout.Flex{Alignment: layout.Middle}.Layout(gtx, ch...)
			row := m.Stop()
			defer clip.Rect{Max: image.Pt(gtx.Constraints.Max.X, d.Size.Y)}.Push(gtx.Ops).Pop()
			row.Add(gtx.Ops)
			return d
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return u.dp.btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				fill := u.tok.Surface2
				if u.dp.open {
					fill = u.tok.Violet
				}
				return u.ctlFrame(gtx, fill, gtx.Focused(&u.dp.btn), func(gtx layout.Context) layout.Dimensions {
					return u.ctlText(gtx, "◐ Display", u.tok.Text1)
				})
			})
		}))
}

// displayPanel draws the open panel at the right of the host tab, below the top bar. ui.layout lays it out before the
// tab, so a pick reaches the charts in the same frame, and adds it after them, on top. Reading Esc here, first in
// the frame and draining every press, keeps it from the tab's own Esc (remotetab.go also skips it while open).
func (u *ui) displayPanel(gtx layout.Context) layout.Dimensions {
	p := &u.dp
	if !p.open {
		return layout.Dimensions{}
	}
	inset := gtx.Dp(4)
	size := image.Pt(gtx.Dp(displayPanelDp), gtx.Constraints.Max.Y-p.top-inset)
	defer op.Offset(image.Pt(gtx.Constraints.Max.X-size.X-inset, p.top)).Push(gtx.Ops).Pop()
	all := pointer.ScrollRange{Min: math.MinInt32, Max: math.MaxInt32}
	for { // the catcher: nothing beneath the panel sees its pointer events; the FocusFilter makes it focusable
		ev, ok := gtx.Event(key.FocusFilter{Target: p}, pointer.Filter{Target: p, ScrollX: all, ScrollY: all,
			Kinds: pointer.Press | pointer.Release | pointer.Move | pointer.Drag | pointer.Enter | pointer.Leave | pointer.Scroll | pointer.Cancel})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok && e.Kind == pointer.Scroll { // the wheel the rows and the list left: on the list
			u.listScrolled = gtx.Now
		}
	}
	if p.focus {
		gtx.Execute(key.FocusCmd{Tag: p})
		p.focus = false
	}
	// Opaque under the glass: the side panel's text must not show through.
	paint.FillShape(gtx.Ops, u.tok.Surface3, clip.UniformRRect(image.Rectangle{Max: size}, gtx.Dp(6)).Op(gtx.Ops))
	u.glass(gtx, image.Rectangle{Max: size})
	area := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, p)
	gtx.Constraints = layout.Exact(size)
	layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions { // the rows scroll; the button below stays
			tabFocus(gtx, p.tags, p.spans, &p.list.Position.Offset, gtx.Constraints.Max.Y) // Tab cycles through the panel's controls only
			p.tags, p.spans, p.drawn = p.tags[:0], p.spans[:0], p.drawn[:0]
			p.list.Axis = layout.Vertical
			at := p.list.Position
			return p.list.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
				if pos := p.list.Position; pos.First != at.First || pos.Offset != at.Offset { // the list scrolls before its rows
					u.listScrolled = gtx.Now
				}
				return layout.UniformInset(12).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return u.displayRows(gtx, size.Y-gtx.Dp(12)+p.list.Position.Offset)
				})
			})
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions { // laid out first (a Rigid): it takes no Tab stop here
			return layout.Inset{Top: 8, Left: 12, Right: 12, Bottom: 12}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				dims, _ := u.button(gtx, &p.all, "All settings →", false) // ui.layout reads the click, next frame
				return dims
			})
		}))
	p.tags, p.spans = append(p.tags, &p.all), append(p.spans, image.Rectangle{}) // last in the Tab order; no span: not in the list
	area.Pop()
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			break
		}
		// escHeld already set: an open dropdown took this Esc (or its auto-repeat), which must not also close the panel.
		if e, ok := ev.(key.Event); ok && e.State == key.Press && !u.escHeld {
			u.closeDisplay(gtx)
			u.escHeld = true
		}
	}
	return layout.Dimensions{Size: size}
}

// pairRow lays a and b, each at its natural width (at most w), on one line when they fit in w with gap between them,
// centred on each other: b at the right edge when spread, else right after the gap. Otherwise b goes under a, 4 dp
// down, so it is never squeezed. a is laid out first (Tab order). line reports the one-line layout.
func pairRow(gtx layout.Context, w, gap int, spread bool, a, b layout.Widget) (d layout.Dimensions, line bool) {
	return pairIf(gtx, w, gap, spread, a, b, nil)
}

// pairIf is pairRow that also puts b under a when may, asked after both are laid out, says no.
func pairIf(gtx layout.Context, w, gap int, spread bool, a, b layout.Widget, may func() bool) (layout.Dimensions, bool) {
	gtx.Constraints = layout.Constraints{Max: image.Pt(w, gtx.Constraints.Max.Y)}
	place := func(c op.CallOp, x, y int) {
		defer op.Offset(image.Pt(x, y)).Push(gtx.Ops).Pop()
		c.Add(gtx.Ops)
	}
	m := op.Record(gtx.Ops)
	ad := a(gtx)
	ac := m.Stop()
	m = op.Record(gtx.Ops)
	bd := b(gtx)
	bc := m.Stop()
	if (may == nil || may()) && ad.Size.X+gap+bd.Size.X <= w {
		h, x := max(ad.Size.Y, bd.Size.Y), ad.Size.X+gap
		if spread {
			x = w - bd.Size.X
		}
		place(ac, 0, (h-ad.Size.Y)/2)
		place(bc, x, (h-bd.Size.Y)/2)
		return layout.Dimensions{Size: image.Pt(max(x+bd.Size.X, ad.Size.X), h)}, true
	}
	place(ac, 0, 0)
	place(bc, 0, ad.Size.Y+gtx.Dp(4))
	return layout.Dimensions{Size: image.Pt(max(ad.Size.X, bd.Size.X), ad.Size.Y+gtx.Dp(4)+bd.Size.Y)}, false
}

// tabFocus moves focus on Tab and Shift+Tab through tags, wrapping (from outside them: the first, or the last going
// back), and scrolls the focused tag's span into a list of height viewH, since a focus command does not scroll a list.
// The list's 12 dp inset is the margin; an empty span (a tag outside the list) scrolls nothing.
func tabFocus(gtx layout.Context, tags []event.Tag, spans []image.Rectangle, off *int, viewH int) {
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameTab, Optional: key.ModShift})
		if !ok {
			return
		}
		e, ok := ev.(key.Event)
		n := len(tags)
		if !ok || e.State != key.Press || n == 0 {
			continue
		}
		step, i := 1, slices.IndexFunc(tags, gtx.Focused)
		if e.Modifiers.Contain(key.ModShift) {
			step = n - 1
		}
		if i < 0 {
			i = 0
			if step == 1 {
				i = n - 1
			}
		}
		i = (i + step) % n
		gtx.Execute(key.FocusCmd{Tag: tags[i]})
		if sp := spans[i]; !sp.Empty() {
			*off = max(min(*off, sp.Min.Y), sp.Max.Y+2*gtx.Dp(12)-viewH, 0)
		}
	}
}

// displayRows lays the panel's rows out top to bottom; bottom is the panel's bottom edge in the rows' coordinates,
// which gives each dropdown its room.
func (u *ui) displayRows(gtx layout.Context, bottom int) layout.Dimensions {
	p, st := &u.dp, u.settings
	w, y := gtx.Constraints.Max.X, 0
	add := func(gap unit.Dp, row layout.Widget) {
		y += gtx.Dp(gap)
		defer op.Offset(image.Pt(0, y)).Push(gtx.Ops).Pop()
		c := gtx
		c.Constraints = layout.Constraints{Min: image.Pt(w, 0), Max: image.Pt(w, gtx.Constraints.Max.Y)}
		top, n := y, len(p.tags)
		y += row(c).Size.Y
		for range p.tags[n:] {
			p.spans = append(p.spans, image.Rect(0, top, w, y))
		}
	}
	text := func(s string, col color.NRGBA) layout.Widget {
		p.drawn = append(p.drawn, s)
		return func(gtx layout.Context) layout.Dimensions { return u.ctlText(gtx, s, col) }
	}
	spread := func(left, right layout.Widget) layout.Widget {
		return func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, layout.Rigid(left),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions { return layout.Dimensions{Size: gtx.Constraints.Min} }),
				layout.Rigid(right))
		}
	}
	// row puts the label left and the control right; where both do not fit, the control goes under its label.
	row := func(label string, ctl layout.Widget) layout.Widget {
		l := text(label, u.tok.Text1)
		return func(gtx layout.Context) layout.Dimensions { d, _ := pairRow(gtx, w, gtx.Dp(8), true, l, ctl); return d }
	}
	// fontRow is row with a font and a size dropdown: all on one line, else the label above the two, else the label,
	// the font and the size each on its own line; a dropdown is never squeezed below its natural width.
	fontRow := func(label string, font, size layout.Widget) layout.Widget {
		l := text(label, u.tok.Text1)
		return func(gtx layout.Context) layout.Dimensions {
			line := false
			ctl := func(gtx layout.Context) layout.Dimensions {
				d, ok := pairRow(gtx, w, gtx.Dp(4), false, font, size)
				line = ok
				return d
			}
			d, _ := pairIf(gtx, w, gtx.Dp(8), true, l, ctl, func() bool { return line })
			return d
		}
	}
	// pick maps the setting cur ("" is def) to an option index; the controls only ever save values from vals.
	pick := func(vals []string, cur, def string) int {
		if cur == "" {
			cur = def
		}
		return max(slices.Index(vals, cur), 0)
	}
	seg := func(s *segmented, labels, vals []string, cur string, set func(*settings, string)) layout.Widget {
		return func(gtx layout.Context) layout.Dimensions {
			sel := pick(vals, cur, vals[0])
			dims, n := u.segmented(gtx, s, labels, sel)
			if n != sel {
				u.setDisplay(func(st *settings) { set(st, vals[n]) })
			}
			for i := range s.btns {
				if !s.disabled { // disabled buttons take no focus
					p.tags = append(p.tags, &s.btns[i])
				}
			}
			return dims
		}
	}
	dd := func(d *dropdown, labels, vals []string, cur, def string, set func(*settings, string)) layout.Widget {
		return func(gtx layout.Context) layout.Dimensions {
			d.room = bottom - y // the field sits at the top of its row
			sel := pick(vals, cur, def)
			if !d.disabled { // a disabled dropdown takes no focus
				p.tags = append(p.tags, &d.btn)
			}
			dims, n := u.dropdown(gtx, d, labels, sel)
			if n != sel {
				u.setDisplay(func(st *settings) { set(st, vals[n]) })
			}
			return dims
		}
	}
	title := material.Subtitle1(u.mth, "Display")
	title.Color = u.tok.Text1
	live := text("● changes apply live", u.tok.Text2)
	add(0, spread(func(gtx layout.Context) layout.Dimensions { // one line: the Smooth scrolling row took the room of the caption's own
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx, layout.Rigid(title.Layout), layout.Rigid(layout.Spacer{Width: 8}.Layout),
			layout.Rigid(live))
	}, func(gtx layout.Context) layout.Dimensions {
		p.tags = append(p.tags, &p.close)
		dims, clicked := u.button(gtx, &p.close, "×", false)
		if clicked {
			u.closeDisplay(gtx)
		}
		return dims
	}))

	add(2.5, text("Charts", u.tok.Text2))
	add(2.5, row("Named layers per chart", func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Min.X, gtx.Constraints.Max.X = gtx.Dp(64), gtx.Dp(64)
		p.tags = append(p.tags, &p.layers.ed)
		dims, v, ok := u.numberInput(gtx, &p.layers, "")
		if ok {
			n := int(v)
			u.setDisplay(func(st *settings) { st.NamedLayers = &n })
		}
		return dims
	}))
	if p.reasonW = 0; p.layers.err != "" { // under the row at its full width: the 64 dp field would cut it short
		add(2, func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.X = 0
			d := u.ctlText(gtx, p.layers.err, u.tok.Crit)
			p.reasonW = d.Size.X
			return d
		})
	}
	add(2.5, row("Stacks", seg(&p.stacks, []string{"Stacked", "Lines"}, []string{"stack", "lines"}, st.Stacks,
		func(st *settings, v string) { st.setStacks(v) })))
	add(2.5, func(gtx layout.Context) layout.Dimensions {
		if p.cross.Update(gtx) {
			on := p.cross.Value
			u.setDisplay(func(st *settings) { st.Crosshair = &on })
		}
		p.tags = append(p.tags, &p.cross)
		return u.toggle(gtx, &p.cross, "Shared crosshair")
	})
	motion := ""
	if m := st.ReduceMotion; m != nil {
		motion = *m
	}
	add(2.5, row("Reduce motion", dd(&p.motion, []string{"Follow Windows", "On", "Off"}, []string{"", "on", "off"}, motion, "",
		func(st *settings, v string) {
			if v == "" {
				st.ReduceMotion = nil
			} else {
				st.ReduceMotion = &v
			}
		})))
	add(2, func(gtx layout.Context) layout.Dimensions { // 2 dp: it belongs to Reduce motion above, one group
		if p.smooth.Update(gtx) {
			on := p.smooth.Value
			u.setDisplay(func(st *settings) { st.SmoothScroll = on })
		}
		p.tags = append(p.tags, &p.smooth)
		p.drawn = append(p.drawn, smoothScrollText)
		return u.tip(gtx, &p.smoothTip, &p.smooth, smoothScrollText, func(gtx layout.Context) layout.Dimensions {
			return u.toggle(gtx, &p.smooth, "Smooth scrolling")
		})
	})

	add(2.5, text("Names and units", u.tok.Text2))
	add(2.5, row("Program names", dd(&p.names, []string{"Friendly", "Technical", "Both"}, namesKeys[:], st.Proc.Names, "both",
		func(st *settings, v string) { st.Proc.Names = v })))
	add(0, func(gtx layout.Context) layout.Dimensions { // wraps: the panel is 300 dp wide
		p.drawn = append(p.drawn, namesCaption)
		l := material.Caption(u.mth, namesCaption)
		l.Color = u.tok.Text2
		return l.Layout(gtx)
	})
	add(2.5, row("Memory units", seg(&p.units, []string{"GiB", "GB"}, []string{"GiB", "GB"}, st.Units,
		func(st *settings, v string) { st.Units = v })))
	add(2.5, row("Time", seg(&p.clock, []string{"24 h", "12 h"}, []string{"24h", "12h"}, st.Clock,
		func(st *settings, v string) { st.Clock = v })))

	add(2.5, text("Text and lines", u.tok.Text2))
	size := "" // 0 picks the default, 100 %
	if st.TextSize != 0 {
		size = strconv.Itoa(st.TextSize)
	}
	font, weight := st.face()
	add(2.5, fontRow("Text", dd(&p.font, fontNames[1:], fontKeys[1:], faceKey(font, weight), "", func(st *settings, v string) { st.setFace(v, false) }),
		dd(&p.size, []string{"90 %", "100 %", "110 %", "125 %"}, []string{"90", "100", "110", "125"}, size, "100",
			func(st *settings, v string) { st.TextSize, _ = strconv.Atoi(v) })))
	menuSize := "" // 0: "As text", the Text size and its % scaling
	if st.MenuSize != 0 {
		menuSize = strconv.Itoa(st.MenuSize)
	}
	menuKey := "" // "As text": the interface follows the text's font and weight
	if st.MenuFont != "" || st.MenuWeight != "" {
		menuKey = faceKey(st.menuFace())
	}
	add(2.5, fontRow("Interface", dd(&p.menuFont, fontNames[:], fontKeys[:], menuKey, "", func(st *settings, v string) { st.setFace(v, true) }),
		dd(&p.menuSize, []string{"As text", "11", "12", "13", "14"}, []string{"", "11", "12", "13", "14"}, menuSize, "",
			func(st *settings, v string) { st.MenuSize, _ = strconv.Atoi(v) })))
	add(2.5, row("Lines", seg(&p.lines, []string{"Thin", "Normal"}, []string{"thin", "normal"}, st.Lines,
		func(st *settings, v string) { st.Lines = v })))
	add(2.5, func(gtx layout.Context) layout.Dimensions {
		if p.glassTip.Visible() { // the tip's text is laid out only while it shows
			p.drawn = append(p.drawn, glassText)
		}
		return u.tip(gtx, &p.glassTip, &p.glass.btn, glassText, row("Glass", dd(&p.glass, glassNames[:], glassKeys[:], glassKey(st.Glass, st.HardEdges), "",
			func(st *settings, v string) { st.setGlass(v) })))
	})

	if len(p.monitors) > 0 { // read-only: what to write as "monitor" in the settings file or after -panel
		add(2.5, text("Monitors", u.tok.Text2))
		for _, name := range p.monitors {
			add(2.5, text(name, u.tok.Text1))
		}
		add(2.5, func(gtx layout.Context) layout.Dimensions {
			p.drawn = append(p.drawn, monitorsCaption)
			l := material.Caption(u.mth, monitorsCaption)
			l.Color = u.tok.Text2
			return l.Layout(gtx)
		})
	}
	return layout.Dimensions{Size: image.Pt(w, y)}
}
