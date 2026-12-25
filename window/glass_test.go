package main

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"
	"testing"

	"gioui.org/gpu/headless"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/unit"

	"usualsuspects/ui/chart"
	"usualsuspects/ui/theme"
)

// fakeAcrylic makes the window a fake HWND whose backdrop calls succeed inline, so acrylicOn turns true on the second
// frame (as backdropUI, for any test or benchmark).
func fakeAcrylic(tb testing.TB) {
	tb.Helper()
	oldApply, oldDark, oldSolid, oldGo, oldH := applyBackdrop, applyDarkMode, systemWantsSolid, goBackdrop, mainHWND.Load()
	applyBackdrop = func(uintptr, bool) error { return nil }
	applyDarkMode = func(uintptr) error { return nil }
	systemWantsSolid = func() bool { return false }
	goBackdrop = func(f func()) { f() }
	mainHWND.Store(0x1234)
	tb.Cleanup(func() {
		applyBackdrop, applyDarkMode, systemWantsSolid, goBackdrop = oldApply, oldDark, oldSolid, oldGo
		mainHWND.Store(oldH)
	})
}

var glassModes = []struct{ name, key string }{{"solid", glassSolid}, {"chrome", glassChrome}, {"panels", ""}, {"whole", glassWhole}}

// glassUI is the goldens' local overview over a fake Acrylic window in Glass mode key, settled two frames.
func glassUI(tb testing.TB, key string) *ui {
	tb.Helper()
	u, _ := localDemoUI(tb)
	fakeAcrylic(tb)
	u.settings.Glass = key
	layoutOnce(u)
	layoutOnce(u)
	return u
}

// Each Glass setting draws its level over Acrylic; without Acrylic (any fallback) every setting is solid.
func TestGlassLevels(t *testing.T) {
	want := map[string]int{glassSolid: lvlSolid, glassChrome: lvlChrome, "": lvlPanels, glassWhole: lvlWhole}
	for _, m := range glassModes {
		u := glassUI(t, m.key)
		if u.glassLvl != want[m.key] {
			t.Errorf("%s: level %d, want %d", m.name, u.glassLvl, want[m.key])
		}
		u.bd.sysSolid.Store(true) // Transparency off, Battery Saver or High Contrast
		layoutOnce(u)
		if u.glassLvl != lvlSolid || u.frameFill() != u.tok.Bg {
			t.Errorf("%s with the system wanting solid: level %d, fill %v", m.name, u.glassLvl, u.frameFill())
		}
	}
}

// seriesText is a known limit: text in a series colour on a card or a plot
// (the Events table's kinds, the Network busiest list, values over plots) is below 4.5:1 even on an opaque ground in
// solid, and stays so on Whole window's 93 % cards. Any other colour on a card must pass.
var seriesText = func() map[color.NRGBA]bool {
	k := theme.Dark()
	m := map[color.NRGBA]bool{}
	for _, c := range k.Series {
		m[c] = true
	}
	return m
}()

