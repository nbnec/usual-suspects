// Remote tab: the server's charts on one shared time axis. Hover shows values on every chart, click pins a moment and
// lists its top contributors, drag selects a span and ranks what rose against the span before, Esc clears.
package main

import (
	"cmp"
	"context"
	"fmt"
	"image"
	"image/color"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"usualsuspects/ui/chart"
)

var serverRanges = []struct {
	label string
	sec   int64
}{{"5 min", 300}, {"15 min", 900}, {"30 min", 1800}, {"60 min", 3600}, {"3 h", 3 * 3600}, {"6 h", 6 * 3600}, {"12 h", 12 * 3600}, {"24 h", 86400}, {"7 d", 7 * 86400}, {"15 d", 15 * 86400}, {"30 d", 30 * 86400}}

const (
	chCPU = iota
	chRAM
	chPSI
	chDisk
	chLatency
	chNet
	chSessions
	chTemp
	chCores
	chStorage
	chEvents
	nCharts
)

// bandNames: one series per chart gets the normal band (more would overlap). localBandNames: the same for the local tab.
var (
	bandNames      = []string{"host.psi.cpu.some", "probe.internet_ms", "probe.watcher_rx"}
	localBandNames = []string{"host.cpu.busy_core", "win.disk.read_ms", "win.hard_faults"}
)

// localMaxRange: every local tier keeps 7 days, so the local tab has no 30 d segment.
const localMaxRange = 7 * 86400

const sidePanelDp = 300 // the default width, and the nominal one serverPlotW keeps

type rect struct {
	r      image.Rectangle
	name   string // legend: focus name; session: unused
	kind   focusKind
	action string       // legend: "help:<id>", "mode:<key>" or "copy:<text>"; such an entry never becomes focus
	t0, t1 int64        // session span
	entry  *legendEntry // legend: the entry this frame drew (its shown name and columns, for the legend menu)
}

type srvCacheKey struct {
	count, bver int
	seq         uint64
	byProc      bool
	zoom        *zoom  // a fetch zoom's data, not the view's
	flags       uint64 // the local flag log's version; 0 on the server
}

type drawnChart struct {
	idx    int
	legend []string
	cols   []color.NRGBA // the legend entries' colours
	ymax   float64       // lineChart: the y axis top
	order  []int         // stackChart: layer indexes in draw order
	lines  bool          // stackChart: drawn as lines, one per layer
	alpha  []uint8       // stackChart: per layer in draw order; lineChart: per spec (0: not drawn)
	shaded int           // pixel columns shaded as on battery
	shedPx int           // stackChart: pixel columns banded as shed (collector under load)
	heldPx int           // stackChart: pixel columns hatched as a provisional hold
	hl     string        // the highlighted layer or line (a stack outlines it)
	label  string        // its label's text, by the pointer or in the plot's corner
	pinned string        // the pinned name: its legend entry and label are boxed
	cursor bool          // the time-cursor line was drawn
	ring   bool          // the keyboard-focus outline was drawn

	unitAt image.Rectangle // stackChart: where the legend's unit was drawn
}

// yHold is one chart's held y top: it rises at once and falls only when a bin closes (T1 moves) or key changes.
type yHold struct {
	key yHoldKey
	t1  int64
	v   float64
}

type yHoldKey struct {
	rangeSec, bin     int64
	zoom              int64 // the zoom's from
	x0, x1, lview     int
	byProc, gpuByProc bool
	lines             bool         // a stack chart drawn as lines has a different top
	b                 *dataBuilder // a fresh builder is a real rebuild
}

type stackRes struct {
	layers []Layer // the top N, then "other"
	cols   [][]chart.Column
	has    []bool   // a column holds any point
	labels []string // fixedStack: the legend text per layer; nil for stack
}

// srvTab is the remote tab's state; only the UI goroutine touches it, except the band fields under bandMu.
type srvTab struct {
	rangeSec int64
	maxRange int64    // 0: every serverRanges entry
	rangeDD  rangeCtl // the top bar's Range: one item per shownRanges entry
	groupDD  dropdown // the top bar's Group by: byProc
	byProc   bool
	rowBtn   [24]widget.Clickable
	rowName  [24]string
	rowKind  [24]focusKind // a row is a process, or a program in the net list
	rowTag   [24]int       // each row's secondary-press tag (no focus: the row's Clickable is its one Tab stop)
	tags     [nCharts]int

	lview     int              // one of the lv* views (the remote: overview, processes, events or commands)
	viewDD    dropdown         // the top bar's View: viewNames on this computer, remoteViews on the remote
	cmds      remoteView       // The remote command constructor (details row, Commands view)
	cgNow     []serverCgroup   // the newest cgroups streamed: the constructor's group targets
	evBtn     widget.Clickable // the side panel's events line: opens the Events view
	side      sideState        // the panel's divider, collapse control and strip (sidepanel.go)
	gpuByProc bool
	shown     ServerView   // the view this frame draws (the local charts read frame-only detail from it)
	proc      procView     // the Processes view
	ev        eventsView   // the Events view
	drawn     []drawnChart // this frame's charts in draw order: slot and legend text (tests and the slot check)
	sideLines []string     // this frame's side-panel text

	hoverX, hoverY, hoverChart int // hoverX < 0: not over a chart
	scroll                     int // smooth-scroll offset of the last frame: screen x + scroll is the x the axis was drawn at
	pressing                   bool
	pressX, pressY, pressChart int
	dragX                      int
	pinT, selA, selB           int64
	help, helpKept             string            // the ⓘ id in the side panel: under the pointer / kept by a click
	copyReq, copyKind          string            // a copy asked for (a legend copy: action, a menu's copy) and its kind, made by serverTab
	menuAsk                    *legendAsk        // a legend or plot menu asked for by the pointer or the keys, opened by serverTab
	mouseFocus                 int               // the chart a press or a pointer-opened menu focused: no outline; -1 for none
	menuUp                     bool              // a menu holds the focus this frame: a chart losing it keeps mouseFocus
	pressed                    bool              // a press marked a chart this frame: the chart still focused gets no outline
	hidden                     [nCharts][]string // per chart: names hidden from it (chartmenu.go); cleared with the pin
	only                       [nCharts]string   // per chart: the one name it shows, "" for all
	hideView                   int               // the view hidden and only belong to
	evTag                      [10]int           // the side panel's Latest events rows: their secondary-press tags
	cfg                        *settings         // the window's settings (mode toggles)
	flagLog                    *flagLog          // this computer's flag events; nil on the remote tab
	sticky                     string            // contributor clicked in the side panel or the plot
	stickyKind                 focusKind
	area                       string                         // the layer or line under the pointer (last frame's hit); never a focus
	hit                        [nCharts]func(x, y int) string // set during draw, read the next frame
	hitKind                    [nCharts]focusKind
	plot                       [nCharts]image.Rectangle // each chart's plot as last drawn: a right press opens the plot menu only there
	legend                     [nCharts][]rect
	sessRects                  []rect
	axis                       chart.Axis
	t1Key                      [4]int64 // rangeSec, X0, X1, Bin of the held t1
	t1                         int64
	yHold                      [nCharts]yHold
	parts                      [nCharts][2]plotPart // each chart's fills and lines, replayed while unchanged (plotcache.go)
	evHover                    *serverEvent

	barState
	zoom    *zoom
	clicked bool // the last click in the plot, for a double click
	clickX  int
	clickAt time.Duration

	key       srvCacheKey
	data      *serverData
	envAxis   chart.Axis
	envs      map[string][]chart.Column
	stacks    map[string]*stackRes
	gut       gutter // the charts' left edge
	maxStep   int64
	dataVer   int64
	builder   *dataBuilder
	recent    *serverData // recentData's cache, for recentKey (the frame count of s.shown)
	recentKey int

	view    *ServerView // the last Snapshot, reused while no frame or backfill arrived
	sideKey [4]int64    // selA, selB, pinT, dataVer of sideCS
	sideCS  []Contributor
	sideN   float64 // scanned seconds covered: the "before" span of a selection, the pinned point otherwise
	sideCur float64 // scanned seconds of the selection itself
	sideBF  float64 // frames of the selection's "before" span

	refillAt time.Time

	demo    *ServerView
	demoKey [2]int64
	demoGen int

	open      bool
	bandMu    sync.Mutex
	bands     map[string]*hourBand
	bandHours int
	bandErr   string
	bandTry   time.Time
	bandOK    time.Time
	bandBusy  bool
	bandRaw   []serverBucket // the hourly buckets held, sorted by T, at most 30 d; the bands are recomputed from them
	bandNames []string       // the series names of the last good fetch; a change forces a full fetch
	// fetch is a test seam; nil: the client's FetchBuckets.
	fetch func(ctx context.Context, rangeSec, step int64, names []string) ([]serverBucket, error)
}

func newSrvTab(rangeSec int64) *srvTab {
	s := &srvTab{rangeSec: 3600, hoverX: -1, mouseFocus: -1}
	for _, r := range serverRanges {
		if r.sec == rangeSec {
			s.rangeSec = rangeSec
		}
	}
	return s
}

// newLocalSrvTab is newSrvTab with ranges up to 7 d; a longer saved range falls back to 60 min.
func newLocalSrvTab(rangeSec int64) *srvTab {
	s := newSrvTab(rangeSec)
	s.flagLog = &flagLog{start: wallNow()}
	if s.maxRange = localMaxRange; s.rangeSec > s.maxRange {
		s.rangeSec = 3600
	}
	return s
}

// shownRanges are the serverRanges indices this tab offers (this computer's stop at 7 d).
func (s *srvTab) shownRanges() []int {
	var out []int
	for i, r := range serverRanges {
		if s.maxRange == 0 || r.sec <= s.maxRange {
			out = append(out, i)
		}
	}
	return out
}

// step: the live ring plus 1-s backfill up to 60 min, rolled-up buckets above.
func (s *srvTab) step(plotW int) int64 {
	if s.rangeSec <= 3600 {
		return 1
	}
	return chooseStep(s.rangeSec, plotW)
}

// serverPlotW is the plot width for the stream's step at a nominal 56-dp gutter: the step must not follow the measured
// gutter (s.gut), or a wider label could restart the stream.
func serverPlotW(width int, gtx layout.Context) int {
	return width - gtx.Dp(8+sidePanelDp+56+8)
}

const (
	bandSpan   = 30 * 86400    // the history the bands are built from
	bandMaxAge = 2 * time.Hour // a newest held bucket older than this means a gap: refetch everything
)

// bandTick fetches 30 d of hourly buckets when the tab opens and then only the new hours (plus the still-open one)
// every hour; a failure retries after 5 min with a full fetch, as does a gap over bandMaxAge or a changed names list.
// An open within 10 min of a good fetch skips it, so tab flipping starts no ssh storm.
func (s *srvTab) bandTick(c *ServerClient, names []string, opened bool) {
	s.bandMu.Lock()
	defer s.bandMu.Unlock()
	if s.bandBusy {
		return
	}
	wait := time.Hour
	if s.bandErr != "" {
		wait = 5 * time.Minute
	}
	if opened && time.Since(s.bandOK) > 10*time.Minute {
		wait = 0
	}
	if time.Since(s.bandTry) < wait {
		return
	}
	rangeSec, now := int64(bandSpan), time.Now().Unix()
	if n := len(s.bandRaw); n > 0 && s.bandErr == "" && slices.Equal(names, s.bandNames) && now-s.bandRaw[n-1].T <= int64(bandMaxAge/time.Second) {
		rangeSec = now/3600*3600 - s.bandRaw[n-1].T + 3600 // from the newest held hour, which is replaced
	} else {
		s.bandRaw = nil // a full fetch replaces what is held: buckets the collector no longer returns must not stay
	}
	fetch := s.fetch
	if fetch == nil {
		fetch = c.FetchBuckets
	}
	s.bandBusy, s.bandTry = true, time.Now()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		bs, err := fetch(ctx, rangeSec, 3600, names) // a full fetch is ~40 MB without the filter
		s.setBands(bs, names, err)
	}()
}

