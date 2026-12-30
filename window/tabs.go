// Tabs: a thin row above the views. Only the visible tab draws. The remote's stream (ssh to the server) runs only while its tab
// is shown; this computer's (the collector's socket) runs while the window runs, so its flags are always evaluated, also
// while Settings shows.
package main

import (
	"fmt"
	"image"
	"slices"
	"sync/atomic"
	"time"

	"gioui.org/io/event"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget/material"

	"usualsuspects/ui/chart"
)

// The tabs, by the value settings.json and -tab carry; tabLocal and tabRemote also name the two hosts in notes, chart
// modes, flags and u.hosts. tabLabel is what the window shows.
const (
	tabNetwork  = "network"
	tabRemote   = "remote"
	tabLocal    = "local"
	tabSettings = "settings"
)

var tabNames = [4]string{tabNetwork, tabRemote, tabLocal, tabSettings}

// tabLabel is how a tab or host reads to a person.
func tabLabel(name string) string {
	switch name {
	case tabNetwork:
		return "Network"
	case tabRemote:
		return remoteCfg.label()
	case tabLocal:
		return "This computer"
	}
	return "Settings"
}

// tabShown: every tab but an unconfigured remote (remotesettings.go) has its button; its entry stays in u.hosts.
func tabShown(name string) bool { return name != tabRemote || remoteCfg.ok() }

// hostTab is one host's tab: its view state, its stream client and the series that get the normal band.
type hostTab struct {
	tab    *srvTab
	client *ServerClient
	name   string // the tab name: tabRemote or tabLocal
	bands  []string
	ev     *flagEval                 // this host's flag evaluator; the redraw goroutine only
	seen   map[string]flagSeen       // this computer's flag-event tracker; the redraw goroutine only
	flags  atomic.Pointer[[]redFlag] // its latest list: stored there, read by the UI goroutine
	paused atomic.Bool               // the remote's evaluation was skipped (stream not live)
	rules  atomic.Pointer[maskRead]  // the newest maskrules answer, stored by its request goroutine
	asked  bool                      // the remote: its rules were asked for during this showing of its tab
}

func (u *ui) layout(gtx layout.Context) layout.Dimensions {
	gtx.Metric.PxPerSp *= u.settings.textScale() // the text size: every Sp below, never a Dp
	defer u.dropUnlaid()
	u.publishMem()
	u.overlayKeys(gtx) // first: an open modal's keys never reach the views
	u.syncBackdrop()
	u.setTheme()
	u.frameGlass()
	paint.Fill(gtx.Ops, u.frameFill()) // the Backing over Acrylic: the bars, status strip and gutters show it
	for i := range u.tabBtn {
		if tabShown(tabNames[i]) && u.tabBtn[i].Clicked(gtx) {
			u.showTab(gtx, tabNames[i])
		}
	}
	if u.stg.secBtn[0].Clicked(gtx) { // Settings' "Display (live) →": the panel on the host tab shown last
		h := u.cur
		if !u.hostShown { // none yet: this computer, whose stream runs anyway (the remote's would start ssh to the server)
			h = u.hosts[1]
		}
		u.showTab(gtx, h.name)
		u.openDisplay()
	}
	if u.dp.all.Clicked(gtx) { // the panel's "All settings →"
		u.showTab(gtx, tabSettings)
	}
	if u.pendingTab != "" { // a menu item's, picked in overlayKeys this frame or in menuLayer the frame before
		u.showTab(gtx, u.pendingTab)
		u.pendingTab = ""
	}
	if u.tab != tabSettings {
		u.leaveSettings()
	}
	for _, h := range u.hosts { // a hidden remote stops its stream; a hidden local keeps it (flags) but pauses its zoom and poll
		if h.name != u.tab {
			if h.name != tabLocal {
				h.client.Stop()
			}
			h.tab.open = false
			h.tab.zoomPause()
			h.tab.proc.stopPoll()
			h.tab.proc.det.clear()
			h.tab.dropBuilt()
			h.asked = false
		}
	}
	for _, h := range u.hosts {
		if h.name == u.tab {
			u.cur, u.sv, u.srv, u.hostShown = h, h.tab, h.client, true
			u.startServer(gtx.Constraints.Max.X, gtx)
			if h.name == tabRemote { // kept for Settings, where its stream is off
				u.askRules(h, &h.asked)
			}
		}
	}
	dims := layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(u.tabBar),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			if u.tab == tabNetwork {
				return u.network(gtx)
			}
			if u.tab == tabSettings {
				return u.ground(gtx, u.settingsTab) // its section list and body are a panel
			}
			m := op.Record(gtx.Ops)
			u.displayPanel(gtx) // laid out first, so a pick redraws the charts in this frame; drawn on top of them
			panel := m.Stop()
			dims := u.serverTab(gtx)
			panel.Add(gtx.Ops)
			return dims
		}))
	u.menuLayer(gtx) // over the page and its Display panel, under a modal
	if u.mdl != nil {
		u.modalLayer(gtx, u.mdl)
	}
	u.endTake()
	u.clipTake(gtx)
	u.shellTake()
	u.toastLayer(gtx)
	return dims
}

