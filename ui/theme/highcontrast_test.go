package theme

import (
	"image/color"
	"testing"
)

// On Windows 11's four contrast themes and the classic black and white ones: every text and data colour reads as text
// on the window, text reads on a selected fill and on a disabled row's, borders keep 3:1, and the eight series differ.
func TestHighContrast(t *testing.T) {
	for name, s := range map[string]SysColours{
		"aquatic":   {rgb(0x202020), rgb(0xFFFFFF), rgb(0x8EE3F0)},
		"desert":    {rgb(0xFFFAEF), rgb(0x3D3D3D), rgb(0x903909)},
		"dusk":      {rgb(0x2D3236), rgb(0xFFFFFF), rgb(0xA1BFDE)},
		"night sky": {rgb(0x000000), rgb(0xFFFFFF), rgb(0xD6B4FD)},
		"white":     {rgb(0xFFFFFF), rgb(0x000000), rgb(0x37006E)},
	} {
		k := HighContrast(s)
		if k.Bg != s.Window || k.Text1 != s.Text {
			t.Errorf("%s: window %v, text %v: not the system's", name, k.Bg, k.Text1)
		}
		check := func(what string, fg, bg color.NRGBA, want float64) {
			if r := Contrast(fg, bg); r < want {
				t.Errorf("%s: %s %.2f:1, want %.1f", name, what, r, want)
			}
		}
		for what, c := range map[string]color.NRGBA{"Text1": k.Text1, "Warn": k.Warn, "Crit": k.Crit, "OK": k.OK, "Hilite": k.Hilite,
			"Other": k.Other, "Overlay": k.Overlay} {
			check(what, c, k.Bg, 4.5)
		}
		seen := map[color.NRGBA]bool{}
		for _, c := range k.Series {
			check("a series", c, k.Bg, 4.5)
			seen[c] = true
		}
		if len(seen) != len(k.Series) {
			t.Errorf("%s: only %d of %d series colours differ", name, len(seen), len(k.Series))
		}
		check("text on a selected fill", k.Text1, k.Violet, 4.5)
		check("text on a tooltip", k.Text1, k.Surface3, 4.5)
		check("text on a disabled row's fill", k.Text2, k.Border, 3)
		check("a border", k.Border, k.Bg, 3)
	}
}
