// The process row's context menu. The menu acts on the identity captured when it opened: its header
// names that process and every item reads it, never the row now under the pointer. A [Now] action item first shows
// its row (goToProcess: the Processes view, [Now], no filter, selected, scrolled into view); a [This range] row of one
// process acts in place, on the live process with the same PID and start. Either way the pick then opens today's
// confirmation through the action line's own checks. A merged range row offers "Show its processes": [Now] filtered.
package main

import (
	"cmp"
	"image"
	"slices"
	"strconv"
	"strings"
	"time"

	"gioui.org/layout"
)

// procMenu is a procView's row menu and pending go to process, the UI goroutine's.
type procMenu struct {
	open   *menuLevel // the row menu's root while it is the open menu; nil otherwise
	h      *hostTab
	id     procID
	row    procRowView
	ranged bool                       // the table was in [This range] when the menu opened: its items stay as they opened
	copy   func() (kind, text string) // a picked copy, made in the next serverTab with its gtx; "" text copies nothing

	goID   procID
	goThen func()    // nil: no go pending
	goAt   time.Time // the first procMenuFrame's gtx.Now after goToProcess; the lapse runs on that clock
	goWait bool      // the poll was not running: then waits for a list newer than goList
	goList time.Time // listAt when goToProcess was called
}

// procName is what a name-only menu knows: a row merged by name from Top, a legend entry, a side-panel line.
type procName struct{ Group, Comm, Friendly string }

// goLapse bounds a pending go to process: a row that could not be shown by then is given up.
const goLapse = 10 * time.Second

const (
	mergedAct   = "merged row: ungroup to act"
	mergedText  = "merged row: ungroup first"
	viewChanged = "the table changed view: open the menu again"
	showProcs   = "Show its processes"
)

// listed reports whether id is in the newest list (an exiting row held on screen is not).
func listed(rows []procRow, id procID) bool {
	return slices.ContainsFunc(rows, func(r procRow) bool { return procID{r.PID, r.Start} == id })
}

// liveWhy is why a [This range] row's process can't be acted on ("" when id is in the newest list): its PID runs with
// another start (a reused PID), or not at all.
func liveWhy(rows []procRow, id procID) string {
	switch {
	case listed(rows, id):
		return ""
	case slices.ContainsFunc(rows, func(r procRow) bool { return r.PID == id.PID }):
		return "process changed"
	}
	return "not running now"
}

// rowMenuHeader is "Friendly (Tech) · PID n"; a merged row has no PID.
func rowMenuHeader(row procRowView) string {
	s := row.Friendly
	if row.Tech != "" && row.Tech != row.Friendly {
		s += " (" + row.Tech + ")"
	}
	if row.Count == 1 && row.ID.PID != 0 {
		s += " · PID " + strconv.Itoa(row.ID.PID)
	}
	return s
}

// openRowMenu opens the menu for the row of h's table keyed key at at (the press, or at.X < 0 from the keyboard): a
// procID's row menu, or a procName's name menu for a row merged by name. Focus goes back to the table when it closes.
func (u *ui) openRowMenu(h *hostTab, key any, at image.Point) {
	p := &h.tab.proc
	if p.tbl == nil {
		return
	}
	if n, ok := key.(procName); ok {
		u.openMenu(at, rowMenuHeader(procRowView{Friendly: n.Friendly, Tech: n.Comm}), u.nameMenu(h, n), &p.tbl.focus)
		return
	}
	id, _ := key.(procID)
	i := slices.IndexFunc(p.views, func(v procRowView) bool { return v.ID == id })
	if id == (procID{}) || i < 0 {
		return
	}
	row := p.views[i]
	u.openMenu(at, rowMenuHeader(row), u.rowMenu(h, id, row, p.ranged), &p.tbl.focus)
	if u.mn.open {
		p.pm.open, p.pm.h, p.pm.id, p.pm.row, p.pm.ranged = u.mn.levels[0], h, id, row, p.ranged
	}
}