// setBands merges bs into the held hourly buckets (a bucket of the same T replaces the old one), drops those over 30 d
// older than the newest and rebuilds the bands from what is held.
func (s *srvTab) setBands(bs []serverBucket, names []string, err error) {
	s.bandMu.Lock()
	defer s.bandMu.Unlock()
	s.bandBusy = false
	if err != nil {
		s.bandErr = err.Error()
		return
	}
	s.bandErr, s.bandOK, s.bandHours = "", time.Now(), 0
	if !slices.Equal(names, s.bandNames) {
		s.bandRaw = nil // buckets filtered for other names hold none of these series
	}
	s.bandNames = slices.Clone(names)
	byT := make(map[int64]serverBucket, len(s.bandRaw)+len(bs))
	for _, b := range slices.Concat(s.bandRaw, bs) {
		byT[b.T] = b
	}
	raw := slices.SortedFunc(maps.Values(byT), func(a, b serverBucket) int { return cmp.Compare(a.T, b.T) })
	if n := len(raw); n > 0 {
		cut := raw[n-1].T - bandSpan
		raw = raw[slices.IndexFunc(raw, func(b serverBucket) bool { return b.T > cut }):]
	}
	s.bandRaw = raw
	for _, b := range raw {
		if b.Step == 3600 {
			s.bandHours++
		}
	}
	s.bands = normalBands(raw, names, time.Local)
}

// prepare rebuilds the data on new data and the envelopes on new data or a new axis.
func (s *srvTab) prepare(v ServerView, a chart.Axis) {
	k, b := srvCacheKey{count: v.FrameCount, seq: v.LastSeq, bver: v.BucketVer, byProc: s.byProc}, &s.builder
	if s.flagLog != nil {
		k.flags = s.flagLog.ver.Load() // before all(): an add in between rebuilds again next frame
	}
	if z := s.fetching(); z != nil {
		k.zoom, b = z, &z.builder
		if s.builder != nil { // the live data waits out a fetch zoom (no second copy); zoomOff rebuilds it, as a show does
			s.builder, s.yHold = nil, [nCharts]yHold{}
		}
	}
	if s.data == nil || k != s.key {
		if k.zoom == nil && s.builder != nil && s.builder.fresh(v, s.byProc) {
			s.dropData() // the old columns die before the new ones are built: one copy at a time
			if rebuildHook != nil {
				rebuildHook()
			}
		}
		*b = (*b).update(v, s.byProc)
		if s.flagLog != nil { // after every build, live or zoom (update may return a fresh builder); never into frames
			(*b).events(s.flagLog.all())
		}
		s.key, s.data = k, (*b).finish()
		s.dataVer++
		s.envs = nil
		if k.zoom == nil { // a zoom's axis has its own step; the first live frame after it needs this one
			s.maxStep = 1
			for _, st := range s.data.Step {
				s.maxStep = max(s.maxStep, st)
			}
		}
	}
	if s.envs == nil || a != s.envAxis {
		s.envAxis, s.envs, s.stacks = a, map[string][]chart.Column{}, map[string]*stackRes{}
	}
}

// rebuildHook runs in prepare after the old data is dropped and before the rebuild (tests only).
var rebuildHook func()

// dropData drops the built data and everything that references it; the view, shown, cgNow and the zoom stay.
func (s *srvTab) dropData() {
	s.key, s.data, s.builder, s.envs, s.stacks, s.evHover, s.recent = srvCacheKey{}, nil, nil, nil, nil, nil, nil
	s.yHold, s.hit = [nCharts]yHold{}, [nCharts]func(x, y int) string{} // yHold keys hold the builder; hit closures, the data
	s.legend = [nCharts][]rect{}                                        // legend entries hold their columns
	s.sideCS, s.sideKey = nil, [4]int64{}
}

// recentSeries are what the memory verdict and the automatic sort read over the newest minute.
var recentSeries = []string{"win.commit.used", "win.commit.limit", "win.hard_faults", "host.mem.available", "host.mem.used",
	"win.disk.queue", "host.psi.mem.some", "host.psi.cpu.some"}

// recentData is the data for readings over the newest 60 s: s.data, or in a rolled view (its newest points span a step)
// the newest 60 frames of s.shown as 1-s points of recentSeries, cached per frame count.
func (s *srvTab) recentData() *serverData {
	if s.data == nil || !s.data.Rolled {
		return s.data
	}
	if s.recent == nil || s.recentKey != s.shown.FrameCount {
		b := newDataBuilder(s.byProc)
		b.names, b.only = s.shown.Names, map[string]bool{}
		for _, n := range recentSeries {
			b.only[n] = true
		}
		fr := s.shown.Frames
		for i := max(0, len(fr)-60); i < len(fr); i++ {
			b.addFrame(&fr[i])
		}
		s.recent, s.recentKey = b.finish(), s.shown.FrameCount
	}
	return s.recent
}

// dropBuilt drops everything built from the client's ring for a hidden tab (the 8-h profile: ~160 MB per tab); the next
// prepare rebuilds it (~125 ms for an hour of frames). Kept: the ring, the normal bands (a refetch is a collector request),
// the zoom and its fetched frames (only its builder and view go), the selection, pin and notes. UI goroutine only.
func (s *srvTab) dropBuilt() {
	s.dropData()
	s.view, s.shown, s.cgNow = nil, ServerView{}, nil
	if z := s.zoom; z != nil {
		z.mu.Lock()
		z.builder, z.shown = nil, ServerView{}
		z.mu.Unlock()
	}
}

func (s *srvTab) env(name string) []chart.Column {
	if c, ok := s.envs[name]; ok {
		return c
	}
	// Always one column per pixel, empty (N == 0) without data: charts index these by pixel. Before the first
	// frame arrives every series is missing, and an empty slice here crashed the tab on open.
	cols := make([]chart.Column, max(s.envAxis.X1-s.envAxis.X0, 0))
	if c := s.data.col(name); c != nil {
		lo, hi := c.bounds()
		cols = chart.EnvelopeOf(s.data.Ts, lo, hi, c.Mean, s.envAxis)
	}
	s.envs[name] = cols
	return cols
}

func (s *srvTab) stack(family string, n int) *stackRes {
	if r := s.stacks[family]; r != nil {
		return r
	}
	layers, other := StackTopN(s.data, family, n)
	r := &stackRes{layers: append(layers, other)}
	for _, l := range r.layers {
		r.cols = append(r.cols, chart.Envelope(l.Mean, s.data.Ts, s.envAxis))
	}
	r.has = make([]bool, max(s.envAxis.X1-s.envAxis.X0, 0))
	for _, t := range s.data.Ts {
		if x := s.envAxis.BinCol(t); x >= 0 && x < len(r.has) {
			r.has[x] = true
		}
	}
	s.stacks[family] = r
	return r
}

// band is one fixed layer of a stack: mean is aligned to serverData.Ts, NaN where the band has no point.
type band struct {
	name, label string
	col         color.NRGBA
	mean        []float64
}

// fixedStack is a stack of the bands bands returns (called on a cache miss only), cached like stack (both are dropped with
// envs). A band missing at a point adds 0 there; a point where every band is missing is a gap (has stays false).
func (s *srvTab) fixedStack(key string, bands func() []band) *stackRes {
	key = "fixed:" + key // apart from the family keys of stack
	if r := s.stacks[key]; r != nil {
		return r
	}
	r := &stackRes{has: make([]bool, max(s.envAxis.X1-s.envAxis.X0, 0))}
	for _, b := range bands() {
		r.layers = append(r.layers, Layer{Name: b.name, Colour: b.col, Mean: b.mean})
		r.labels = append(r.labels, b.label)
		r.cols = append(r.cols, chart.Envelope(b.mean, s.data.Ts, s.envAxis))
	}
	for _, cs := range r.cols {
		for x, c := range cs {
			r.has[x] = r.has[x] || c.N > 0
		}
	}
	s.stacks[key] = r
	return r
}

// gapPx: wider gaps than this between points are drawn as gaps.
func (s *srvTab) gapPx() float32 { return chart.GapPx(s.envAxis) }

// timeAxis is the chart axis at the server second nowSec: T1 snaps up to the bin after nowSec's and never falls for one range,
// width and Bin, so clock-offset jitter can't flip it; a step back of more than 2 bins resets it.
func (s *srvTab) timeAxis(nowSec int64, x0, x1 int) chart.Axis {
	if z := s.zoom; z != nil { // held: time passing does not move a zoom
		return zoomAxis(z.from, z.to, x0, x1, z.step)
	}
	bin := chart.AxisBin(s.rangeSec, int64(x1-x0), s.maxStep)
	// floor+1, not ceil: at nowSec on a boundary ceil puts the newest frame's bin at X1, off screen
	t1 := (chart.FloorDiv(nowSec, bin) + 1) * bin
	if k := [4]int64{s.rangeSec, int64(x0), int64(x1), bin}; k == s.t1Key && t1 <= s.t1 && t1 >= s.t1-2*bin {
		t1 = s.t1
	} else {
		s.t1Key = k
	}
	s.t1 = t1
	return chart.Axis{T0: t1 - s.rangeSec, T1: t1, X0: x0, X1: x1, Bin: bin}
}

// holdYmax is chart idx's y top for this frame's data top m (see yHold).
func (s *srvTab) holdYmax(idx int, m float64, lines bool) float64 {
	a := s.axis
	k := yHoldKey{rangeSec: s.rangeSec, bin: a.Bin, x0: a.X0, x1: a.X1, lview: s.lview, byProc: s.byProc, gpuByProc: s.gpuByProc, lines: lines, b: s.builder}
	if z := s.fetching(); z != nil {
		k.b = z.builder // the builder the charts read
	}
	if s.zoom != nil {
		k.zoom = s.zoom.from
	}
	if h := &s.yHold[idx]; h.key != k || m > h.v || a.T1 != h.t1 {
		*h = yHold{key: k, t1: a.T1, v: m}
	}
	return s.yHold[idx].v
}

// colAt is column x's value, or the nearest within r px (a sparse range leaves columns empty).
func colAt(cols []chart.Column, x, r int) (chart.Column, bool) {
	for d := 0; d <= r; d++ {
		for _, i := range []int{x - d, x + d} {
			if i >= 0 && i < len(cols) && cols[i].N > 0 {
				return cols[i], true
			}
		}
	}
	return chart.Column{}, false
}

// lastCol is the newest column with data.
func lastCol(cols []chart.Column) (chart.Column, bool) {
	for i := len(cols) - 1; i >= 0; i-- {
		if cols[i].N > 0 {
			return cols[i], true
		}
	}
	return chart.Column{}, false
}

// pointerEvents reads the charts' pointer events and, when esc, the tab's Esc.
func (s *srvTab) pointerEvents(gtx layout.Context, esc bool) {
	for i := range s.tags {
		for {
			ev, ok := gtx.Event(pointer.Filter{Target: &s.tags[i],
				Kinds: pointer.Move | pointer.Enter | pointer.Leave | pointer.Press | pointer.Drag | pointer.Release | pointer.Cancel})
			if !ok {
				break
			}
			e, ok := ev.(pointer.Event)
			if !ok {
				continue
			}
			x, y := int(e.Position.X), int(e.Position.Y)
			switch e.Kind {
			case pointer.Enter, pointer.Move:
				s.hoverX, s.hoverY, s.hoverChart = x, y, i
			case pointer.Leave:
				if s.hoverChart == i && !s.pressing {
					s.hoverX = -1
				}
			case pointer.Press:
				if e.Buttons == pointer.ButtonPrimary {
					s.pressing, s.pressX, s.pressY, s.pressChart, s.dragX = true, x, y, i, x
					s.mouseFocus, s.pressed = i, true
					gtx.Execute(key.FocusCmd{Tag: &s.tags[i]}) // Left, Right and Shift+F10 then reach this chart
				} else if e.Buttons.Contain(pointer.ButtonSecondary) {
					if s.secondary(i, x, y); s.menuAsk != nil {
						s.mouseFocus, s.pressed = i, true // the menu gives the focus back to this chart when it closes
					}
				}
			case pointer.Drag:
				s.dragX, s.hoverX = x, x
			case pointer.Release:
				if s.pressing {
					s.release(gtx, x, e.Time)
				}
				s.pressing = false
			case pointer.Cancel:
				s.pressing = false
			}
		}
		s.chartKeys(gtx, i)
	}
	for esc {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			if s.noting && gtx.Focused(&s.editor) { // Esc in the editor closes it and keeps the selection
				s.cancelNote()
			} else if gtx.Focused(&s.proc.filter) { // Esc in the process filter clears it and lets go of the keys
				s.proc.filter.SetText("")
				gtx.Execute(key.FocusCmd{})
			} else if gtx.Focused(&s.ev.filter) { // and so in the events filter
				s.ev.filter.SetText("")
				gtx.Execute(key.FocusCmd{})
			} else {
				s.escape()
				s.letGo(gtx)
			}
		}
	}
}

// letGo takes the keyboard focus off a focused chart; focus anywhere else (the table, the filter) stays.
func (s *srvTab) letGo(gtx layout.Context) {
	for i := range s.tags {
		if gtx.Focused(&s.tags[i]) {
			gtx.Execute(key.FocusCmd{})
		}
	}
}

