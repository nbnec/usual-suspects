// The events (side) panel on the host tabs: a 6-dp divider drags its width, a 34-dp strip holds it folded. Both are
// saved (settings side_panel_dp, side_panel_collapsed). Only the charts' width and the axis follow: serverPlotW keeps the
// nominal 300 dp, so the stream's step never changes and no data restarts.

package main

import (
	"image"
	"image/color"
	"math"

	"gioui.org/f32"
	"gioui.org/gesture"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"

	"usualsuspects/ui/chart"
)

const (
	sidePanelMinDp = 220
	sidePanelMaxDp = 600
	sideStripDp    = 34
	sideDividerDp  = 6
	sideKeyDp      = 10 // an arrow key's step on the divider
)

// sideState is the panel's widgets and what the last frame drew.
type sideState struct {
	collapse, expand widget.Clickable // the control in the open panel, and the strip
	tips             [2]tipArea
	divider          int // the divider's focus tag: Left and Right move it
	drag             gesture.Drag
	click            gesture.Click // a double-click resets the width
	hover            gesture.Hover // the collapse control shows while the pointer is over the panel
	off              float32       // where in the divider the drag took hold, px
	px               int           // the open panel's width in the last frame, px
	mouse, ring      bool          // the focus came from the mouse: no ring; a ring was drawn this frame
}

// sideWidthDp is the panel's width: set (0: 300) within [220, min(600, a third of the body)] dp, the divider
// included, so the charts keep at least twice the panel. A body too narrow for that gives the minimum.
func sideWidthDp(set int, bodyDp float32) int {
	if set == 0 {
		set = sidePanelDp
	}
	hi := max(min(sidePanelMaxDp, int(bodyDp/3)), sidePanelMinDp)
	return min(max(set, sidePanelMinDp), hi)
}

// sideSize is the dock's width in px (the strip, or the divider and the panel) and the open panel's.
func (u *ui) sideSize(gtx layout.Context, body int) (dock, panel int) {
	if u.settings.SidePanelCollapsed {
		return gtx.Dp(sideStripDp), 0
	}
	panel = gtx.Dp(unit.Dp(sideWidthDp(u.settings.SidePanelDp, float32(body)/gtx.Metric.PxPerDp)))
	return panel, panel // the divider is inside it: at 300 dp the charts keep today's width
}

// sideEvents reads last frame's clicks and drags, before the layout sizes the charts. A toggle by keyboard hands the
// focus to the control that replaces the one used.
func (u *ui) sideEvents(gtx layout.Context, body int) {
	s := &u.sv.side
	toggle := func(collapsed bool, to event.Tag) {
		if (gtx.Focused(&s.collapse) || gtx.Focused(&s.expand)) && !s.mouse {
			gtx.Execute(key.FocusCmd{Tag: to})
		}
		u.settings.set(func(st *settings) { st.SidePanelCollapsed = collapsed })
	}
	if s.expand.Clicked(gtx) {
		toggle(false, &s.collapse)
	}
	if s.collapse.Clicked(gtx) {
		toggle(true, &s.expand)
	}
	setPx := func(px int) { // the panel px wide, clamped
		w := sideWidthDp(int(math.Round(float64(max(px, 1))/float64(gtx.Metric.PxPerDp))), float32(body)/gtx.Metric.PxPerDp) // 0 would mean the default width
		u.settings.set(func(st *settings) { st.SidePanelDp = w })
	}
	bodyDp := float32(body) / gtx.Metric.PxPerDp
	for { // several presses in one frame add up
		ev, ok := gtx.Event(key.FocusFilter{Target: &s.divider},
			key.Filter{Focus: &s.divider, Name: key.NameLeftArrow}, key.Filter{Focus: &s.divider, Name: key.NameRightArrow})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press && s.px > 0 {
			step := sideKeyDp
			if e.Name == key.NameRightArrow { // the divider goes right: a narrower panel
				step = -step
			}
			w := sideWidthDp(sideWidthDp(u.settings.SidePanelDp, bodyDp)+step, bodyDp)
			u.settings.set(func(st *settings) { st.SidePanelDp = w })
		}
	}
	var e pointer.Event
	for {
		ev, ok := s.drag.Update(gtx.Metric, gtx.Source, gesture.Horizontal)
		if !ok {
			break
		}
		switch ev.Kind {
		case pointer.Press:
			s.off = ev.Position.X
		case pointer.Drag:
			e = ev
		}
	}
	if e.Kind == pointer.Drag && s.px > 0 { // the divider moved with last frame's width: the panel grows as the pointer goes left of it
		setPx(s.px - int(math.Round(float64(e.Position.X-s.off))))
	}
	for {
		c, ok := s.click.Update(gtx.Source)
		if !ok {
			break
		}
		if c.Kind == gesture.KindClick && c.NumClicks >= 2 {
			u.settings.set(func(st *settings) { st.SidePanelDp = 0 })
		}
	}
}

// rangeEvents is the number of events in the axis range: what the panel lists.
func (s *srvTab) rangeEvents() (n int) {
	for _, e := range s.data.Events {
		if e.T >= s.axis.T0 && e.T <= s.axis.T1 {
			n++
		}
	}
	return n
}

