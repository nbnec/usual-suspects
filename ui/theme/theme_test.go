package theme

import (
	"fmt"
	"image/color"
	"math"
	"reflect"
	"runtime"
	"testing"
	"unicode"

	"gioui.org/font"
	"gioui.org/font/gofont"
	"gioui.org/text"
	gotext "github.com/go-text/typesetting/font"
	"golang.org/x/image/math/fixed"
)

// shape lays s out in face and returns its glyphs.
func shape(sh *text.Shaper, face font.Typeface, s string) []text.Glyph {
	sh.LayoutString(text.Parameters{Font: font.Font{Typeface: face}, PxPerEm: fixed.I(16), MaxWidth: 1 << 20}, s)
	var gs []text.Glyph
	for g, ok := sh.NextGlyph(); ok; g, ok = sh.NextGlyph() {
		gs = append(gs, g)
	}
	return gs
}

// gid and faceIdx unpack a GlyphID (gioui.org/text/shaper.go:603-631): glyph in the low 32 bits, face index in the top 16.
func gid(g text.Glyph) uint32  { return uint32(g.ID) }
func faceIdx(g text.Glyph) int { return int(uint64(g.ID) >> 48) }

func noMissing(t *testing.T, name, s string, gs []text.Glyph) {
	t.Helper()
	if len(gs) == 0 {
		t.Errorf("%s: %q shaped to no glyphs", name, s)
	}
	for i, g := range gs {
		if gid(g) == 0 {
			t.Errorf("%s: %q glyph %d is missing (glyph ID 0)", name, s, i)
		}
	}
}

func TestTokensContrast(t *testing.T) {
	if c := Contrast(color.NRGBA{A: 255}, color.NRGBA{255, 255, 255, 255}); c < 20.99 || c > 21.01 {
		t.Fatalf("Contrast(black, white) = %.3f, want 21", c)
	}
	k := Dark()
	check := func(name string, fg color.NRGBA, min float64, bgs map[string]color.NRGBA) {
		for bn, bg := range bgs {
			if c := Contrast(fg, bg); c < min {
				t.Errorf("%s on %s: %.2f < %.1f", name, bn, c, min)
			}
		}
	}
	all := map[string]color.NRGBA{"Bg": k.Bg, "Surface1": k.Surface1, "Surface2": k.Surface2, "Surface3": k.Surface3}
	check("Text1", k.Text1, 4.5, all)
	check("Text2", k.Text2, 4.5, all)
	check("Text3", k.Text3, 4.5, map[string]color.NRGBA{"Bg": k.Bg, "Surface1": k.Surface1, "Surface2": k.Surface2})
	for i, s := range k.Series {
		check("Series["+string(rune('0'+i))+"]", s, 3.0, map[string]color.NRGBA{"Bg": k.Bg, "Surface1": k.Surface1})
	}
	check("Warn", k.Warn, 4.5, map[string]color.NRGBA{"Bg": k.Bg})
	check("Crit", k.Crit, 4.5, map[string]color.NRGBA{"Bg": k.Bg})
	if k.LineThin != 1 || k.LineNormal != 1.5 {
		t.Errorf("lines = %v, %v; want 1, 1.5", k.LineThin, k.LineNormal)
	}
}

