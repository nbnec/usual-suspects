// Drawing: header, mirrored charts (upload above zero, download below), latency, and the bottom strip
// (status, queue, busiest programs) with sortable, resizable tables.
package main

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"gioui.org/gesture"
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
	"usualsuspects/ui/theme"
)

type series struct {
	label, src string // src: "nic" or a group name
	hue        int    // its index in the palette's Series, or hueOverlay
}

const hueOverlay = -1

// col is the series' colour in the palette in use.
func (s series) col() color.NRGBA {
	if s.hue == hueOverlay {
		return darkTok.Overlay
	}
	return darkTok.Series[s.hue]
}

type pairChart struct {
	title  string
	series []series
}

// trafficPairs are the Network tab's default view; mediaPairs the optional Media pipeline view (pipeline_dir set).
var trafficPairs = []pairChart{
	{"All traffic and Tailscale", []series{{"All traffic", "nic", hueOverlay}, {"Tailscale tunnel", "Tailscale tunnel", 5}}},
	{"Firefox", []series{{"Firefox", "Firefox", 3}}},
	{other, []series{{other, other, 1}}},
}

var mediaPairs = []pairChart{
	{"Downloads and uploads", []series{{"Media upload", "Media upload (rclone, rsync)", 2}}}, // an add-on may add its series first
	{"Jellyfin", []series{{"MPV Shim", "Jellyfin MPV Shim", 3}, {"server (local)", "Jellyfin server (local)", 4}}},
}

// ---------- text helpers ----------

type span struct {
	s   string
	col color.NRGBA
}

// Text size tiers:
//   - bodySp, 13 sp (was 12): text read as content: status and header lines, top-bar captions, flag chips, events rows
//     and their filter, the process filter, side-panel titles, box titles, hints and the server notes.
//   - chartSp, 12 sp: chart titles on every tab and the Network legends (host-tab legend entries are 11 sp).
//   - Unchanged: tables 11 sp, axis labels 10/9 sp, menus bodySp, buttons and dropdowns Body2 (14 sp).
//
// Text (u.th) is the dashboard's content; Interface (u.mth, Display › Interface) is every control, menu, dialog and the
// Settings tab. Interface sizes go through u.isp or mth's own Body2/Subtitle1 sizes, so menu_size scales them all.
const (
	bodySp  unit.Sp = 13
	chartSp unit.Sp = 12
)

// textSink, when a test sets it, is given the text of every label and wrapped label drawn.
var textSink func(string)

// colSink, when a test sets it, is given the text and colour of every label and wrapped label drawn.
var colSink func(string, color.NRGBA)

func label(th *material.Theme, gtx layout.Context, s string, col color.NRGBA, size unit.Sp) layout.Dimensions {
	if textSink != nil {
		textSink(s)
	}
	if colSink != nil {
		colSink(s, col)
	}
	l := material.Label(th, size, s)
	l.Color = col
	l.MaxLines = 1
	return l.Layout(gtx)
}

func spans(th *material.Theme, gtx layout.Context, size unit.Sp, sp ...span) layout.Dimensions {
	var ch []layout.FlexChild
	for _, x := range sp {
		x := x
		ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions { return label(th, gtx, x.s, x.col, size) }))
	}
	return layout.Flex{Alignment: layout.Baseline}.Layout(gtx, ch...)
}

func wrapLabel(th *material.Theme, gtx layout.Context, s string, col color.NRGBA, size unit.Sp, lines int) layout.Dimensions {
	if textSink != nil {
		textSink(s)
	}
	if colSink != nil {
		colSink(s, col)
	}
	l := material.Label(th, size, s)
	l.Color = col
	l.MaxLines = lines
	return l.Layout(gtx)
}

// ---------- geometry ----------

// binned averages samples into slots of width w seconds anchored to the clock (NaN-aware); slots keep their value as
// they scroll, so curves don't shimmer.
func binned(t, a, b []float64, w float64) (bt, ba, bb []float64) {
	if len(t) == 0 {
		return
	}
	var ka float64 = math.Floor(t[0] / w)
	var sa, sb float64
	var na, nb int
	flush := func() {
		bt = append(bt, (ka+0.5)*w)
		ba = append(ba, ifNaN(sa, na))
		bb = append(bb, ifNaN(sb, nb))
		sa, sb, na, nb = 0, 0, 0, 0
	}
	for i := range t {
		k := math.Floor(t[i] / w)
		if k != ka {
			flush()
			ka = k
		}
		if !math.IsNaN(a[i]) {
			sa += a[i]
			na++
		}
		if !math.IsNaN(b[i]) {
			sb += b[i]
			nb++
		}
	}
	flush()
	return
}

func ifNaN(s float64, n int) float64 {
	if n == 0 {
		return math.NaN()
	}
	return s / float64(n)
}

// view is the shared x range of every chart: right edge aligned to a whole slot.
type view struct {
	t0, t1, binw float64
}

func (v view) x(t float64, x0, w int) float32 {
	return float32(x0) + float32((t-v.t0)/(v.t1-v.t0))*float32(w)
}

// px converts a duration to pixels at the current scale.
func (v view) px(sec float64, w int) float32 { return float32(sec / (v.t1 - v.t0) * float64(w)) }

// polyline is chart.Polyline; a var: tests record widths.
var polyline = chart.Polyline

// ---------- the window ----------

