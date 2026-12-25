// Package theme holds the window's design tokens and fonts. It has no Windows-only imports.
package theme

import (
	"image/color"
	"math"
)

// Tokens are the palette and line weights.
type Tokens struct {
	Bg, Surface1, Surface2, Surface3, Grid, Border   color.NRGBA
	Text1, Text2, Text3, Warn, Crit, Crimson, Violet color.NRGBA

	Series               [8]color.NRGBA
	LineThin, LineNormal float32

	// Roles. Status colours (Warn, Crit, OK) never colour data; they always come with an icon and a word.
	OK, Hilite, Other, Pin                        color.NRGBA
	Overlay                                       color.NRGBA // host-total lines drawn over a stack (a light violet)
	Selection, Cursor, ShadeBattery, ShadeOffline color.NRGBA // translucent overlays
	Backing                                       color.NRGBA // behind text drawn over a plot (>= 70 % opaque)
}

func rgb(h uint32) color.NRGBA { return color.NRGBA{uint8(h >> 16), uint8(h >> 8), uint8(h), 255} }

// Dark is the violet-tinted dark palette.
func Dark() Tokens {
	k := Tokens{
		Bg: rgb(0x110D17), Surface1: rgb(0x18121F), Surface2: rgb(0x211929), Surface3: rgb(0x2B2135),
		Grid: rgb(0x2E2539), Border: rgb(0x43365A),
		// Text is tinted violet; neutral light grey and white are reserved for alerts, brighter = more severe.
		Text1: rgb(0xDCC6FF), Text2: rgb(0xC6B0E6), Text3: rgb(0x987CBA),
		Warn: rgb(0xCCCCCC), Crit: rgb(0xFFFFFF),
		Crimson: rgb(0xC2185B), Violet: rgb(0x8E3BD9),
		// Deep reds, purples, violets and magentas only, ordered so neighbouring indices differ most.
		Series: [8]color.NRGBA{rgb(0xD284FC), rgb(0xDE0600), rgb(0xA266FC), rgb(0xD24ED2),
			rgb(0xCC248A), rgb(0xAE0CFC), rgb(0xF02A42), rgb(0xC64E6C)},
		LineThin: 1, LineNormal: 1.5,
	}
	k.OK, k.Hilite, k.Other, k.Pin = rgb(0xC23BFF), rgb(0xF878B8), rgb(0x7A529E), k.Text1
	k.Overlay = rgb(0xE8B8FF)
	k.Selection, k.Cursor = alpha(k.Violet, 70), alpha(k.Text2, 140)
	k.ShadeBattery, k.ShadeOffline = alpha(k.Border, 45), alpha(k.Border, 40)
	k.Backing = alpha(k.Bg, 179)
	return k
}

func alpha(c color.NRGBA, a uint8) color.NRGBA { c.A = a; return c }

// Contrast is the WCAG 2.x contrast ratio of two opaque colours (alpha is ignored).
func Contrast(a, b color.NRGBA) float64 {
	la, lb := luminance(a), luminance(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

func luminance(c color.NRGBA) float64 {
	lin := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}
