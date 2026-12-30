// The window's backdrop: Acrylic where the system allows it, else solid. With Acrylic on, Gio clears each
// frame to transparent (the patched app.TransparentClear) and the window's own fill is the translucent Backing, so the
// tab bar, top bar, status strip and gutters show the blurred desktop. How much more shows it is settings.Glass
// (frameGlass): chrome keeps charts, tables and panels on opaque grounds; panels lays the panels and the gaps between
// charts on a light scrim and keeps plots and tables opaque; whole also turns plots and tables translucent. Text over
// the bare backing is Text1 only (onBacking); over the scrim Text3 becomes Text2 and colours that fail 4.5:1 become
// Text1 (overGlass). The platform calls are in backdrop_windows.go/_other.go.
package main

import (
	"image"
	"image/color"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget/material"

	"usualsuspects/ui/chart"
	"usualsuspects/ui/theme"
)

// settings.Glass: "" (the default) is Panels.
const (
	glassSolid  = "solid"  // Off: solid colour
	glassChrome = "chrome" // Top bars only: the earlier look
	glassWhole  = "whole"  // Whole window
)

// The Glass dropdown (Display panel): one entry per (Glass, HardEdges) pair that matters. Off and Top bars only leave
// hard_edges as it is, so picking Off and back to Panels keeps the user's edge choice.
var (
	glassNames = [...]string{"Off — solid colour", "Top bars only", "Panels, soft edges", "Panels, hard edges", "Whole window, soft edges", "Whole window, hard edges"}
	glassKeys  = [...]string{glassSolid, glassChrome, "panels-soft", "panels-hard", "whole-soft", "whole-hard"}
)

// glassText is the Display row's tooltip.
const glassText = "Glass shows the blurred desktop (Acrylic) while Usual Suspects is focused, on Windows 11 24H2. The window turns solid with Transparency effects off, in Battery Saver and in High Contrast."

// glassKey is the dropdown entry for the stored settings.
func glassKey(glass string, hard bool) string {
	switch glass {
	case glassSolid, glassChrome:
		return glass
	case glassWhole:
		return map[bool]string{false: "whole-soft", true: "whole-hard"}[hard]
	}
	return map[bool]string{false: "panels-soft", true: "panels-hard"}[hard]
}

// setGlass stores a glassKeys entry; solid and chrome leave HardEdges alone.
func (st *settings) setGlass(key string) {
	switch key {
	case glassSolid, glassChrome:
		st.Glass = key
	default:
		g, edge, _ := strings.Cut(key, "-")
		st.Glass, st.HardEdges = map[string]string{"panels": "", "whole": glassWhole}[g], edge == "hard"
	}
}

// The glass a frame draws (frameGlass), in order of how much of the window shows the desktop.
const (
	lvlSolid = iota
	lvlChrome
	lvlPanels
	lvlWhole
)

const (
	// scrimA: Bg at this alpha over the Backing under panels and gaps (panels, whole). Bare Backing keeps only Text1
	// at 4.5:1 over a white desktop (Text2 3.75); the scrim (78 % composite) lifts Text2 to 4.9 there.
	scrimA = 64
	// plotA: plot and table grounds in whole. Over the scrim it keeps every series line at 3:1 or more over white
	// (3.12; 170 would just pass at 3.05); a value of 110 left Series[1] at 2.25.
	plotA = 180
)

// goBackdrop runs a backdrop request off the UI goroutine (the DWM call must not run inline, as SetWindowPos); tests
// run it inline.
var goBackdrop = func(f func()) { go f() }

type backdropState struct {
	hwnd     uintptr                          // the window the last request went to
	want     bool                             // that request asked for Acrylic
	seq      atomic.Int64                     // the newest request; an older one finishing late changes nothing
	okSeq    atomic.Int64                     // the request whose Acrylic the system accepted; Acrylic shows only while it is the newest (seq)
	sysSolid atomic.Bool                      // systemWantsSolid's last answer (pollBackdrop)
	hc       atomic.Pointer[theme.SysColours] // the contrast theme's colours, nil with High Contrast off (pollBackdrop)
	mu       sync.Mutex                       // one DWM request at a time, in request order
}