// Readability over the worst desktops (white, the inactive grey, saturated red and green), per mode:
//   - every text colour drawn anywhere in panels and whole keeps 4.5:1 over the scrim, the thinnest ground text can
//     sit on there (plots and cards are denser); Text3 is Text2 there and series colours turn Text1 (overGlass);
//   - chrome draws text over glass only on the bars, which onBacking limits to Text1, Warn and Crit over the Backing;
//   - in whole, Text1/Text2 keep 4.5:1 and every series line, the overlay and the highlight 3:1 over a plot.
func TestTextOverGlassPerMode(t *testing.T) {
	type use struct {
		text string
		col  color.NRGBA
		card bool
	}
	k := theme.Dark()
	scrim, plot := k.Bg, k.Surface1
	scrim.A, plot.A = scrimA, plotA
	for _, c := range []color.NRGBA{k.Text1, k.Warn, k.Crit} {
		if r := glassContrast(c, k.Backing); r < 4.5 {
			t.Errorf("chrome: %v on the Backing: %.2f < 4.5", c, r)
		}
	}
	worstText, worstLine := 99.0, 99.0
	for _, m := range glassModes[2:] {
		u := glassUI(t, m.key)
		seen := map[color.NRGBA]use{}
		colSink = func(s string, col color.NRGBA) {
			s = strings.TrimSpace(s)
			if s == "■" || s == "●" { // a colour mark beside its words, not text (the report gives its contrast)
				return
			}
			if x, ok := seen[col]; s != "" && (!ok || x.card && onCard == 0) {
				seen[col] = use{s, col, onCard > 0}
			}
		}
		for _, tab := range []string{tabLocal, tabRemote} {
			u.tab = tab
			for _, v := range viewNames {
				pickView(u.hosts[0].tab, u.hosts[1].tab, v)
				layoutOnce(u)
				layoutOnce(u)
			}
		}
		u.settings.PipelineDir = t.TempDir() // the Media pipeline sub-tab exists (no status yet)
		for _, nv := range []string{"", "media"} {
			u.settings.NetView, u.tab = nv, tabNetwork
			layoutOnce(u)
			layoutOnce(u)
		}
		u.tab = tabSettings
		layoutOnce(u)
		layoutOnce(u)
		colSink = nil
		if len(seen) < 3 {
			t.Fatalf("%s: only %d text colours seen", m.name, len(seen))
		}
		for c, x := range seen {
			if x.card { // on a plot or a table: opaque in panels, as in solid; whole is checked against its card
				if m.key != glassWhole {
					continue
				}
				switch r := glassContrast(c, k.Backing, scrim, plot); {
				case r < 4.5 && seriesText[c]:
					t.Logf("whole: %q in a series colour on a card: %.2f (the documented limit)", x.text, r)
				case r < 4.5:
					t.Errorf("whole: %q in %v on a card: %.2f < 4.5", x.text, c, r)
				}
				continue
			}
			r := glassContrast(c, k.Backing, scrim)
			worstText = min(worstText, r)
			if r < 4.5 {
				t.Errorf("%s: %q in %v over the scrim: %.2f < 4.5", m.name, x.text, c, r)
			}
		}
	}
	for n, c := range map[string]color.NRGBA{"Text1": k.Text1, "Text2": k.Text2} {
		if r := glassContrast(c, k.Backing, scrim, plot); r < 4.5 {
			t.Errorf("whole: %s on a plot: %.2f < 4.5", n, r)
		}
	}
	lines := map[string]color.NRGBA{"Overlay": k.Overlay, "Hilite": k.Hilite, "Text1": k.Text1}
	for i, c := range k.Series {
		lines[fmt.Sprintf("Series[%d]", i)] = c
	}
	for n, c := range lines {
		r := glassContrast(c, k.Backing, scrim, plot)
		worstLine = min(worstLine, r)
		if r < 3 {
			t.Errorf("whole: the %s line on a plot: %.2f < 3", n, r)
		}
	}
	t.Logf("worst: text over the scrim %.2f, a line over a whole-mode plot %.2f", worstText, worstLine)
}

// Idle cost: in every Glass mode an unchanged frame replays every chart part (records nothing), on every host view.
func TestPlotReplayGlassModes(t *testing.T) {
	size := image.Pt(1920, 1048)
	for _, m := range glassModes {
		u := glassUI(t, m.key)
		var ops op.Ops
		frame := func() {
			ops.Reset()
			u.layout(shotContext(&ops, size))
		}
		for _, tab := range []string{tabLocal, tabRemote} {
			u.tab = tab
			for _, v := range viewNames {
				pickView(u.hosts[0].tab, u.hosts[1].tab, v)
				frame()
				frame()
				before, cards := plotRecs(u), u.cards.recs
				frame()
				if n := plotRecs(u) - before; n != 0 {
					t.Errorf("%s, %s %s: an unchanged frame recorded %d parts", m.name, tab, v, n)
				}
				if n := u.cards.recs - cards; n != 0 {
					t.Errorf("%s, %s %s: an unchanged frame recorded %d card shapes", m.name, tab, v, n)
				}
			}
		}
		u.settings.PipelineDir = t.TempDir() // the Media pipeline sub-tab exists (no status yet)
		for _, c := range []struct{ tab, net string }{{tabNetwork, ""}, {tabNetwork, "media"}, {tabSettings, ""}} {
			u.tab, u.settings.NetView = c.tab, c.net
			frame()
			frame()
			cards := u.cards.recs
			frame()
			if n := u.cards.recs - cards; n != 0 {
				t.Errorf("%s, %s %q: an unchanged frame recorded %d card shapes", m.name, c.tab, c.net, n)
			}
		}
	}
}