// actWhy is why the action items are disabled for id ("" when they are not): a table that changed view under the
// menu (opened in ranged), merged rows, no action layer, a run in flight, a process gone or reused, and the checks not
// yet made for id. A [This range] row's process must be in the newest list with the same PID and start.
func (u *ui) actWhy(p *procView, id procID, row procRowView, ranged bool) string {
	a := &p.act
	switch {
	case p.ranged != ranged:
		return viewChanged
	case row.Count != 1:
		return mergedAct
	case a.ops == nil:
		return "no actions in this mode (-demo or -shot)"
	case a.running():
		return "an action is running"
	case ranged && !listed(p.cur, id):
		return liveWhy(p.cur, id)
	case !listed(p.cur, id):
		return "process changed"
	case a.prepFor != id || a.prep == nil:
		return "checking…"
	}
	return ""
}

// filterWord is what "Show its processes" filters [Now] by: the name, else the group, without a merged row's " ×N".
func filterWord(name, group string) string {
	w, _, _ := strings.Cut(cmp.Or(name, group), " ×")
	return w
}

// nameMenu is the menu for a process known only by its name. It never offers an action, details, a command line or
// a file location: no one process stands behind a name.
func (u *ui) nameMenu(h *hostTab, n procName) []menuItem {
	s := h.tab
	name := cmp.Or(n.Friendly, n.Comm)
	merged := "" // grouping merged names (its " ×N" on the key it grouped by): no one program
	if strings.Contains(n.Group, " ×") || strings.Contains(n.Comm, " ×") {
		merged = mergedText
	}
	items := []menuItem{
		{Label: "Highlight in charts", Disabled: merged, Do: func() { s.sticky, s.stickyKind = n.Group+"/"+n.Comm, focusProc }},
		{Label: showProcs, Do: func() { u.showNow(h, filterWord(n.Comm, n.Group), procID{}) }},
		{Label: "Copy name", Do: func() { s.proc.pm.copy = func() (string, string) { return "Name", name } }},
		{Label: "Search the web for this program", Disabled: merged, Do: func() { u.searchWeb(name, "") }},
	}
	if f := (procRowView{Friendly: n.Friendly, Tech: n.Comm, Group: n.Group}); u.shortable(f) {
		items = append(items, u.shortItem(cutCount(n.Friendly, " +"), merged))
	}
	if h.name != tabLocal {
		return items
	}
	add := cutCount(name, " +") // not name: Copy name and Search read it
	if merged != "" {
		add = cutCount(n.Comm, " ×") // merged by name: that name, as rowMenu; merged by group: "", no one program
	}
	return append(items, u.protItems(add, n.Friendly, n.Comm, nil)...)
}

// protItems is a local menu's Protected programs items: Remove for each entry that matches the element (protMatches),
// else Add for name, greyed when name is "" (a merged row: no one program).
func (u *ui) protItems(name, friendly, tech string, services []string) []menuItem {
	var items []menuItem
	for _, e := range u.settings.Protected {
		if protMatches(e, friendly, tech, services) {
			items = append(items, menuItem{Label: "Remove '" + e + "' from protected programs", Do: func() {
				u.settings.set(func(st *settings) {
					st.Protected = slices.DeleteFunc(st.Protected, func(p string) bool { return p == e })
				})
				u.toast("Removed '" + e + "' from protected programs")
			}})
		}
	}
	if len(items) > 0 {
		return items
	}
	why := ""
	if name == "" {
		why = mergedText
	}
	return []menuItem{{Label: "Add to protected programs", Disabled: why, Do: func() {
		if u.protect(name) {
			u.toast("Added '" + strings.TrimSpace(name) + "' to protected programs")
		}
	}}}
}

// shortItem is "Set a short name…" for name, a program's unshortened friendly name: it opens Settings › Processes with
// name in the Short names field. It edits a display setting only, never a process (the server's included).
func (u *ui) shortItem(name, why string) menuItem {
	return menuItem{Label: "Set a short name…", Disabled: why, Do: func() {
		u.pendingShort, u.pendingTab = name, tabSettings
		if u.invalidate != nil {
			u.invalidate()
		}
	}}
}

// shortable reports that "Set a short name…" applies to row: a friendly name of its own, outside Technical (where short
// names never show).
func (u *ui) shortable(row procRowView) bool {
	return u.settings.Proc.Names != "technical" && row.Friendly != "" && !row.techFallback()
}

