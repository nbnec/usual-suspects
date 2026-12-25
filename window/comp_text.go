package main

import (
	"gioui.org/layout"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// editCommit drains ed's events and returns its text when the user committed it: Enter, or focus moving away
// (had is the caller's memory of the previous frame's focus).
func editCommit(gtx layout.Context, ed *widget.Editor, had *bool) (string, bool) {
	ed.SingleLine, ed.Submit = true, true
	text, commit := "", false
	for {
		ev, ok := ed.Update(gtx)
		if !ok {
			break
		}
		if s, isSubmit := ev.(widget.SubmitEvent); isSubmit {
			text, commit = s.Text, true
		}
	}
	focused := gtx.Focused(ed)
	if *had && !focused {
		text, commit = ed.Text(), true
	}
	*had = focused
	return text, commit
}

// editor draws ed in a cell with the focus ring.
func (u *ui) editor(gtx layout.Context, ed *widget.Editor, hint string) layout.Dimensions {
	return u.ctlFrame(gtx, u.tok.Surface2, gtx.Focused(ed), func(gtx layout.Context) layout.Dimensions {
		e := material.Editor(u.mth, ed, hint)
		e.Color, e.HintColor = u.tok.Text1, u.tok.Text3
		return e.Layout(gtx)
	})
}

// textField is a single-line text field, used for folders.
type textField struct {
	ed  widget.Editor
	val string // the last committed text
	had bool   // had focus last frame
}

// set shows s as the committed text. Call it when the value changes outside the field (load, reset, panel open),
// never every frame: while the field has focus it does nothing, so it cannot clobber typing.
func (f *textField) set(s string) {
	if f.had {
		return
	}
	f.val = s
	f.ed.SetText(s)
}

// textField returns the text and whether it was committed this frame by Enter or focus loss and differs from before.
func (u *ui) textField(gtx layout.Context, f *textField, hint string) (layout.Dimensions, string, bool) {
	text, commit := editCommit(gtx, &f.ed, &f.had)
	ok := commit && text != f.val
	if ok {
		f.val = text
	}
	return u.editor(gtx, &f.ed, hint), f.val, ok
}