type ui struct {
	th           *material.Theme
	mth          *material.Theme   // Interface (controls, menus, Settings, dialogs): th's palette; th's shaper when its face is the body's, else its own; TextSize from menu_size (menuTheme)
	hc           *theme.SysColours // the contrast theme drawn in, nil for the dark palette (setTheme)
	tok          theme.Tokens      // design tokens for new surfaces; existing views keep the c* colours
	st           *store
	windowSec    float64
	scrollG      atomic.Pointer[scrollGeom] // the drawn chart's slot and pixel for the redraw loop; nil: smooth scrolling off
	minimised    atomic.Bool                // the window is minimised: the redraw loop falls back to today's cadence
	frameScroll  int                        // this frame's smooth-scroll offset in physical px (0: off)
	scrollPx     int                        // frameScroll while a plot is drawn under its offset, else 0
	netRange     rangeCtl                   // the Network tab's Range (its history) in the top bar
	queue        *table
	programs     *table
	settings     *settings
	short        *shortener // display-only program names; rebuilt by setNames
	notify       *notifier  // Local flag alerts into settings.AlertsDir; nil in a -shot run
	toastReg     bool       // the live window (not -shot or -demo): the toast registration follows settings.OSNotify
	sent         float64    // store.mediaSent at this frame
	tab          string     // one of tabNames
	pendingTab   string     // a menu item's tab to show; layout shows it on the next frame (showTab needs its gtx)
	pendingShort string     // "Set a short name…": the name for Settings' Short names field, filled on its seeding frame
	tabBtn       [4]widget.Clickable
	netViewDD    dropdown         // the Network tab's View (Traffic or Media pipeline) in the top bar
	barBare      bool             // the host top bar is short of room: its captions show as tooltips instead (fitBar)
	barAll       bool             // View is in the "⋯" menu too (fitBar)
	barFocus     event.Tag        // takes the focus of a control that the last fitBar folded or unfolded away
	barFold      bool             // shorter still: Range and Group by are in the "⋯" menu (fitBar)
	barMore      widget.Clickable // "⋯"
	barTips      [4]tipArea       // View, Range, Group by while barBare, and "⋯"
	moreX        int              // px, last frame: where "⋯" starts in the bar
	tabsW, barW  int              // px, last frame: the tabs' width, and what the tabs, controls and flag line share
	hosts        []*hostTab       // Remote (the server), local (daybook)
	cur          *hostTab         // the host tab shown last; u.srv and u.sv are its client and state
	hostShown    bool             // a host tab has been shown: cur is one the user saw, not the initial remote
	srv          *ServerClient
	sv           *srvTab
	sweep        sweeper                // the flag chips' one-shot sweeps (sweep.go)
	chipTip      []*tipArea             // one tooltip per chip shown (flagline.go)
	tst          toastState             // the toast shown (comp_toast.go)
	cp           clipState              // the private copy in flight and the "✓ Copied" mark (details.go)
	sh           shellState             // the web search's approval and the shell calls' failures (search.go)
	mdl          *modal                 // the modal opened last; drawn and fed keys by ui.layout while open
	dd           *dropdown              // the dropdown opened last; closeOverlays closes it
	listScrolled time.Time              // a list holding dropdowns (Settings body, Display panel) last scrolled: wheelPass
	mn           menu                   // the context menu (comp_menu.go); closeOverlays closes it
	dp           displayPanel           // the Display panel ◐ over the host tabs
	stg          settingsTabState       // the Settings tab
	chooseFolder func() (string, error) // the OS folder picker (explorer); nil in a -shot run and in tests
	escHeld      bool                   // an overlay closed on Esc and that Esc is still down: its repeats are swallowed
	invalidate   func()                 // the window's Invalidate; nil in a -shot run and in tests
	labW         int                    // the widest gutter label drawn so far this frame (gutterLabel); a chart view resets it
	netGut       gutter                 // the Network tab's chart left edge
	bd           backdropState          // the Acrylic backdrop's requests and system state (backdrop.go)
	acrylic      bool                   // this frame draws over Acrylic: acrylicOn, read once at the top of the layout
	glassLvl     int                    // this frame's glass, lvlSolid..lvlWhole (frameGlass, backdrop.go)
	text3        color.NRGBA            // the palette's Text3; frameGlass sets tok.Text3 from it each frame
	cards        cardCache              // the card shapes on glass, recorded once (glasscard.go)
	glassOK      map[color.NRGBA]bool   // overGlass's contrast verdicts this glass level
}

var histChoices = []struct {
	label string
	sec   float64
}{{"5 min", 300}, {"15 min", 900}, {"30 min", 1800}, {"60 min", 3600}}

var subTabNames = [2]string{"Traffic", "Media pipeline"}

// hasMediaTab: the Media pipeline view (the top bar's View) exists only with a pipeline folder.
func (u *ui) hasMediaTab() bool { return u.settings.PipelineDir != "" }

// netView is the Network sub-tab shown: "media" only when saved and the pipeline is configured, else "traffic".
func (u *ui) netView() string {
	if u.hasMediaTab() && u.settings.NetView == "media" {
		return "media"
	}
	return "traffic"
}