func TestBundledFontsTabularAndCyrillic(t *testing.T) {
	for _, f := range []Family{PlexSans, NotoSans, Roboto} {
		var width [2]fixed.Int26_6
		for i, w := range []Weight{Regular, Light} {
			name := string(f) + " " + string(w)
			sh, face := Shaper(f, w)
			digits := shape(sh, face, "0123456789")
			if len(digits) != 10 {
				t.Fatalf("%s: %d digit glyphs, want 10", name, len(digits))
			}
			for _, g := range digits {
				if g.Advance != digits[0].Advance {
					t.Errorf("%s: digit advances differ: %v vs %v", name, g.Advance, digits[0].Advance)
				}
			}
			cyr := shape(sh, face, "Жж")
			noMissing(t, name, "Жж", cyr)
			// Face 0 is the first collection face: the bundled file shaped it, not a system fallback.
			for _, g := range append(digits, cyr...) {
				if faceIdx(g) != 0 {
					t.Errorf("%s: glyph shaped by face %d, want the bundled face 0", name, faceIdx(g))
				}
			}
			for _, g := range shape(sh, face, "Hamburgefonstiv") {
				width[i] += g.Advance
			}
			mono := shape(sh, MonoTypeface(f), "0")
			if len(mono) != 1 || faceIdx(mono[0]) != 1 {
				t.Errorf("%s: mono %q did not resolve to the bundled mono face 1", name, MonoTypeface(f))
			}
		}
		if width[0] == width[1] {
			t.Errorf("%s: Light shapes as wide as Regular (%v): the Light file is not in use", f, width[0])
		}
	}
}

func TestSymbolsRender(t *testing.T) {
	const s = "■ⓘ▲▸▾●┄▶→↑↓◐✓⚙◆×·"
	for _, f := range []Family{PlexSans, NotoSans, Roboto, System} {
		sh, face := Shaper(f, Regular)
		noMissing(t, string(f), s, shape(sh, face, s))
	}
}

// noCyr hides Cyrillic from a cmap, so a face lacks the script.
type noCyr struct{ gotext.Cmap }

func (c noCyr) Lookup(r rune) (gotext.GID, bool) {
	if unicode.Is(unicode.Cyrillic, r) {
		return 0, false
	}
	return c.Cmap.Lookup(r)
}
func (c noCyr) Iter() gotext.CmapIter { return noCyrIter{c.Cmap.Iter()} }

type noCyrIter struct{ gotext.CmapIter }

func (it noCyrIter) Next() bool {
	for it.CmapIter.Next() {
		if r, _ := it.Char(); !unicode.Is(unicode.Cyrillic, r) {
			return true
		}
	}
	return false
}

type testFace struct{ f *gotext.Face }

func (t testFace) Face() *gotext.Face { return t.f }

func TestSystemFontFallsBack(t *testing.T) {
	if _, face := Shaper("Comic Sans", Regular); face != typeface(families[PlexSans][0]) {
		t.Errorf("unknown family face = %q, want the Plex Sans default", face)
	}
	if got := MonoTypeface("Comic Sans"); got != MonoTypeface(PlexSans) {
		t.Errorf("unknown family mono = %q, want Plex Mono", got)
	}
	fnt := *gofont.Regular()[0].Face.Face().Font
	fnt.Cmap = noCyr{fnt.Cmap}
	sys := text.FontFace{Font: font.Font{Typeface: systemFace}, Face: testFace{gotext.NewFace(&fnt)}}
	const s = "Москва 1979"
	for _, w := range []Weight{Regular, Light} { // System has no Light: both shape alike
		sh, face := shaper(System, w, []text.FontFace{sys})
		if face != systemFace {
			t.Errorf("System %s face = %q, want %q", w, face, systemFace)
		}
		gs := shape(sh, face, s)
		noMissing(t, "System "+string(w), s, gs)
		// The injected "system" face 0 stays primary for what it covers; Cyrillic falls back to the bundled default, face 1.
		for i, g := range gs {
			want := 1
			if i == 6 {
				continue // the space may join either run
			} else if i > 6 {
				want = 0
			}
			if faceIdx(g) != want {
				t.Errorf("System %s: %q glyph %d shaped by face %d, want %d", w, s, i, faceIdx(g), want)
			}
		}
	}
}

// TestSystemFontPrimary pins the production System path: Latin comes from a system face (index 2 and up, loaded on
// demand), not from the bundled Plex (0) or Cascadia (1). Windows only: elsewhere the OS UI font may be missing.
func TestSystemFontPrimary(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("system-ui resolves to Segoe UI only on Windows")
	}
	sh, face := Shaper(System, Regular)
	if gs := shape(sh, face, "A"); len(gs) != 1 || faceIdx(gs[0]) < 2 {
		t.Errorf("System %q shaped \"A\" with a bundled face, want a system face", face)
	}
}