// The Network tab's bottom strip and the Media pipeline's boxes are cards from Panels on, like the plots: drawn
// through the card cache (rounded, soft, translucent in whole), and plain rectangles below.
func TestNetworkBoxesAreCards(t *testing.T) {
	for _, m := range glassModes {
		u := glassUI(t, m.key)
		u.settings.PipelineDir = t.TempDir()
		for _, net := range []string{"", "media"} {
			u.tab, u.settings.NetView = tabNetwork, net
			layoutOnce(u)
			layoutOnce(u)
			boxes := 0
			for k := range u.cards.cur {
				if k.col.R == u.tok.Surface1.R && k.col.G == u.tok.Surface1.G && k.size.Y > 220 && k.size.Y < 245 { // a box body: the 250-dp strip less its title
					boxes++
				}
			}
			want := map[string]int{"": 2, "media": 2}[net]
			if net == "media" && addon.Box != "" { // an add-on's third box
				want++
			}
			if m.key == glassSolid || m.key == glassChrome {
				want = 0
			}
			if boxes != want {
				t.Errorf("%s, Network %q: %d box cards, want %d", m.name, net, boxes, want)
			}
		}
	}
}

// The soft fade plus a plot card's corner margin stays inside the 8 dp a plot keeps free (chartFrame's right margin)
// at every scale: the fade is clamped where 6 dp would overreach (125 %).
func TestSoftFadeWithinMargin(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 1.5, 1.75, 2} {
		gtx := layout.Context{Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale}}
		ext, w := plotCardMargins(gtx, true)
		if ext+w > gtx.Dp(8) || w < gtx.Dp(softDp)-1 {
			t.Errorf("x%v: corner margin %d + fade %d px against 8 dp = %d px (fade %d dp = %d px)", scale, ext, w, gtx.Dp(8), softDp, gtx.Dp(softDp))
		}
		if _, w := plotCardMargins(gtx, false); w != 0 {
			t.Errorf("x%v: hard edges fade %d px", scale, w)
		}
	}
}

// overGlass keeps its contrast verdicts per colour and drops them when the glass level changes.
func TestOverGlassMemo(t *testing.T) {
	u := glassUI(t, "")
	k := u.tok
	for range 3 {
		if u.overGlass(k.Series[1]) != k.Text1 || u.overGlass(k.Text2) != k.Text2 {
			t.Fatal("panels: wrong colours")
		}
	}
	if ok, seen := u.glassOK[k.Series[1]]; !seen || ok {
		t.Fatalf("memo for Series[1]: %v %v", ok, seen)
	}
	if ok := u.glassOK[k.Text2]; !ok {
		t.Fatal("memo for Text2: not kept as passing")
	}
	u.settings.Glass = glassChrome
	layoutOnce(u)
	if len(u.glassOK) != 0 || u.overGlass(k.Series[1]) != k.Series[1] {
		t.Fatalf("chrome: memo %d, colour %v", len(u.glassOK), u.overGlass(k.Series[1]))
	}
}

