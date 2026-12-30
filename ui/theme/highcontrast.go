package theme

import (
	"image/color"
	"math"
)

// SysColours are the system colours of a Windows contrast theme that the palette is built from.
type SysColours struct {
	Window, Text, Highlight color.NRGBA
}

// HighContrast is the palette while the system's High Contrast is on, for a dark or a light contrast theme: the
// system's window and text colours, fills from its highlight. Data colours keep their hue and move toward the text
// colour until they read as text (4.5:1) on the window. Statuses take the text colour: their icon and word tell them apart.
func HighContrast(s SysColours) Tokens {
	k := Dark()
	k.Bg, k.Surface1 = s.Window, s.Window
	k.Surface2, k.Surface3 = toward(s.Window, s.Text, s.Window, 1.2), toward(s.Window, s.Text, s.Window, 1.5)
	k.Grid, k.Border = toward(s.Window, s.Text, s.Window, 1.8), toward(s.Window, s.Text, s.Window, 3)
	k.Text1, k.Text2, k.Text3, k.Warn, k.Crit, k.Pin = s.Text, s.Text, s.Text, s.Text, s.Text, s.Text
	k.Violet = toward(s.Highlight, s.Window, s.Text, 4.5) // a fill under Text1
	for _, c := range []*color.NRGBA{&k.Crimson, &k.OK, &k.Hilite, &k.Other, &k.Overlay} {
		*c = toward(*c, s.Text, s.Window, 4.5)
	}
	for i, c := range k.Series {
		k.Series[i] = toward(c, s.Text, s.Window, 4.5)
	}
	k.Selection, k.Cursor = alpha(k.Violet, 70), alpha(k.Text2, 140)
	k.ShadeBattery, k.ShadeOffline = alpha(k.Border, 45), alpha(k.Border, 40)
	k.Backing = alpha(k.Bg, 179)
	return k
}

// toward moves c toward end in steps of 2 % until its contrast with against is at least ratio; end itself if none is.
func toward(c, end, against color.NRGBA, ratio float64) color.NRGBA {
	mix := func(a, b uint8, f float64) uint8 { return uint8(math.Round(float64(a) + f*(float64(b)-float64(a)))) }
	for i := range 50 {
		f := float64(i) / 50
		if m := (color.NRGBA{mix(c.R, end.R, f), mix(c.G, end.G, f), mix(c.B, end.B, f), 255}); Contrast(m, against) >= ratio {
			return m
		}
	}
	return end
}