// escape clears everything Esc clears.
func (s *srvTab) escape() {
	s.zoomOff()
	s.pinT, s.selA, s.selB, s.sticky, s.stickyKind = 0, 0, 0, "", focusNone
	s.help, s.helpKept = "", ""
	s.hidden, s.only = [nCharts][]string{}, [nCharts]string{}
}

// doAction runs a legend entry's action.
func (s *srvTab) doAction(gtx layout.Context, action string) {
	kind, arg, _ := strings.Cut(action, ":")
	switch kind {
	case "help":
		s.helpKept = arg
	case "mode":
		s.toggleMode(arg)
	case "copy":
		s.copyReq, s.copyKind = arg, "Command"
	}
}

// toggleMode switches the chart with mode key k between stack and lines.
func (s *srvTab) toggleMode(k string) {
	s.cfg.set(func(st *settings) {
		v := !st.chartLines(k)
		if v == (st.Stacks == "lines") { // the default: no entry, so a later Stacks change applies to this chart
			delete(st.ChartLines, k)
			return
		}
		if st.ChartLines == nil {
			st.ChartLines = map[string]bool{}
		}
		st.ChartLines[k] = v
	})
}

// toggleSticky makes name the sticky focus, or clears it when it already is.
func (s *srvTab) toggleSticky(name string, kind focusKind) {
	if s.sticky == name {
		s.sticky, s.stickyKind = "", focusNone
		return
	}
	s.sticky, s.stickyKind = name, kind
}

// release ends a press: a short move is a click (a legend entry toggles focus, a session bar selects its span; in the plot a
// click clears a sticky focus, else it pins the moment and makes the layer or line under it sticky), a longer one selects the
// dragged span.
func (s *srvTab) release(gtx layout.Context, x int, at time.Duration) {
	a := s.axis
	if abs(x-s.pressX) < 4 {
		for _, l := range s.legend[s.pressChart] {
			if image.Pt(s.pressX, s.pressY).In(l.r) {
				if l.action != "" {
					s.doAction(gtx, l.action)
				} else {
					s.toggleSticky(l.name, l.kind)
				}
				return
			}
		}
		if s.pressChart == chSessions {
			for _, r := range s.sessRects {
				if image.Pt(s.pressX, s.pressY).In(r.r) {
					s.selA, s.selB, s.pinT = r.t0, r.t1, 0
					return
				}
			}
		}
		if x >= a.X0 && x < a.X1 {
			if s.doubleClick(x, at) { // back to the default view: the first click's pin goes too
				s.escape()
				return
			}
			if s.sticky != "" { // a sticky layer moves to the bottom: the same pixel then hits another one
				s.sticky, s.stickyKind, s.pinT = "", focusNone, 0
				return
			}
			s.pinT, s.selA, s.selB = a.T(min(x+s.scroll, a.X1-1)), 0, 0 // as cursorX: never past T1
			if h := s.hit[s.pressChart]; h != nil {
				if name := h(s.pressX, s.pressY); name != "" {
					s.sticky, s.stickyKind = name, s.hitKind[s.pressChart]
				}
			}
		}
		return
	}
	lo, hi := min(x, s.pressX), max(x, s.pressX)
	lo, hi = max(lo, a.X0), min(hi, a.X1)
	if hi > lo {
		s.selA, s.selB, s.pinT = a.T(min(lo+s.scroll, a.X1-1)), a.T(min(hi+s.scroll, a.X1)), 0 // T(X1) is T1
	}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// wallNow is this computer's clock for the views and the -demo data; a var: the goldens fix it.
var wallNow = time.Now

// hostNow is the host's clock, in seconds.
func hostNow(v ServerView) int64 {
	return chart.FloorDiv(wallNow().UnixMilli(), 1000) + int64(math.Round(v.OffsetMs/1000))
}

// serverView is the client's snapshot, or the -demo data for the current range.
func (u *ui) serverView(plotW int) ServerView {
	s := u.sv
	if s.demo == nil {
		st := u.srv.Status()
		if s.view == nil || st.FrameCount != s.view.FrameCount || st.LastSeq != s.view.LastSeq || st.BucketVer != s.view.BucketVer {
			v := u.srv.Snapshot()
			s.view = &v
		}
		v := *s.view
		v.State, v.LastErr, v.AgeSec, v.OffsetMs, v.RttMs = st.State, st.LastErr, st.AgeSec, st.OffsetMs, st.RttMs
		return v
	}
	k := [2]int64{s.rangeSec, s.step(plotW)}
	if k != s.demoKey {
		v := demoView(wallNow().Unix(), k[0], k[1])
		if u.cur.name == tabLocal {
			v = localDemoView(wallNow().Unix(), k[0], k[1])
		}
		s.demoGen++
		v.BucketVer = s.demoGen
		s.demo, s.demoKey = &v, k
	}
	return *s.demo
}

func (u *ui) serverTab(gtx layout.Context) layout.Dimensions {
	s := u.sv
	for i := range s.rowBtn {
		if s.rowBtn[i].Clicked(gtx) && s.rowName[i] != "" {
			s.toggleSticky(s.rowName[i], s.rowKind[i])
		}
		u.sideRowMenu(gtx, i)
	}
	if s.evBtn.Clicked(gtx) {
		s.lview = lvEvents
	}
	s.cfg = u.settings
	u.barClicks(gtx)
	if s.hideView != s.lview { // hide and only belong to the view's charts: slots are reused across views
		s.hidden, s.only, s.hideView = [nCharts][]string{}, [nCharts]string{}, s.lview
		s.letGo(gtx) // and the focus: a kept one would outline another chart
	}
	s.menuUp, s.pressed = u.mn.open, false
	s.pointerEvents(gtx, !u.dp.open && (u.dd == nil || !u.dd.open)) // the open Display panel and an open dropdown take Esc
	if q := s.menuAsk; q != nil {
		s.menuAsk = nil
		u.openChartMenu(q)
	}
	if s.copyReq != "" {
		u.copyOut(gtx, s.copyKind, s.copyReq, false) // a fix command or a chart value: not process details
		s.copyReq = ""
	}
	if f := s.proc.pm.copy; f != nil { // here, not in the table: name menus open on chart views too
		s.proc.pm.copy = nil
		if kind, text := f(); text != "" {
			u.copyOut(gtx, kind, text, true) // process details, command lines and event texts: private
		}
	}
	s.help = s.helpKept
	if s.hoverX >= 0 && !s.pressing {
		for _, l := range s.legend[s.hoverChart] {
			if id, ok := strings.CutPrefix(l.action, "help:"); ok && image.Pt(s.hoverX, s.hoverY).In(l.r) {
				s.help = id
			}
		}
	}
	s.area = ""
	if h := s.hit[s.hoverChart]; h != nil && s.hoverX >= 0 && !s.pressing {
		s.area = h(s.hoverX, s.hoverY)
	}
	s.drawn, s.sideLines = s.drawn[:0], s.sideLines[:0]
	s.drawnNotes, s.notesDone = s.drawnNotes[:0], false

	inset := gtx.Dp(4)
	u.dp.top = inset // the Display panel opens at the body's top, under the top bar
	body := gtx.Constraints.Max.X - 2*inset
	u.sideEvents(gtx, body)
	dock, panel := u.sideSize(gtx, body)
	chartsW := body - dock
	v := u.serverView(serverPlotW(gtx.Constraints.Max.X, gtx))
	nowSec := hostNow(v)
	a := s.timeAxis(nowSec, s.gut.x0(gtx), chartsW-gtx.Dp(8))
	s.axis = a
	if s.zoom != nil { // held: time passing does not move a zoom
		u.setScroll(nil, 0)
	} else {
		u.setScroll(geomOf(a), unix(wallNow())+math.Round(v.OffsetMs/1000)) // hostNow's clock, to the sub-second
	}
	s.scroll = u.frameScroll
	u.labW = 0
	s.shown = v // the header keeps reading v, so it ticks through a zoom
	s.cgNow = nil
	for i := len(v.Frames) - 1; i >= 0 && s.cgNow == nil; i-- { // the live view's newest frame with cgroups: a tick whose read was skipped has none
		s.cgNow = v.Frames[i].Cgroups
	}
	if z := s.fetching(); z != nil {
		z.resume(u.srv, v.State == "live")
		s.shown = z.view()
		s.shown.Latest = v.Latest // the Known rows name the present state
	}
	s.prepare(s.shown, a)
	u.procOpen(v)
	if s.demo == nil && s.rangeSec > 3600 && needsRefill(v) && time.Since(s.refillAt) > 10*time.Minute {
		s.refillAt = time.Now() // a hole between the backfill and the ring: ask for a fresh backfill
		u.srv.Restart()
	}

	dims := layout.UniformInset(unit.Dp(4)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return u.ground(gtx, func(gtx layout.Context) layout.Dimensions { return u.zoomStrip(gtx, nowSec) })
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				if s.lview == lvEvents {
					return u.card(gtx, u.eventsBody)
				}
				return layout.Flex{}.Layout(gtx, // over Acrylic: opaque charts and events panel, the gutter between them shows it
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						if s.lview == lvProcs || s.lview == lvCommands { // tables: cards like the plots
							return u.card(gtx, u.remoteCharts)
						}
						return u.ground(gtx, u.remoteCharts)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return u.ground(gtx, func(gtx layout.Context) layout.Dimensions { return u.sideDock(gtx, dock, panel) })
					}))
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return u.statusStrip(gtx, headerItems(u.cur.name, v, s.selfCPU(v), s.demo != nil))
			}))
	})
	if len(s.drawn) == 0 { // no plot this frame (Processes, Commands, Events): nothing scrolls, so the redraw loop keeps its idle cadence
		u.setScroll(nil, 0)
	}
	for i := range s.hit { // a chart of a hidden view must not serve the area
		if !slices.ContainsFunc(s.drawn, func(d drawnChart) bool { return d.idx == i }) {
			s.hit[i], s.hitKind[i] = nil, focusNone
		}
	}
	if s.lview != lvEvents { // no chart drew a label: the gutter, and so the axis, stays as the last chart view had it
		s.gut.done(gtx, u.labW, [3]int64{int64(s.lview), s.rangeSec, int64(gtx.Sp(100))})
	}
	return dims
}

// remoteViews are the remote's views in its header's order: Charts, Processes, Commands, Events.
var remoteViews = [...]struct {
	v    int
	name string
}{{lvOverview, "Charts"}, {lvProcs, "Processes"}, {lvCommands, "Commands"}, {lvEvents, "Events"}}

// selfCPU is the header's reading of the collector's own CPU: the chart's newest value, or in a zoom the newest live frame's.
func (s *srvTab) selfCPU(v ServerView) string {
	if n := len(v.Frames); s.zoom != nil && n > 0 {
		return fmt.Sprintf("%.1f %%", v.Frames[n-1].Self.CPU)
	}
	if c, ok := lastCol(s.env("self.cpu")); ok {
		return fmt.Sprintf("%.1f %%", c.Mean)
	}
	return "–"
}

type hdrItem struct {
	text string
	col  color.NRGBA
}

// headerItems is the header's right side for host (tabRemote or tabLocal). This computer's clock is the window's own, its
// header adds the scan interval, a failed Job Object cap and a GPU problem, and "collector down" carries the start command.
func headerItems(host string, v ServerView, selfCPU string, demo bool) []hdrItem {
	var out []hdrItem
	add := func(t string, col color.NRGBA) { out = append(out, hdrItem{t, col}) }
	state := func() { // live: the dot in OK and the word in Text1; any other state is a warning
		if v.State == "live" || demo {
			add("● ", darkTok.OK)
			add(v.State, darkTok.Text1)
			return
		}
		add("▲ "+v.State, darkTok.Warn)
	}
	if host != tabLocal {
		age := remoteCfg.label() + " data –"
		if !math.IsNaN(v.AgeSec) {
			age = fmt.Sprintf("%s data %.0f s old", remoteCfg.label(), v.AgeSec)
		}
		add(age+"   ·   ", darkTok.Text1)
		add(fmt.Sprintf("clock offset %+.0f ms   ·   ", v.OffsetMs), darkTok.Text1)
		state()
		add("   ·   daybook CPU "+selfCPU, darkTok.Text1)
	} else {
		age := "daybook data –"
		if !math.IsNaN(v.AgeSec) {
			age = fmt.Sprintf("daybook data %.0f s old", v.AgeSec)
		}
		add(age+"   ·   clock: local   ·   ", darkTok.Text1)
		state()
		if strings.HasPrefix(v.State, "collector down") {
			add("   ·   ▲ start it: "+localStartCmd, darkTok.Warn)
		}
		add("   ·   collector CPU "+selfCPU, darkTok.Text1)
		if n := procScanSec(v); n > 0 {
			add(fmt.Sprintf("   ·   process scan %d s", n), darkTok.Text1)
		}
		if st := limitsState(v); st != "" {
			add("   ·   ▲ "+st, darkTok.Warn)
		}
		if n := len(v.Frames); n > 0 && v.Frames[n-1].Win != nil {
			switch g := v.Frames[n-1].Win.GPUState; {
			case g == gpuStateNone: // no NVIDIA driver: a fact about the machine, not a problem
				add("   ·   no NVIDIA GPU", darkTok.Text2)
			case g != "" && g != "ok":
				add("   ·   ▲ GPU "+g, darkTok.Warn)
			}
		}
	}
	for _, st := range lastingStates(v) {
		add("   ·   ▲ "+st, darkTok.Warn)
	}
	if v.LastErr != "" {
		add("   ·   ◆ "+v.LastErr, darkTok.Crit)
	}
	return out
}