// rowMenu is the menu for id, whose row was row when it opened, in [This range] when ranged. What it offers follows
// only these, so a per-frame rebuild keeps its items (and the submenus indexed by position).
func (u *ui) rowMenu(h *hostTab, id procID, row procRowView, ranged bool) []menuItem {
	s, local := h.tab, h.name == tabLocal
	p := &s.proc
	need := func(ok bool, why string) string {
		if ok {
			return ""
		}
		return why
	}
	copyOf := func(kind string, text func() string) func() {
		return func() { p.pm.copy = func() (string, string) { return kind, text() } }
	}
	var items []menuItem
	if ranged && row.Count != 1 { // no one process: its members in [Now]
		items = append(items, menuItem{Label: showProcs, Do: func() { u.showNow(h, filterWord(row.Tech, row.Group), procID{}) }})
	} else {
		// a table that changed view under the open menu has no details row for it; a range row needs its live process
		show := cmp.Or(need(p.ranged == ranged, viewChanged), need(row.Count == 1, mergedText))
		if ranged && show == "" {
			show = liveWhy(p.cur, id)
		}
		items = append(items, menuItem{Label: "Show details", Disabled: show, Do: func() {
			p.sel = id
			if p.tbl != nil {
				p.tbl.scrollTo(id)
			}
		}})
	}
	items = append(items,
		menuItem{Label: "Highlight in charts", Disabled: need(row.Count <= 1, mergedText), Do: func() {
			s.sticky, s.stickyKind = row.Group+"/"+row.Tech, focusProc
		}},
		menuItem{Label: "Copy name", Do: copyOf("Name", func() string { return row.Friendly })},
		menuItem{Label: "Copy details for your AI", Preview: func() string { return rowAIText(row, h.name) },
			Do: copyOf("Details for your AI", func() string { return rowAIText(row, h.name) })})
	if local {
		d := &p.det
		cl := menuItem{Label: "Copy command line", Do: copyOf("Command line", func() string {
			if d.id == id && !d.revealed { // the line on screen now, still its own and masked
				return d.line
			}
			return ""
		})}
		switch {
		case d.id != id || d.line == "":
			cl.Disabled = "no command line fetched for this process"
		case d.revealed:
			cl.Disabled = "revealed: copy it from the details row"
		}
		items = append(items, cl)
		if row.Path != "" && row.Count == 1 {
			path := row.Path
			items = append(items, menuItem{Label: "Open file location", Do: func() {
				u.shellJob("Open file location", func() error { return openFileLocation(path) })
			}})
		}
	}
	items = append(items, menuItem{Label: "Search the web for this program", Disabled: need(row.Count <= 1, mergedText), Do: func() {
		company := ""
		if row.Count == 1 {
			company = row.Company
		}
		u.searchWeb(row.Friendly, company)
	}})
	if u.shortable(row) { // row and the names mode only (no switch while a menu is open): Priority is found by its position
		items = append(items, u.shortItem(cutCount(row.Friendly, " +"), need(row.Count <= 1, mergedText)))
	}
	if !local {
		return items
	}

	// Actions: in [Now] each goes to the row first; in [This range] it acts on the row selected under the menu. Either
	// way actionLine opens today's confirmation, only for the live process with id's PID and start.
	why, pr := u.actWhy(p, id, row, ranged), p.act.prep
	act := func(k actKind, v int) func() {
		return func() {
			if !p.act.running() { // an idle panel goes at the pick, not when the pick lands
				p.act.conf = nil
			}
			want := func() { p.act.want = actWant{id: id, k: k, v: v} }
			if !ranged {
				u.goToProcess(h, id, want)
				return
			}
			// checked again at the pick: the menu may have stayed open while the list or the view changed
			if w := cmp.Or(need(p.ranged && p.sel == id, viewChanged), liveWhy(p.cur, id)); w != "" {
				u.toast(row.Friendly + ": " + w + "; nothing done")
				return
			}
			want()
		}
	}
	whyOf := func(k actKind) string {
		if why != "" || pr == nil {
			return why
		}
		return pr.refusal(k)
	}
	prio := menuItem{Label: "Priority", Disabled: whyOf("cpu")}
	for _, pk := range prioKinds {
		label := map[actKind]string{"cpu": "CPU", "io": "I/O", "mem": "Memory"}[pk.k]
		if why == "" && pr != nil {
			label += ": " + pr.prio[pk.k]
		}
		kind := menuItem{Label: label, Disabled: prio.Disabled}
		for _, v := range pk.vals {
			kind.Sub = append(kind.Sub, menuItem{Label: prioValue(pk.k, v), Disabled: prio.Disabled, Do: act(pk.k, v)})
		}
		prio.Sub = append(prio.Sub, kind)
	}
	items = append(items, prio,
		menuItem{Label: "End process…", Disabled: whyOf("end"), Do: act("end", 0)},
		menuItem{Label: "End process tree…", Disabled: whyOf("tree"), Do: act("tree", 0)})

	// Protected programs, last: their count varies, and the Priority submenu is found by its position. A [Now] row
	// matches by its services too; a ranged row by name only (its services are not in the frames).
	name, svcs := cmp.Or(cutCount(row.Friendly, " +"), row.Tech), []string(nil)
	if row.Count > 1 {
		name = cutCount(row.Tech, " ×")
	}
	if i := slices.IndexFunc(p.cur, func(r procRow) bool { return procID{r.PID, r.Start} == id }); !ranged && row.Count == 1 && i >= 0 {
		svcs = p.cur[i].Services
	}
	return append(items, u.protItems(name, row.Friendly, row.Tech, svcs)...)
}