// network is the tabNetwork tab body: Traffic by default, or the Media pipeline view.
func (u *ui) network(gtx layout.Context) layout.Dimensions {
	// Slot = 2 physical pixels of the chart area; the right edge only moves in whole slots.
	plotW := gtx.Constraints.Max.X - gtx.Dp(8) - u.netGut.x0(gtx)
	if plotW < 100 {
		plotW = 100
	}
	binw := math.Max(0.05, u.windowSec/(float64(plotW)/2))
	t1 := math.Floor(unix(wallNow())/binw) * binw
	v := view{t0: t1 - u.windowSec, t1: t1, binw: binw}
	u.setScroll(&scrollGeom{slotSec: binw, pxSec: u.windowSec / float64(plotW)}, unix(wallNow()))

	k := [3]int64{int64(u.windowSec * 1000), 0, int64(gtx.Sp(100))} // the gutter's view: history, sub-tab, text size
	if u.netView() == "media" {
		k[1] = 1
	}
	u.labW = 0
	defer func() { u.netGut.done(gtx, u.labW, k) }()
	return layout.UniformInset(unit.Dp(4)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		children := []layout.FlexChild{layout.Rigid(u.header)}
		media := u.netView() == "media"
		ps := trafficPairs
		if media {
			ps = mediaPairs
		}
		for i := range ps {
			pc := ps[i]
			children = append(children, layout.Flexed(10, func(gtx layout.Context) layout.Dimensions {
				return u.ground(gtx, func(gtx layout.Context) layout.Dimensions { return u.pair(gtx, pc, v) })
			}))
		}
		if !media {
			children = append(children, layout.Flexed(6, func(gtx layout.Context) layout.Dimensions {
				return u.ground(gtx, func(gtx layout.Context) layout.Dimensions { return u.latency(gtx, v) })
			}))
		}
		children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = gtx.Dp(250), gtx.Dp(250)
			if media {
				return u.ground(gtx, u.mediaBottom)
			}
			return u.ground(gtx, u.bottom)
		}), layout.Rigid(u.netStatus))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
	})
}

// header is the Network tab's reading note over its charts.
func (u *ui) header(gtx layout.Context) layout.Dimensions {
	return layout.Inset{Bottom: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return label(u.th, gtx, "above the zero line = upload, below = download (Mbit/s); figures in titles = average of 4-2 s ago", u.onBacking(u.tok.Text2), bodySp)
	})
}

// netStatus is the Network tab's state at the window's foot: the collector live in Text3, or not running as a warning.
func (u *ui) netStatus(gtx layout.Context) layout.Dimensions {
	u.st.mu.Lock()
	live := wallNow().Sub(u.st.lastPacket) < 5*time.Second
	u.st.mu.Unlock()
	items := []hdrItem{{"▲ collector not running  ·  Go", u.tok.Warn}}
	if live {
		items = []hdrItem{{"● ", u.tok.OK}, {"collector live  ·  Go", u.tok.Text3}}
	}
	u.backingItems(items)
	return layout.Inset{Top: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions { return u.truncRow(gtx, items) })
}

// chartFrame lays out title + plot area and calls draw with the plot rectangle; returns the full size.
// The plot's ground is painted first, under the title: a soft edge fades under it.
func (u *ui) chartFrame(gtx layout.Context, title func(gtx layout.Context) layout.Dimensions, draw func(ops *op.Ops, r image.Rectangle)) layout.Dimensions {
	var r image.Rectangle // the plot, in the frame's coordinates
	m := op.Record(gtx.Ops)
	d := layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			d := layout.Center.Layout(gtx, title)
			r.Min.Y = d.Size.Y
			return d
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			sz := gtx.Constraints.Max
			pr := image.Rect(u.netGut.x0(gtx), 0, sz.X-gtx.Dp(8), sz.Y-gtx.Dp(2))
			if r = pr.Add(image.Pt(0, r.Min.Y)); pr.Dx() > 10 && pr.Dy() > 10 {
				u.scrolled(gtx, func() { draw(gtx.Ops, pr) })
			} else {
				r = image.Rectangle{}
			}
			return layout.Dimensions{Size: sz}
		}))
	c := m.Stop()
	if !r.Empty() {
		u.plotGround(gtx, r, u.tok.Surface1) // the plot's own ground
	}
	c.Add(gtx.Ops)
	return d
}

func (u *ui) yAxis(gtx layout.Context, r image.Rectangle, ymin, ymax float64, unitTxt string) func(float64) float32 {
	ymap := func(y float64) float32 {
		return float32(r.Max.Y) - float32((y-ymin)/(ymax-ymin))*float32(r.Dy())
	}
	for _, y := range chart.YTicks(ymin, ymax, r.Dy(), gtx.Sp(14)) {
		py := int(ymap(y))
		u.gutterLabel(gtx, r.Min.X-gtx.Dp(4), py-gtx.Sp(7), gtx.Sp(14), chart.FmtNum(y), u.tok.Text3, 10)
	}
	return ymap
}

// yLines draws yAxis's horizontal gridlines. The caller picks the moment: over a chart's fills, under its lines.
func (u *ui) yLines(gtx layout.Context, r image.Rectangle, ymin, ymax float64) {
	for _, y := range chart.YTicks(ymin, ymax, r.Dy(), gtx.Sp(14)) {
		py := int(float32(r.Max.Y) - float32((y-ymin)/(ymax-ymin))*float32(r.Dy()))
		chart.FillRect(gtx.Ops, image.Rect(r.Min.X, py, r.Max.X, py+1), u.tok.Grid)
	}
}

// gutterLabel draws s right-aligned to end at x (at most 50 dp wide) and keeps the frame's widest such label in u.labW.
func (u *ui) gutterLabel(gtx layout.Context, x, y, h int, s string, col color.NRGBA, size unit.Sp) {
	st := op.Offset(image.Pt(x-gtx.Dp(50)+u.scrollPx, y)).Push(gtx.Ops) // +scrollPx: the y labels do not scroll
	g2 := gtx
	g2.Constraints = layout.Exact(image.Pt(gtx.Dp(50), h))
	layout.E.Layout(g2, func(gtx layout.Context) layout.Dimensions {
		onCard-- // the gutter is beside the plot, on the glass (backdrop.go)
		defer func() { onCard++ }()
		d := label(u.th, gtx, s, col, size)
		u.labW = max(u.labW, d.Size.X)
		return d
	})
	st.Pop()
}