// --- palette v2 helpers: CIEDE2000 and Machado 2009 colour-vision simulation (no dependency) ---

func linear(v uint8) float64 {
	s := float64(v) / 255
	if s <= 0.04045 {
		return s / 12.92
	}
	return math.Pow((s+0.055)/1.055, 2.4)
}

func toLab(r, g, b float64) [3]float64 { // linear sRGB -> CIE L*a*b* (D65)
	x := 0.4124564*r + 0.3575761*g + 0.1804375*b
	y := 0.2126729*r + 0.7151522*g + 0.0721750*b
	z := 0.0193339*r + 0.1191920*g + 0.9503041*b
	f := func(t float64) float64 {
		if t > 216.0/24389 {
			return math.Cbrt(t)
		}
		return (24389.0/27*t + 16) / 116
	}
	fx, fy, fz := f(x/0.95047), f(y), f(z/1.08883)
	return [3]float64{116*fy - 16, 500 * (fx - fy), 200 * (fy - fz)}
}

func labOf(c color.NRGBA) [3]float64 { return toLab(linear(c.R), linear(c.G), linear(c.B)) }

// deltaE2000 is the CIEDE2000 colour difference (Sharma, Wu, Dalal 2005), kL = kC = kH = 1.
func deltaE2000(a, b [3]float64) float64 {
	rad := func(d float64) float64 { return d * math.Pi / 180 }
	deg := func(r float64) float64 { return r * 180 / math.Pi }
	c1, c2 := math.Hypot(a[1], a[2]), math.Hypot(b[1], b[2])
	cm7 := math.Pow((c1+c2)/2, 7)
	g := 0.5 * (1 - math.Sqrt(cm7/(cm7+math.Pow(25, 7))))
	a1, a2 := (1+g)*a[1], (1+g)*b[1]
	cp1, cp2 := math.Hypot(a1, a[2]), math.Hypot(a2, b[2])
	hue := func(y, x float64) float64 {
		if x == 0 && y == 0 {
			return 0
		}
		h := deg(math.Atan2(y, x))
		if h < 0 {
			h += 360
		}
		return h
	}
	h1, h2 := hue(a[2], a1), hue(b[2], a2)
	dL, dC := b[0]-a[0], cp2-cp1
	var dh float64
	if cp1*cp2 != 0 {
		dh = h2 - h1
		if dh > 180 {
			dh -= 360
		} else if dh < -180 {
			dh += 360
		}
	}
	dH := 2 * math.Sqrt(cp1*cp2) * math.Sin(rad(dh)/2)
	lm, cm := (a[0]+b[0])/2, (cp1+cp2)/2
	hm := h1 + h2
	if cp1*cp2 != 0 {
		if math.Abs(h1-h2) > 180 {
			if h1+h2 < 360 {
				hm = (h1 + h2 + 360) / 2
			} else {
				hm = (h1 + h2 - 360) / 2
			}
		} else {
			hm = (h1 + h2) / 2
		}
	}
	t := 1 - 0.17*math.Cos(rad(hm-30)) + 0.24*math.Cos(rad(2*hm)) + 0.32*math.Cos(rad(3*hm+6)) - 0.20*math.Cos(rad(4*hm-63))
	dTheta := 30 * math.Exp(-math.Pow((hm-275)/25, 2))
	cm7p := math.Pow(cm, 7)
	rc := 2 * math.Sqrt(cm7p/(cm7p+math.Pow(25, 7)))
	sl := 1 + 0.015*math.Pow(lm-50, 2)/math.Sqrt(20+math.Pow(lm-50, 2))
	sc, sh := 1+0.045*cm, 1+0.015*cm*t
	rt := -math.Sin(rad(2*dTheta)) * rc
	return math.Sqrt(math.Pow(dL/sl, 2) + math.Pow(dC/sc, 2) + math.Pow(dH/sh, 2) + rt*(dC/sc)*(dH/sh))
}