// syncBackdrop asks the window for the backdrop the setting and the system want, once per change (a refusal is not
// retried every frame). Called at the top of each layout; no window (a -shot run, tests without a fake) asks nothing.
func (u *ui) syncBackdrop() {
	b := &u.bd
	h := mainHWND.Load()
	want := h != 0 && u.settings.Glass != glassSolid && !b.sysSolid.Load()
	if h == b.hwnd && want == b.want {
		return
	}
	fresh := h != b.hwnd
	b.hwnd, b.want = h, want
	seq := b.seq.Add(1) // solid from this frame until this request is accepted: okSeq no longer matches
	if h == 0 {
		return
	}
	inval := u.invalidate
	goBackdrop(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if fresh { // a new window asks once for dark mode, whatever the backdrop: Usual Suspects' palette is dark-only
			if err := applyDarkMode(h); err != nil {
				os.Stderr.WriteString("dark mode: " + err.Error() + "; light title bar\n")
			}
		}
		if (fresh && !want) || b.seq.Load() != seq {
			return // a new window starts solid: nothing to undo
		}
		err := applyBackdrop(h, want)
		if err != nil {
			os.Stderr.WriteString("backdrop: " + err.Error() + "; solid\n")
		}
		if want && err == nil {
			b.okSeq.Store(seq) // tagged: a newer request has already changed seq, so a late store shows nothing
			if inval != nil {
				inval() // the next frame draws the Backing
			}
		}
	})
}

// acrylicOn: the setting allows it, the system does not want solid, and the window accepted the last request.
func (u *ui) acrylicOn() bool {
	ok := u.bd.okSeq.Load() // 0: no request accepted yet (requests count from 1)
	return u.settings.Glass != glassSolid && !u.bd.sysSolid.Load() && ok != 0 && ok == u.bd.seq.Load()
}

// frameFill is the whole frame's first fill: the translucent Backing over Acrylic, else the opaque Bg.
func (u *ui) frameFill() color.NRGBA {
	if u.acrylic {
		return u.tok.Backing
	}
	return u.tok.Bg
}

// onBacking is the colour for text drawn straight on the frame fill: over the Acrylic backing only Text1 keeps 4.5:1
// (Text2 and Text3 become Text1); alert and accent colours, and everything off the backing, are unchanged.
func (u *ui) onBacking(c color.NRGBA) color.NRGBA {
	if u.acrylic && (c == u.tok.Text2 || c == u.tok.Text3 || c == u.text3) {
		return u.tok.Text1
	}
	return c
}

// backingItems applies onBacking to a status line's items.
func (u *ui) backingItems(items []hdrItem) {
	for i := range items {
		items[i].col = u.onBacking(items[i].col)
	}
}

// frameGlass sets this frame's acrylic and glass level, and Text3: Text2 wherever text can sit on the scrim (Text3
// keeps 4.5:1 there only above about 94 % opacity).
func (u *ui) frameGlass() {
	u.cards.sweep()
	u.acrylic = u.acrylicOn()
	was := u.glassLvl
	u.glassLvl = lvlSolid
	if u.acrylic {
		switch u.settings.Glass {
		case glassChrome:
			u.glassLvl = lvlChrome
		case glassWhole:
			u.glassLvl = lvlWhole
		default:
			u.glassLvl = lvlPanels
		}
	}
	if u.glassLvl != was {
		clear(u.glassOK) // overGlass's verdicts hold for one level's grounds
	}
	u.tok.Text3 = u.text3
	if u.glassLvl >= lvlPanels {
		u.tok.Text3 = u.tok.Text2
	}
}

// ground lays w out on its block's ground: nothing without Acrylic (the frame fill is already Bg), opaque Bg in chrome,
// the scrim in panels and whole.
func (u *ui) ground(gtx layout.Context, w layout.Widget) layout.Dimensions {
	if u.glassLvl == lvlSolid {
		return w(gtx)
	}
	m := op.Record(gtx.Ops)
	d := w(gtx)
	c := m.Stop()
	col := u.tok.Bg
	if u.glassLvl >= lvlPanels {
		col.A = scrimA
	}
	chart.FillRect(gtx.Ops, image.Rectangle{Max: d.Size}, col)
	c.Add(gtx.Ops)
	return d
}

// onCard counts the cards and plots being drawn into (card, scrolled): tests tell text on a card or plot from text
// on the glass by it.
var onCard int

