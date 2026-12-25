// The Display panel's settings: font and weight, chart line weight, named layers per stack, the default chart mode, the
// shared crosshair, memory units and the clock. "" or nil is each one's default.
package main

import (
	"fmt"
	"slices"
	"strings"

	"gioui.org/unit"
	"gioui.org/widget/material"

	"usualsuspects/ui/theme"
)

// validDisplay resets every present but unknown value to its default ("" or nil) with one note each.
func validDisplay(s *settings) (notes []string) {
	// def names what "" means in the note.
	oneOf := func(key, def string, v *string, ok ...string) {
		if *v != "" && !slices.Contains(ok, *v) {
			notes = append(notes, fmt.Sprintf("%s %q is not one of %s; using %s", key, *v, strings.Join(ok, ", "), def))
			*v = ""
		}
	}
	oneOf("font", string(theme.PlexSans), &s.Font, string(theme.PlexSans), string(theme.NotoSans), string(theme.Roboto), string(theme.System))
	oneOf("weight", "regular", &s.Weight, "regular", "light")
	oneOf("menu_font", "the text font", &s.MenuFont, string(theme.PlexSans), string(theme.NotoSans), string(theme.Roboto), string(theme.System))
	oneOf("menu_weight", "the text weight", &s.MenuWeight, "regular", "light")
	oneOf("lines", "thin", &s.Lines, "thin", "normal")
	oneOf("stacks", "stack", &s.Stacks, "stack", "lines")
	oneOf("units", "GiB", &s.Units, "GiB", "GB")
	oneOf("clock", "24h", &s.Clock, "24h", "12h")
	if s.Glass == "panels" {
		s.Glass = ""
	}
	oneOf("glass", "panels", &s.Glass, glassSolid, glassChrome, glassWhole)
	if m := s.ReduceMotion; m != nil && !slices.Contains([]string{"", "on", "off"}, *m) {
		notes = append(notes, fmt.Sprintf("reduce_motion %q is not one of on, off; following Windows", *m))
		s.ReduceMotion = nil
	}
	if n := s.NamedLayers; n != nil && (*n < 1 || *n > 8) {
		notes = append(notes, fmt.Sprintf("named_layers %d is outside 1..8; using 6", *n))
		s.NamedLayers = nil
	}
	if n := s.TextSize; n != 0 && !slices.Contains([]int{90, 100, 110, 125}, n) {
		notes = append(notes, fmt.Sprintf("text_size %d is not one of 90, 100, 110, 125; using 100", n))
		s.TextSize = 0
	}
	if n := s.MenuSize; n != 0 && (n < 11 || n > 14) {
		notes = append(notes, fmt.Sprintf("menu_size %d is outside 11..14; using the text size", n))
		s.MenuSize = 0
	}
	return notes
}

// textScale is the text size as a factor on every Sp.
func (s *settings) textScale() float32 {
	if s.TextSize == 0 {
		return 1
	}
	return float32(s.TextSize) / 100
}

// face maps the font settings to the theme's family and weight.
func (s *settings) face() (theme.Family, theme.Weight) {
	f, w := theme.Family(s.Font), theme.Regular
	if f == "" {
		f = theme.PlexSans
	}
	if s.Weight == "light" && f != theme.System { // the system font comes in one weight
		w = theme.Light
	}
	return f, w
}

// menuFace is face with the menu's own font and weight where set.
func (s *settings) menuFace() (theme.Family, theme.Weight) {
	f, w := s.face()
	if s.MenuFont != "" {
		f = theme.Family(s.MenuFont)
	}
	if s.MenuWeight != "" {
		w = theme.Regular
		if s.MenuWeight == "light" {
			w = theme.Light
		}
	}
	if f == theme.System {
		w = theme.Regular
	}
	return f, w
}

// menuTheme sets mth, the Interface theme: its TextSize from the Interface size, and th's shaper and face while the
// Interface face is the body's (no second shaper); otherwise a shaper of its own for that face, built only when mth
// shares th's or the face changed from was.
func menuTheme(s *settings, th, mth *material.Theme, was [2]string) {
	mth.TextSize = s.ifaceTextSize()
	f, w := s.menuFace()
	if bf, bw := s.face(); f == bf && w == bw {
		mth.Shaper, mth.Face = th.Shaper, th.Face
	} else if mth.Shaper == th.Shaper || was != [2]string{string(f), string(w)} {
		mth.Shaper, mth.Face = theme.Shaper(f, w)
	}
}

// ifaceTextSize is the Interface theme's TextSize, the factor every interface text size scales by (as Body2 and
// Subtitle1 already do from th.TextSize, 16): 16 while Interface is "As text" (menu_size 0), so it follows the Text size
// and its % scaling; an explicit N makes a 13 sp text N sp whatever the Text size, cancelling textScale on PxPerSp.
func (s *settings) ifaceTextSize() unit.Sp {
	if s.MenuSize == 0 {
		return 16
	}
	return unit.Sp(16 * float32(s.MenuSize) / float32(bodySp) / s.textScale())
}

// isp is an interface text size: sp scaled as the Interface theme's own sizes are.
func (u *ui) isp(sp unit.Sp) unit.Sp { return sp * u.mth.TextSize / 16 }

// chartLines: a chart's own choice when it has one, else the Stacks default.
func (s *settings) chartLines(key string) bool {
	if v, ok := s.ChartLines[key]; ok {
		return v
	}
	return s.Stacks == "lines"
}

// setStacks sets the Stacks default. Entries equal to the old default showed no choice of their own, so they go and
// those charts follow the new default; entries that differ stay.
func (s *settings) setStacks(v string) {
	old := s.Stacks == "lines"
	for k, l := range s.ChartLines {
		if l == old {
			delete(s.ChartLines, k)
		}
	}
	s.Stacks = v
}

func (u *ui) chartLines(key string) bool { return u.settings.chartLines(key) }

func (u *ui) layers() int {
	if n := u.settings.NamedLayers; n != nil {
		return *n
	}
	return 6
}

func (u *ui) crosshair() bool { return u.settings.Crosshair == nil || *u.settings.Crosshair }

// reduceMotion is the Reduce motion setting: "on" and "off" are the user's say, anything else follows Windows.
func (u *ui) reduceMotion() bool {
	if u.settings != nil && u.settings.ReduceMotion != nil {
		switch *u.settings.ReduceMotion {
		case "on":
			return true
		case "off":
			return false
		}
	}
	return reducedMotion()
}

func (u *ui) lineWidth() float32 {
	if u.settings.Lines == "normal" {
		return u.tok.LineNormal
	}
	return u.tok.LineThin
}

// setDisplay changes display settings live. Gio's text widgets re-shape when the shaper or face changes, so swapping
// them drops every shaped layout; the stack cache is keyed by family only, so a new layer count clears it. The menu
// theme shares the body's shaper while its face is the body's, and builds its own only when the menu face changes.
func (u *ui) setDisplay(f func(*settings)) {
	ff, fw := u.settings.face()
	mf, mw := u.settings.menuFace()
	n := u.layers()
	u.settings.set(f)
	nf, nw := u.settings.face()
	if nf != ff || nw != fw {
		u.th.Shaper, u.th.Face = theme.Shaper(nf, nw)
	}
	menuTheme(u.settings, u.th, u.mth, [2]string{string(mf), string(mw)})
	if u.layers() != n {
		for _, h := range u.hosts {
			clear(h.tab.stacks)
		}
	}
	if u.invalidate != nil {
		u.invalidate()
	}
}