// showTab switches to tab name and saves it; the Display panel belongs to the tab it was opened on, so it closes.
func (u *ui) showTab(gtx layout.Context, name string) {
	if u.tab == name || !tabShown(name) {
		return
	}
	u.tab = name
	u.settings.set(func(st *settings) { st.Tab = name })
	if u.dp.open {
		u.closeDisplay(gtx)
	}
}

// startServer keeps the visible host's stream on the chosen range (a new range restarts it) and its normal band fetched.
func (u *ui) startServer(width int, gtx layout.Context) {
	opened := !u.sv.open
	u.sv.open = true
	if u.sv.demo != nil {
		return
	}
	u.srv.Start(u.sv.rangeSec, u.sv.step(serverPlotW(width, gtx)))
	u.sv.bandTick(u.srv, u.cur.bands, opened)
}

// tabBar is the window's top bar: the tabs, then the shown tab's controls (View, Range, Group by on a host tab; View
// and Range on the Network tab), and on a host tab its flag line and the ◐ Display button at the right.
func (u *ui) tabBar(gtx layout.Context) layout.Dimensions {
	var ch []layout.FlexChild
	u.tabsW = gtx.Dp(8) // the gap after them
	for i := range tabNames {
		if !tabShown(tabNames[i]) {
			continue
		}
		ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			d := u.tabCell(gtx, i)
			u.tabsW += d.Size.X
			return d
		}))
	}
	ch = append(ch, layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout))
	return layout.Inset{Left: unit.Dp(4), Right: unit.Dp(4), Top: unit.Dp(4), Bottom: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		switch u.tab {
		case tabSettings:
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, ch...)
		case tabNetwork:
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, append(ch, u.netControls()...)...)
		}
		ch = append(ch, u.hostControls()...)
		ch = append(ch, layout.Flexed(1, func(gtx layout.Context) layout.Dimensions { // the flag line, cut at the ◐ button
			gtx.Constraints.Min.X = 0
			u.fitBar(gtx)
			return layout.Inset{Left: unit.Dp(8), Right: unit.Dp(8)}.Layout(gtx, u.flagRow)
		}))
		return u.displayBtnRow(gtx, ch)
	})
}

// tabCell is tab i: Text2, the shown one Text1 on Surface1 over a 2 dp Series[0] underline; a ring when focused.
func (u *ui) tabCell(gtx layout.Context, i int) layout.Dimensions {
	on := tabNames[i] == u.tab
	return u.tabBtn[i].Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		col := u.onBacking(u.tok.Text2) // an unselected tab sits on the frame fill
		if on {
			col = u.tok.Text1
		}
		m := op.Record(gtx.Ops)
		d := layout.Inset{Left: unit.Dp(14), Right: unit.Dp(14), Top: unit.Dp(6), Bottom: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return u.ctlText(gtx, tabLabel(tabNames[i]), col)
		})
		text := m.Stop()
		r, rr := image.Rectangle{Max: d.Size}, gtx.Dp(6)
		if on {
			paint.FillShape(gtx.Ops, u.tok.Surface1, clip.UniformRRect(r, rr).Op(gtx.Ops))
			chart.FillRect(gtx.Ops, image.Rect(0, d.Size.Y-gtx.Dp(2), d.Size.X, d.Size.Y), u.tok.Series[0])
		}
		text.Add(gtx.Ops)
		if gtx.Focused(&u.tabBtn[i]) {
			chart.InnerStroke(gtx.Ops, r, rr, gtx.Dp(2), u.tok.Series[0])
		}
		return d
	})
}

