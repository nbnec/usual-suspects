package main

import (
	"image"
	"image/color"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"usualsuspects/ui/chart"
)

// ctlFrame draws w inside a rounded 6 dp cell: fill, 1 dp border, and a 2 dp ring in Series[0] when focus is set.
func (u *ui) ctlFrame(gtx layout.Context, fill color.NRGBA, focus bool, w layout.Widget) layout.Dimensions {
	m := op.Record(gtx.Ops)
	dims := layout.Inset{Left: 12, Right: 12, Top: 6, Bottom: 6}.Layout(gtx, w)
	content := m.Stop()
	r, rr := image.Rectangle{Max: dims.Size}, gtx.Dp(6)
	paint.FillShape(gtx.Ops, fill, clip.UniformRRect(r, rr).Op(gtx.Ops))
	content.Add(gtx.Ops)
	chart.InnerStroke(gtx.Ops, r, rr, max(gtx.Dp(1), 1), u.tok.Border)
	if focus {
		chart.InnerStroke(gtx.Ops, r, rr, gtx.Dp(2), u.tok.Series[0])
	}
	return dims
}

// ctlText is one line of control text in the bundled face.
func (u *ui) ctlText(gtx layout.Context, s string, col color.NRGBA) layout.Dimensions {
	if colSink != nil {
		colSink(s, col)
	}
	l := material.Body2(u.mth, s)
	l.Color, l.MaxLines = col, 1
	return l.Layout(gtx)
}

// button is a clickable cell; primary is Violet. It reports a click this frame (Clickable.Layout would drain it).
func (u *ui) button(gtx layout.Context, c *widget.Clickable, text string, primary bool) (layout.Dimensions, bool) {
	fill := u.onFill(primary)
	clicked := c.Clicked(gtx)
	return u.btnFace(gtx, c, text, fill), clicked
}

// btnFace draws c as a button in fill without reading its clicks: for callers that read them before the layout.
func (u *ui) btnFace(gtx layout.Context, c *widget.Clickable, text string, fill color.NRGBA) layout.Dimensions {
	return c.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return u.ctlFrame(gtx, fill, gtx.Focused(c), func(gtx layout.Context) layout.Dimensions {
			return u.ctlText(gtx, text, u.tok.Text1)
		})
	})
}

// onFill is a toggle or option cell's fill: Violet while on, as a segmented's selection.
func (u *ui) onFill(on bool) color.NRGBA {
	if on {
		return u.tok.Violet
	}
	return u.tok.Surface2
}

// segmented is a row of mutually exclusive buttons. A disabled one ignores clicks and keys and draws dimmed.
type segmented struct {
	btns     []widget.Clickable
	disabled bool
}

// segmented returns the new selection.
func (u *ui) segmented(gtx layout.Context, s *segmented, labels []string, sel int) (layout.Dimensions, int) {
	if len(s.btns) != len(labels) {
		s.btns = make([]widget.Clickable, len(labels))
	}
	if s.disabled {
		gtx = gtx.Disabled()
	}
	kids := make([]layout.FlexChild, len(labels))
	for i := range labels {
		b := &s.btns[i]
		if b.Clicked(gtx) {
			sel = i
		}
		fill, col := u.tok.Surface2, u.tok.Text1
		if s.disabled {
			col = u.tok.Text3
		} else if i == sel {
			fill = u.tok.Violet
		}
		kids[i] = layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Right: 4}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return b.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return u.ctlFrame(gtx, fill, gtx.Focused(b), func(gtx layout.Context) layout.Dimensions {
						return u.ctlText(gtx, labels[i], col)
					})
				})
			})
		})
	}
	return layout.Flex{}.Layout(gtx, kids...), sel
}
