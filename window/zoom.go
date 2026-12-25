// Zoom: a span of the shared time axis at its real resolution. A span the tab holds at 1 s, or one per-second history cannot
// serve, is a crop: only the axis changes. Any other span is fetched from the collector, 300 s a request so live frames keep
// flowing, into a store of its own: the live ring, lastSeq and the live builder never see it.
package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"sort"
	"sync"
	"time"

	"gioui.org/layout"

	"usualsuspects/ui/chart"
)

const (
	zoomChunk    = 300           // s per request
	zoomMaxFetch = 3600          // s, the collector's limit
	zoomMaxAge   = 7*86400 - 120 // s; the margin keeps a chunk from being refused as its start ages past 7 days
	zoomRetry    = 5 * time.Second
	zoomClickGap = 400 * time.Millisecond
	zoomClickPx  = 4
)

type zoomMode int

const (
	zoomCrop  zoomMode = iota // the tab's own data, a narrower axis
	zoomFetch                 // the span's 1-s frames, fetched
)

// chooseZoom: span > zoomMaxFetch, or from older than now-zoomMaxAge: crop. Rolled data is never cropped below that: its
// points are minutes, and the ring or collector serves the seconds. Span held at 1 s (every point of d in the span
// has Step 1 and the oldest 1-s point is <= from): crop. Otherwise fetch.
func chooseZoom(d *serverData, from, to, now int64) zoomMode {
	if to-from > zoomMaxFetch || from < now-zoomMaxAge {
		return zoomCrop
	}
	if d == nil || d.Rolled || spanStep(d, from, to) != 1 {
		return zoomFetch
	}
	if i := slices.Index(d.Step, 1); i >= 0 && d.Ts[i] <= from {
		return zoomCrop
	}
	return zoomFetch
}

// ringHolds: the ring's frames (by T) reach from from to to. A gap inside the span stays a gap in the zoom, as in the
// <= 60-min crop.
func ringHolds(fs []serverFrame, from, to int64) bool {
	return len(fs) > 0 && fs[0].T <= from && fs[len(fs)-1].T >= to
}

// spanStep is the coarsest point of d in [from, to]; 1 without one.
func spanStep(d *serverData, from, to int64) int64 {
	st := int64(1)
	if d != nil {
		for i, t := range d.Ts {
			if t >= from && t <= to {
				st = max(st, d.Step[i])
			}
		}
	}
	return st
}

// zoomChunks: range ends are inclusive and to > from is required, so chunks are [a, a+zoomChunk-1], [a+zoomChunk, ...], and a
// last chunk of one second is folded into the one before it (which may then reach zoomChunk s).
func zoomChunks(from, to int64) [][2]int64 {
	var out [][2]int64
	for a := from; a <= to; {
		b := a + zoomChunk - 1
		if b >= to-1 {
			b = to
		}
		out = append(out, [2]int64{a, b})
		a = b + 1
	}
	return out
}

// zoomAxis covers [from, to] with bins of a multiple of maxStep, the smallest that leaves a column at most one bin start.
func zoomAxis(from, to int64, x0, x1 int, maxStep int64) chart.Axis {
	w, st := int64(x1-x0), max(maxStep, 1)
	for bin := max((to-from)/max(w, 1)/st, 1) * st; ; bin += st {
		t0, t1 := chart.FloorDiv(from, bin)*bin, (chart.FloorDiv(to, bin)+1)*bin // floor+1, like timeAxis: the frame at to stays on screen
		if w <= 0 || t1-t0 <= w*bin {
			return chart.Axis{T0: t0, T1: t1, X0: x0, X1: x1, Bin: bin}
		}
	}
}

// zoom is one zoom; only the UI goroutine touches it, except mu's fields.
type zoom struct {
	from, to int64 // the span shown; a drag inside a fetch narrows it, chunks stay
	mode     zoomMode
	ring     bool       // a fetch zoom whose frames came from the client's ring: no request
	step     int64      // the axis's maxStep: a crop's coarsest point in the span
	cropNote string     // a crop short of per-second: why
	chunks   [][2]int64 // the fetch's plan; read-only
	cancel   context.CancelFunc
	tried    time.Time    // the last fetch start
	builder  *dataBuilder // UI goroutine only

	mu      sync.Mutex
	frames  []serverFrame // by T, compacted with comp
	comp    *lapCompactor // this zoom's own name table
	held    heldWin
	next    int64 // next second to fetch
	running bool
	done    bool
	err     string
	shown   ServerView // the last view; cached by len(frames)
}