// limitsState is the collector's Job Object state when the cap failed (it then runs uncapped); "" when the cap holds. Every
// frame carries it (Self.Limits); a collector without that field falls back to the "limits: failed" probe error of its
// newest start, whose events all come in its first frame, collector-start among them.
func limitsState(v ServerView) string {
	if n := len(v.Frames); n > 0 && v.Frames[n-1].Self.Limits != "" {
		if l := v.Frames[n-1].Self.Limits; !strings.HasPrefix(l, "limits: ok") {
			return l
		}
		return ""
	}
	return startError(v, "limits: failed")
}

// startError is the probe error starting with prefix that the collector's newest start reported ("" when none): a start's
// events all come in its first frame, collector-start among them.
func startError(v ServerView, prefix string) string {
	evs := make([][]serverEvent, 0, len(v.Buckets)+len(v.Frames))
	for _, b := range v.Buckets {
		evs = append(evs, b.Events)
	}
	for _, f := range v.Frames {
		evs = append(evs, f.Events)
	}
	for _, es := range slices.Backward(evs) {
		started := false
		for _, e := range es {
			if e.Kind == "probe-error" && strings.HasPrefix(e.Text, prefix) {
				return e.Text
			}
			started = started || e.Kind == "collector-start"
		}
		if started {
			return ""
		}
	}
	return ""
}

// procScanSec is the newest frame's per-process scan interval (0 when there is no frame).
func procScanSec(v ServerView) int {
	if n := len(v.Frames); n > 0 {
		return v.Frames[n-1].Self.ProcScanSec
	}
	return 0
}

// lastingStates are the newest frame's conditions that last (a stuck mount probe, paused 1-s history), for the header.
func lastingStates(v ServerView) []string {
	n := len(v.Frames)
	if n == 0 {
		return nil
	}
	f := &v.Frames[n-1]
	var out []string
	if st := f.Probes.MountState; st != "" && st != "ok" && st != "idle" {
		out = append(out, "mount probe "+st)
	}
	if f.Self.Paused {
		out = append(out, "recording paused (disk low)")
	}
	return out
}

func (u *ui) remoteCharts(gtx layout.Context) layout.Dimensions {
	gib, mu := u.memUnit()
	if u.cur.name == tabLocal {
		return u.localCharts(gtx)
	}
	s := u.sv
	users := map[string]bool{}
	for _, sp := range s.data.Sessions {
		if sp.End > s.axis.T0 {
			users[sp.User] = true
		}
	}
	laneH := withText(gtx, 15+4+3, 15) + len(users)*gtx.Sp(16) // srvChart's legend row and plot insets, then the rows
	fixed := func(h int, w layout.Widget) layout.FlexChild {
		return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = h, h
			return w(gtx)
		})
	}
	switch s.lview {
	case lvProcs:
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, layout.Flexed(1, u.procTable), fixed(eventLaneH(gtx), u.eventLane))
	case lvCommands:
		return u.hostCommands(gtx)
	}
	cores := len(coreNames(s.data, "util"))
	ch := []layout.FlexChild{
		layout.Flexed(18, func(gtx layout.Context) layout.Dimensions {
			// host busy: what the stack should add up to; the gap is CPU no cgroup or listed process holds
			busy := []lineSpec{{name: "host.cpu.busy_core", label: "host busy", col: u.tok.Overlay, scale: 1}}
			if s.byProc {
				return u.stackChart(gtx, chCPU, "CPU by process", "proc.cpu", 1, "% of one core", busy)
			}
			return u.stackChart(gtx, chCPU, "CPU by cgroup", "cg.cpu", 1, "% of one core", busy)
		}),
		fixed(withText(gtx, 22, 15)+min(cores, 8)*gtx.Sp(12), func(gtx layout.Context) layout.Dimensions {
			return u.heatStrip(gtx, chCores, "Load per core", coreNames(s.data, "util"), 0, 100, "%")
		}),
		layout.Flexed(14, func(gtx layout.Context) layout.Dimensions {
			return u.stackChart(gtx, chRAM, "RAM by cgroup (anon)", "cg.mem_anon", gib, mu,
				[]lineSpec{{name: "host.mem.used", label: "host used", col: u.tok.Overlay, scale: gib}})
		}),
		layout.Flexed(10, func(gtx layout.Context) layout.Dimensions {
			return u.lineChart(gtx, chPSI, "Pressure (avg10)", "%", 0, 5, []lineSpec{
				{name: "host.psi.cpu.some", label: "cpu", col: u.tok.Series[1], scale: 1, band: true},
				{name: "host.psi.mem.some", label: "memory", col: u.tok.Series[4], scale: 1},
				{name: "host.psi.io.some", label: "io", col: u.tok.Series[3], scale: 1},
				{name: "host.psi.mem.full", label: "memory full", col: u.tok.Series[5], scale: 1},
				{name: "host.psi.io.full", label: "io full", col: u.tok.Series[0], scale: 1},
				info("psi")}, nil)
		}),
		layout.Flexed(7, func(gtx layout.Context) layout.Dimensions {
			return u.lineChart(gtx, chDisk, "Disk free (/)", "GB", 0, 1, []lineSpec{
				{name: "host.root.free", label: "free", col: u.tok.Series[2], scale: 1e-9}}, nil)
		}),
	}
	// the storage, watcher and media rows and lines show only when their data exists
	d := s.data
	if d.reported("probe.mount_free", "probe.space_free", "probe.mount_total", "probe.space_total") { // a full box: free is 0, never put
		ch = append(ch, layout.Flexed(7, func(gtx layout.Context) layout.Dimensions { return u.storageChart(gtx) }))
	}
	lat := []lineSpec{{name: "probe.internet_ms", label: "internet", col: u.tok.Series[1], scale: 1, band: true}}
	var offline func(gtx layout.Context, r image.Rectangle)
	watcher := d.reported("probe.watcher_ms")
	if watcher {
		lat = append(lat, lineSpec{name: "probe.watcher_ms", label: "watcher", col: u.tok.Series[4], scale: 1})
	}
	if d.reported("probe.mount_ms") {
		lat = append(lat, lineSpec{name: "probe.mount_ms", label: "mount", col: u.tok.Series[3], scale: 1})
	}
	if watcher {
		lat, offline = append(lat, lineSpec{label: "shaded = watcher offline", col: u.tok.Text2}), u.peerOffline
	}
	ch = append(ch, layout.Flexed(10, func(gtx layout.Context) layout.Dimensions {
		return u.lineChart(gtx, chLatency, "Latency", "ms", 0, 20, lat, offline)
	}))
	if d.reported("probe.watcher_rx", "probe.watcher_tx") {
		ch = append(ch, layout.Flexed(8, func(gtx layout.Context) layout.Dimensions {
			return u.lineChart(gtx, chNet, "Watcher traffic (Tailscale)", "Mbit/s", 0, 1, []lineSpec{
				{name: "probe.watcher_rx", label: "rx", col: u.tok.Series[1], scale: 8 / 1e6, band: true},
				{name: "probe.watcher_tx", label: "tx", col: u.tok.Series[2], scale: 8 / 1e6}}, nil)
		}))
	}
	if len(users) > 0 {
		ch = append(ch, fixed(laneH, u.sessionLanes))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, append(ch, fixed(eventLaneH(gtx), u.eventLane))...)
}

// storageChart: free space on the mounted storage and in the space file, in TB; a total is a legend value only, and only once its probe has reported.
func (u *ui) storageChart(gtx layout.Context) layout.Dimensions {
	const tb = 1.0 / (1 << 40)
	specs := []lineSpec{
		{name: "probe.mount_free", label: "mount free", col: u.tok.Series[3], scale: tb},
		{name: "probe.space_free", label: "space file free", col: u.tok.Series[4], scale: tb}}
	for _, t := range []lineSpec{{name: "probe.mount_total", label: "mount total", col: u.tok.Series[3]}, {name: "probe.space_total", label: "space file total", col: u.tok.Series[4]}} {
		if _, ok := u.sv.data.Series[t.name]; ok {
			t.scale, t.legendOnly = tb, true
			specs = append(specs, t)
		}
	}
	return u.lineChart(gtx, chStorage, "Remote storage", "TB", 0, 1, append(specs, info("storage")), nil)
}

type lineSpec struct {
	name, label string
	col         color.NRGBA
	scale       float64
	band        bool
	legendOnly  bool   // the value in the legend, no line (another unit than the chart's axis)
	action      string // a spec without a name: the legend note's action (see rect.action)
}

type legendEntry struct {
	text    string
	col     color.NRGBA
	focus   string
	kind    focusKind
	action  string // see rect.action
	pinned  bool   // set by hlLabel: the chart's highlighted entry is the pinned name
	unitTag bool   // the unit, the last entry
	// For the legend menu: the shown name, and the columns the value is read from with their scale and unit.
	name  string
	full  string // hlLabel: the full name, the note and the value
	cols  []chart.Column
	scale float64
	unit  string

	friendly string // the layer's own friendly name, unshortened, without " +N": what a short name is set for; "" when it has none
}

// withText is n dp of which the text rows' t grow with the text size; at 100 % it is exactly gtx.Dp(n).
func withText(gtx layout.Context, n, t int) int {
	return gtx.Dp(unit.Dp(n)) + gtx.Sp(unit.Sp(t)) - gtx.Dp(unit.Dp(t))
}

