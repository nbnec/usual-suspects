package main

import (
	"image"
	"testing"

	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"golang.org/x/image/math/fixed"

	"usualsuspects/ui/theme"
)

// glyphText has fractional advances in Plex Sans and more than the 32 glyphs widget.Label paints per chunk.
const glyphText = "Laptop 12:00 CPU 37 % GPU 41 C Memory 18.4 GiB of 31.7 GiB used, swap 2.3 GiB"

// shapeLine shapes s as widget.Label does (LayoutString, then NextGlyph) at bodySp and the given px per sp.
func shapeLine(sh *text.Shaper, face font.Typeface, scale float32, s string) []text.Glyph {
	m := unit.Metric{PxPerDp: scale, PxPerSp: scale}
	sh.LayoutString(text.Parameters{Font: font.Font{Typeface: face}, PxPerEm: fixed.I(m.Sp(bodySp)), MaxWidth: 1 << 20}, s)
	var gs []text.Glyph
	for g, ok := sh.NextGlyph(); ok; g, ok = sh.NextGlyph() {
		gs = append(gs, g)
	}
	return gs
}

// Every glyph's X lands on a whole pixel at 100, 125 and 150 % (Gio patch 2): the pen position is rounded, not each
// advance, so glyph i sits at round(unpatched X); each glyph ends where the next starts, and the line keeps its exact
// unpatched right edge, so label widths (and every layout measured from them) do not change.
func TestGlyphXWholePixel(t *testing.T) {
	sh, face := theme.Shaper(theme.PlexSans, theme.Regular)
	was := text.WholePixelGlyphs.Load()
	t.Cleanup(func() { text.WholePixelGlyphs.Store(was) })
	for _, scale := range []float32{1, 1.25, 1.5} {
		text.WholePixelGlyphs.Store(false)
		raw := shapeLine(sh, face, scale, glyphText)
		text.WholePixelGlyphs.Store(true)
		gs := shapeLine(sh, face, scale, glyphText)
		if len(gs) != len(raw) || len(gs) <= 32 {
			t.Fatalf("scale %v: %d glyphs, unpatched %d (want the same, more than 32)", scale, len(gs), len(raw))
		}
		frac := 0
		for _, g := range raw {
			if g.X&63 != 0 {
				frac++
			}
		}
		if frac == 0 {
			t.Fatalf("scale %v: the unpatched glyphs are already whole pixels: the test text proves nothing", scale)
		}
		for i, g := range gs {
			if g.X&63 != 0 || (i < len(gs)-1 && (g.X+g.Advance) != gs[i+1].X) {
				t.Fatalf("scale %v glyph %d: X %v, right edge %v (want a whole pixel, meeting the next glyph)", scale, i, g.X, g.X+g.Advance)
			}
			if want := fixed.I(raw[i].X.Round()); g.X != want {
				t.Fatalf("scale %v glyph %d: X %v, want round(%v) = %v (pen rounded, not advances)", scale, i, g.X, raw[i].X, want)
			}
		}
		end, rawEnd := gs[len(gs)-1].X+gs[len(gs)-1].Advance, raw[len(raw)-1].X+raw[len(raw)-1].Advance
		t.Logf("scale %v: %d glyphs (%d fractional unpatched), right edge %v, unpatched %v", scale, len(gs), frac, end, rawEnd)
		if end != rawEnd {
			t.Fatalf("scale %v: right edge %v, unpatched %v (want the same)", scale, end, rawEnd)
		}
	}
}

// The filter boxes are widget.Editors: with whole-pixel glyphs the caret at each rune boundary sits on the glyph's X
// (whole pixels; after the last glyph, on the line's exact end), so the caret and selection never drift from the text.
func TestEditorCaretMatchesGlyphs(t *testing.T) {
	sh, face := theme.Shaper(theme.PlexSans, theme.Regular)
	const s = "Laptop 12:00 CPU 37 % GPU 41 C"
	for _, scale := range []float32{1, 1.25, 1.5} {
		gs := shapeLine(sh, face, scale, s)
		var ed widget.Editor
		ed.SingleLine = true
		ed.SetText(s)
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale}, Constraints: layout.Constraints{Max: image.Pt(4000, 200)}}
		for i := 0; i <= len(gs); i++ {
			ed.SetCaret(i, i)
			ops.Reset()
			ed.Layout(gtx, sh, font.Font{Typeface: face}, bodySp, op.CallOp{}, op.CallOp{})
			x := ed.CaretCoords().X
			want := gs[min(i, len(gs)-1)].X
			if i == len(gs) {
				want += gs[i-1].Advance
			}
			if x != float32(want)/64 || (i < len(gs) && x != float32(int(x))) {
				t.Fatalf("scale %v rune %d: caret X %v, glyph X %v (want equal, whole pixels)", scale, i, x, float32(want)/64)
			}
		}
	}
}