// barCaptions are the host top bar's control names, in its order.
var barCaptions = [3]string{"View", "Range", "Group by"}

// barLabel is a top-bar control's name, in Text2 before it.
func (u *ui) barLabel(text string) layout.FlexChild {
	return layout.Rigid(func(gtx layout.Context) layout.Dimensions { return u.barCaption(gtx, text) })
}

func (u *ui) barCaption(gtx layout.Context, text string) layout.Dimensions {
	return layout.Inset{Left: unit.Dp(10), Right: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return label(u.mth, gtx, text, u.onBacking(u.tok.Text2), u.isp(bodySp))
	})
}

// flagRoomDp is the room the flag line keeps before Range and Group by fold away: a short chip and "+N".
const flagRoomDp = 120

// barText is the host bar's field texts as shown: View, Range, Group by.
func (s *srvTab) barText(local bool) [3]string {
	t := [3]string{"", rangeShort(s.rangeSec), "Process"}
	if local {
		t[0] = viewNames[s.lview]
	}
	for _, w := range remoteViews {
		if !local && remoteViewOn(s.lview, w.v) {
			t[0] = w.name
		}
	}
	if !s.byProc {
		t[2] = map[bool]string{true: "Program group", false: "cgroup"}[local]
	}
	return t
}

// fitBar decides, from the widths the tabs and the bar had this frame, how the next frame's host bar shows. A bar short
// of room drops the captions first (each becomes its control's tooltip), then folds Range and Group by into the "⋯" menu
// once the flag line would get less than flagRoomDp (or than its own need): no control is ever cut for the flag line's
// sake. The answer depends on natural widths only, never on the state shown, so the bar can't flip back and forth; a
// change asks for one more frame.
func (u *ui) fitBar(gtx layout.Context) {
	width := func(w layout.Widget) int { // w's natural width; drawn nowhere
		m := op.Record(gtx.Ops)
		defer m.Stop()
		g := gtx
		g.Constraints = layout.Constraints{Max: image.Pt(1<<20, gtx.Constraints.Max.Y)}
		return w(g).Size.X
	}
	caps, bare := 0, 0
	for i, text := range u.sv.barText(u.cur.name == tabLocal) {
		field := width(func(gtx layout.Context) layout.Dimensions {
			return u.ctlFrame(gtx, u.tok.Surface2, false, func(gtx layout.Context) layout.Dimensions {
				l := material.Body2(u.mth, ddLabel(text)) // not ctlText: tests count its text as drawn
				l.MaxLines = 1
				return l.Layout(gtx)
			})
		})
		caps += width(func(gtx layout.Context) layout.Dimensions { return u.barCaption(gtx, barCaptions[i]) }) + field
		bare += gtx.Dp(8) + field
	}
	// the flag line's natural width with its insets
	need := gtx.Dp(16) + u.flagNeed(gtx)
	room := u.barW - u.tabsW // for the controls and the flag line
	b := room-caps < need
	f := b && room-bare < min(need, gtx.Dp(16+flagRoomDp))
	if b != u.barBare || f != u.barFold {
		u.barBare, u.barFold = b, f
		gtx.Execute(op.InvalidateCmd{})
	}
}