// srvChart lays out a legend row and the plot rectangle below it, registers the chart's pointer area and draws the shared
// overlays (selection, pin, crosshair).
func (u *ui) srvChart(gtx layout.Context, idx int, legend []legendEntry, draw func(gtx layout.Context, r image.Rectangle)) layout.Dimensions {
	s := u.sv
	sz := gtx.Constraints.Max
	rowH := gtx.Sp(15) // the legend row holds 11-12 sp text
	x := s.axis.X0
	s.legend[idx] = s.legend[idx][:0]
	s.hit[idx], s.hitKind[idx] = nil, focusNone
	for i, e := range legend {
		switch { // the mark is not colour alone
		case e.pinned:
			legend[i].col = u.tok.Text1 // boxed below: a box takes no width, a long process name does not
		case e.focus != "" && e.focus == s.area:
			legend[i].text, legend[i].col = "▸ "+e.text, u.tok.Text1
		}
	}
	dc := drawnChart{idx: idx}
	for _, e := range legend {
		dc.legend, dc.cols = append(dc.legend, e.text), append(dc.cols, e.col)
		if e.pinned {
			dc.pinned = e.focus
		}
	}
	dk := len(s.drawn)
	s.drawn = append(s.drawn, dc)
	r := image.Rect(s.axis.X0, rowH+gtx.Dp(4), s.axis.X1, sz.Y-gtx.Dp(3)) // 4 dp: the top tick label clears the legend
	if idx == chEvents {
		r.Max.Y = sz.Y - gtx.Sp(16) // time labels below
	}
	s.plot[idx] = r
	plot := r.Dx() > 10 && r.Dy() > 4
	if plot {
		u.plotGround(gtx, r, u.tok.Surface1) // the plot's own ground, before the legend: a soft edge fades under it
	}
	// The unit closes the row, so a full row would cut it first: it is measured first and the others stop before it. A
	// unit wider than the row is cut like any entry. Its Text2 reads on the scrim, so it takes no swatch.
	unitW := 0
	if n := len(legend); n > 0 && legend[n-1].unitTag {
		m := op.Record(gtx.Ops) // measured only: not through label, which reports drawn text
		g2 := gtx
		g2.Constraints = layout.Constraints{Max: image.Pt(1<<20, rowH)}
		l := material.Label(u.th, 11, legend[n-1].text)
		l.MaxLines = 1
		if w := l.Layout(g2).Size.X; x+w <= sz.X {
			unitW = w
		}
		m.Stop()
	}
	for i, e := range legend {
		size := unit.Sp(11)
		if i == 0 {
			size = chartSp
		}
		tc, txt := u.overGlass(e.col), e.text // over the scrim a series colour fails 4.5:1: Text1, and a swatch carries it
		if tc != e.col {
			txt = strings.TrimPrefix(txt, "■ ") // the swatch replaces the mark
		}
		room := sz.X - x
		switch {
		case unitW == 0:
		case e.unitTag:
			x = min(x, sz.X-unitW)
			room = sz.X - x
		default:
			room -= unitW + gtx.Dp(14)
			if tc != e.col {
				room -= u.swatchWidth(gtx)
			}
			if room <= 0 {
				continue // nothing left before the unit: nothing to draw or to hit
			}
		}
		m := op.Record(gtx.Ops)
		g2 := gtx
		g2.Constraints = layout.Constraints{Max: image.Pt(max(room, 0), rowH)}
		d := label(u.th, g2, txt, tc, size)
		c := m.Stop()
		x0 := x
		if tc != e.col {
			st := op.Offset(image.Pt(x, 0)).Push(gtx.Ops)
			x += u.swatch(gtx, e.col, rowH)
			st.Pop()
		}
		st := op.Offset(image.Pt(x, 0)).Push(gtx.Ops)
		c.Add(gtx.Ops)
		st.Pop()
		if e.pinned {
			chart.BoxRect(gtx.Ops, image.Rect(x0-gtx.Dp(3), 0, x+d.Size.X+gtx.Dp(3), rowH), u.tok.Pin) // inside the row: the 14-dp gap leaves room
		}
		if e.focus != "" || e.action != "" {
			s.legend[idx] = append(s.legend[idx], rect{r: image.Rect(x0, 0, x+d.Size.X, rowH), name: e.focus, kind: e.kind, action: e.action, entry: &legend[i]})
		}
		if e.unitTag {
			s.drawn[dk].unitAt = image.Rect(x0, 0, x+d.Size.X, rowH)
		}
		x += d.Size.X + gtx.Dp(14)
	}
	if plot {
		u.scrolled(gtx, func() {
			u.powerShade(gtx, r) // under the data
			draw(gtx, r)
			u.overlays(gtx, r)
		})
	}
	if gtx.Focused(&s.tags[idx]) && s.mouseFocus != idx && !s.pressed {
		chart.InnerStroke(gtx.Ops, image.Rectangle{Max: sz}, gtx.Dp(4), gtx.Dp(2), u.tok.Series[0])
		s.drawn[dk].ring = true
	}
	area := clip.Rect(image.Rectangle{Max: sz}).Push(gtx.Ops)
	event.Op(gtx.Ops, &s.tags[idx])
	pointer.CursorCrosshair.Add(gtx.Ops)
	area.Pop()
	return layout.Dimensions{Size: sz}
}

// onBatteryRuns: the pixel runs of the time axis spent on battery. None on AC, with the setting off, or without a power source (the server).
func (u *ui) onBatteryRuns() (runs [][2]int) {
	s := u.sv
	if _, ok := s.data.Series["win.on_ac"]; !ok || !u.settings.powerView() {
		return nil
	}
	cols := s.env("win.on_ac")
	on := func(c chart.Column) bool { return c.N > 0 && c.Mean < 0.5 }
	if !slices.ContainsFunc(cols, on) {
		return nil
	}
	spans := chart.BinSpans(cols, s.axis, s.gapPx())
	for x, c := range cols {
		switch {
		case !on(c):
		case len(runs) > 0 && runs[len(runs)-1][1] >= spans[x][0]:
			runs[len(runs)-1][1] = max(runs[len(runs)-1][1], spans[x][1])
		default:
			runs = append(runs, spans[x])
		}
	}
	return runs
}

func (u *ui) powerShade(gtx layout.Context, r image.Rectangle) {
	defer u.plotClip(gtx.Ops, r).Pop()
	for _, run := range u.onBatteryRuns() {
		chart.FillRect(gtx.Ops, image.Rect(run[0], r.Min.Y, run[1], r.Max.Y), u.tok.ShadeBattery)
		u.sv.drawn[len(u.sv.drawn)-1].shaded += run[1] - run[0]
	}
}

const (
	shedTip = "process scan every 10 s (collector under load); CPU and I/O shown on the seconds they cover"
	heldTip = "provisional: replaced when the next scan arrives"
)

// pointRuns are the pixel runs of the time axis over the points where on holds.
func (s *srvTab) pointRuns(on func(j int) bool) (runs [][2]int) {
	d, a := s.data, s.axis
	for j, t := range d.Ts {
		if !on(j) {
			continue
		}
		x0 := a.X(t)
		x1 := max(a.X(t+max(d.Step[j], 1)), x0+1)
		if n := len(runs); n > 0 && runs[n-1][1] >= x0 {
			runs[n-1][1] = max(runs[n-1][1], x1)
		} else {
			runs = append(runs, [2]int{x0, x1})
		}
	}
	return runs
}

func (d *serverData) shedAt(j int) bool { return j >= 0 && j < len(d.Shed) && d.Shed[j] > 0 }
func (d *serverData) heldAt(j int) bool { return j >= 0 && j < len(d.Held) && d.Held[j] }

// provisional: a held point worth marking. A lone held second (the copy between two 2-s scans) is not; a held second under
// shed, or in a held run of 2 s or more (a late scan), is.
func (d *serverData) provisional(j int) bool {
	return d.heldAt(j) && (d.shedAt(j) || d.heldAt(j-1) || d.heldAt(j+1))
}

// loadMarks marks a process-rate stack: a band along the bottom under the seconds whose process scan was shed (the
// collector under load), and hatching over the provisional seconds (rates held from the last scan until the next one).
func (u *ui) loadMarks(gtx layout.Context, r image.Rectangle) {
	s := u.sv
	d, dc := s.data, &s.drawn[len(s.drawn)-1]
	band := gtx.Dp(4)
	for _, run := range s.pointRuns(d.shedAt) {
		chart.FillRect(gtx.Ops, image.Rect(run[0], r.Max.Y-band, run[1], r.Max.Y), u.tok.Violet)
		dc.shedPx += run[1] - run[0]
	}
	for _, run := range s.pointRuns(d.provisional) {
		// u.text3, not tok.Text3: frameGlass swaps tok.Text3 for Text2 on glass, and the hatch must not change with it
		chart.Hatch(gtx.Ops, image.Rect(run[0], r.Min.Y, run[1], r.Max.Y), gtx.Dp(4), withAlpha(u.text3, 160))
		dc.heldPx += run[1] - run[0]
	}
}

// loadTip is the tooltip of loadMarks' marks under the pointer in chart idx: the band's along the bottom, else a held
// second's; "" elsewhere.
func (u *ui) loadTip(gtx layout.Context, idx int, r image.Rectangle) string {
	s := u.sv
	if s.hoverChart != idx || !image.Pt(s.hoverX, s.hoverY).In(r) {
		return ""
	}
	j := s.data.at(s.axis.T(s.hoverX + s.scroll))
	switch {
	case s.data.shedAt(j) && s.hoverY >= r.Max.Y-gtx.Dp(8):
		return shedTip
	case s.data.provisional(j):
		return heldTip
	}
	return ""
}

func (u *ui) overlays(gtx layout.Context, r image.Rectangle) {
	s := u.sv
	a := s.axis
	defer u.plotClip(gtx.Ops, r).Pop()
	if s.pressing && abs(s.dragX-s.pressX) >= 4 {
		chart.FillRect(gtx.Ops, image.Rect(min(s.dragX, s.pressX)+u.scrollPx, r.Min.Y, max(s.dragX, s.pressX)+u.scrollPx, r.Max.Y), u.tok.Selection)
	} else if s.selB > s.selA {
		chart.FillRect(gtx.Ops, image.Rect(a.X(s.selA), r.Min.Y, max(a.X(s.selB), a.X(s.selA)+1), r.Max.Y), u.tok.Selection)
	}
	if !s.notesDone { // the first chart of the view that has a plot
		s.notesDone = true
		u.drawNotes(gtx, r)
	}
	if s.pinT != 0 {
		x := a.X(s.pinT)
		chart.FillRect(gtx.Ops, image.Rect(x, r.Min.Y, x+1, r.Max.Y), u.tok.Pin)
	}
	dc := &s.drawn[len(s.drawn)-1] // srvChart recorded this chart just before
	if s.hoverX >= r.Min.X && s.hoverX < r.Max.X && (u.crosshair() || s.hoverChart == dc.idx) {
		chart.FillRect(gtx.Ops, image.Rect(s.hoverX+u.scrollPx, r.Min.Y, s.hoverX+u.scrollPx+1, r.Max.Y), u.tok.Cursor)
		dc.cursor = true
	}
}

// hlLabel is the label of name's legend entry: its full name and value, and the unit. A pinned entry is marked
// (boxed) in the legend too, so the box, the label and the outline follow the chart's one match rule.
func hlLabel(legend []legendEntry, name, unitTxt string, pinned bool) string {
	for i, e := range legend {
		if name != "" && e.focus == name {
			t := strings.TrimSpace(e.full + " " + unitTxt)
			legend[i].pinned = pinned
			return t
		}
	}
	return ""
}

// focusLabel records the highlighted name and draws its label on the panel colour: by the pointer while it is over this
// plot and follow is set, else in the plot's top-left corner (a pinned name away from its layer, a legend-hovered name).
func (u *ui) focusLabel(gtx layout.Context, idx int, r image.Rectangle, hl, text string, follow, pinned bool) {
	s := u.sv
	dc := &s.drawn[len(s.drawn)-1]
	dc.hl, dc.label = hl, text
	if text == "" {
		return
	}
	m := op.Record(gtx.Ops)
	g2 := gtx
	g2.Constraints = layout.Constraints{Max: r.Size()}
	d := label(u.th, g2, text, u.tok.Text1, 11)
	c := m.Stop()
	p := r.Min.Add(image.Pt(gtx.Dp(4), gtx.Dp(2)))
	if follow && s.hoverChart == idx && image.Pt(s.hoverX, s.hoverY).In(r) {
		p = image.Pt(s.hoverX+gtx.Dp(10), max(s.hoverY-d.Size.Y-gtx.Dp(6), r.Min.Y))
		if p.X+d.Size.X > r.Max.X { // the right edge: the label goes left of the pointer, but stays in the plot
			p.X = max(s.hoverX-gtx.Dp(10)-d.Size.X, r.Min.X)
		}
	}
	p.X += u.scrollPx // drawn under the picture's offset: it stays where the pointer is
	box := image.Rectangle{Min: p, Max: p.Add(d.Size)}.Inset(-gtx.Dp(2))
	chart.FillRect(gtx.Ops, box, u.tok.Backing)
	if pinned {
		chart.BoxRect(gtx.Ops, box, u.tok.Pin)
	}
	st := op.Offset(p).Push(gtx.Ops)
	c.Add(gtx.Ops)
	st.Pop()
}

// cursorX is where legend values are read: the crosshair, else the newest data.
func (s *srvTab) cursorX() int {
	if s.hoverX >= s.axis.X0 && s.hoverX < s.axis.X1 {
		return min(s.hoverX+s.scroll, s.axis.X1-1) - s.axis.X0
	}
	return -1
}

func (s *srvTab) valueAt(cols []chart.Column, cx int) (float64, bool) {
	var c chart.Column
	var ok bool
	if cx >= 0 {
		c, ok = colAt(cols, cx, int(s.gapPx())+1)
	} else {
		c, ok = lastCol(cols)
	}
	return c.Mean, ok
}

func fmtVal(v float64) string {
	switch a := math.Abs(v); {
	case a >= 100:
		return fmt.Sprintf("%.0f", v)
	case a >= 10:
		return fmt.Sprintf("%.1f", v)
	default:
		return fmt.Sprintf("%.2f", v)
	}
}

