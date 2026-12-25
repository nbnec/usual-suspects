// The one-shot pearlescent sweep over a flag chip that has just appeared. The evaluator feeds it once a second
// off the UI goroutine, the drawing reads it on the UI goroutine, so it keeps its own lock.
package main

import (
	"image"
	"image/color"
	"sync"
	"time"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

const (
	sweepDur   = 1600 * time.Millisecond // one sweep
	sweepGuard = 10 * time.Minute        // a flag seen raised this recently is flapping, not new
	sweepRate  = time.Minute             // at most one sweep per this, window-wide
)

type sweeper struct {
	mu      sync.Mutex
	seen    map[string]time.Time // key -> the last evaluation that listed it raised
	lastAny time.Time            // the last sweep started, any chip
	start   map[string]time.Time // key -> its running sweep's start
}

// newFlags takes the raised keys of one evaluation. A key not seen raised within sweepGuard starts a sweep, unless one
// started within sweepRate. A key that stays listed never sweeps again.
func (s *sweeper) newFlags(keys []string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen, s.start = map[string]time.Time{}, map[string]time.Time{}
	}
	for _, k := range keys {
		prev, had := s.seen[k]
		s.seen[k] = now
		if had && now.Sub(prev) < sweepGuard || !s.lastAny.IsZero() && now.Sub(s.lastAny) < sweepRate {
			continue
		}
		s.start[k], s.lastAny = now, now
	}
	for k, t := range s.seen { // forget what is old enough to count as new again
		if now.Sub(t) >= sweepGuard {
			delete(s.seen, k)
		}
	}
	for k, t := range s.start {
		if now.Sub(t) >= sweepDur {
			delete(s.start, k)
		}
	}
}

// phase is key's sweep position, 0..1 over sweepDur; false when none is running at now.
func (s *sweeper) phase(key string, now time.Time) (float32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.start[key]
	if d := now.Sub(st); !ok || d < 0 || d >= sweepDur {
		return 0, false
	}
	return float32(now.Sub(st)) / float32(sweepDur), true
}

// paintSweep draws the band over a chip of size (the caller clips to its shape): crit (Tokens.Crit, white), alpha 90 at its middle, clear at
// both edges, moved from before the left edge to past the right one by p.
func paintSweep(gtx layout.Context, size image.Point, p float32, crit color.NRGBA) {
	bw := max(size.X/3, gtx.Dp(24))
	x0 := int(float32(size.X+bw)*p) - bw
	none, white := crit, crit // Crit is the white the palette reserves for alerts
	none.A, white.A = 0, 90
	half := func(a, b int, c1, c2 color.NRGBA) {
		st := clip.Rect(image.Rect(a, 0, b, size.Y)).Push(gtx.Ops)
		paint.LinearGradientOp{Stop1: f32.Pt(float32(a), 0), Stop2: f32.Pt(float32(b), 0), Color1: c1, Color2: c2}.Add(gtx.Ops)
		paint.PaintOp{}.Add(gtx.Ops)
		st.Pop()
	}
	half(x0, x0+bw/2, none, white)
	half(x0+bw/2, x0+bw, white, none)
}