// Machado, Oliveira, Fernandes 2009, severity 1.0, applied to linear RGB.
var (
	machadoProtan = [3][3]float64{{0.152286, 1.052583, -0.204868}, {0.114503, 0.786281, 0.099216}, {-0.003882, -0.048116, 1.051998}}
	machadoDeutan = [3][3]float64{{0.367322, 0.860646, -0.227968}, {0.280085, 0.672501, 0.047413}, {-0.011820, 0.042940, 0.968881}}
)

func simulate(m [3][3]float64, c color.NRGBA) [3]float64 {
	v := [3]float64{linear(c.R), linear(c.G), linear(c.B)}
	var o [3]float64
	for i := range o {
		o[i] = math.Min(1, math.Max(0, m[i][0]*v[0]+m[i][1]*v[1]+m[i][2]*v[2]))
	}
	return toLab(o[0], o[1], o[2])
}

func hsl(c color.NRGBA) (h, s, l float64) {
	r, g, b := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	mx, mn := math.Max(r, math.Max(g, b)), math.Min(r, math.Min(g, b))
	l = (mx + mn) / 2
	if mx == mn {
		return 0, 0, l
	}
	d := mx - mn
	s = d / (1 - math.Abs(2*l-1))
	switch mx {
	case r:
		h = math.Mod((g-b)/d, 6)
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	h *= 60
	if h < 0 {
		h += 360
	}
	return
}

// seriesHue: deep reds, purples, violets and magentas only (no teal, blue, green, orange or brown).
func seriesHue(h float64) bool { return h >= 260 || h <= 15 }

// TestSeriesVioletsAndReds pins palette v4: every series is a saturated red, purple, violet or magenta, and at least
// four are violets or purples (hue 260-300), which took the teal's place.
func TestSeriesVioletsAndReds(t *testing.T) {
	violets := 0
	for i, c := range Dark().Series {
		h, s, _ := hsl(c)
		if !seriesHue(h) {
			t.Errorf("Series[%d] %v: hue %.0f is outside [260,360] and [0,15]", i, c, h)
		}
		if s < 0.30 {
			t.Errorf("Series[%d] %v: saturation %.2f < 0.30", i, c, s)
		}
		if h >= 260 && h <= 300 {
			violets++
		}
	}
	if violets < 4 {
		t.Errorf("%d violet series, want at least 4", violets)
	}
}

// TestStatusNeutralAndOrdered: light grey and white are reserved for alerts, the brighter the higher the severity:
// Warn is a neutral light grey, Crit is white.
func TestStatusNeutralAndOrdered(t *testing.T) {
	k := Dark()
	for n, c := range map[string]color.NRGBA{"Warn": k.Warn, "Crit": k.Crit} {
		if _, s, _ := hsl(c); s > 0.05 {
			t.Errorf("%s %v: saturation %.2f > 0.05, want a neutral", n, c, s)
		}
	}
	if k.Crit != rgb(0xFFFFFF) {
		t.Errorf("Crit = %v, want white", k.Crit)
	}
	if luminance(k.Crit) <= luminance(k.Warn) {
		t.Error("Crit must be brighter than Warn")
	}
	if d := deltaE2000(labOf(k.Warn), labOf(k.Crit)); d < 8 {
		t.Errorf("Warn vs Crit dE2000 %.1f < 8: the grey must read clearly dimmer than white", d)
	}
}

// TestTextTiersViolet: interface text is tinted violet so plain white and grey appear only in alerts.
func TestTextTiersViolet(t *testing.T) {
	k := Dark()
	tiers := []struct {
		n string
		c color.NRGBA
	}{{"Text1", k.Text1}, {"Text2", k.Text2}, {"Text3", k.Text3}}
	for _, tr := range tiers {
		h, s, _ := hsl(tr.c)
		if h < 260 || h > 300 || s < 0.30 {
			t.Errorf("%s %v: hue %.0f saturation %.2f, want hue in [260,300] and saturation >= 0.30", tr.n, tr.c, h, s)
		}
		for sn, st := range map[string]color.NRGBA{"Warn": k.Warn, "Crit": k.Crit} {
			if d := deltaE2000(labOf(tr.c), labOf(st)); d < 12 {
				t.Errorf("%s vs %s: dE2000 %.1f < 12, text would read as an alert", tr.n, sn, d)
			}
		}
	}
	if r := Contrast(k.Text1, k.Bg); r < 10 {
		t.Errorf("Text1 on Bg: %.2f < 10", r)
	}
	// A nudge: Text2 sits about 4 L* lighter than the old #BBA5DB (8.31 on Surface1), same hue and chroma.
	if r := Contrast(k.Text2, k.Surface1); r < 9 {
		t.Errorf("Text2 on Surface1: %.2f < 9, the sharper-text nudge is missing", r)
	}
	t.Logf("contrast on Bg/Surface1/Surface2/Surface3: Text1 %.2f/%.2f/%.2f/%.2f, Text2 %.2f/%.2f/%.2f/%.2f, Text3 %.2f/%.2f/%.2f/%.2f",
		Contrast(k.Text1, k.Bg), Contrast(k.Text1, k.Surface1), Contrast(k.Text1, k.Surface2), Contrast(k.Text1, k.Surface3),
		Contrast(k.Text2, k.Bg), Contrast(k.Text2, k.Surface1), Contrast(k.Text2, k.Surface2), Contrast(k.Text2, k.Surface3),
		Contrast(k.Text3, k.Bg), Contrast(k.Text3, k.Surface1), Contrast(k.Text3, k.Surface2), Contrast(k.Text3, k.Surface3))
}

// TestRoleColours pins the non-series roles of palette v4.
func TestRoleColours(t *testing.T) {
	k := Dark()
	minDE := func(c color.NRGBA) float64 {
		m := math.Inf(1)
		for _, s := range k.Series {
			m = math.Min(m, deltaE2000(labOf(c), labOf(s)))
		}
		return m
	}
	vsStatus := func(c color.NRGBA) float64 {
		return math.Min(deltaE2000(labOf(c), labOf(k.Warn)), deltaE2000(labOf(c), labOf(k.Crit)))
	}
	// Overlay: the light violet of host-total lines drawn over stacks (they were white).
	if h, s, _ := hsl(k.Overlay); h < 260 || h > 300 || s < 0.30 {
		t.Errorf("Overlay %v: hue %.0f saturation %.2f, want a light violet", k.Overlay, h, s)
	}
	if d := minDE(k.Overlay); d < 12 {
		t.Errorf("Overlay is dE2000 %.1f from a series, want >= 12", d)
	}
	if d := vsStatus(k.Overlay); d < 20 {
		t.Errorf("Overlay is dE2000 %.1f from a status colour, want >= 20", d)
	}
	// Other: a dim violet, darker than every series, still a visible fill.
	if _, s, _ := hsl(k.Other); s < 0.15 {
		t.Errorf("Other %v: saturation %.2f < 0.15, it reads grey", k.Other, s)
	}
	if r := Contrast(k.Other, k.Surface1); r < 3 {
		t.Errorf("Other on Surface1: %.2f < 3", r)
	}
	for i, s := range k.Series {
		if luminance(k.Other) >= luminance(s) {
			t.Errorf("Other is not darker than Series[%d]", i)
		}
	}
	// OK: the live dot, an intense bright purple.
	if h, s, _ := hsl(k.OK); h < 260 || h > 300 || s < 0.8 {
		t.Errorf("OK %v: hue %.0f saturation %.2f, want an intense purple", k.OK, h, s)
	}
	if r := Contrast(k.OK, k.Bg); r < 4.5 {
		t.Errorf("OK on Bg: %.2f < 4.5", r)
	}
	// Hilite: a bright violet/magenta outline, no cyan, white or grey.
	if h, s, _ := hsl(k.Hilite); !seriesHue(h) || s < 0.5 {
		t.Errorf("Hilite %v: hue %.0f saturation %.2f, want a bright violet or magenta", k.Hilite, h, s)
	}
	if d := minDE(k.Hilite); d < 15 {
		t.Errorf("Hilite is dE2000 %.1f from a series, want >= 15", d)
	}
	// Cursor and Pin come from the violet text tiers.
	if c := k.Cursor; (color.NRGBA{c.R, c.G, c.B, 255}) != k.Text2 {
		t.Errorf("Cursor %v is not Text2", c)
	}
	if k.Pin != k.Text1 {
		t.Errorf("Pin %v is not Text1", k.Pin)
	}
	t.Logf("min dE2000 to a series: Overlay %.1f, Other %.1f, OK %.1f, Hilite %.1f; Other on Surface1 %.2f, OK on Bg %.2f",
		minDE(k.Overlay), minDE(k.Other), minDE(k.OK), minDE(k.Hilite), Contrast(k.Other, k.Surface1), Contrast(k.OK, k.Bg))
}

// TestNoNeutralOutsideStatus: apart from the status colours (Warn, Crit), every token, surfaces included, is tinted
// (saturation >= 0.15): no white, grey or near-grey token can colour anything else.
func TestNoNeutralOutsideStatus(t *testing.T) {
	skip := map[string]bool{"Warn": true, "Crit": true}
	v := reflect.ValueOf(Dark())
	n := 0
	check := func(name string, c color.NRGBA) {
		n++
		if _, s, _ := hsl(c); s < 0.15 {
			t.Errorf("%s %v: saturation %.2f < 0.15", name, c, s)
		}
	}
	for i := range v.NumField() {
		f, name := v.Field(i), v.Type().Field(i).Name
		switch c := f.Interface().(type) {
		case color.NRGBA:
			if !skip[name] {
				check(name, c)
			}
		case [8]color.NRGBA:
			for j, s := range c {
				check(fmt.Sprintf("%s[%d]", name, j), s)
			}
		}
	}
	if n < 20 {
		t.Errorf("%d colours checked", n)
	}
}

func TestSeriesContrast(t *testing.T) {
	k := Dark()
	for i, c := range k.Series {
		for n, bg := range map[string]color.NRGBA{"Surface1": k.Surface1, "Bg": k.Bg} {
			if r := Contrast(c, bg); r < 3 {
				t.Errorf("Series[%d] on %s: %.2f < 3", i, n, r)
			}
		}
	}
}

func TestSeriesNotStatus(t *testing.T) {
	k := Dark()
	for i, c := range k.Series {
		for n, st := range map[string]color.NRGBA{"Warn": k.Warn, "Crit": k.Crit} {
			if d := deltaE2000(labOf(c), labOf(st)); d < 20 {
				t.Errorf("Series[%d] vs %s: dE2000 %.1f < 20", i, n, d)
			}
		}
	}
}

func TestDeltaE2000Reference(t *testing.T) { // Sharma et al. 2005 test pairs 1 and 3
	for _, c := range []struct {
		a, b [3]float64
		want float64
	}{
		{[3]float64{50, 2.6772, -79.7751}, [3]float64{50, 0, -82.7485}, 2.0425},
		{[3]float64{50, 2.5, 0}, [3]float64{50, 0, -2.5}, 4.3065},
	} {
		if got := deltaE2000(c.a, c.b); math.Abs(got-c.want) > 1e-3 {
			t.Errorf("dE2000(%v, %v) = %.4f, want %.4f", c.a, c.b, got, c.want)
		}
	}
}

// TestSeriesSeparation: normal vision must tell every pair apart (dE2000 >= 10). The colour-blind minima are only
// logged: colour-blind palettes are a later item.
func TestSeriesSeparation(t *testing.T) {
	s := Dark().Series
	normal, prot, deut := math.Inf(1), math.Inf(1), math.Inf(1)
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			normal = math.Min(normal, deltaE2000(labOf(s[i]), labOf(s[j])))
			prot = math.Min(prot, deltaE2000(simulate(machadoProtan, s[i]), simulate(machadoProtan, s[j])))
			deut = math.Min(deut, deltaE2000(simulate(machadoDeutan, s[i]), simulate(machadoDeutan, s[j])))
		}
	}
	adj := math.Inf(1)
	for i := range s {
		adj = math.Min(adj, deltaE2000(labOf(s[i]), labOf(s[(i+1)%len(s)])))
	}
	t.Logf("min pairwise dE2000: normal %.2f, protanopia %.2f, deuteranopia %.2f; neighbouring indices %.2f", normal, prot, deut, adj)
	if normal < 10 {
		t.Errorf("normal-vision minimum separation %.2f < 10", normal)
	}
}