// moreBtn is the folded bar's "⋯": a menu with Range and Group by, the current choice ticked.
func (u *ui) moreBtn(gtx layout.Context, groups []string) layout.Dimensions {
	s := u.sv
	tick := func(on bool, text string) string {
		if on {
			return "✓ " + text
		}
		return text
	}
	if u.barMore.Clicked(gtx) {
		var ranges, by []menuItem
		for _, i := range s.shownRanges() {
			sec := serverRanges[i].sec
			ranges = append(ranges, menuItem{Label: tick(sec == s.rangeSec, rangeShort(sec)), Do: func() { u.pickRange(sec) }})
		}
		for i, g := range groups {
			by = append(by, menuItem{Label: tick(s.byProc == (i == 1), g), Do: func() { s.byProc = i == 1 }})
		}
		u.openMenu(image.Pt(gtx.Dp(4)+u.moreX, u.dp.top), "", []menuItem{{Label: "Range", Sub: ranges}, {Label: "Group by", Sub: by}}, &u.barMore)
	}
	return u.tip(gtx, &u.barTips[3], &u.barMore, "Range and Group by", func(gtx layout.Context) layout.Dimensions {
		return u.barMore.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return u.ctlFrame(gtx, u.tok.Surface2, gtx.Focused(&u.barMore), func(gtx layout.Context) layout.Dimensions {
				return u.ctlText(gtx, "⋯", u.tok.Text1)
			})
		})
	})
}

// rangeShort is a range's segment text: "5 m", "1 h", "7 d".
func rangeShort(sec int64) string {
	switch {
	case sec%86400 == 0 && sec > 86400: // 24 h stays hours, as the old labels
		return fmt.Sprintf("%d d", sec/86400)
	case sec%3600 == 0:
		return fmt.Sprintf("%d h", sec/3600)
	}
	return fmt.Sprintf("%d m", sec/60)
}

// hostControls are the host tab's View, Range and Group by. A pick applies as the header buttons' clicks did: View
// sets lview; Range leaves a zoom (also on the range shown) and saves a new range, which the next frame's
// startServer streams; Group by switches byProc.
func (u *ui) hostControls() []layout.FlexChild {
	s, local := u.sv, u.cur.name == tabLocal
	views, sel := viewNames[:], s.lview
	groups := []string{"Program group", "Process"}
	if !local {
		views, sel, groups = nil, 0, []string{"cgroup", "Process"}
		for i, w := range remoteViews {
			views = append(views, w.name)
			if remoteViewOn(s.lview, w.v) {
				sel = i
			}
		}
	}
	shown := s.shownRanges()
	fields := [3]event.Tag{&s.viewDD.btn, &s.rangeDD.btn, &s.groupDD.btn}
	// ctl is control i: after its caption, or with the caption as its tooltip while the bar is short of room (fitBar)
	ctl := func(i int, w0 layout.Widget) []layout.FlexChild {
		// a control keeps its natural width: squeezed, a dropdown shrank to 0 and handed its room to the flag line, so fitBar
		// saw room and kept the captions while Group by vanished. Too wide, the row overflows and displayBtnRow clips it.
		w := func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.X, gtx.Constraints.Max.X = 0, 1<<20
			return w0(gtx)
		}
		if !u.barBare {
			return []layout.FlexChild{u.barLabel(barCaptions[i]), layout.Rigid(w)}
		}
		return []layout.FlexChild{layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout), layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return u.tip(gtx, &u.barTips[i], fields[i], barCaptions[i], w)
		})}
	}
	view := ctl(0, func(gtx layout.Context) layout.Dimensions {
		d, n := u.dropdown(gtx, &s.viewDD, views, sel)
		if n != sel {
			s.lview = n
			if !local {
				s.lview = remoteViews[n].v
			}
		}
		u.moreX = u.tabsW + gtx.Dp(16) + d.Size.X // "⋯" follows View and two 8-dp gaps
		return d
	})
	if u.barFold {
		return append(view, layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions { return u.moreBtn(gtx, groups) }))
	}
	return slices.Concat(view,
		ctl(1, func(gtx layout.Context) layout.Dimensions {
			secs := make([]int64, len(shown))
			for j, i := range shown {
				secs[j] = serverRanges[i].sec
			}
			d, sec, picked := u.rangeDropdown(gtx, &s.rangeDD, secs, s.rangeSec)
			if picked { // the range shown too: it leaves a zoom
				u.pickRange(sec)
			}
			return d
		}),
		ctl(2, func(gtx layout.Context) layout.Dimensions {
			cur := 0
			if s.byProc {
				cur = 1
			}
			d, n := u.dropdown(gtx, &s.groupDD, groups, cur)
			s.byProc = n == 1
			return d
		}))
}

