// The charts' plot and legend menus and keyboard, the process table's header menu and the side panel's row and event
// menus. A right press in a plot opens the plot menu (it pins nothing by itself); on a legend entry it opens
// the entry's menu. A clicked chart takes the keys: Left and Right move the pin one column, Shift+F10 opens the
// highlighted entry's menu.
package main

import (
	"cmp"
	"image"
	"slices"
	"strings"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op/clip"

	"usualsuspects/ui/chart"
)

// legendAsk is a legend or plot menu asked for in pointerEvents, opened by serverTab (which has the ui): chart idx's
// entry l (a plot menu: the layer under the press, if any), at the press in the chart's coordinates, or at.X < 0 from
// the keyboard.
type legendAsk struct {
	idx  int
	l    rect
	at   image.Point
	plot bool  // a plot menu, not a legend entry's
	t    int64 // a plot menu: the time under the press
}

// shows reports whether chart idx draws name: not hidden from it, and the one it shows only, if any.
func (s *srvTab) shows(idx int, name string) bool {
	return (s.only[idx] == "" || s.only[idx] == name) && !slices.Contains(s.hidden[idx], name)
}

// secondary is a right press at (x, y) in chart i: on a named legend entry it asks for its menu, in the plot for the
// plot menu, with the named layer or line under the press (the hit test, not the highlight: a pinned one may be
// elsewhere).
func (s *srvTab) secondary(i, x, y int) {
	named := func(l rect) bool { return l.name != "" && l.entry != nil }
	for _, l := range s.legend[i] {
		if image.Pt(x, y).In(l.r) {
			if named(l) {
				s.menuAsk = &legendAsk{idx: i, l: l, at: image.Pt(x, y)}
			}
			return
		}
	}
	if !image.Pt(x, y).In(s.plot[i]) {
		return
	}
	q := &legendAsk{idx: i, at: image.Pt(x, y), plot: true, t: s.axis.T(x + s.scroll)}
	if h := s.hit[i]; h != nil {
		if name := h(x, y); name != "" {
			if k := slices.IndexFunc(s.legend[i], func(l rect) bool { return named(l) && l.name == name }); k >= 0 {
				q.l = s.legend[i][k]
			}
		}
	}
	s.menuAsk = q
}

