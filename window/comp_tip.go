package main

import (
	"image"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/widget/material"
	"gioui.org/x/component"

	"usualsuspects/ui/chart"
)

const tipDelay = 600 * time.Millisecond

// tipArea is a tooltip's state: gio-x's TipArea does the hover, and tipFocus shows it for the keyboard too.
type tipArea struct {
	component.TipArea
	press   int  // the tag that sees presses inside the area, and the Tab stop of a tip whose content has none
	mouse   bool // the focus came from a press: the pointer is there, so hover alone shows the tip
	held    bool // the control had the focus in the last frame
	focused bool // and the keyboard gave it
	fading  bool // hidden while still fading in, which gio-x ignores: hide again until the fade is over
}

// tip shows text under w after 600 ms of hover, or of keyboard focus on tag, the control inside w (nil: w has none, and
// the tip makes itself a Tab stop with a ring). The tooltip itself is built here so its text goes through u.mth (the
// Interface face and size, with the bundled symbol fallback).
func (u *ui) tip(gtx layout.Context, t *tipArea, tag event.Tag, text string, w layout.Widget) layout.Dimensions {
	return u.tipIn(gtx, u.mth, t, tag, text, w)
}

// tipIn is tip in th: u.th for a tip that shows data (a flag chip's full text), not a control's help.
func (u *ui) tipIn(gtx layout.Context, th *material.Theme, t *tipArea, tag event.Tag, text string, w layout.Widget) layout.Dimensions {
	t.HoverDelay = tipDelay
	own := tag == nil
	if own {
		tag = &t.press
	}
	u.tipFocus(gtx, t, tag, own)
	l := material.Body2(th, text)
	l.Color = u.tok.Text1
	bg := u.tok.Surface3
	bg.A = 230 // the glass fill
	return t.Layout(gtx, component.Tooltip{Inset: layout.UniformInset(6), CornerRadius: 4, Text: l, Bg: bg}, func(gtx layout.Context) layout.Dimensions {
		d := w(gtx)
		r := image.Rectangle{Max: d.Size}
		if own && gtx.Focused(tag) {
			chart.InnerStroke(gtx.Ops, r, gtx.Dp(6), gtx.Dp(2), u.tok.Series[0])
		}
		defer clip.Rect(r).Push(gtx.Ops).Pop()
		defer pointer.PassOp{}.Push(gtx.Ops).Pop() // presses go on to the control
		event.Op(gtx.Ops, &t.press)
		return d
	})
}

// tipFocus shows t while tag holds a focus the keyboard gave it, after the hover's delay, and hides it when the focus
// leaves or tag's dropdown opens (its list takes the tip's place).
func (u *ui) tipFocus(gtx layout.Context, t *tipArea, tag event.Tag, own bool) {
	fs := []event.Filter{pointer.Filter{Target: &t.press, Kinds: pointer.Press | pointer.Leave}}
	if own {
		fs = append(fs, key.FocusFilter{Target: tag})
	}
	held := gtx.Focused(tag)
	lent := u.mn.open && u.mn.back == tag // to the menu tag opened, which gives it back
	for {
		ev, ok := gtx.Event(fs...)
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok {
			t.mouse = e.Kind == pointer.Press || t.mouse && (held || lent)
		}
	}
	on := held && !t.mouse && !(u.dd != nil && u.dd.open && tag == event.Tag(&u.dd.btn))
	switch {
	case on && !t.focused:
		t.Hover.SetTarget(gtx.Now.Add(tipDelay))
		t.fading = false
	case !on && (t.focused || t.fading):
		t.Hover.ClearTarget()
		t.Disappear(gtx.Now)
		t.fading = t.Animating()
	}
	if t.held && !held && !lent {
		t.mouse = false
	}
	t.held, t.focused = held, on
}