// goToProcess shows id's row in h's table: the Processes view, [Now] (the pin and zoom stay), no filter, the row
// selected and scrolled into view. then runs once, in the first frame after that lays the row out wholly inside
// the list, and only while it is still selected, listed and its own row. A process not in the list toasts
// "process changed" and then never runs.
func (u *ui) goToProcess(h *hostTab, id procID, then func()) {
	s := h.tab
	p := &s.proc
	if !listed(p.cur, id) {
		u.toast("process changed")
		return
	}
	polling := s.lview == lvProcs && !p.ranged && p.cancel != nil
	u.showNow(h, "", id)
	g := &p.pm
	g.goID, g.goThen, g.goAt, g.goWait, g.goList = id, then, time.Time{}, !polling, p.listAt // goAt: procMenuFrame's gtx.Now
	if p.tbl != nil {
		p.tbl.scrollTo(id)
	}
}

// showNow shows h's Processes view in [Now] (the pin and zoom stay) filtered by filter, with sel selected, the log
// closed and no go to process pending, and asks for a redraw.
func (u *ui) showNow(h *hostTab, filter string, sel procID) {
	s := h.tab
	p := &s.proc
	// spanKey follows a pin or selection made on another view, so the view does not flip back to [This range]
	s.lview, p.ranged, p.spanKey = lvProcs, false, s.spanNow()
	p.filter.SetText(filter)
	p.sel, p.selName, p.act.showLog = sel, procName{}, false // the log takes the table's place
	p.pm.goThen = nil
	if u.invalidate != nil {
		u.invalidate()
	}
}

// shown is the table's word that id's row is in view: a pending go for id runs its then.
func (p *procView) shown(id procID) {
	g := &p.pm
	if g.goThen == nil || id != g.goID || g.goWait && p.listAt == g.goList {
		return
	}
	then := g.goThen
	g.goThen = nil
	then()
}

// procMenuFrame is procTable's part for the row menu, after the rows are built: it keeps an open row menu's items
// current (checks that came in, a process that left) and keeps a pending go to process asking
// for its row, or gives it up.
func (u *ui) procMenuFrame(gtx layout.Context, p *procView) {
	m := &p.pm
	if m.open != nil {
		if lv := u.mn.levels; !u.mn.open || len(lv) == 0 || lv[0] != m.open {
			m.open = nil
		} else {
			lv[0].items = u.rowMenu(m.h, m.id, m.row, m.ranged) // the same items, so highlights and open submenus stay
			for l := 1; l < len(lv); l++ {
				lv[l].items = lv[l-1].items[lv[l].from].Sub
			}
		}
	}
	if m.goThen == nil {
		return
	}
	if m.goAt.IsZero() {
		m.goAt = gtx.Now
	}
	own := slices.ContainsFunc(p.views, func(v procRowView) bool { return v.ID == m.goID && v.Count == 1 })
	switch {
	case p.sel != m.goID || p.ranged: // the user moved on
		m.goThen = nil
	case gtx.Now.Sub(m.goAt) > goLapse:
		m.goThen = nil
		u.toast("The process could not be shown; nothing done")
	case m.goWait && p.listAt == m.goList: // a list from before the view was shown: wait for the next
	case !listed(p.cur, m.goID):
		m.goThen = nil
		u.toast("process changed")
	case !own:
		m.goThen = nil
		u.toast(mergedAct)
	case p.tbl != nil && p.tbl.want == nil:
		p.tbl.scrollTo(m.goID)
	}
}
