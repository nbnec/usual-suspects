package main

import (
	"image"
	"image/color"

	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget"
)

// toggle is a switch with its label; Space or a click flips b.Value.
func (u *ui) toggle(gtx layout.Context, b *widget.Bool, label string) layout.Dimensions {
	return b.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return u.switchShape(gtx, b.Value, gtx.Focused(b), u.tok.Text1, label)
	})
}

// toggleOff is a greyed switch showing on, for a setting that does not apply now: no input, not a Tab stop.
func (u *ui) toggleOff(gtx layout.Context, on bool, label string) layout.Dimensions {
	return u.switchShape(gtx, on, false, u.tok.Text3, label)
}

func (u *ui) switchShape(gtx layout.Context, on, focused bool, col color.NRGBA, label string) layout.Dimensions {
	w, h := gtx.Dp(36), gtx.Dp(20)
	track := image.Rect(0, 0, w, h)
	fill, knob, cx := u.tok.Surface3, h/2-gtx.Dp(3), h/2
	if on {
		cx = w - h/2
		if col == u.tok.Text1 {
			fill = u.tok.Violet
		}
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			paint.FillShape(gtx.Ops, fill, clip.UniformRRect(track, h/2).Op(gtx.Ops))
			paint.FillShape(gtx.Ops, col, clip.Ellipse(image.Rect(cx-knob, h/2-knob, cx+knob, h/2+knob)).Op(gtx.Ops))
			if focused {
				ring := clip.Stroke{Path: clip.UniformRRect(track.Inset(gtx.Dp(1)), h/2).Path(gtx.Ops), Width: float32(gtx.Dp(2))}
				paint.FillShape(gtx.Ops, u.tok.Series[0], ring.Op())
			}
			return layout.Dimensions{Size: track.Size()}
		}),
		layout.Rigid(layout.Spacer{Width: 8}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions { return u.ctlText(gtx, label, col) }),
	)
}