func TestTextTiers(t *testing.T) {
	k := Dark()
	for n, bg := range map[string]color.NRGBA{"Bg": k.Bg, "Surface1": k.Surface1, "Surface2": k.Surface2} {
		for tn, fg := range map[string]color.NRGBA{"Text1": k.Text1, "Text2": k.Text2, "Text3": k.Text3} {
			if r := Contrast(fg, bg); r < 4.5 {
				t.Errorf("%s on %s: %.2f < 4.5", tn, n, r)
			}
		}
	}
	for tn, fg := range map[string]color.NRGBA{"Text1": k.Text1, "Text2": k.Text2} {
		if r := Contrast(fg, k.Surface3); r < 4.5 {
			t.Errorf("%s on Surface3: %.2f < 4.5", tn, r)
		}
	}
	if r := Contrast(k.Text3, k.Surface3); r >= 4.5 {
		t.Errorf("Text3 on Surface3 is %.2f; the rule says it stays below 4.5 (do not put Text3 text on Surface3)", r)
	}
}

// blendOver composites c over an opaque colour in sRGB values.
func blendOver(c, under color.NRGBA) color.NRGBA {
	a := float64(c.A) / 255
	mix := func(f, b uint8) uint8 { return uint8(math.Round(float64(f)*a + float64(b)*(1-a))) }
	return color.NRGBA{mix(c.R, under.R), mix(c.G, under.G), mix(c.B, under.B), 255}
}