// gutter is a chart view's left edge: last frame's widest gutter label plus a margin, so every chart of
// the view shares one X0 and the time axes stay aligned.
type gutter struct {
	w   int      // the widest label, px
	key [3]int64 // the view it was measured in
}

// x0 is the plot's left edge: the widest label with 8 dp around it, at least 20 dp.
func (g *gutter) x0(gtx layout.Context) int { return max(g.w+gtx.Dp(8), gtx.Dp(20)) }

// done takes the frame's widest label w once the charts drew; a change asks for one more frame (no frame otherwise). It
// grows at once but shrinks only when key (view, range, text size) changes: a new edge moves the bins and so the tops and
// labels, and a free shrink could flip between two widths every frame.
// shortcut: a spike's wider label keeps the gutter until the view changes; shrink on a timer if that bothers.
func (g *gutter) done(gtx layout.Context, w int, key [3]int64) {
	if key == g.key {
		w = max(w, g.w)
	}
	if w != g.w {
		gtx.Execute(op.InvalidateCmd{})
	}
	g.w, g.key = w, key
}

func (u *ui) timeGrid(gtx layout.Context, r image.Rectangle, v view) {
	steps := []float64{10, 15, 30, 60, 120, 300, 600, 900, 1800}
	step := steps[len(steps)-1]
	for _, s := range steps {
		if float64(r.Dx())*s/(v.t1-v.t0) >= float64(gtx.Dp(70)) {
			step = s
			break
		}
	}
	for t := math.Ceil(v.t0/step) * step; t <= v.t1; t += step {
		x := int(v.x(t, r.Min.X, r.Dx()))
		chart.FillRect(gtx.Ops, image.Rect(x, r.Min.Y, x+1, r.Max.Y), u.tok.Grid)
	}
}

func (u *ui) pair(gtx layout.Context, pc pairChart, v view) layout.Dimensions {
	type data struct {
		xs           []float64 // Unix seconds: float32 would round them to 128 s
		up, dn       []float64
		lastA, lastB float64
		ok           bool
	}
	now := unix(wallNow())
	u.st.mu.Lock()
	live := wallNow().Sub(u.st.lastPacket) < 5*time.Second
	var ds []data
	for _, s := range pc.series {
		rg := u.st.nic
		if s.src != "nic" {
			rg = u.st.groups[s.src]
		}
		t, a, b := rg.view(v.t0 - v.binw)
		la, lb, ok := rg.mean(now-4, now-2) // same 2-s slice for every series: the collector runs 2 s behind
		bt, ba, bb := binned(t, a, b, v.binw)
		ds = append(ds, data{up: ba, dn: bb, lastA: la, lastB: lb, ok: ok, xs: bt})
	}
	u.st.mu.Unlock()
	title := func(gtx layout.Context) layout.Dimensions {
		sp := []span{{pc.title + "     ", u.tok.Text1}}
		for i, s := range pc.series {
			if s.src != "nic" && !live {
				sp = append(sp, span{"◆ " + s.label + " no data (collector not running)     ", u.tok.Crit})
				continue
			}
			sp = append(sp, span{"■ ", s.col()}, span{fmt.Sprintf("%s  ↑ %.1f  ↓ %.1f     ", s.label, nz(ds[i].lastA)/1e6, nz(ds[i].lastB)/1e6), u.overGlass(s.col())})
		}
		if pc.title == other && live {
			if t := u.topOther(); t != "" {
				sp = append(sp, span{"(" + t + ")", u.tok.Text2})
			}
		}
		return spans(u.th, gtx, chartSp, sp...)
	}
	return u.chartFrame(gtx, title, func(ops *op.Ops, r image.Rectangle) {
		upMax, dnMax := 0.0, 0.0
		for _, d := range ds {
			for i := range d.xs {
				if d.xs[i] < v.t0 || d.xs[i] > v.t1 {
					continue
				}
				if !math.IsNaN(d.up[i]) {
					upMax = math.Max(upMax, d.up[i]/1e6)
				}
				if !math.IsNaN(d.dn[i]) {
					dnMax = math.Max(dnMax, d.dn[i]/1e6)
				}
			}
		}
		if upMax == 0 && dnMax == 0 {
			upMax, dnMax = 0.1, 0.1
		}
		upMax, dnMax = upMax*1.08, dnMax*1.08
		defer clip.Rect(image.Rect(r.Min.X-gtx.Dp(54), r.Min.Y-2, r.Max.X, r.Max.Y+gtx.Sp(16))).Push(ops).Pop()
		ymap := u.yAxis(gtx, r, -dnMax, upMax, "Mbit/s")
		u.yLines(gtx, r, -dnMax, upMax)
		u.timeGrid(gtx, r, v)
		y0 := ymap(0)
		cr := u.plotClip(ops, r)
		for i, d := range ds {
			col := pc.series[i].col()
			xs := make([]float32, len(d.xs))
			yu := make([]float32, len(d.xs))
			yd := make([]float32, len(d.xs))
			for k := range d.xs {
				xs[k] = v.x(d.xs[k], r.Min.X, r.Dx())
				yu[k] = ymap(d.up[k] / 1e6)
				yd[k] = ymap(-d.dn[k] / 1e6)
			}
			gap := v.px(5, r.Dx())
			polyline(ops, xs, yu, y0, col, color.NRGBA{col.R, col.G, col.B, 60}, u.lineWidth(), gap)
			polyline(ops, xs, yd, y0, col, color.NRGBA{col.R, col.G, col.B, 30}, u.lineWidth(), gap)
		}
		chart.FillRect(ops, image.Rect(r.Min.X, int(y0), r.Max.X, int(y0)+1), u.tok.Border)
		cr.Pop()
	})
}

