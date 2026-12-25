package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"gioui.org/layout"
	"gioui.org/widget"
)

// numberField is a single-line number editor with a range. A refused entry keeps the old value and sets err.
type numberField struct {
	ed       widget.Editor
	min, max float64
	whole    bool // integers only
	err      string
	val      float64
	had      bool // had focus last frame
}

// set makes v the current value and shows it. Call it when the value changes outside the field (load, reset, panel
// open), never every frame: while the field has focus it does nothing, so it cannot clobber typing.
func (f *numberField) set(v float64) {
	if f.had {
		return
	}
	f.val, f.err = v, ""
	f.show()
}

func (f *numberField) show() { f.ed.SetText(strconv.FormatFloat(f.val, 'f', -1, 64)) }

// parse returns the value in s, or why it is refused.
func (f *numberField) parse(s string) (float64, string) {
	s = strings.TrimSpace(s)
	v, err := strconv.ParseFloat(s, 64)
	switch {
	// ParseFloat also takes hex, exponent and underscore forms; a settings field wants plain decimals.
	case err != nil || strings.ContainsAny(s, "xXpPeE_") || math.IsNaN(v) || math.IsInf(v, 0):
		return 0, "not a number"
	case f.whole && v != math.Trunc(v):
		return 0, "whole number"
	case v < f.min:
		return 0, fmt.Sprintf("minimum %g", f.min)
	case v > f.max:
		return 0, fmt.Sprintf("maximum %g", f.max)
	}
	return v, ""
}

// numberInput returns the current value and whether a valid, different one was committed this frame by Enter or focus
// loss. It draws no reason: the caller shows f.err where it has room.
func (u *ui) numberInput(gtx layout.Context, f *numberField, unit string) (layout.Dimensions, float64, bool) {
	text, commit := editCommit(gtx, &f.ed, &f.had)
	ok := false
	if commit {
		v, why := f.parse(text)
		f.err = why
		if why == "" {
			ok, f.val = v != f.val, v
			f.show() // the canonical form: " 042" reads "42"
		}
	}
	dims := layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions { return u.editor(gtx, &f.ed, "") }),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Left: 8}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return u.ctlText(gtx, unit, u.tok.Text2)
			})
		}))
	return dims, f.val, ok
}
