// Optional smooth scrolling (Settings › Display, off by default). The charts' slots and their averages never change: the
// finished picture just moves left by whole physical pixels between two slot edges, so a graph is exactly as informative
// as without it. Off, none of this runs: the redraw loop keeps today's cadence and no op is added to a frame.

package main

import (
	"image"
	"math"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"usualsuspects/ui/chart"
)

// smoothScrollText is the Display row's tooltip: what the switch costs.
const smoothScrollText = "Smooth scrolling: more CPU at short ranges, about 4 % of one core at 5 min on a 4K screen"

// scrollGeom is a chart's slot and pixel size in seconds: what the offset and the redraw wait are computed from.
type scrollGeom struct{ slotSec, pxSec float64 }

// geomOf is a's slot (Bin seconds, at least 1) and pixel.
func geomOf(a chart.Axis) *scrollGeom {
	if a.T1 <= a.T0 || a.X1 <= a.X0 {
		return nil
	}
	return &scrollGeom{slotSec: float64(max(a.Bin, 1)), pxSec: float64(a.T1-a.T0) / float64(a.X1-a.X0)}
}

// phase is the time since the last slot edge; maxOff the largest whole-pixel offset inside one slot.
func (g *scrollGeom) phase(sec float64) float64 { return sec - math.Floor(sec/g.slotSec)*g.slotSec }
func (g *scrollGeom) maxOff() int               { return max(int(math.Ceil(g.slotSec/g.pxSec-1e-9))-1, 0) }

// offset is floor(phase · px/s), clamped to [0, slot px).
func (g *scrollGeom) offset(sec float64) int {
	if g == nil {
		return 0
	}
	return min(max(int(g.phase(sec)/g.pxSec), 0), g.maxOff())
}

// next is the time until the offset changes by one pixel (the slot edge, from the last pixel of a slot).
func (g *scrollGeom) next(sec float64) time.Duration {
	ph, off := g.phase(sec), g.offset(sec)
	wait := float64(off+1)*g.pxSec - ph
	if off >= g.maxOff() {
		wait = g.slotSec - ph
	}
	return max(time.Duration(wait*float64(time.Second))+time.Millisecond/2, time.Millisecond) // +0.5 ms: land inside the next pixel
}

// scrollOffset is the whole physical pixels the finished picture has moved since the last slot edge of axis a.
func scrollOffset(now time.Time, a chart.Axis) int { return geomOf(a).offset(unix(now)) }

// nextScrollFrame is the time until scrollOffset changes by one pixel.
func nextScrollFrame(now time.Time, a chart.Axis) time.Duration {
	g := geomOf(a)
	if g == nil {
		return time.Hour
	}
	return g.next(unix(now))
}

// redrawDelay is the redraw loop's sleep. Today's table (g == nil: smoothing off, or no chart drawn yet) follows the history
// length; with smoothing on, a host tab or Network that is on screen sleeps no longer than the next pixel step.
func redrawDelay(windowSec float64, tab string, g *scrollGeom, now time.Time, minimised bool) time.Duration {
	d := map[float64]time.Duration{300: 100, 900: 200, 1800: 400, 3600: 500}[windowSec]
	if tab != tabNetwork { // host data arrives once a second: 2 Hz is enough while idle
		d = 500
	}
	if d == 0 {
		d = 200
	}
	d *= time.Millisecond
	// shortcut: only a minimised window drops back to today's cadence; a window covered by another still redraws at the pixel
	// step (Gio reports no occlusion), so smoothing costs CPU there; upgrade if the user reports it.
	if g != nil && !minimised && (tab == tabNetwork || tab == tabLocal || tab == tabRemote) {
		d = min(d, g.next(unix(now)))
	}
	return d
}

// plotClip is clip.Rect(r) in the plot's own (scrolled) coordinates: under the offset it lands on r.
func (u *ui) plotClip(ops *op.Ops, r image.Rectangle) clip.Stack {
	return clip.Rect(r.Add(image.Pt(u.scrollPx, 0))).Push(ops)
}

// setScroll publishes the drawn chart's geometry for the redraw loop and this frame's offset; nil, or the setting off,
// clears both so the loop keeps today's cadence.
func (u *ui) setScroll(g *scrollGeom, sec float64) {
	if g == nil || u.settings == nil || !u.settings.SmoothScroll {
		u.scrollG.Store(nil)
		u.frameScroll = 0
		return
	}
	u.scrollG.Store(g)
	u.frameScroll = g.offset(sec)
}

// scrolled runs draw with the plot moved left by this frame's offset; with no offset it adds nothing to the frame.
func (u *ui) scrolled(gtx layout.Context, draw func()) {
	onCard++ // a plot's content (backdrop.go)
	defer func() { onCard-- }()
	if u.frameScroll == 0 {
		draw()
		return
	}
	u.scrollPx = u.frameScroll
	st := op.Offset(image.Pt(-u.scrollPx, 0)).Push(gtx.Ops)
	draw()
	st.Pop()
	u.scrollPx = 0
}
