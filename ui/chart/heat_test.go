package chart

import (
	"image/color"
	"math"
	"testing"
)

// Colour helpers copied from ui/theme/theme_test.go (CIEDE2000, Sharma et al. 2005).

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

func hueOf(c color.NRGBA) float64 {
	r, g, b := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	mx, mn := math.Max(r, math.Max(g, b)), math.Min(r, math.Min(g, b))
	if mx == mn {
		return 0
	}
	d := mx - mn
	var h float64
	switch mx {
	case r:
		h = math.Mod((g-b)/d, 6)
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	if h *= 60; h < 0 {
		h += 360
	}
	return h
}

func relLum(c color.NRGBA) float64 {
	return 0.2126*linear(c.R) + 0.7152*linear(c.G) + 0.0722*linear(c.B)
}

// TestHeatRampMonotone: the heat ramp gets lighter at every stop, stays in violet/magenta/red hues (no blue, green,
// yellow or orange; the darkest stop may be a near-black violet), and its top stop is a saturated colour, distinguishable
// from Warn and Crit.
func TestHeatRampMonotone(t *testing.T) {
	for i, st := range heatStops {
		if i > 0 && relLum(st.c) <= relLum(heatStops[i-1].c) {
			t.Errorf("stop %d %v: luminance %.4f is not above stop %d (%.4f)", i, st.c, relLum(st.c), i-1, relLum(heatStops[i-1].c))
		}
		if h := hueOf(st.c); h > 15 && h < 260 {
			t.Errorf("stop %d %v: hue %.0f is outside the series hues [260,360] and [0,15]", i, st.c, h)
		}
	}
	prev := -1.0
	for l := uint8(1); l <= HeatLevels; l++ { // the interpolated levels must not dip either
		if y := relLum(HeatColour(l)); y < prev {
			t.Errorf("level %d dips in luminance", l)
		} else {
			prev = y
		}
	}
	top := heatStops[len(heatStops)-1].c
	for n, st := range map[string]color.NRGBA{"Warn": {0xCC, 0xCC, 0xCC, 255}, "Crit": {0xFF, 0xFF, 0xFF, 255}} {
		if d := deltaE2000(labOf(top), labOf(st)); d < 20 { // as far as a series: a hot cell must not read as an alert
			t.Errorf("top stop %v vs %s: dE2000 %.1f < 20", top, n, d)
		}
	}
	// No near-white top: white and light grey are reserved for alerts.
	r, g, b := float64(top.R)/255, float64(top.G)/255, float64(top.B)/255
	mx, mn := math.Max(r, math.Max(g, b)), math.Min(r, math.Min(g, b))
	if l := (mx + mn) / 2; (mx-mn)/(1-math.Abs(2*l-1)) < 0.30 {
		t.Errorf("top stop %v: saturation below 0.30", top)
	}
}