// zoomTo shows [from, to]. Inside a fetch zoom it only narrows the axis: the zoom's data is already per-second.
func (s *srvTab) zoomTo(c *ServerClient, from, to, now int64) {
	if to <= from {
		return
	}
	s.pinT, s.selA, s.selB = 0, 0, 0
	if z := s.zoom; z != nil && z.mode == zoomFetch {
		if lo, hi := z.chunks[0][0], z.chunks[len(z.chunks)-1][1]; from < hi && to > lo {
			z.from, z.to = max(from, lo), min(to, hi)
			return
		}
	}
	d := s.data
	if s.fetching() != nil { // the zoom's data says nothing of what the tab holds elsewhere
		d = nil
	}
	mode, step := chooseZoom(d, from, to, now), spanStep(d, from, to)
	s.zoomOff()
	z := &zoom{from: from, to: to, mode: mode, step: step}
	s.zoom = z
	if mode == zoomFetch {
		z.step = 1
		// A span reaching the right edge (a drag clamped to the axis end, a running session) ends past the newest frame: the ring
		// serves it while the newest frame is fresh, else the collector may hold newer ones.
		if snap := c.Snapshot(); len(snap.Frames) > 0 && snap.Frames[len(snap.Frames)-1].T >= now-5 &&
			ringHolds(snap.Frames, from, min(to, snap.Frames[len(snap.Frames)-1].T)) {
			lo, hi := sort.Search(len(snap.Frames), func(i int) bool { return snap.Frames[i].T >= from }),
				sort.Search(len(snap.Frames), func(i int) bool { return snap.Frames[i].T > to })
			// The ring's frames are shared read-only; the names are clipped, and the table only appends.
			z.ring, z.frames, z.comp = true, slices.Clone(snap.Frames[lo:hi]), &lapCompactor{names: snap.Names}
			z.chunks, z.next, z.done = [][2]int64{{from, to}}, to+1, true
			return
		}
		z.comp, z.next, z.chunks = newLapCompactor(), from, zoomChunks(from, to)
		z.start(c)
		return
	}
	switch {
	case from < now-zoomMaxAge:
		z.cropNote = "older than 7 days: stored as 1-min or 1-h points"
	case to-from > zoomMaxFetch:
		z.cropNote = "crop only: select at most 1 h for per-second data"
	}
}

// zoomPause cancels the fetch; a later resume carries on at next.
func (s *srvTab) zoomPause() {
	if z := s.zoom; z != nil && z.cancel != nil {
		z.cancel()
	}
}

// zoomOff drops the zoom and everything built from it. A fetch zoom had dropped the live builder, so the next prepare
// rebuilds it from the stream's frames; a crop zoom kept it. Call it between frames: a fetch zoom's s.data goes with it.
func (s *srvTab) zoomOff() {
	z := s.zoom
	if z == nil {
		return
	}
	s.zoomPause()
	if z.mode == zoomFetch {
		s.key, s.data, s.envs, s.stacks, s.shown = srvCacheKey{}, nil, nil, nil, ServerView{}
	}
	s.zoom, s.yHold = nil, [nCharts]yHold{}
}

// fetching is the zoom whose data the tab draws, if any.
func (s *srvTab) fetching() *zoom {
	if s.zoom != nil && s.zoom.mode == zoomFetch {
		return s.zoom
	}
	return nil
}

func (z *zoom) start(c *ServerClient) {
	ctx, cancel := context.WithCancel(context.Background())
	z.cancel, z.tried = cancel, time.Now()
	z.mu.Lock()
	z.running = true
	z.mu.Unlock()
	go func() {
		defer cancel()
		z.fetch(ctx, c)
	}()
}

// resume restarts a paused fetch on a live client, at most once per zoomRetry.
func (z *zoom) resume(c *ServerClient, live bool) {
	z.mu.Lock()
	idle := !z.done && !z.running
	z.mu.Unlock()
	if idle && live && time.Since(z.tried) >= zoomRetry {
		z.start(c)
	}
}

// fetch runs the chunks from next. No session, a busy collector or a cancel pause it, done false, for resume to retry; any
// other error is a refusal and ends it.
func (z *zoom) fetch(ctx context.Context, c *ServerClient) {
	defer func() {
		z.mu.Lock()
		z.running = false
		z.mu.Unlock()
	}()
	z.mu.Lock()
	first := z.chunk()
	z.mu.Unlock()
	for i := first; i < len(z.chunks); i++ {
		ch := z.chunks[i]
		_, err := c.Range(ctx, ch[0], ch[1], z.sink)
		if err != nil && (errors.Is(err, errNoSession) || errors.Is(err, errBusy) || ctx.Err() != nil) {
			return
		}
		z.mu.Lock()
		if err != nil {
			z.err, z.done = err.Error(), true
		} else {
			z.next, z.done = ch[1]+1, i == len(z.chunks)-1
		}
		end := z.done
		z.mu.Unlock()
		if end || !sleepCtx(ctx, c.rangeGap) { // the collector's limit runs from this reply
			return
		}
	}
}