func nz(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return v
}

func (u *ui) topOther() string {
	agg := map[string]float64{}
	u.st.mu.Lock()
	n := len(u.st.recent)
	for _, p := range u.st.recent {
		for path, v := range p {
			if groupOf(path) == other {
				agg[path] += v[0] + v[1]
			}
		}
	}
	u.st.mu.Unlock()
	type kv struct {
		k string
		v float64
	}
	var l []kv
	for k, v := range agg {
		if n > 0 && v*8/float64(n) > 50e3 {
			l = append(l, kv{k, v * 8 / float64(n)})
		}
	}
	sort.Slice(l, func(i, j int) bool { return l[i].v > l[j].v })
	var out []string
	for i := 0; i < len(l) && i < 3; i++ {
		out = append(out, fmt.Sprintf("%s %.1f", programName(l[i].k), l[i].v/1e6))
	}
	return strings.Join(out, ", ")
}

func (u *ui) latency(gtx layout.Context, v view) layout.Dimensions {
	now := unix(wallNow())
	u.st.mu.Lock()
	t, a, b := u.st.lat.view(v.t0 - v.binw)
	ra, rb, _ := u.st.lat.mean(now-3, now)
	u.st.mu.Unlock()
	two := u.st.ping2 != "" // no second target: only the router's series (an old history's second column is not drawn)
	bt, ba, bb := binned(t, a, b, v.binw)
	title := func(gtx layout.Context) layout.Dimensions {
		ms := func(v float64) string {
			if math.IsNaN(v) {
				return "–"
			}
			return fmt.Sprintf("%.0f ms", v)
		}
		sp := []span{{"Latency     ", u.tok.Text1}, {"■ ", u.tok.Series[1]}, {"router " + ms(ra), u.overGlass(u.tok.Series[1])}}
		if two {
			sp = append(sp, span{"     ", u.tok.Text1}, span{"■ ", u.tok.Series[4]}, span{u.settings.Net.ping2Label() + " " + ms(rb), u.overGlass(u.tok.Series[4])})
		}
		return spans(u.th, gtx, chartSp, sp...)
	}
	return u.chartFrame(gtx, title, func(ops *op.Ops, r image.Rectangle) {
		ymax := 50.0
		for i := range bt {
			if bt[i] >= v.t0 {
				ymax = math.Max(ymax, nz(ba[i]))
				if two {
					ymax = math.Max(ymax, nz(bb[i]))
				}
			}
		}
		ymax *= 1.08
		defer clip.Rect(image.Rect(r.Min.X-gtx.Dp(54), r.Min.Y-2, r.Max.X, r.Max.Y+gtx.Sp(16))).Push(ops).Pop()
		ymap := u.yAxis(gtx, r, 0, ymax, "ms")
		u.yLines(gtx, r, 0, ymax)
		u.timeGrid(gtx, r, v)
		cr := u.plotClip(ops, r)
		xs := make([]float32, len(bt))
		y1 := make([]float32, len(bt))
		y2 := make([]float32, len(bt))
		for i := range bt {
			xs[i] = v.x(bt[i], r.Min.X, r.Dx())
			y1[i], y2[i] = float32(math.NaN()), float32(math.NaN())
			if !math.IsNaN(ba[i]) {
				y1[i] = ymap(ba[i])
			}
			if !math.IsNaN(bb[i]) {
				y2[i] = ymap(bb[i])
			}
		}
		gap := v.px(5, r.Dx())
		polyline(ops, xs, y1, 0, u.tok.Series[1], color.NRGBA{}, u.lineWidth(), gap)
		if two {
			polyline(ops, xs, y2, 0, u.tok.Series[4], color.NRGBA{}, u.lineWidth(), gap)
		}
		cr.Pop()
	})
}

// ---------- bottom strip ----------

// box is a titled panel of the Network tab's bottom strip or the Media pipeline view; its body is a card like a
// plot's (plotGround), painted first so a soft edge fades under the title.
func (u *ui) box(gtx layout.Context, title string, w layout.Widget) layout.Dimensions {
	return layout.Inset{Right: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		var body image.Rectangle
		m := op.Record(gtx.Ops)
		d := layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				d := label(u.th, gtx, title, u.tok.Text1, bodySp)
				body.Min.Y = d.Size.Y
				return d
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				body.Max = body.Min.Add(gtx.Constraints.Max)
				onCard++
				defer func() { onCard-- }()
				return layout.UniformInset(unit.Dp(5)).Layout(gtx, w)
			}))
		c := m.Stop()
		u.plotGround(gtx, body, u.tok.Surface1)
		c.Add(gtx.Ops)
		return d
	})
}

func fixedW(gtx layout.Context, dp unit.Dp, w layout.Widget) layout.Dimensions {
	gtx.Constraints.Min.X, gtx.Constraints.Max.X = gtx.Dp(dp), gtx.Dp(dp)
	return w(gtx)
}

// healthLine: Traffic's constable health text.
func healthLine(h map[string]any) string {
	if late, ok := h["late"].(float64); ok {
		return fmt.Sprintf("collector: %.0f late events", late)
	}
	return "collector health: not available"
}