// chartKeys reads focused chart i's keys: Left and Right move the pin, Shift+F10 asks for the menu of the
// highlighted entry, else the first.
func (s *srvTab) chartKeys(gtx layout.Context, i int) {
	tag := &s.tags[i]
	for {
		ev, ok := gtx.Event(key.FocusFilter{Target: tag},
			key.Filter{Focus: tag, Name: key.NameLeftArrow}, key.Filter{Focus: tag, Name: key.NameRightArrow},
			key.Filter{Focus: tag, Name: key.NameF10, Required: key.ModShift})
		if !ok {
			break
		}
		// focus left for good (not to a menu, not a loss older than a press on it this frame, and not the window losing
		// the focus: Windows sends a FocusEvent and the router keeps the chart focused): its next focus is the
		// keyboard's unless a press says so.
		// shortcut: a chart that loses the focus to a side-row menu keeps its mark, so a later Tab back onto it shows no
		// outline until a key; track the focus gain if the user reports it.
		if f, ok := ev.(key.FocusEvent); ok && !f.Focus && !s.menuUp && !s.pressed && s.mouseFocus == i && !gtx.Focused(tag) {
			s.mouseFocus = -1
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press {
			continue
		}
		s.mouseFocus = -1 // keys in use: show where they go
		switch e.Name {
		case key.NameLeftArrow:
			s.movePin(-1)
		case key.NameRightArrow:
			s.movePin(1)
		case key.NameF10:
			if l, ok := s.keyEntry(i); ok {
				s.menuAsk = &legendAsk{idx: i, l: l, at: image.Point{X: -1}}
			}
		}
	}
}

// movePin moves the pin d columns (bins) along the axis, inside it; with no pin it starts at the newest column.
func (s *srvTab) movePin(d int64) {
	a := s.axis
	b := max(a.Bin, 1)
	if a.T1 <= a.T0 {
		return
	}
	newest, oldest := chart.FloorDiv(a.T1-1, b)*b, -chart.FloorDiv(-a.T0, b)*b
	if s.pinT == 0 {
		s.pinT = newest
	} else {
		s.pinT = min(max(chart.FloorDiv(s.pinT, b)*b+d*b, oldest), newest)
	}
	s.selA, s.selB = 0, 0
}

// keyEntry is chart i's highlighted legend entry as last drawn, else its first named one.
func (s *srvTab) keyEntry(i int) (rect, bool) {
	hl := ""
	for _, d := range s.drawn {
		if d.idx == i {
			hl = d.hl
		}
	}
	named := func(l rect) bool { return l.name != "" && l.entry != nil }
	if k := slices.IndexFunc(s.legend[i], func(l rect) bool { return named(l) && l.name == hl }); k >= 0 {
		return s.legend[i][k], true
	}
	if k := slices.IndexFunc(s.legend[i], named); k >= 0 {
		return s.legend[i][k], true
	}
	return rect{}, false
}

// openChartMenu opens q's menu: the legend entry's, headed by its shown name, or the plot's, headed by the press's
// time: Pin here, Unpin when pinned, and the entry under the press as a submenu of its legend items.
func (u *ui) openChartMenu(q *legendAsk) {
	s := u.sv
	if !q.plot {
		// Shift+F10 opens an entry's menu: the GPU mode pair is there too, for the keyboard
		u.openMenu(q.at, q.l.entry.name, append(u.legendItems(q), u.gpuModeItems(q.idx)...), &s.tags[q.idx])
		return
	}
	t := q.t
	items := []menuItem{{Label: "Pin here", Do: func() { s.pinT, s.selA, s.selB = t, 0, 0 }}}
	if s.pinT != 0 {
		items = append(items, menuItem{Label: "Unpin", Do: func() { s.pinT = 0 }})
	}
	if q.l.entry != nil {
		items = append(items, menuItem{Label: q.l.entry.name, Sub: u.legendItems(q)})
	}
	items = append(items, u.gpuModeItems(q.idx)...)
	u.openMenu(q.at, time.Unix(t, 0).Format(u.clock(true)), items, &s.tags[q.idx])
}

// gpuModeItems are the GPU load charts' radio pair (this computer's GPU view, NVIDIA and Intel load): by engine type or
// by process, the shown one ticked. Slots are reused across views, so any other chart gets none.
func (u *ui) gpuModeItems(idx int) []menuItem {
	s := u.sv
	if u.cur.name != tabLocal || s.lview != lvGPU || idx != gpuNvLoad && idx != gpuIntel {
		return nil
	}
	mark := func(on bool) string {
		if on {
			return "✓ "
		}
		return "    "
	}
	return []menuItem{
		{Label: mark(!s.gpuByProc) + "GPU load by engine type", Do: func() { s.gpuByProc = false }},
		{Label: mark(s.gpuByProc) + "GPU load by process", Do: func() { s.gpuByProc = true }},
	}
}

// legendItems is q's legend entry's menu. Everything it reads is captured now, from the frame that drew the legend:
// the name, its kind, and the value (its columns go with that frame's axis).
func (u *ui) legendItems(q *legendAsk) []menuItem {
	s := u.sv
	idx, name, kind, e := q.idx, q.l.name, q.l.kind, q.l.entry
	pin := "Pin highlight"
	if s.sticky == name {
		pin = "Unpin highlight"
	}
	items := []menuItem{
		{Label: pin, Do: func() { s.toggleSticky(name, kind) }},
		{Label: "Hide from this chart", Do: func() { s.hidden[idx] = append(s.hidden[idx], name) }},
		{Label: "Show only this", Do: func() { s.hidden[idx], s.only[idx] = nil, name }},
	}
	if kind.entity() {
		items = append(items, u.goItem(name))
	}
	if e.friendly != "" {
		items = append(items, u.shortItem(e.friendly, ""))
	}
	for _, l := range s.legend[idx] {
		if mode, ok := strings.CutPrefix(l.action, "mode:"); ok {
			label := "Chart as lines"
			if u.chartLines(mode) {
				label = "Chart as stack"
			}
			items = append(items, menuItem{Label: label, Do: func() { s.toggleMode(mode) }})
		}
	}
	label, cx := "Copy latest value", -1
	if s.pinT != 0 {
		label, cx = "Copy value at "+time.Unix(s.pinT, 0).Format(u.clock(true)), s.axis.BinCol(s.pinT)
	}
	cp := menuItem{Label: label, Disabled: "no data there"}
	if v, ok := s.valueAt(e.cols, cx); ok && (s.pinT == 0 || cx >= 0) { // cx < 0 would read the newest
		text := strings.TrimSpace(fmtVal(v*e.scale) + " " + e.unit)
		cp.Disabled, cp.Do = "", func() { s.copyReq, s.copyKind = text, "Value" }
	}
	return append(items, cp)
}

// goItem is the legend's "Show its processes" for an entity name: the Processes view in [Now], filtered by the name,
// nothing selected. It never picks a row: on a chart view the process list is not polled, so no list here is current.
func (u *ui) goItem(name string) menuItem {
	h := u.cur
	_, word := cutKind(name) // what procMatch finds: a process layer's comm, a cgroup's name (its rows' group), a program
	return menuItem{Label: showProcs, Do: func() { u.showNow(h, word, procID{}) }}
}

// eventRow adds a Latest events row to the side panel's children, a Tab stop: a right press on it, or Shift+F10, opens
// its menu.
func (u *ui) eventRow(ch *[]layout.FlexChild, tag *int, e serverEvent) {
	s := u.sv
	head := time.Unix(e.T, 0).Format("Mon "+u.clock(true)) + "  " + e.Kind
	txt, text := head+"  "+e.Text, e.Text
	s.sideLines = append(s.sideLines, txt)
	*ch = append(*ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		menuOpener(gtx, tag, func(at image.Point) {
			u.openMenu(at, head, []menuItem{{Label: "Copy event text", Do: func() {
				s.proc.pm.copy = func() (string, string) { return "Event text", text } // private: a text can carry a command line
			}}}, tag)
		})
		d := wrapLabel(u.th, gtx, txt, ColourFor(e.Kind), 11, sideMaxLines(txt))
		if gtx.Focused(tag) {
			chart.InnerStroke(gtx.Ops, image.Rectangle{Max: d.Size}, 0, gtx.Dp(1), u.tok.Series[0])
		}
		defer clip.Rect{Max: d.Size}.Push(gtx.Ops).Pop()
		event.Op(gtx.Ops, tag)
		return d
	}))
}

