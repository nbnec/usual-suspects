package main

import (
	"image"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
)

const toastHold, toastFade = 3 * time.Second, 300 * time.Millisecond

// toastState is the toast shown, if any.
type toastState struct {
	text  string
	start time.Time // zero until the first frame that draws it
}

// toast shows text for 3 s, then fades it over 300 ms (no fade with reduced motion). Call it on the UI goroutine.
func (u *ui) toast(text string) { u.tst = toastState{text: text} }

// toastLayer draws the toast bottom-centre over the window. It requests frames only while a toast is up.
func (u *ui) toastLayer(gtx layout.Context) {
	t := &u.tst
	if t.text == "" {
		return
	}
	if t.start.IsZero() { // toast has no gtx, so the clock starts here, on gtx.Now
		t.start = gtx.Now
	}
	fade := toastFade
	if u.reduceMotion() {
		fade = 0
	}
	age := gtx.Now.Sub(t.start)
	if age >= toastHold+fade {
		t.text = ""
		return
	}
	alpha := float32(1)
	if age < toastHold {
		gtx.Execute(op.InvalidateCmd{At: t.start.Add(toastHold)})
	} else {
		alpha = 1 - float32(age-toastHold)/float32(fade)
		gtx.Execute(op.InvalidateCmd{}) // every frame of the fade
	}
	gtx.Constraints.Min = image.Point{}
	call, dims := u.glassPanel(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Inset{Left: 12, Right: 12, Top: 8, Bottom: 8}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return u.ctlText(gtx, t.text, u.tok.Text1)
		})
	})
	win := gtx.Constraints.Max
	defer op.Offset(image.Pt((win.X-dims.Size.X)/2, win.Y-dims.Size.Y-gtx.Dp(24))).Push(gtx.Ops).Pop()
	defer paint.PushOpacity(gtx.Ops, alpha).Pop()
	call.Add(gtx.Ops)
}