// bottom is Traffic's strip: the busiest programs and the collector's health.
func (u *ui) bottom(gtx layout.Context) layout.Dimensions {
	u.st.mu.Lock()
	recent := append([]map[string][4]float64(nil), u.st.recent...)
	health := u.st.health
	u.st.mu.Unlock()
	return layout.Flex{}.Layout(gtx,
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			return u.box(gtx, "Busiest programs (last 5 s, Mbit/s)", func(gtx layout.Context) layout.Dimensions { return u.busiest(gtx, recent) })
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return fixedW(gtx, 300, func(gtx layout.Context) layout.Dimensions {
				return u.box(gtx, "Collector", func(gtx layout.Context) layout.Dimensions {
					return label(u.th, gtx, healthLine(health), u.tok.Text2, bodySp)
				})
			})
		}))
}

// mediaBottom is the Media pipeline strip: status, upload queue and, with an add-on, its box (pipeaddon.go).
func (u *ui) mediaBottom(gtx layout.Context) layout.Dimensions {
	u.st.mu.Lock()
	p := u.st.pipe
	p.Health = u.st.health
	// 10-s average for the shown speed and ETA: the instantaneous rate swings 0-60 Mbit/s on a Wi-Fi link
	now := unix(time.Now())
	media, _, ok := u.st.groups[groups[0].name].mean(now-12, now-2)
	if !ok || math.IsNaN(media) {
		media = 0
	}
	media /= 8
	u.sent = u.st.mediaSent
	u.st.mu.Unlock()
	queue := func(gtx layout.Context) layout.Dimensions {
		return u.box(gtx, "Upload queue", func(gtx layout.Context) layout.Dimensions { return u.queueBox(gtx, p) })
	}
	ch := []layout.FlexChild{layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		return fixedW(gtx, 400, func(gtx layout.Context) layout.Dimensions {
			return u.box(gtx, "Status", func(gtx layout.Context) layout.Dimensions { return u.status(gtx, p, media) })
		})
	})}
	if addon.Box == "" { // the queue takes the rest of the strip
		ch = append(ch, layout.Flexed(1, queue))
	} else {
		ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions { return fixedW(gtx, 270, queue) }),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return u.box(gtx, addon.Box, func(gtx layout.Context) layout.Dimensions { return addon.Draw(u, gtx, p) })
			}))
	}
	return layout.Flex{}.Layout(gtx, ch...)
}

func human(b float64) string { return fmt.Sprintf("%.1f GB", b/1e9) } // decimal, like the drive sizes and the queue column

func spanDur(sec float64) string {
	if sec <= 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		return "--"
	}
	s := int(sec)
	if s >= 3600 {
		return fmt.Sprintf("%dh%02dm", s/3600, s%3600/60)
	}
	return fmt.Sprintf("%dm%02ds", s/60, s%60)
}

func (u *ui) busiest(gtx layout.Context, recent []map[string][4]float64) layout.Dimensions {
	return u.programs.layout(gtx, u.th, busiestRows(recent, u.settings.Proc.Names, u.short))
}

// namesCaption sits under the Program names setting in the Display panel and Settings.
const namesCaption = "Processes table, chart legends, the side panel and the Network tab's programs."

// expandCaption sits under Expand short names in Settings › Processes, a line per sentence: a caption row does not wrap.
var expandCaption = [...]string{"A shortened or cut legend name shows in full when you click it (or hover over it, if chosen).",
	"The hover label always shows the full name."}

// netName is a Busiest programs row's name for mode, given key's friendly name f; keys stay the executable paths.
func netName(mode, key, f string) string {
	if mode == "friendly" {
		return f
	}
	base := filepath.Base(key)
	if mode == "technical" {
		return base
	}
	if strings.HasPrefix(key, "pid ") || strings.EqualFold(f, base) || strings.Contains(strings.ToLower(f), strings.ToLower(base)) {
		return f
	}
	return f + " (" + base + ")"
}

func busiestRows(recent []map[string][4]float64, mode string, sh *shortener) [][]cell {
	agg := map[string][2]float64{}
	for _, p := range recent {
		for path, v := range p {
			x := agg[path]
			x[0] += v[0]
			x[1] += v[1]
			agg[path] = x
		}
	}
	n := math.Max(1, float64(len(recent)))
	type kv struct {
		k    string
		u, d float64
	}
	var l []kv
	for k, v := range agg {
		l = append(l, kv{k, v[0] * 8 / n, v[1] * 8 / n})
	}
	sort.Slice(l, func(i, j int) bool { return l[i].u+l[i].d > l[j].u+l[j].d })
	if len(l) > 15 {
		l = l[:15]
	}
	var rows [][]cell
	for _, x := range l {
		f := programName(x.k)
		name := netName(mode, x.k, f)
		if mode != "technical" { // only the friendly part: " (file.exe)" was decided on the full name
			name = sh.shortName(f, f == filepath.Base(x.k) || strings.HasPrefix(x.k, "pid ")) + name[len(f):]
		}
		rows = append(rows, []cell{{name, nil}, {groupOf(x.k), nil}, {fmt.Sprintf("%.2f", x.u/1e6), x.u}, {fmt.Sprintf("%.2f", x.d/1e6), x.d}})
	}
	return rows
}

// ---------- table: sortable (click a header), resizable (drag a header's right edge) ----------

type cell struct {
	text string
	key  any // float64 sorts numerically; nil sorts by text
}