// chunk is the index of the chunk holding next; call with mu held.
func (z *zoom) chunk() int {
	return slices.IndexFunc(z.chunks, func(c [2]int64) bool { return c[1] >= z.next })
}

// sink takes one rframe on the client's reader. A frame before next is a late one of a finished chunk; a second that
// arrives twice replaces, like addFrame. compact grows comp.names, which view hands to the UI, so all of it is under mu.
func (z *zoom) sink(f *serverFrame) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if f.T < z.next {
		return
	}
	z.held.apply(f.T, f.Win)
	cf := z.comp.compact(*f)
	i := sort.Search(len(z.frames), func(i int) bool { return z.frames[i].T >= f.T })
	if i < len(z.frames) && z.frames[i].T == f.T {
		z.frames[i] = cf
	} else {
		z.frames = slices.Insert(z.frames, i, cf)
	}
}

// view is what the charts read: a copy, so the sink never writes under them, and the name table of that moment. A replaced
// frame leaves len as it was, so the cached view keeps the first copy of that second; the builder would skip it anyway.
func (z *zoom) view() ServerView {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.shown.FrameCount != len(z.frames) {
		z.shown = ServerView{Frames: slices.Clone(z.frames), Names: slices.Clip(z.comp.names), FrameCount: len(z.frames)}
	}
	return z.shown
}

// progress is "loading 3 of 12", "no data in this span", the error, or "" once a fetch holds its span.
func (z *zoom) progress() string {
	z.mu.Lock()
	defer z.mu.Unlock()
	switch {
	case z.mode == zoomCrop:
		return ""
	case z.err != "":
		return z.err
	case !z.done:
		return fmt.Sprintf("loading %d of %d", z.chunk()+1, len(z.chunks))
	case len(z.frames) == 0:
		return "no data in this span"
	}
	return ""
}

// note is the overview strip's text.
func (z *zoom) note() string {
	if z.cropNote != "" {
		return z.cropNote
	}
	if p := z.progress(); p != "" {
		return "per-second · " + p + " · Esc returns"
	}
	return "per-second · Esc returns"
}

// zoomNote is the strip's text: a crop with no point in view says so.
func (s *srvTab) zoomNote() string {
	z := s.zoom
	if d := s.data; z.mode == zoomCrop && z.cropNote == "" && d != nil {
		if i, _ := slices.BinarySearch(d.Ts, z.from); i == len(d.Ts) || d.Ts[i] > z.to {
			return "no data in this span"
		}
	}
	return z.note()
}

// doubleClick says whether a click at x, at, is the second of a double click in a zoom.
func (s *srvTab) doubleClick(x int, at time.Duration) bool {
	d := s.zoom != nil && s.clicked && at-s.clickAt <= zoomClickGap && abs(x-s.clickX) <= zoomClickPx
	s.clicked, s.clickX, s.clickAt = !d, x, at
	return d
}

// zoomStrip is the fixed row under the header while zoomed: the full range as a bar, the zoom on it, the note beside it.
func (u *ui) zoomStrip(gtx layout.Context, nowSec int64) layout.Dimensions {
	s := u.sv
	z := s.zoom
	if z == nil {
		return layout.Dimensions{}
	}
	gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = gtx.Sp(14), gtx.Sp(14)
	t0 := nowSec - s.rangeSec
	end := func(t int64) layout.FlexChild {
		return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			f := u.clock(false)
			if s.rangeSec > 86400 {
				f = "Mon 2 Jan"
			}
			return layout.Inset{Left: 4, Right: 4}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return label(u.th, gtx, time.Unix(t, 0).Format(f), u.tok.Text3, 10)
			})
		})
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx, end(t0),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			w, h := gtx.Constraints.Max.X, gtx.Constraints.Max.Y
			chart.FillRect(gtx.Ops, image.Rect(0, h/3, w, h-h/3), u.tok.Grid)
			x := func(t int64) int { return int(min(max(t-t0, 0), s.rangeSec) * int64(w) / s.rangeSec) }
			x0 := x(z.from)
			chart.FillRect(gtx.Ops, image.Rect(x0, 0, max(x(z.to), x0+2), h), u.tok.Violet) // a short zoom of a long range stays visible
			return layout.Dimensions{Size: image.Pt(w, h)}
		}),
		end(nowSec),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions { return label(u.th, gtx, s.zoomNote(), u.tok.Text1, 11) }))
}
