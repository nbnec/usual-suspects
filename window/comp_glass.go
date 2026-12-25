package main

import (
	"image"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"

	"usualsuspects/ui/chart"
)

// glass is the overlay surface ("fake glass", no blur): Surface3 at alpha 230, a 1 dp Border edge and a
// 1 px Text1 top highlight (alpha 40). Text on it is Text1 or Text2 only.
func (u *ui) glass(gtx layout.Context, r image.Rectangle) {
	rr, bw := gtx.Dp(6), max(gtx.Dp(1), 1)
	fill := u.tok.Surface3
	fill.A = 230
	paint.FillShape(gtx.Ops, fill, clip.UniformRRect(r, rr).Op(gtx.Ops))
	chart.InnerStroke(gtx.Ops, r, rr, bw, u.tok.Border)
	top := r.Min.Y + bw
	hi := u.tok.Text1 // a violet, not white: white is reserved for alerts
	hi.A = 40
	paint.FillShape(gtx.Ops, hi, clip.Rect(image.Rect(r.Min.X+rr, top, r.Max.X-rr, top+1)).Op())
}

// glassPanel records w on a glass panel of w's size; the caller places the call.
func (u *ui) glassPanel(gtx layout.Context, w layout.Widget) (op.CallOp, layout.Dimensions) {
	m := op.Record(gtx.Ops)
	dims := w(gtx)
	content := m.Stop()
	m = op.Record(gtx.Ops)
	u.glass(gtx, image.Rectangle{Max: dims.Size})
	content.Add(gtx.Ops)
	return m.Stop(), dims
}