// A soft card (the cards' own colours: Surface1 and Bg, opaque and at plotA) on the frame: inside it is a plain fill of
// its colour within one level (the fade never thins the ground under data; the rings' alphas round), and outside it
// falls by at most a few levels per pixel (one ring per pixel: no bands) to the frame's colour within the fade width,
// at 100, 125 and 150 %. (Gio blends in linear light, so a light colour fading over black would drop steeply at its
// tail; no card is light.)
func TestSoftCardFade(t *testing.T) {
	size := image.Pt(200, 120)
	w, err := headless.NewWindow(size.X, size.Y)
	if err != nil {
		t.Skipf("no headless renderer: %v", err)
	}
	defer w.Release()
	shot := func(f func(ops *op.Ops)) *image.RGBA {
		var ops op.Ops
		paint.Fill(&ops, color.NRGBA{0x60, 0x40, 0x80, 255}) // lighter than any card: the fade shows
		f(&ops)
		if err := w.Frame(&ops); err != nil {
			t.Fatal(err)
		}
		img := image.NewRGBA(image.Rectangle{Max: size})
		w.Screenshot(img)
		return img
	}
	r := image.Rect(40, 30, 160, 90)
	k := theme.Dark()
	s1a, bga := k.Surface1, k.Bg
	s1a.A, bga.A = plotA, plotA
	for _, col := range []color.NRGBA{k.Surface1, k.Bg, s1a, bga} {
		plain := shot(func(ops *op.Ops) { chart.FillRect(ops, r, col) })
		for _, px := range []int{6, 8, 9} { // softDp at 100, 125 and 150 %
			var c cardCache
			soft := shot(func(ops *op.Ops) { c.draw(ops, r.Min, cardKey{size: r.Size(), w: px, col: col}) })
			for _, p := range []image.Point{{41, 31}, {100, 60}, {159, 89}, {40, 60}} {
				if a, b := soft.RGBAAt(p.X, p.Y), plain.RGBAAt(p.X, p.Y); absDiff(a.R, b.R) > 1 || absDiff(a.G, b.G) > 1 || absDiff(a.B, b.B) > 1 {
					t.Errorf("%v w %d: inside at %v %v, a plain fill %v", col, px, p, a, b)
				}
			}
			in, out := int(soft.RGBAAt(r.Max.X-1, 60).G), int(soft.RGBAAt(r.Max.X+px+1, 60).G)
			if out != int(shot(func(*op.Ops) {}).RGBAAt(r.Max.X+px+1, 60).G) {
				t.Errorf("%v w %d: the fade reaches past its width", col, px)
			}
			prev, maxStep := in, (out-in)*3/(2*px)+2 // 1.5 times the even step (linear-light blending); 2-px rings take 2
			for x := r.Max.X; x <= r.Max.X+px; x++ {
				g := int(soft.RGBAAt(x, 60).G)
				if g < prev || g-prev > maxStep {
					t.Errorf("%v w %d: fade at x+%d: %d after %d (step limit %d)", col, px, x-r.Max.X, g, prev, maxStep)
				}
				prev = g
			}
		}
	}
}

func absDiff(a, b uint8) int { return max(int(a), int(b)) - min(int(a), int(b)) }

// Rounded cards: from panels on, a plot's card keeps every pixel of the plot on its full ground (the corner arcs pass
// outside the plot's corners) and is rounded beyond them; at 100, 125 and 150 %, soft edges on and off. Below panels
// the plot ground is the plain rectangle it was.
func TestRoundedCardKeepsPlotCorners(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	size := image.Pt(220, 140)
	w, err := headless.NewWindow(size.X, size.Y)
	if err != nil {
		t.Skipf("no headless renderer: %v", err)
	}
	defer w.Release()
	oldScale := shotScale
	t.Cleanup(func() { shotScale = oldScale })
	u := newUI(newStore())
	under := color.NRGBA{0x60, 0x40, 0x80, 255}
	r := image.Rect(50, 40, 170, 100)
	for _, scale := range []float32{1, 1.25, 1.5} {
		shotScale = scale
		for _, lvl := range []int{lvlChrome, lvlPanels} {
			for _, hard := range []bool{false, true} {
				u.glassLvl, u.settings.HardEdges = lvl, hard
				var ops op.Ops
				paint.Fill(&ops, under)
				u.plotGround(shotContext(&ops, size), r, u.tok.Surface1)
				if err := w.Frame(&ops); err != nil {
					t.Fatal(err)
				}
				img := image.NewRGBA(image.Rectangle{Max: size})
				w.Screenshot(img)
				ground := img.RGBAAt(110, 70)
				for _, p := range []image.Point{r.Min, {r.Max.X - 1, r.Min.Y}, {r.Min.X, r.Max.Y - 1}, r.Max.Sub(image.Pt(1, 1))} {
					if c := img.RGBAAt(p.X, p.Y); c != ground {
						t.Errorf("x%v level %d hard %v: plot corner %v is %v, not the ground %v", scale, lvl, hard, p, c, ground)
					}
				}
				e := int(math.Ceil(float64(shotContext(&ops, size).Dp(cardDp)) * (1 - math.Sqrt2/2)))
				if lvl < lvlPanels { // the plain rectangle: the frame shows right outside it
					if c := img.RGBAAt(r.Min.X-1, r.Min.Y-1); c != img.RGBAAt(5, 5) {
						t.Errorf("x%v chrome: outside the plot's corner %v", scale, c)
					}
				} else if c := img.RGBAAt(r.Min.X-e, r.Min.Y-e); c == ground {
					t.Errorf("x%v hard %v: the card's corner %v is square", scale, hard, c)
				}
			}
		}
	}
}