// grid draws time lines (and labels under r) at a step that leaves >= 90 px between lines, aligned to local time.
func (u *ui) grid(gtx layout.Context, r image.Rectangle, labels bool) {
	a := u.sv.axis
	steps := []int64{10, 15, 30, 60, 300, 600, 900, 1800, 3600, 3 * 3600, 6 * 3600, 12 * 3600, 86400, 2 * 86400, 7 * 86400}
	step := steps[len(steps)-1]
	for _, st := range steps {
		if float64(a.X1-a.X0)*float64(st)/float64(a.T1-a.T0) >= float64(gtx.Dp(90)) {
			step = st
			break
		}
	}
	_, off := wallNow().Zone()
	for t := a.T0 - floorMod(a.T0+int64(off), step) + step; t <= a.T1; t += step {
		x := a.X(t)
		chart.FillRect(gtx.Ops, image.Rect(x, r.Min.Y, x+1, r.Max.Y), u.tok.Grid)
		if labels {
			f := u.clock(false)
			if step < 60 {
				f = u.clock(true)
			} else if step >= 86400 {
				f = "Mon 2 Jan"
			} else if a.T1-a.T0 > 86400 && floorMod(t+int64(off), 86400) == 0 {
				f = "Mon 2"
			}
			st := op.Offset(image.Pt(x-gtx.Dp(40), r.Max.Y+gtx.Dp(1))).Push(gtx.Ops)
			g2 := gtx
			g2.Constraints = layout.Exact(image.Pt(gtx.Dp(80), gtx.Sp(14)))
			layout.N.Layout(g2, func(gtx layout.Context) layout.Dimensions {
				return label(u.th, gtx, time.Unix(t, 0).Format(f), u.tok.Text3, 10)
			})
			st.Pop()
		}
	}
}

func floorMod(a, b int64) int64 { return a - chart.FloorDiv(a, b)*b }

// lineChart: per series a min-max envelope (light) and the mean line; the band series gets the faint violet normal band and its
// out-of-band columns in the warning colour. A spec without a name is a legend note only.
func (u *ui) lineChart(gtx layout.Context, idx int, title, unitTxt string, ymin, ymaxFloor float64, specs []lineSpec,
	under func(gtx layout.Context, r image.Rectangle)) layout.Dimensions {
	s := u.sv
	cx := s.cursorX()
	s.bandMu.Lock()
	bands := s.bands
	s.bandMu.Unlock()
	legend := []legendEntry{{text: title, col: u.tok.Text1}}
	cols := make([][]chart.Column, len(specs))
	focus, fk := s.focusBoth()
	dim := make([]bool, len(specs)) // a focus on one of this chart's lines dims the others; on none, the chart draws as usual
	for _, sp := range specs {
		if sp.name != "" && !sp.legendOnly && focusMatch(sp.name, focus, kindLine, fk) {
			for i, o := range specs {
				dim[i] = !focusMatch(o.name, focus, kindLine, fk)
			}
			break
		}
	}
	for i, sp := range specs {
		if sp.name == "" {
			legend = append(legend, legendEntry{text: sp.label, col: sp.col, action: sp.action})
			continue
		}
		cols[i] = s.env(sp.name)
		val := "–"
		if v, ok := s.valueAt(cols[i], cx); ok {
			val = fmtVal(v * sp.scale)
		}
		mark := "■"
		if sp.legendOnly {
			mark = "·"
		}
		e := legendEntry{text: fmt.Sprintf("%s %s %s %s", mark, sp.label, val, unitTxt), col: sp.col, name: sp.label, cols: cols[i], scale: sp.scale, unit: unitTxt,
			full: sp.label + " " + val + " " + unitTxt}
		if !sp.legendOnly {
			e.focus, e.kind = sp.name, focusSeries
		}
		if dim[i] {
			e.col = u.tok.Text2
		}
		if !s.shows(idx, sp.name) { // hidden: no line, no part in the y axis or the hit test
			e.col, cols[i] = u.tok.Text2, nil
		}
		legend = append(legend, e)
	}
	hl := "" // the focused line, else the one under the pointer
	for _, sp := range specs {
		if sp.name != "" && !sp.legendOnly && focusMatch(sp.name, focus, kindLine, fk) {
			hl = sp.name
			break
		}
	}
	if hl == "" && s.hoverChart == idx {
		hl = s.area
	}
	pinned := hl != "" && hl == s.sticky
	hlText := hlLabel(legend, hl, "", pinned)
	return u.srvChart(gtx, idx, legend, func(gtx layout.Context, r image.Rectangle) {
		defer u.focusLabel(gtx, idx, r, hl, hlText, !pinned || s.area == hl, pinned) // over the lines
		a := s.axis
		ymax := ymaxFloor
		for i, sp := range specs {
			for _, c := range cols[i] {
				if c.N > 0 && !sp.legendOnly {
					ymax = math.Max(ymax, c.Max*sp.scale)
				}
			}
		}
		ymax = s.holdYmax(idx, ymax*1.08, false)
		dc := &s.drawn[len(s.drawn)-1] // srvChart recorded this chart just before draw
		dc.ymax, dc.alpha = ymax, make([]uint8, len(specs))
		ymap := u.yAxis(gtx, r, ymin, ymax, unitTxt)
		tol := gtx.Dp(6)
		s.hit[idx], s.hitKind[idx] = func(x, y int) string {
			if !image.Pt(x, y).In(r) {
				return ""
			}
			return lineHit(specs, cols, ymap, a.BinCol(a.T(x+s.scroll)), y, tol) // only a bin's own column holds data
		}, focusSeries
		defer u.plotClip(gtx.Ops, r).Pop()
		if under != nil {
			under(gtx, r)
		}
		gap := s.gapPx()
		fills, strokes := newPlotBatch(), newPlotBatch()
		bandCol := u.tok.Text3
		bandCol.A = 45
		type drawn struct { // one spec's line, drawn after the grid so the gridlines lie over the fills
			xs, ys []float32
			lc     color.NRGBA
			out    []float32 // out-of-band marks (NaN: none)
		}
		lines := make([]*drawn, len(specs))
		for i, sp := range specs {
			if sp.name == "" || sp.legendOnly || !s.shows(idx, sp.name) {
				continue
			}
			var hb *hourBand
			if sp.band && bands != nil {
				hb = bands[sp.name]
			}
			if hb != nil {
				for x := r.Min.X; x < r.Max.X; x++ {
					if lo, hi, ok := hb.at(a.T(x), time.Local); ok {
						fills.rect(image.Rect(x, int(ymap(hi*sp.scale)), x+1, int(ymap(lo*sp.scale))+1), bandCol)
					}
				}
			}
			lc, envA := sp.col, uint8(70)
			if dim[i] {
				lc.A, envA = 70, 25
			}
			dc.alpha[i] = lc.A
			env := color.NRGBA{sp.col.R, sp.col.G, sp.col.B, envA}
			xs := make([]float32, len(cols[i]))
			ys := make([]float32, len(cols[i]))
			spans := chart.BinSpans(cols[i], a, gap)
			for k, c := range cols[i] {
				xs[k], ys[k] = a.BinX(k), float32(math.NaN())
				if c.N == 0 {
					continue
				}
				ys[k] = ymap(c.Mean * sp.scale)
				if y0, y1 := int(ymap(c.Max*sp.scale)), int(ymap(c.Min*sp.scale)); y1-y0 >= 2 {
					fills.rect(image.Rect(spans[k][0], y0, spans[k][1], y1), env)
				}
			}
			lines[i] = &drawn{xs: xs, ys: ys, lc: lc}
			if hb != nil && a.T1-a.T0 >= 6*3600 { // the band is hourly: shorter ranges show it without marks
				out := outOfBandHours(cols[i], a, hb, time.Local)
				ws := make([]float32, len(ys))
				for k := range ys {
					ws[k] = float32(math.NaN())
					if out[k] {
						ws[k] = ys[k]
					}
				}
				lines[i].out = ws
			}
		}
		s.parts[idx][0].flush(gtx.Ops, fills)
		u.yLines(gtx, r, ymin, ymax)
		u.grid(gtx, r, false)
		for _, l := range lines {
			if l == nil {
				continue
			}
			strokes.line(l.xs, l.ys, l.lc, u.lineWidth(), gap, false)
			if l.out != nil {
				strokes.line(l.xs, l.out, u.tok.Crit, 1.8, gap, false)
			}
		}
		s.parts[idx][1].flush(gtx.Ops, strokes)
	})
}

// stackChart stacks the top u.layers() of a family plus a dim violet "other"; the focused name moves to the bottom and the rest dim.
func (u *ui) stackChart(gtx layout.Context, idx int, title, family string, scale float64, unitTxt string, lines []lineSpec) layout.Dimensions {
	return u.stackChartX(gtx, idx, title, family, scale, unitTxt, lines, nil)
}

// stackChartX is stackChart with note, which adds text to a layer's legend entry (nil: none). A line without a name is a
// legend note only.
func (u *ui) stackChartX(gtx layout.Context, idx int, title, family string, scale float64, unitTxt string, lines []lineSpec,
	note func(layer string) string) layout.Dimensions {
	return u.stackChartRes(gtx, idx, title, u.sv.stack(family, u.layers()), scale, unitTxt, lines,
		stackOpt{family: family, note: note, modeKey: u.cur.name + ":" + family})
}

// stackOpt: family names what the layers are ("" for a fixedStack: no peak outline, process-style names), note adds text to
// a layer's legend entry, help is a helpTexts id for the ⓘ entry, modeKey (when set) adds the stack-or-lines entry.
// overlap: the layers can share what they count (a shared GPU allocation is charged to every holder), so a stack or an
// "other" sum would mean nothing: always one line per layer, no "other", and lines lead the legend.
type stackOpt struct {
	family  string
	note    func(string) string
	help    string
	modeKey string
	overlap bool
}