type table struct {
	name   string
	titles []string
	widths []int // dp; the last column takes the rest
	sortBy int
	asc    bool
	heads  []gesture.Click
	drags  []gesture.Drag
	dragX  []float32
	dragW  []int
	list   widget.List
	onSave func()
	// A row may carry one more cell than titles: its id, which onRow gets on a click and rowBG colours by.
	onRow    func(id any)
	rowBG    func(id any) color.NRGBA
	rowClick []gesture.Click
	// The keyboard and the row menu, for a table with sel (the selected id): a row click focuses the table, whose
	// Up/Down then move the selection through onRow; a right press on a row selects it and calls onMenu with the press
	// in the row's coordinates (openMenu takes window coordinates: this point serves only because menuLayer re-anchors
	// a menu opened in the frame of a right press at that press), Shift+F10 with the selected row and at.X < 0.
	// scrollTo brings a row into view; onShown
	// gets its id once, in the frame that lays it out inside the list.
	sel     func() any
	onMenu  func(id any, at image.Point)
	onShown func(id any)
	// The header row's menu, when onHead is set: a right press on the row calls it with the press (as onMenu), and
	// head, its owner's tag (it outlives a rebuilt table), is the row's focus: a header click focuses it, Shift+F10
	// then calls onHead with at.X < 0.
	head    event.Tag
	onHead  func(at image.Point)
	focus   int
	rowTags map[any]*rowTag // per row id, the rows laid out last frame
	want    any
	tried   bool // want's scroll was made
}

// rowTag is one row's secondary-press tag (not zero-size, so each pointer is distinct).
type rowTag struct{ id any }

// scrollTo asks for id's row in view by the next frames; onShown gets it when it is.
func (t *table) scrollTo(id any) { t.want, t.tried = id, false }

func newTable(name string, titles []string, widths []int, sortBy int, asc bool) *table {
	t := &table{name: name, titles: titles, widths: widths, sortBy: sortBy, asc: asc,
		heads: make([]gesture.Click, len(titles)), drags: make([]gesture.Drag, len(titles)),
		dragX: make([]float32, len(titles)), dragW: make([]int, len(titles))}
	t.list.Axis = layout.Vertical
	return t
}

func less(a, b cell) bool {
	fa, oka := a.key.(float64)
	fb, okb := b.key.(float64)
	if oka && okb {
		return fa < fb
	}
	return strings.ToLower(a.text) < strings.ToLower(b.text)
}

func (t *table) layout(gtx layout.Context, th *material.Theme, rows [][]cell) layout.Dimensions {
	if t.sortBy < len(t.titles) {
		c := t.sortBy
		sort.SliceStable(rows, func(i, j int) bool {
			if c >= len(rows[i]) || c >= len(rows[j]) {
				return false
			}
			if t.asc {
				return less(rows[i][c], rows[j][c])
			}
			return less(rows[j][c], rows[i][c])
		})
	}
	rowH := gtx.Sp(18)                       // 11-sp cells
	colX := func(gtx layout.Context) []int { // pixel x of each column start
		xs := []int{0}
		for i := 0; i < len(t.titles)-1; i++ {
			xs = append(xs, xs[i]+gtx.Dp(unit.Dp(t.widths[i])))
		}
		return xs
	}(gtx)
	cellText := func(gtx layout.Context, i int, s string, col color.NRGBA, size unit.Sp) {
		x1 := gtx.Constraints.Max.X
		if i+1 < len(colX) {
			x1 = colX[i+1]
		}
		st := op.Offset(image.Pt(colX[i]+gtx.Dp(3), 0)).Push(gtx.Ops)
		cl := clip.Rect(image.Rect(0, 0, x1-colX[i]-gtx.Dp(6), rowH)).Push(gtx.Ops)
		g2 := gtx
		g2.Constraints = layout.Exact(image.Pt(x1-colX[i]-gtx.Dp(6), rowH))
		label(th, g2, s, col, size)
		cl.Pop()
		st.Pop()
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions { // header
			w := gtx.Constraints.Max.X
			chart.FillRect(gtx.Ops, image.Rect(0, 0, w, rowH), darkTok.Surface2)
			if t.onHead != nil {
				menuOpener(gtx, t.head, t.onHead)
				if gtx.Focused(t.head) {
					chart.InnerStroke(gtx.Ops, image.Rect(0, 0, w, rowH), gtx.Dp(2), gtx.Dp(1), darkTok.Series[0])
				}
				defer clip.Rect(image.Rect(0, 0, w, rowH)).Push(gtx.Ops).Pop() // encloses the cells' own areas
				event.Op(gtx.Ops, t.head)
			}
			for i := range t.titles {
				x1 := w
				if i+1 < len(colX) {
					x1 = colX[i+1]
				}
				for { // click: sort by this column (again: reverse)
					e, ok := t.heads[i].Update(gtx.Source)
					if !ok {
						break
					}
					if e.Kind == gesture.KindClick {
						if t.sortBy == i {
							t.asc = !t.asc
						} else {
							t.sortBy, t.asc = i, true
						}
						t.save()
						if t.onHead != nil {
							gtx.Execute(key.FocusCmd{Tag: t.head})
						}
					}
				}
				area := clip.Rect(image.Rect(colX[i], 0, x1-gtx.Dp(4), rowH)).Push(gtx.Ops)
				t.heads[i].Add(gtx.Ops)
				pointer.CursorPointer.Add(gtx.Ops)
				area.Pop()
				arrow := ""
				if t.sortBy == i {
					arrow = " ▼"
					if t.asc {
						arrow = " ▲"
					}
				}
				cellText(gtx, i, t.titles[i]+arrow, darkTok.Text1, 11)
				if i < len(t.titles)-1 { // drag the right edge to resize
					for {
						e, ok := t.drags[i].Update(gtx.Metric, gtx.Source, gesture.Horizontal)
						if !ok {
							break
						}
						switch e.Kind {
						case pointer.Press:
							t.dragX[i], t.dragW[i] = e.Position.X, t.widths[i]
						case pointer.Drag:
							dw := int(float32(e.Position.X-t.dragX[i]) / gtx.Metric.PxPerDp)
							t.widths[i] = max(30, t.dragW[i]+dw)
						case pointer.Release:
							t.save()
						}
					}
					h := clip.Rect(image.Rect(x1-gtx.Dp(4), 0, x1+gtx.Dp(2), rowH)).Push(gtx.Ops)
					t.drags[i].Add(gtx.Ops)
					pointer.CursorColResize.Add(gtx.Ops)
					h.Pop()
					chart.FillRect(gtx.Ops, image.Rect(x1-1, gtx.Dp(3), x1, rowH-gtx.Dp(3)), darkTok.Border)
				}
			}
			return layout.Dimensions{Size: image.Pt(w, rowH)}
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			for t.onRow != nil && len(t.rowClick) < len(rows) {
				t.rowClick = append(t.rowClick, gesture.Click{})
			}
			idOf := func(r int) any {
				if n := len(t.titles); n < len(rows[r]) {
					return rows[r][n].key
				}
				return nil
			}
			keys := t.sel != nil && t.onRow != nil
			if keys {
				t.rowKeys(gtx, len(rows), idOf)
				area := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
				event.Op(gtx.Ops, &t.focus)
				area.Pop()
			}
			prevTags := t.rowTags
			if t.onMenu != nil {
				t.rowTags = make(map[any]*rowTag, len(prevTags))
			}
			listH := gtx.Constraints.Max.Y
			dims := material.List(th, &t.list).Layout(gtx, len(rows), func(gtx layout.Context, r int) layout.Dimensions {
				id := idOf(r)
				w := gtx.Constraints.Max.X
				if t.rowBG != nil {
					chart.FillRect(gtx.Ops, image.Rect(0, 0, w, rowH), t.rowBG(id))
				}
				var tag *rowTag
				if t.onMenu != nil && id != nil {
					if tag = prevTags[id]; tag == nil {
						tag = &rowTag{id}
					}
					t.rowTags[id] = tag
					if at, ok := secondaryPress(gtx, tag); ok {
						t.onRow(id)
						t.onMenu(id, at)
					}
				}
				if t.onRow != nil {
					for {
						e, ok := t.rowClick[r].Update(gtx.Source)
						if !ok {
							break
						}
						if e.Kind == gesture.KindClick {
							t.onRow(id)
							if keys {
								gtx.Execute(key.FocusCmd{Tag: &t.focus})
							}
						}
					}
					area := clip.Rect(image.Rect(0, 0, w, rowH)).Push(gtx.Ops)
					t.rowClick[r].Add(gtx.Ops)
					if tag != nil {
						event.Op(gtx.Ops, tag)
					}
					area.Pop()
				}
				for i := range t.titles {
					if i < len(rows[r]) {
						cellText(gtx, i, rows[r][i].text, darkTok.Text1, 11)
					}
				}
				return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, rowH)}
			})
			t.reveal(gtx, len(rows), idOf, rowH, listH)
			return dims
		}))
}