// Text over the window's Acrylic backing (window backdrop.go): Backing composited over the worst light backdrops, pure
// white and the flat grey DWM paints while the window is inactive (measured), keeps Text1, Warn and Crit at
// 4.5:1 or more. The blend is in sRGB values, which matched screen captures within one level.
func TestTextOverAcrylicBacking(t *testing.T) {
	k := Dark()
	for bn, under := range map[string]color.NRGBA{"white": {255, 255, 255, 255}, "inactive grey": {215, 211, 218, 255}} {
		bg := blendOver(k.Backing, under)
		for n, fg := range map[string]color.NRGBA{"Text1": k.Text1, "Warn": k.Warn, "Crit": k.Crit} {
			if c := Contrast(fg, bg); c < 4.5 {
				t.Errorf("%s on Backing over %s (%v): %.2f < 4.5", n, bn, bg, c)
			}
		}
	}
}

// TestTextOverGlass: Surface3 at alpha 230 (menus, tooltips, the Display panel) over every series colour, Overlay, Hilite
// and white keeps Text1 and Text2 at 4.5:1 or more.
func TestTextOverGlass(t *testing.T) {
	k := Dark()
	glass := k.Surface3
	glass.A = 230
	unders := map[string]color.NRGBA{"Overlay": k.Overlay, "Hilite": k.Hilite, "white": {255, 255, 255, 255}}
	for i, c := range k.Series {
		unders[fmt.Sprintf("Series[%d]", i)] = c
	}
	worst := map[string]float64{"Text1": 99, "Text2": 99}
	for un, under := range unders {
		bg := blendOver(glass, under)
		for n, fg := range map[string]color.NRGBA{"Text1": k.Text1, "Text2": k.Text2} {
			r := Contrast(fg, bg)
			worst[n] = math.Min(worst[n], r)
			if r < 4.5 {
				t.Errorf("%s on Surface3@230 over %s (%v): %.2f < 4.5", n, un, bg, r)
			}
		}
	}
	t.Logf("worst case: Text1 %.2f, Text2 %.2f", worst["Text1"], worst["Text2"])
}
