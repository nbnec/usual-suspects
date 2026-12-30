package main

import (
	"image/color"
	"maps"
	"slices"
	"testing"

	"usualsuspects/ui/chart"
	"usualsuspects/ui/theme"
)

// With High Contrast on, every view draws in the contrast theme: the system's window colour, every text at 4.5:1 or
// more on it. Off again, the palette is the dark one, and a chart's built stack doesn't keep the theme's colours.
func TestHighContrastWindow(t *testing.T) {
	was := contrastTheme
	t.Cleanup(func() { contrastTheme, darkTok = was, theme.Dark() })
	on := &theme.SysColours{Window: color.NRGBA{255, 250, 239, 255}, Text: color.NRGBA{61, 61, 61, 255}, Highlight: color.NRGBA{144, 57, 9, 255}}
	contrastTheme = func() *theme.SysColours { return on }
	u, _ := localDemoUI(t)
	frames := 0
	u.invalidate = func() { frames++ }
	layoutOnce(u)
	u.pollBackdrop()
	u.pollBackdrop()
	if frames != 1 {
		t.Errorf("the poll asked for %d frames, want 1: only on a change", frames)
	}
	views := func(what string, seen func(s string, c color.NRGBA)) {
		colSink = seen
		defer func() { colSink = nil }()
		for _, tab := range []string{tabLocal, tabRemote, tabNetwork, tabSettings} {
			u.tab = tab
			for _, v := range viewNames {
				if tab == tabLocal || tab == tabRemote {
					pickView(u.hosts[0].tab, u.hosts[1].tab, v)
				}
				layoutOnce(u)
				layoutOnce(u)
			}
		}
	}
	layoutOnce(u)
	if u.frameFill() != on.Window || u.th.Palette.Fg != on.Text || u.mth.Palette.Bg != on.Window {
		t.Fatalf("fill %v, palettes %v and %v: not the contrast theme's", u.frameFill(), u.th.Palette, u.mth.Palette)
	}
	n := 0
	views("on", func(s string, c color.NRGBA) {
		n++
		if r := theme.Contrast(c, on.Window); r < 4.5 {
			t.Errorf("%q in %v: %.2f:1 on the window", s, c, r)
		}
	})
	if n < 500 {
		t.Fatalf("only %d texts seen", n)
	}
	// the built stacks of a chart view that stays on screen follow both switches
	s := u.hosts[1].tab
	u.tab, s.lview = tabLocal, lvOverview
	layoutOnce(u)
	layers := func() (cs []color.NRGBA) {
		for _, k := range slices.Sorted(maps.Keys(s.stacks)) {
			for _, l := range s.stacks[k].layers {
				cs = append(cs, l.Colour)
			}
		}
		return cs
	}
	light := layers()
	if low, high := theme.Contrast(u.heatColour(1), on.Window), theme.Contrast(u.heatColour(chart.HeatLevels), on.Window); low > high {
		t.Errorf("heat strip on a light ground: an idle cell stands out more (%.1f:1) than a full one (%.1f:1)", low, high)
	}
	contrastTheme = func() *theme.SysColours { return nil }
	u.pollBackdrop()
	layoutOnce(u)
	if dark := layers(); len(dark) == 0 || slices.Equal(dark, light) {
		t.Errorf("%d built layers kept the contrast theme's colours", len(dark))
	}
	if u.heatColour(1) != chart.HeatColour(1) {
		t.Error("the heat strip changed on the dark palette")
	}
	dark := map[color.NRGBA]bool{}
	k := theme.Dark()
	for _, c := range append(k.Series[:], k.Text1, k.Text2, k.Text3, k.Warn, k.Crit, k.OK, k.Hilite, k.Other, k.Overlay) {
		dark[c] = true
	}
	views("off", func(s string, c color.NRGBA) {
		if !dark[c] {
			t.Errorf("%q in %v after High Contrast went off: not a dark-palette colour", s, c)
		}
	})
}