// stackChartRes draws st as a stack, or as one line per layer when the chart's mode is on.
func (u *ui) stackChartRes(gtx layout.Context, idx int, title string, st *stackRes, scale float64, unitTxt string, lines []lineSpec,
	opt stackOpt) layout.Dimensions {
	s := u.sv
	family, note := opt.family, opt.note
	asLines := opt.overlap || opt.modeKey != "" && u.chartLines(opt.modeKey)
	if opt.overlap && len(st.layers) > 0 && st.labels == nil { // drop "other" from a copy: st is the shared cache entry
		c := *st
		c.layers, c.cols = c.layers[:len(c.layers)-1], c.cols[:len(c.cols)-1]
		st = &c
	}
	var reserved []color.NRGBA // the lines drawn over the stack keep their colours: no layer takes one
	for _, sp := range lines {
		if sp.name != "" && !sp.legendOnly {
			reserved = append(reserved, sp.col)
		}
	}
	if l := avoidColours(st.layers, reserved); len(l) > 0 && &l[0] != &st.layers[0] { // st is the shared cache entry: recolour a copy
		c := *st
		c.layers, st = l, &c
	}
	cx := s.cursorX()
	focus, fk := s.focusBoth()
	fixed := st.labels != nil // bands are not entities: only a focus on one of its own layers counts, and it dims no other stack
	if fixed {
		if !slices.ContainsFunc(st.layers, func(l Layer) bool { return l.Name == focus }) {
			focus = ""
		}
	} else if !fk.entity() { // a line or a core focus leaves the stacks alone
		focus = ""
	}
	kind, src := kindProc, focusProc // src: what this chart's own layers are, for its legend entries
	switch {
	case fixed:
		kind, src = kindLine, focusSeries
	case strings.HasPrefix(family, "cg."):
		kind, src = kindCg, focusCg
	case strings.HasPrefix(family, "net."):
		kind, src = kindNet, focusNet
	}
	order := make([]int, 0, len(st.layers))
	for i, l := range st.layers {
		if focusMatch(l.Name, focus, kind, fk) {
			order = append(order, i)
		}
	}
	for i, l := range st.layers {
		if !focusMatch(l.Name, focus, kind, fk) {
			order = append(order, i)
		}
	}
	order = slices.DeleteFunc(order, func(i int) bool { return !s.shows(idx, st.layers[i].Name) }) // order is this frame's own
	legend := []legendEntry{{text: title, col: u.tok.Text1}}
	if opt.modeKey != "" {
		legend = append(legend, legendEntry{text: map[bool]string{false: "as lines", true: "as stack"}[asLines], col: u.tok.Text2, action: "mode:" + opt.modeKey})
	}
	if opt.help != "" {
		legend = append(legend, legendEntry{text: "ⓘ", col: u.tok.Text2, action: "help:" + opt.help})
	}
	head := len(legend) // where the layers start: lines move here when they lead
	// named: the layers are programs, drawn by Settings > Program names
	nk, named := nameProc, !fixed
	switch {
	case !named, strings.HasPrefix(family, "proc."):
	case strings.HasPrefix(family, "cg."):
		nk = nameGroup
	case family == "net.total":
		nk = nameNet
	default:
		named = false // a GPU engine type
	}
	var legNames, longNames, fullNames, ownNames []string
	hover, under, underKind := u.settings.Proc.Expand == "hover", "", focusNone
	if named {
		legNames, longNames, fullNames, ownNames = layerNames(u.settings.Proc.Names, st.layers, nk, u.nameSrc(), u.short)
		if hover {
			under, underKind = s.legendHover()
		}
	}
	for i, l := range st.layers {
		val := "–"
		if v, ok := s.valueAt(st.cols[i], cx); ok {
			val = fmtVal(v * scale)
		}
		name := l.Name
		switch {
		case st.labels != nil:
			name = st.labels[i]
		case !strings.HasPrefix(family, "proc."):
			_, name = cutKind(name)
		}
		shown, friendly := name, ""
		if named {
			name, shown, friendly = legNames[i], fullNames[i], ownNames[i]
			if hover && focusMatch(l.Name, under, kind, underKind) || !hover && focusMatch(l.Name, s.sticky, kind, s.stickyKind) {
				name = longNames[i] // expanded: the name only; the note and value are never cut
			}
			if u.cur.name == tabLocal { // The server runs no chart fetch
				s.proc.noteDrawn(l.Name, nk)
			}
		}
		n := ""
		if note != nil {
			n = note(l.Name)
		}
		col := l.Colour
		if focus != "" && !focusMatch(l.Name, focus, kind, fk) || !s.shows(idx, l.Name) {
			col = u.tok.Text2
		}
		legend = append(legend, legendEntry{text: fmt.Sprintf("■ %s%s %s", name, n, val), col: col, focus: l.Name, kind: src,
			name: shown, full: shown + n + " " + val, cols: st.cols[i], scale: scale, unit: unitTxt, friendly: friendly})
	}
	lcols := make([][]chart.Column, len(lines))
	for i, sp := range lines {
		if sp.name == "" {
			legend = append(legend, legendEntry{text: sp.label, col: sp.col})
			continue
		}
		lcols[i] = s.env(sp.name)
		val := "–"
		if v, ok := s.valueAt(lcols[i], cx); ok {
			val = fmtVal(v * sp.scale)
		}
		legend = append(legend, legendEntry{text: fmt.Sprintf("— %s %s", sp.label, val), col: sp.col})
	}
	if opt.overlap { // rotate the line entries in front of the layers
		nl := len(legend) - head - len(st.layers)
		slices.Reverse(legend[head:])
		slices.Reverse(legend[head : head+nl])
		slices.Reverse(legend[head+nl:])
	}
	legend = append(legend, legendEntry{text: unitTxt, col: u.tok.Text2, unitTag: true})
	hl := "" // the focused layer (drawn first), else the one under the pointer
	if len(order) > 0 && focusMatch(st.layers[order[0]].Name, focus, kind, fk) {
		hl = st.layers[order[0]].Name
	} else if s.hoverChart == idx {
		hl = s.area
	}
	pinned := hl != "" && focusMatch(hl, s.sticky, kind, s.stickyKind)
	hlText := hlLabel(legend, hl, unitTxt, pinned)
	// The bottom layer (the focused one, else the largest) gets its per-column max as an outline: means hide a 1-s spike.
	var peak []chart.Column
	var peakCol color.NRGBA
	if !asLines && family != "" && len(order) > 0 && st.layers[order[0]].Name != "other" && !strings.HasPrefix(st.layers[order[0]].Name, unlistedPre) {
		pre, suf := familyParts(family)
		peak, peakCol = s.env(pre+st.layers[order[0]].Name+suf), st.layers[order[0]].Colour
	}
	marks := rateProcSeries(family) // a process-rate stack: the shed band and the held hatching
	return u.srvChart(gtx, idx, legend, func(gtx layout.Context, r image.Rectangle) {
		text, follow, tip := hlText, !pinned || s.area == hl, ""
		if marks {
			tip = u.loadTip(gtx, idx, r)
		}
		switch {
		case tip == shedTip || tip != "" && text == "": // the band's tip replaces the layer's label
			text, follow = tip, true
		case tip != "":
			text += "  ·  " + tip
		}
		defer u.focusLabel(gtx, idx, r, hl, text, follow, pinned) // over the layers
		a := s.axis
		w := len(st.has)
		tops := make([][]float32, len(order)) // cumulative, in draw order
		ymax := 0.0
		cum := make([]float64, w)
		for k, li := range order {
			tops[k] = make([]float32, w)
			for x := range w {
				if c := st.cols[li][x]; st.has[x] && c.N > 0 {
					if asLines {
						cum[x] = c.Mean * scale
					} else {
						cum[x] += c.Mean * scale
					}
				} else if asLines {
					cum[x] = math.NaN()
				}
				if !math.IsNaN(cum[x]) {
					ymax = math.Max(ymax, cum[x])
				}
			}
			for x := range w {
				tops[k][x] = float32(cum[x])
			}
		}
		for i, sp := range lines {
			for _, c := range lcols[i] {
				if c.N > 0 && !sp.legendOnly {
					ymax = math.Max(ymax, c.Max*sp.scale)
				}
			}
		}
		for _, c := range peak {
			if c.N > 0 {
				ymax = math.Max(ymax, c.Max*scale)
			}
		}
		if ymax == 0 {
			ymax = 1
		}
		ytop := s.holdYmax(idx, ymax*1.08, asLines)
		ymap := u.yAxis(gtx, r, 0, ytop, unitTxt)
		dc := &s.drawn[len(s.drawn)-1] // srvChart recorded this chart just before draw
		dc.order, dc.ymax, dc.lines = order, ymax, asLines
		s.hit[idx], s.hitKind[idx] = func(x, y int) string {
			col := a.BinCol(a.T(x + s.scroll)) // only a bin's own column holds data
			if !image.Pt(x, y).In(r) || col < 0 || col >= w || !st.has[col] {
				return ""
			}
			if asLines { // the nearest line within 6 px
				specs, cols := make([]lineSpec, len(order)), make([][]chart.Column, len(order))
				for k, li := range order {
					specs[k], cols[k] = lineSpec{name: st.layers[li].Name, scale: scale}, st.cols[li]
				}
				return lineHit(specs, cols, ymap, col, y, 6)
			}
			return stackHit(order, st.layers, tops, ymap, col, y)
		}, src
		defer u.plotClip(gtx.Ops, r).Pop()
		xs := make([]float32, w)
		for x := range w {
			xs[x] = a.BinX(x)
		}
		gap := s.gapPx()
		fills, strokes := newPlotBatch(), newPlotBatch()
		lo := make([]float32, w)
		for x := range w {
			lo[x] = ymap(0)
		}
		if asLines { // no fills: the gridlines go under the lines
			u.yLines(gtx, r, 0, ytop)
			u.grid(gtx, r, false)
		}
		type top struct { // a layer's top line, drawn after the fills and the gridlines
			hi  []float32
			col color.NRGBA
		}
		var tops2 []top
		for k, li := range order {
			hi := make([]float32, w)
			if asLines {
				col := st.layers[li].Colour
				if focus != "" && !focusMatch(st.layers[li].Name, focus, kind, fk) {
					col.A = 60
				}
				dc.alpha = append(dc.alpha, col.A)
				for x := range w {
					hi[x] = ymap(float64(tops[k][x])) // a NaN top is a gap
				}
				strokes.line(xs, hi, col, u.lineWidth(), gap, false)
				continue
			}
			for x := range w {
				if !st.has[x] {
					hi[x] = float32(math.NaN())
					continue
				}
				hi[x] = ymap(float64(tops[k][x]))
			}
			col := st.layers[li].Colour // the top line is solid; the fill under it is translucent (35 %)
			fill := col
			fill.A = 89
			if focus != "" && !focusMatch(st.layers[li].Name, focus, kind, fk) {
				col.A, fill.A = 60, 30
			}
			dc.alpha = append(dc.alpha, col.A)
			tops2 = append(tops2, top{hi, col})
			fills.band(xs, slices.Clone(lo), hi, fill, gap) // lo moves up below: the batch keeps this layer's
			for x := range w {
				if st.has[x] {
					lo[x] = hi[x]
				}
			}
			if st.layers[li].Name == hl { // the highlighted layer's top edge, bright, drawn last over every layer and line
				defer polyline(gtx.Ops, xs, hi, 0, u.tok.Hilite, color.NRGBA{}, 2, gap)
			}
		}
		if !asLines {
			s.parts[idx][0].flush(gtx.Ops, fills)
			u.yLines(gtx, r, 0, ytop)
			u.grid(gtx, r, false)
			for _, t := range tops2 {
				strokes.line(xs, t.hi, t.col, u.lineWidth(), gap, false)
			}
		}
		for i, sp := range lines {
			if sp.legendOnly || sp.name == "" {
				continue
			}
			ys := make([]float32, len(lcols[i]))
			for k, c := range lcols[i] {
				ys[k] = float32(math.NaN())
				if c.N > 0 {
					ys[k] = ymap(c.Mean * sp.scale)
				}
			}
			strokes.line(xs, ys, sp.col, u.lineWidth(), gap, false)
		}
		if peak != nil {
			ys := make([]float32, len(peak))
			for k, c := range peak {
				ys[k] = float32(math.NaN())
				if c.N > 0 {
					ys[k] = ymap(c.Max * scale)
				}
			}
			strokes.line(xs, ys, peakCol, 1, gap, false)
		}
		s.parts[idx][1].flush(gtx.Ops, strokes)
		if marks {
			u.loadMarks(gtx, r)
		}
	})
}

// peerOffline shades spans between a peer-offline and the next peer-online event.
func (u *ui) peerOffline(gtx layout.Context, r image.Rectangle) {
	s := u.sv
	a := s.axis
	var from int64 = -1
	shade := func(t0, t1 int64) {
		chart.FillRect(gtx.Ops, image.Rect(max(a.X(t0), r.Min.X), r.Min.Y, min(a.X(t1)+1, r.Max.X), r.Max.Y), u.tok.ShadeOffline)
	}
	for _, e := range s.data.Events {
		switch {
		case e.Text != "watcher": // peer events of other tailnet peers
		case e.Kind == "peer-offline" && from < 0:
			from = e.T
		case e.Kind == "peer-online" && from >= 0:
			shade(from, e.T)
			from = -1
		}
	}
	if from >= 0 {
		shade(from, a.T1)
	}
}

// sessionLanes: one row per user, a bar per session labelled "title · method"; clicking a bar selects its span.
func (u *ui) sessionLanes(gtx layout.Context) layout.Dimensions {
	s := u.sv
	a := s.axis
	var users []string
	for _, sp := range s.data.Sessions {
		if sp.End > a.T0 && !slices.Contains(users, sp.User) {
			users = append(users, sp.User)
		}
	}
	legend := []legendEntry{{text: "Media sessions", col: u.tok.Text1}}
	s.sessRects = s.sessRects[:0]
	return u.srvChart(gtx, chSessions, legend, func(gtx layout.Context, r image.Rectangle) {
		rowH := gtx.Sp(16)
		u.grid(gtx, r, false)
		for ui, user := range users {
			y := r.Min.Y + ui*rowH
			u.gutterLabel(gtx, r.Min.X-gtx.Dp(6), y, rowH, user, u.tok.Text3, 10)
			for _, sp := range s.data.Sessions {
				if sp.User != user || sp.End <= a.T0 {
					continue
				}
				x0, x1 := max(a.X(sp.Start), r.Min.X), min(max(a.X(sp.End), a.X(sp.Start)+2), r.Max.X)
				br := image.Rect(x0, y+1, x1, y+rowH-1)
				col := ColourFor(sp.Title)
				chart.FillRect(gtx.Ops, br, color.NRGBA{col.R, col.G, col.B, 70}) // dark fill under light text
				chart.FillRect(gtx.Ops, image.Rect(br.Min.X, br.Min.Y, br.Max.X, br.Min.Y+2), col)
				s.sessRects = append(s.sessRects, rect{r: br, t0: sp.Start, t1: sp.End})
				if br.Dx() > gtx.Dp(30) {
					cl := clip.Rect(br).Push(gtx.Ops)
					st := op.Offset(image.Pt(x0+gtx.Dp(3), y)).Push(gtx.Ops)
					g2 := gtx
					g2.Constraints = layout.Constraints{Max: image.Pt(br.Dx(), rowH)}
					label(u.th, g2, sp.Title+" · "+sp.Method, u.tok.Text1, 10)
					st.Pop()
					cl.Pop()
				}
			}
		}
	})
}

// eventLaneH is the events lane's height: the legend row (15), a 4-dp gap, an 11-dp plot, the time labels (16).
func eventLaneH(gtx layout.Context) int { return withText(gtx, 46, 15+16) }