// rangeCtl is a Range dropdown and the range its wheel stepped to, applied once the wheel rests.
type rangeCtl struct {
	dropdown
	pend    int64
	pending bool
}

// rangeWheelIdle: a Range stepped by the wheel applies once the wheel has rested this long, so three notches are one
// switch (and one refetch), not three.
const rangeWheelIdle = 300 * time.Millisecond

// rangeDropdown is a Range control: secs as rangeShort labels, cur selected (a cur not among them shows as an extra
// first item). It reports the range picked this frame, the shown one included, by click or key; a wheel step shows
// at once and is reported when the wheel has rested rangeWheelIdle.
func (u *ui) rangeDropdown(gtx layout.Context, r *rangeCtl, secs []int64, cur int64) (layout.Dimensions, int64, bool) {
	shown := cur
	if r.pending {
		shown = r.pend
	}
	labels := make([]string, 0, len(secs)+1)
	for _, sec := range secs {
		labels = append(labels, rangeShort(sec))
	}
	sel, off := slices.Index(secs, shown), 0
	if sel < 0 {
		labels, sel, off = append([]string{rangeShort(shown)}, labels...), 0, 1
	}
	dims, n := u.dropdown(gtx, &r.dropdown, labels, sel)
	switch {
	case r.picked && n >= off && r.byWheel:
		r.pend, r.pending = secs[n-off], true
	case r.picked && n >= off: // a click or key pick applies at once and drops a wheel step not yet applied
		r.pending = false
		return dims, secs[n-off], true
	}
	if !r.pending {
		return dims, cur, false
	}
	if due := r.wheelAt.Add(rangeWheelIdle); gtx.Now.Before(due) {
		gtx.Execute(op.InvalidateCmd{At: due})
		return dims, cur, false
	}
	r.pending = false
	return dims, r.pend, true
}

// pickRange shows the host tab's range sec, leaving a zoom, and saves it when it changed.
func (u *ui) pickRange(sec int64) {
	s := u.sv
	s.zoomOff()
	if s.rangeSec == sec {
		return
	}
	s.rangeSec = sec
	if u.cur.name == tabLocal {
		u.settings.set(func(st *settings) { st.LocalRange = sec })
	} else {
		u.settings.set(func(st *settings) { st.RemoteRange = sec })
	}
}

// netControls are the Network tab's View (Traffic or Media pipeline, with a pipeline folder only) and Range (its
// history), saved as the sub-tab and history buttons saved them.
func (u *ui) netControls() []layout.FlexChild {
	var ch []layout.FlexChild
	if u.hasMediaTab() {
		ch = append(ch, u.barLabel("View"), layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			sel := 0
			if u.netView() == "media" {
				sel = 1
			}
			d, n := u.dropdown(gtx, &u.netViewDD, subTabNames[:], sel)
			if n != sel {
				want := [2]string{"traffic", "media"}[n]
				u.settings.set(func(st *settings) { st.NetView = want })
			}
			return d
		}))
	}
	return append(ch, u.barLabel("Range"), layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		secs := make([]int64, len(histChoices))
		for i, c := range histChoices {
			secs[i] = int64(c.sec)
		}
		d, sec, picked := u.rangeDropdown(gtx, &u.netRange, secs, int64(u.windowSec))
		if picked && float64(sec) != u.windowSec {
			u.windowSec = float64(sec)
			u.settings.set(func(st *settings) { st.WindowSec = u.windowSec })
		}
		return d
	}))
}

// statusStrip is a host tab's state line at the window's foot: quiet Text3 on Bg; a warning or error keeps its colour.
func (u *ui) statusStrip(gtx layout.Context, items []hdrItem) layout.Dimensions {
	for i := range items {
		if c := items[i].col; c == darkTok.Text1 || c == darkTok.Text2 {
			items[i].col = u.tok.Text3
		}
	}
	u.backingItems(items)
	return layout.Inset{Top: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions { return u.truncRow(gtx, items) })
}