// rowKeys handles the focused table's keys: Up/Down select the row above or below the selected one (the first row
// when none is) and scroll it into view; Shift+F10 opens the selected row's menu.
func (t *table) rowKeys(gtx layout.Context, n int, idOf func(int) any) {
	for {
		ev, ok := gtx.Event(key.FocusFilter{Target: &t.focus},
			key.Filter{Focus: &t.focus, Name: key.NameUpArrow}, key.Filter{Focus: &t.focus, Name: key.NameDownArrow},
			key.Filter{Focus: &t.focus, Name: key.NameF10, Required: key.ModShift})
		if !ok {
			break
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press || n == 0 {
			continue
		}
		i := -1
		for r := range n {
			if idOf(r) == t.sel() {
				i = r
				break
			}
		}
		switch e.Name {
		case key.NameF10:
			if i >= 0 && t.onMenu != nil {
				t.onMenu(idOf(i), image.Point{X: -1})
			}
		case key.NameDownArrow:
			i = min(i+1, n-1)
		case key.NameUpArrow:
			i = max(i-1, 0)
		}
		if e.Name != key.NameF10 {
			t.onRow(idOf(i))
			t.scrollTo(idOf(i))
		}
	}
}

// reveal, after the list's layout, gives want to onShown when its row lies wholly inside the list, else scrolls once
// to bring it in (to the top from above, to the bottom from below) and asks for the next frame. A row not in the
// table, or still out of view after its scroll, is dropped.
func (t *table) reveal(gtx layout.Context, n int, idOf func(int) any, rowH, listH int) {
	if t.want == nil {
		return
	}
	i := -1
	for r := range n {
		if idOf(r) == t.want {
			i = r
			break
		}
	}
	ps := t.list.Position
	last := ps.First + ps.Count - 1
	in := i >= 0 && (i > ps.First || i == ps.First && ps.Offset <= 0) && (i < last || i == last && ps.OffsetLast >= 0)
	switch {
	case in:
		id := t.want
		t.want = nil
		if t.onShown != nil {
			t.onShown(id)
			gtx.Execute(op.InvalidateCmd{}) // what onShown changed shows in the next frame
		}
	case i < 0 || t.tried:
		t.want = nil
	case i <= ps.First:
		t.tried = true
		t.list.ScrollTo(i)
		gtx.Execute(op.InvalidateCmd{})
	default:
		t.tried = true
		above := max((i+1)*rowH-listH, 0) // its bottom on the list's bottom
		t.list.Position.First, t.list.Position.Offset = above/rowH, above%rowH
		t.list.Position.BeforeEnd = true
		gtx.Execute(op.InvalidateCmd{})
	}
}

func (t *table) save() {
	if t.onSave != nil {
		t.onSave()
	}
}