// sideRowMenu opens side-panel row i's menu on a right press, or Shift+F10 on the row's own focus (its Clickable: no
// second Tab stop). A process row (group/comm) has the name-only menu; a net row (a program) its legend entry's items.
func (u *ui) sideRowMenu(gtx layout.Context, i int) {
	s := u.sv
	at, ok := secondaryPress(gtx, &s.rowTag[i])
	for {
		ev, got := gtx.Event(key.Filter{Focus: &s.rowBtn[i], Name: key.NameF10, Required: key.ModShift})
		if !got {
			break
		}
		if e, k := ev.(key.Event); k && e.State == key.Press {
			at, ok = image.Point{X: -1}, true
		}
	}
	name, back := s.rowName[i], &s.rowBtn[i]
	if !ok || name == "" {
		return
	}
	if s.rowKind[i] == focusProc {
		group, comm := cutKind(name)
		n := procName{Group: group, Comm: comm, Friendly: cmp.Or(s.proc.names[name], comm)}
		u.openMenu(at, rowMenuHeader(procRowView{Friendly: n.Friendly, Tech: n.Comm}), u.nameMenu(u.cur, n), back)
		return
	}
	u.openMenu(at, name, []menuItem{
		{Label: "Highlight in charts", Do: func() { s.sticky, s.stickyKind = name, focusNet }},
		u.goItem(name),
		{Label: "Copy name", Do: func() { s.proc.pm.copy = func() (string, string) { return "Name", name } }},
		{Label: "Search the web for this program", Do: func() { u.searchWeb(name, "") }},
	}, back)
}

// headMenu is the process table header's menu: the column toggles, as this host offers them.
func (u *ui) headMenu() []menuItem {
	local := u.cur.name == tabLocal
	on := procColsOn(u.settings.Proc.Columns)
	var cols []menuItem
	for c := range nProcCols {
		if !local && procCols[c].localOnly {
			continue
		}
		mark := "    "
		if on[c] {
			mark = "✓ "
		}
		cols = append(cols, menuItem{Label: mark + procCols[c].title, Do: func() { toggleCol(u.settings, procCol(c)) }})
	}
	return []menuItem{{Label: "Columns", Sub: cols}}
}