// eventLane: a tick per event and the time labels; the legend row names the event under the cursor.
func (u *ui) eventLane(gtx layout.Context) layout.Dimensions {
	s := u.sv
	a := s.axis
	s.evHover = nil
	if s.hoverX >= 0 {
		best := gtx.Dp(4) + 1
		for i, e := range s.data.Events {
			if d := abs(a.X(e.T) - s.hoverX - s.scroll); d < best && e.T >= a.T0 {
				best, s.evHover = d, &s.data.Events[i]
			}
		}
	}
	legend := []legendEntry{{text: "Events", col: u.tok.Text1}}
	if e := s.evHover; e != nil {
		legend = append(legend, legendEntry{text: time.Unix(e.T, 0).Format("Mon "+u.clock(true)) + "  " + e.Kind + "  " + e.Text, col: ColourFor(e.Kind)})
	} else {
		legend = append(legend, legendEntry{text: "hover a tick for its kind", col: u.tok.Text2})
	}
	if len(u.onBatteryRuns()) > 0 {
		legend = append(legend, legendEntry{text: "shaded = on battery", col: u.tok.Text2})
	}
	return u.srvChart(gtx, chEvents, legend, func(gtx layout.Context, r image.Rectangle) {
		u.grid(gtx, r, true)
		cl := u.plotClip(gtx.Ops, r)
		for _, e := range s.data.Events {
			if x := a.X(e.T); x >= r.Min.X && x < r.Max.X {
				chart.FillRect(gtx.Ops, image.Rect(x, r.Min.Y+1, x+2, r.Max.Y), ColourFor(e.Kind))
			}
		}
		cl.Pop()
	})
}

// sideMaxLines: a side line wraps to two lines, plus one per line break in it (an event text can carry its command on line 3), at most 6.
func sideMaxLines(t string) int { return min(strings.Count(t, "\n")+2, 6) }

// serverSide: the selection ranking, the pinned moment's top contributors, or a short guide and the latest events.
func (u *ui) serverSide(gtx layout.Context) layout.Dimensions {
	s := u.sv
	u.panelGround(gtx, image.Rectangle{Max: gtx.Constraints.Max}, 0, u.tok.Surface1)
	var ch []layout.FlexChild
	line := func(t string, col color.NRGBA, size unit.Sp) {
		s.sideLines = append(s.sideLines, t)
		ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions { return wrapLabel(u.th, gtx, t, col, size, sideMaxLines(t)) }))
	}
	local := u.cur.name == tabLocal
	resources, perRes := []string{"cpu", "rss"}, 8
	if local {
		resources, perRes = append(resources, "io", "io_write", "gpu", "net"), 4 // 6 lists x 4 rows = the 24 row buttons
	}
	for i := range s.rowName {
		s.rowName[i] = ""
	}
	row, spanSec := 0, 1.0
	mode, names := u.settings.Proc.Names, u.nameSrc()
	list := func(cs []Contributor, res string, delta bool) {
		line(sideTitle(res, local), u.tok.Text1, bodySp)
		n := 0
		for _, c := range cs {
			if c.Resource != res || n == perRes || row == len(s.rowBtn) {
				continue
			}
			n++
			f := func(v float64) string { return sideValue(res, v, spanSec) }
			nk := nameProc
			if res == "net" {
				nk = nameNet
			}
			fr := ""
			if mode != "technical" {
				fr = friendlyOf(c.Name, nk, names)
			}
			name := shortFull(mode, c.Name, nk, fr, u.short)
			txt := f(c.Value) + "   " + name
			if delta {
				txt = fmt.Sprintf("%s%s  (%s → %s)   %s", map[bool]string{true: "+", false: ""}[c.Delta >= 0], f(c.Delta), f(c.Before), f(c.Value), name)
			}
			col := ColourFor(c.Name)
			if c.Name == s.sticky {
				col = u.tok.Text1
			}
			if c.Name == s.area {
				col, txt = u.tok.Text1, "▸ "+txt
			}
			i := row
			s.rowName[i], s.rowKind[i] = c.Name, map[bool]focusKind{true: focusNet, false: focusProc}[res == "net"]
			s.sideLines = append(s.sideLines, txt)
			row++
			ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return s.rowBtn[i].Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					tc, sw := u.overGlass(col), 0 // over the scrim: Text1, and the swatch carries the colour
					m := op.Record(gtx.Ops)
					d := label(u.th, gtx, txt, tc, 11)
					c := m.Stop()
					if tc != col {
						sw = u.swatch(gtx, col, d.Size.Y)
					}
					st := op.Offset(image.Pt(sw, 0)).Push(gtx.Ops)
					c.Add(gtx.Ops)
					st.Pop()
					d.Size.X += sw
					defer clip.Rect{Max: d.Size}.Push(gtx.Ops).Pop()
					event.Op(gtx.Ops, &s.rowTag[i]) // inside the Clickable's area: a press reaches both
					return d
				})
			}))
		}
		if n == 0 {
			line("no process data", u.tok.Text2, 11)
		}
		line(" ", u.tok.Text2, 6)
	}
	tf := u.clock(true)
	if s.axis.T1-s.axis.T0 > 86400 {
		tf = "Mon 2 Jan " + u.clock(false)
	}
	cover := func(scanned float64, span int64) { // the means divide by scanned seconds: say when they are few
		if scanned < 0.95*float64(span) {
			line(fmt.Sprintf("process data for %.0f of %d s", scanned, span), u.tok.Text2, 11)
		}
	}
	if s.selB > s.selA {
		ch = append(ch, u.actionBar(gtx)...)
	}
	switch {
	case s.help != "": // the ⓘ text replaces the panel while it is shown
		for _, t := range helpText(s.help) {
			s.sideLines = append(s.sideLines, t)
			ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions { return wrapLabel(u.th, gtx, t, u.tok.Text1, 11, 16) }))
		}
		line("hover shows it · click keeps it · Esc clears", u.tok.Text2, 11)
	case s.selB > s.selA && !s.rankHidden():
		d := s.selB - s.selA
		spanSec = float64(d)
		line(fmt.Sprintf("Rose in %s – %s", time.Unix(s.selA, 0).Format(tf), time.Unix(s.selB, 0).Format(tf)), u.tok.Text1, 13)
		if k := [4]int64{s.selA, s.selB, 0, s.dataVer}; k != s.sideKey {
			s.sideKey = k
			s.sideCS, s.sideCur, s.sideN, s.sideBF = RoseVersusBefore(s.data, s.selA, s.selB)
		}
		cover(s.sideCur, d)
		switch {
		case s.sideBF == 0:
			line("▲ no data before "+time.Unix(s.selA, 0).Format(tf)+"   (Esc clears)", u.tok.Warn, 11)
		case s.sideN < 0.95*float64(d): // about one frame per second
			line(fmt.Sprintf("versus %s of the %s before   (Esc clears)", spanDur(s.sideN), spanDur(float64(d))), u.tok.Text2, 11)
		default:
			line(fmt.Sprintf("versus the %s before   (Esc clears)", spanDur(float64(d))), u.tok.Text2, 11)
		}
		if s.sideBF > 0 {
			for _, res := range resources {
				list(s.sideCS, res, true)
			}
		}
		if local {
			line(unattributedLine(s.data, s.selA, s.selB), u.tok.Text2, 11)
		}
	case s.pinT != 0:
		from, to := s.pinT, s.pinT+1
		if i := s.data.at(s.pinT); i >= 0 {
			from, to = s.data.Ts[i], s.data.Ts[i]+max(s.data.Step[i], 1)
		}
		spanSec = float64(to - from)
		line("Top contributors at "+time.Unix(s.pinT, 0).Format(tf), u.tok.Text1, 13)
		if k := [4]int64{0, 0, s.pinT, s.dataVer}; k != s.sideKey {
			s.sideKey = k
			s.sideCS, s.sideN = RangeQuery(s.data, from, to)
		}
		cover(s.sideN, to-from)
		line(fmt.Sprintf("%s point   (Esc clears)", spanDur(float64(to-from))), u.tok.Text2, 11)
		for _, res := range resources {
			list(s.sideCS, res, false)
		}
		if local {
			line(unattributedLine(s.data, from, to), u.tok.Text2, 11)
		}
	default:
		line(map[bool]string{false: remoteCfg.label(), true: tabLabel(tabLocal)}[local], u.tok.Text1, 13)
		if q := viewQuestions[s.lview]; q != "" {
			line(q, u.tok.Text1, bodySp)
		}
		line("Select a span to test a hunch against the record.", u.tok.Text2, 11)
		line("hover: values on every chart", u.tok.Text2, 11)
		line("click: pin a moment, list top contributors", u.tok.Text2, 11)
		line("drag: rank what rose versus the span before", u.tok.Text2, 11)
		if local {
			line("Esc clears · the views share the time axis, the pin and the selection", u.tok.Text2, 11)
			line(unattributedLine(s.data, s.axis.T0, s.axis.T1+1), u.tok.Text2, 11)
		} else {
			line("click a session bar: select its span · Esc clears", u.tok.Text2, 11)
		}
		line("hover a legend entry or a contributor: bring it to the bottom of the stack; click it to keep it there", u.tok.Text2, 11)
		line(" ", u.tok.Text2, 6)
		line("Latest events", u.tok.Text1, bodySp)
		var rows []serverEvent // the newest in range, task events hidden
		n, task := 0, false
		for _, e := range slices.Backward(s.data.Events) { // sorted by T; the data reaches an hour before T0
			if e.T > s.axis.T1 {
				continue
			}
			if e.T < s.axis.T0 {
				break
			}
			n++
			if e.Kind == "task-start" || e.Kind == "task-stop" {
				task = true
			} else if len(rows) < len(s.evTag) {
				rows = append(rows, e)
			}
		}
		note := "No events in this range · all events →"
		if n > 0 { // S counts the rows appended: at a large text size the panel may cut the last (accepted)
			note = fmt.Sprintf("%d of %s", len(rows), evCount(n))
			if task {
				note += " · task events hidden"
			}
			note += " · all events →"
		}
		s.sideLines = append(s.sideLines, note)
		ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return s.evBtn.Layout(gtx, func(gtx layout.Context) layout.Dimensions { return wrapLabel(u.th, gtx, note, u.tok.Text2, 11, 2) })
		}))
		for i, e := range rows {
			u.eventRow(&ch, &s.evTag[i], e)
		}
	}
	var vis []rangeNote
	for _, n := range s.cfg.Notes {
		if n.Host == u.cur.name && n.To > s.axis.T0 && n.From < s.axis.T1 {
			vis = append(vis, n)
		}
	}
	if len(vis) > 0 {
		line(" ", u.tok.Text2, 6)
		line("Notes", u.tok.Text1, bodySp)
		slices.SortStableFunc(vis, func(a, b rangeNote) int { return cmp.Compare(a.From, b.From) })
		for _, n := range vis[max(len(vis)-5, 0):] {
			line(time.Unix(n.From, 0).Format(tf)+"  ✎ "+n.Text, u.tok.Text2, 11)
		}
	}
	s.bandMu.Lock()
	band := fmt.Sprintf("Normal band: %d h of hourly history", s.bandHours)
	switch {
	case s.bandErr != "":
		band = "Normal band: fetch failed: " + s.bandErr
	case s.bands == nil && s.bandTry.IsZero():
		band = "Normal band: not fetched yet"
	case s.bands == nil:
		band = fmt.Sprintf("Normal band: hidden until 3 days of history (%d h)", s.bandHours)
	}
	s.bandMu.Unlock()
	return layout.UniformInset(unit.Dp(8)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				defer clip.Rect(image.Rectangle{Max: gtx.Constraints.Max}).Push(gtx.Ops).Pop() // the lines never reach the band label
				layout.Flex{Axis: layout.Vertical}.Layout(gtx, ch...)
				return layout.Dimensions{Size: gtx.Constraints.Max}
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions { return wrapLabel(u.th, gtx, band, u.tok.Text2, 11, 2) }))
	})
}

// outOfBandHours marks the columns of every local hour whose mean (over its columns) lies outside that hour's band.
func outOfBandHours(cols []chart.Column, a chart.Axis, hb *hourBand, loc *time.Location) []bool {
	out := make([]bool, len(cols))
	hourOf := func(k int) int64 {
		t := time.Unix(a.T(a.X0+k), 0).In(loc)
		return t.Unix() - int64(t.Minute()*60+t.Second())
	}
	for k := 0; k < len(cols); {
		h, sum, n := hourOf(k), 0.0, 0
		end := k
		for end < len(cols) && hourOf(end) == h {
			if cols[end].N > 0 {
				sum, n = sum+cols[end].Mean, n+1
			}
			end++
		}
		if lo, hi, ok := hb.at(h, loc); ok && n > 0 && (sum/float64(n) < lo || sum/float64(n) > hi) {
			for j := k; j < end; j++ {
				out[j] = true
			}
		}
		k = end
	}
	return out
}