// card is ground for a table: opaque in chrome and panels, translucent (plotA) over the scrim in whole.
func (u *ui) card(gtx layout.Context, w layout.Widget) layout.Dimensions {
	onCard++
	defer func() { onCard-- }()
	if u.glassLvl < lvlPanels {
		return u.ground(gtx, w)
	}
	return u.ground(gtx, func(gtx layout.Context) layout.Dimensions {
		m := op.Record(gtx.Ops)
		d := w(gtx)
		c := m.Stop()
		u.cardGround(gtx, image.Rectangle{Max: d.Size}, u.tok.Bg, 0) // no fade: it would cover a neighbour's edge
		c.Add(gtx.Ops)
		return d
	})
}

// softDp is the soft edges' fade width outside a card. With a plot card's corner margin (cardDp) it is clamped to the
// 8 dp a plot keeps free on its sides (chartFrame's right margin; srvChart's legend row and gutter are wider), so it
// never covers data. Downward it spills into the next chart's legend row (srvChart keeps 3 dp below a plot) or under
// the Network strip's next title; those are painted after it, on top, so the overlap only darkens their ground.
const softDp = 6

// cardDp is a card's corner radius where it meets glass.
// A plot card reaches 0.3 of it past the plot, so the plot's corners stay on the card.
const cardDp = 6

// plotGround paints a plot's own ground col: plain up to chrome; from panels on a rounded card (translucent, plotA,
// in whole) just larger than r, fading out over softDp with soft edges on. Paint it before the chart's legend and labels.
func (u *ui) plotGround(gtx layout.Context, r image.Rectangle, col color.NRGBA) {
	ext, w := plotCardMargins(gtx, !u.settings.HardEdges)
	if u.glassLvl >= lvlPanels {
		r = r.Inset(-ext)
	}
	u.cardGround(gtx, r, col, w)
}

// plotCardMargins: how far a plot's card reaches past the plot (a corner arc of radius cardDp clears the plot's
// corner) and its fade width, together at most 8 dp (softDp is cut by a pixel at 125 %).
func plotCardMargins(gtx layout.Context, soft bool) (ext, w int) {
	ext = int(math.Ceil(float64(gtx.Dp(cardDp)) * (1 - math.Sqrt2/2)))
	if soft {
		w = min(gtx.Dp(softDp), gtx.Dp(8)-ext)
	}
	return ext, w
}

// cardGround paints col over r: plain up to chrome; from panels on a card with rounded corners (glasscard.go) that
// fades out over w px.
func (u *ui) cardGround(gtx layout.Context, r image.Rectangle, col color.NRGBA, w int) {
	if u.glassLvl < lvlPanels {
		chart.FillRect(gtx.Ops, r, col)
		return
	}
	if u.glassLvl == lvlWhole {
		col.A = plotA
	}
	u.cards.draw(gtx.Ops, r.Min, cardKey{size: r.Size(), rr: gtx.Dp(cardDp), w: w, col: col})
}

// panelGround paints a panel's own surface (the events panel, its folded strip, the Settings body) up to chrome; from
// panels on, the block's scrim alone shows.
func (u *ui) panelGround(gtx layout.Context, r image.Rectangle, rr int, col color.NRGBA) {
	if u.glassLvl < lvlPanels {
		paint.FillShape(gtx.Ops, col, clip.UniformRRect(r, rr).Op(gtx.Ops))
	}
}

// glassUnders are the desktops text over glass is checked against: white, the flat grey DWM paints for an inactive
// window (measured), and saturated red and green.
var glassUnders = []color.NRGBA{{255, 255, 255, 255}, {215, 211, 218, 255}, {255, 0, 0, 255}, {0, 255, 0, 255}}

// blendOver composites c over an opaque colour in sRGB values (the model of theme's TestTextOverAcrylicBacking).
func blendOver(c, under color.NRGBA) color.NRGBA {
	a := float64(c.A) / 255
	mix := func(f, b uint8) uint8 { return uint8(math.Round(float64(f)*a + float64(b)*(1-a))) }
	return color.NRGBA{mix(c.R, under.R), mix(c.G, under.G), mix(c.B, under.B), 255}
}

// glassContrast is fg's worst contrast over layers (bottom first) composited over each of glassUnders.
func glassContrast(fg color.NRGBA, layers ...color.NRGBA) float64 {
	worst := math.Inf(1)
	for _, under := range glassUnders {
		bg := under
		for _, l := range layers {
			bg = blendOver(l, bg)
		}
		worst = min(worst, theme.Contrast(fg, bg))
	}
	return worst
}