// sideDock lays out the divider and the panel, or the strip, in a dock dock px wide (panel px for the open panel).
func (u *ui) sideDock(gtx layout.Context, dock, panel int) layout.Dimensions {
	s := &u.sv.side
	s.ring = false
	if s.collapse.Pressed() || s.expand.Pressed() {
		s.mouse = true
	}
	if !gtx.Focused(&s.collapse) && !gtx.Focused(&s.expand) {
		s.mouse = false
	}
	size := image.Pt(dock, gtx.Constraints.Max.Y)
	if panel == 0 {
		gtx.Constraints = layout.Exact(size)
		return u.sideStrip(gtx)
	}
	s.px = panel
	div := image.Pt(gtx.Dp(sideDividerDp), size.Y)
	area := clip.Rect{Max: div}.Push(gtx.Ops)
	s.drag.Add(gtx.Ops)
	s.click.Add(gtx.Ops)
	event.Op(gtx.Ops, &s.divider)
	pointer.CursorColResize.Add(gtx.Ops)
	area.Pop()
	g := image.Pt(gtx.Dp(2), gtx.Dp(40))
	g0 := image.Pt((div.X-g.X)/2, (div.Y-g.Y)/2)
	chart.FillRect(gtx.Ops, image.Rectangle{Min: g0, Max: g0.Add(g)}, u.tok.Border)
	if gtx.Focused(&s.divider) {
		chart.InnerStroke(gtx.Ops, image.Rectangle{Max: div}, 0, gtx.Dp(2), u.tok.Series[0])
	}

	defer op.Offset(image.Pt(div.X, 0)).Push(gtx.Ops).Pop()
	pr := image.Pt(panel-div.X, size.Y)
	defer clip.Rect{Max: pr}.Push(gtx.Ops).Pop()
	s.hover.Add(gtx.Ops)
	gtx.Constraints = layout.Exact(pr)
	hover := s.hover.Update(gtx.Source)
	layout.Stack{Alignment: layout.NE}.Layout(gtx,
		layout.Expanded(u.serverSide),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: 4, Right: 4}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return u.tip(gtx, &s.tips[1], &s.collapse, "Collapse the events panel", func(gtx layout.Context) layout.Dimensions {
					return s.collapse.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						sz := image.Pt(gtx.Dp(24), gtx.Dp(24))
						focus := gtx.Focused(&s.collapse)
						if hover || focus { // hidden otherwise: the panel's default look stays as it was
							r := image.Rectangle{Max: sz}
							paint.FillShape(gtx.Ops, u.tok.Surface3, clip.UniformRRect(r, gtx.Dp(4)).Op(gtx.Ops))
							u.glyph(gtx, "⇥", sz, u.tok.Text1)
							if focus && !s.mouse {
								chart.InnerStroke(gtx.Ops, r, gtx.Dp(4), gtx.Dp(2), u.tok.Series[0])
								s.ring = true
							}
						}
						return layout.Dimensions{Size: sz}
					})
				})
			})
		}))
	return layout.Dimensions{Size: size}
}

// glyph draws text centred in a box of size sz at the origin.
func (u *ui) glyph(gtx layout.Context, text string, sz image.Point, col color.NRGBA) {
	m := op.Record(gtx.Ops)
	g := gtx
	g.Constraints = layout.Constraints{Max: sz}
	d := label(u.th, g, text, col, 13)
	c := m.Stop()
	defer op.Offset(image.Pt((sz.X-d.Size.X)/2, (sz.Y-d.Size.Y)/2)).Push(gtx.Ops).Pop()
	c.Add(gtx.Ops)
}

// sideStrip is the folded panel: "⇤" over the range's event count, turned to read upward; a click or Enter expands.
func (u *ui) sideStrip(gtx layout.Context) layout.Dimensions {
	s := u.sv
	sd := &s.side
	size := gtx.Constraints.Max
	n := evCount(s.rangeEvents())
	s.sideLines = append(s.sideLines, n)
	return u.tip(gtx, &sd.tips[0], &sd.expand, "Expand the events panel", func(gtx layout.Context) layout.Dimensions {
		return sd.expand.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			r := image.Rectangle{Max: size}
			u.panelGround(gtx, r, 0, u.tok.Surface1)
			u.glyph(gtx, "⇤", image.Pt(size.X, gtx.Dp(30)), u.tok.Text1)
			m := op.Record(gtx.Ops)
			g := gtx
			g.Constraints = layout.Constraints{Max: image.Pt(size.Y, size.X)}
			d := label(u.th, g, n, u.tok.Text2, 11)
			c := m.Stop()
			func() { // turned a quarter counter-clockwise: the text runs up from the bottom of its slot
				defer op.Affine(f32.Affine2D{}.Rotate(f32.Pt(0, 0), -math.Pi/2).Offset(f32.Pt(float32((size.X-d.Size.Y)/2), float32(gtx.Dp(30)+d.Size.X+gtx.Dp(6))))).Push(gtx.Ops).Pop()
				c.Add(gtx.Ops)
			}()
			if gtx.Focused(&sd.expand) && !sd.mouse {
				chart.InnerStroke(gtx.Ops, r, 0, gtx.Dp(2), u.tok.Series[0])
				sd.ring = true
			}
			return layout.Dimensions{Size: size}
		})
	})
}
