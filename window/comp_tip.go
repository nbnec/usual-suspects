package main

import (
	"time"

	"gioui.org/layout"
	"gioui.org/widget/material"
	"gioui.org/x/component"
)

// tip shows text under w after 600 ms of hover. gio-x's TipArea does the timing (its HoverDelay); the tooltip
// itself is built here so its text goes through u.mth (the Interface face and size, with the bundled symbol fallback).
func (u *ui) tip(gtx layout.Context, t *component.TipArea, text string, w layout.Widget) layout.Dimensions {
	return u.tipIn(gtx, u.mth, t, text, w)
}

// tipIn is tip in th: u.th for a tip that shows data (a flag chip's full text), not a control's help.
func (u *ui) tipIn(gtx layout.Context, th *material.Theme, t *component.TipArea, text string, w layout.Widget) layout.Dimensions {
	t.HoverDelay = 600 * time.Millisecond
	l := material.Body2(th, text)
	l.Color = u.tok.Text1
	bg := u.tok.Surface3
	bg.A = 230 // the glass fill
	return t.Layout(gtx, component.Tooltip{Inset: layout.UniformInset(6), CornerRadius: 4, Text: l, Bg: bg}, w)
}