// overGlass is the colour for text that can sit on the scrim (panels, whole): c when it keeps 4.5:1 over the scrim on
// every glassUnders desktop, else Text1, and the caller shows c another way (swatch). Below panels it is c.
func (u *ui) overGlass(c color.NRGBA) color.NRGBA {
	if u.glassLvl < lvlPanels || c == u.tok.Text1 {
		return c
	}
	ok, seen := u.glassOK[c]
	if !seen {
		scrim := u.tok.Bg
		scrim.A = scrimA
		ok = c.A == 255 && glassContrast(c, u.tok.Backing, scrim) >= 4.5
		if u.glassOK == nil {
			u.glassOK = map[color.NRGBA]bool{}
		}
		u.glassOK[c] = ok
	}
	if ok {
		return c
	}
	return u.tok.Text1
}

// cardLabel is a line of text in a data colour on a card. Whole window's translucent cards leave series colours under
// 4.5:1, so there it is Text1 after a swatch of c, whatever c is: a column of them stays aligned.
func (u *ui) cardLabel(gtx layout.Context, s string, c color.NRGBA, size unit.Sp) layout.Dimensions {
	if u.glassLvl != lvlWhole {
		return label(u.th, gtx, s, c, size)
	}
	w := u.swatchWidth(gtx)
	g := gtx
	g.Constraints.Min.X, g.Constraints.Max.X = max(gtx.Constraints.Min.X-w, 0), max(gtx.Constraints.Max.X-w, 0)
	m := op.Record(gtx.Ops)
	d := label(u.th, g, s, u.tok.Text1, size)
	text := m.Stop()
	u.swatch(gtx, c, d.Size.Y)
	defer op.Offset(image.Pt(w, 0)).Push(gtx.Ops).Pop()
	text.Add(gtx.Ops)
	d.Size.X += w
	return d
}

// swatch draws a series colour's 8-dp mark on a 1-dp opaque Bg rim (series colours keep 3:1 on Bg, not on glass),
// centred in a row of height h; it returns its width with a 4-dp gap.
func (u *ui) swatch(gtx layout.Context, col color.NRGBA, h int) int {
	s, rim := gtx.Dp(8), max(gtx.Dp(1), 1)
	y := (h - s) / 2
	chart.FillRect(gtx.Ops, image.Rect(0, y-rim, s+2*rim, y+s+rim), u.tok.Bg)
	chart.FillRect(gtx.Ops, image.Rect(rim, y, rim+s, y+s), col)
	return u.swatchWidth(gtx)
}

// swatchWidth is what swatch takes of a row.
func (u *ui) swatchWidth(gtx layout.Context) int {
	return gtx.Dp(8) + 2*max(gtx.Dp(1), 1) + gtx.Dp(4)
}

// setTheme draws in the contrast theme's colours while High Contrast is on, else in the dark palette. At the top of a
// layout, so a frame is all in one; what keeps a colour past a frame (the built stacks, overGlass's verdicts) goes.
func (u *ui) setTheme() {
	hc := u.bd.hc.Load()
	if hc == u.hc {
		return
	}
	u.hc, darkTok = hc, theme.Dark()
	if hc != nil {
		darkTok = theme.HighContrast(*hc)
	}
	u.tok, u.text3 = darkTok, darkTok.Text3
	for _, th := range []*material.Theme{u.th, u.mth} {
		th.Palette.Fg, th.Palette.Bg, th.Palette.ContrastBg = darkTok.Text1, darkTok.Bg, darkTok.Violet
	}
	clear(u.glassOK)
	for _, h := range u.hosts {
		clear(h.tab.stacks)
	}
}

// pollBackdrop reads systemWantsSolid and the contrast theme, and asks for a frame only when an answer changed.
func (u *ui) pollBackdrop() {
	v, hc := systemWantsSolid(), contrastTheme()
	changed := u.bd.sysSolid.Swap(v) != v
	if old := u.bd.hc.Load(); (old == nil) != (hc == nil) || hc != nil && *old != *hc {
		u.bd.hc.Store(hc)
		changed = true
	}
	if changed && u.invalidate != nil {
		u.invalidate()
	}
}

// runBackdropPoll polls the system's transparency, Battery Saver and High Contrast state every 5 s (the live window only).
func (u *ui) runBackdropPoll() {
	for range time.Tick(5 * time.Second) {
		u.pollBackdrop()
	}
}
