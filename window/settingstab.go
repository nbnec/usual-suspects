// The Settings tab ⚙: the settings that are not visual or need room, applied live with no Apply. A section
// list on the left jumps the scrolling body to a section; its first entry opens the Display panel on a host tab.
package main

import (
	"cmp"
	"errors"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"gioui.org/x/explorer"

	"usualsuspects/ui/chart"
)

var settingsSections = [...]string{"Display (live) →", "General", "Processes", "Red flags & notifications", "Actions",
	"Privacy", "Collectors", "Optional views"}

const settingsNavDp = 160

type settingsTabState struct {
	secBtn             [len(settingsSections)]widget.Clickable // [0] is read by ui.layout: it switches tabs
	secY               [len(settingsSections)]int              // each section's top in the body's rows, from the last layout
	sel                int                                     // the section at the top of the body
	list               layout.List
	wheel              bool // its address is the body's wheel observer: any wheel on the body marks ui.listScrolled
	seeded             bool // the fields hold the settings; cleared when the tab is left, which drops a half-typed edit
	lapAsked           bool // this computer's rules were asked for on this visit
	group, names       dropdown
	expand             dropdown  // Expand short names
	search             dropdown  // the web search engine
	searchURL          textField // its SearXNG address or custom template
	protAdd            textField // Protected programs: the name to add
	protAddBtn         widget.Clickable
	protDel            []widget.Clickable // one Remove per entry
	shortAdd           [2]textField       // Short names: the program name and its short name to add
	shortAddBtn        widget.Clickable
	shortDel           []widget.Clickable // one Remove per entry
	shortY             int                // the Short names title's top in the body's rows, from the last layout
	shortFocus         bool               // a menu's prefill: the next frame scrolls to Short names and focuses the short field
	ruleAdd            [2]textField       // Name rules: the pattern and the replacement to add
	ruleAddBtn         widget.Clickable
	ruleReset          widget.Clickable // Restore default rules
	ruleDel            []widget.Clickable
	ruleErr            string // why the typed rule was refused
	highlight          widget.Bool
	osNote             widget.Bool
	cols               [nProcCols]widget.Bool
	logDays            numberField
	pipeDir, alertsDir textField
	pipeBtn, alertsBtn widget.Clickable
	maskBtn            [4]widget.Clickable // Privacy: copy each masking-rules change step (local open, restart; the server open, restart)
	pipeErr, alertsErr string              // why a typed folder was refused, or the folder picker failed
	flags              []flagRow           // one per flagBases entry
	quiet              textField
	quietErr           string
	choosing           bool // a folder picker is open
	picked             chan folderPick
	seq                [2]int            // per folder (0 pipeline, 1 alerts): the newest check or pick; older answers are dropped
	tags               []event.Tag       // the focusable controls of the last layout, in Tab order
	spans              []image.Rectangle // each tag's row in the body's rows; empty outside the body
	view               image.Rectangle   // the body's viewport in the tab's area
	drawn              []string          // the body's texts of the last layout (tests)
	labels             []string          // the labels of its label-and-control rows (tests)

	// The Protected programs' state: this computer's process list was taken or asked for on this visit, the list held (a
	// list from an earlier visit is not this visit's), and the visit's number.
	procsAsked bool
	procs      atomic.Pointer[protList]
	visit      int
}

// folderPick is the answer of a folder check or picker, sent from its goroutine.
type folderPick struct {
	alerts bool // the alerts folder, else the pipeline folder
	seq    int
	dir    string
	err    error
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// folderJob runs job (a folder check or the picker: file I/O or a modal dialog) off the UI goroutine; settingsTab
// applies its answer when it is still the newest for that folder.
func (u *ui) folderJob(alerts bool, job func() (string, error)) {
	s := &u.stg
	if s.picked == nil {
		s.picked = make(chan folderPick, 4)
	}
	s.seq[b2i(alerts)]++
	ch, seq, wake := s.picked, s.seq[b2i(alerts)], u.invalidate
	go func() {
		dir, err := job()
		ch <- folderPick{alerts, seq, dir, err}
		if wake != nil {
			wake()
		}
	}()
}

// leaveSettings runs while another tab shows: the next visit seeds the fields again and no edit survives the switch.
func (u *ui) leaveSettings() {
	s := &u.stg
	s.seeded, s.logDays.had, s.pipeDir.had, s.alertsDir.had = false, false, false, false
	s.group.open, s.names.open, s.expand.open, s.quiet.had = false, false, false, false
	s.search.open, s.searchURL.had, s.protAdd.had = false, false, false
	s.shortAdd[0].had, s.shortAdd[1].had, s.ruleAdd[0].had, s.ruleAdd[1].had, s.shortFocus = false, false, false, false, false
	for i := range s.flags {
		r := &s.flags[i]
		r.warn.had, r.crit.had, r.notify.open = false, false, false
	}
}

// addProtected adds the add field's name to the Protected programs and empties the field; a blank name or one already
// listed (any case) adds nothing.
func (u *ui) addProtected(gtx layout.Context) {
	ed := &u.stg.protAdd.ed
	v := ed.Text()
	ed.SetText("")
	if u.protect(v) {
		gtx.Execute(op.InvalidateCmd{}) // this frame drew the old rows
	}
}

// addShort adds the Short names add row's pair and empties the row; a blank side adds nothing and keeps the typed
// text. A name already listed (any case) gets the new short name in its place.
func (u *ui) addShort(gtx layout.Context) {
	f := &u.stg.shortAdd
	name, short := strings.TrimSpace(f[0].ed.Text()), strings.TrimSpace(f[1].ed.Text())
	if name == "" || short == "" {
		return
	}
	f[0].ed.SetText("")
	f[1].ed.SetText("")
	cur := u.settings.Proc.Short
	i := slices.IndexFunc(cur, func(e shortEntry) bool { return strings.EqualFold(strings.TrimSpace(e.Name), name) })
	if i >= 0 && cur[i].Short == short {
		return
	}
	next := slices.Clone(cur) // a new slice: rebuildShort reads a shallow copy of the settings
	if i >= 0 {
		next[i].Short = short
	} else {
		next = append(next, shortEntry{name, short})
	}
	u.setNames(func(st *settings) { st.Proc.Short = next })
	gtx.Execute(op.InvalidateCmd{}) // this frame drew the old rows
}

// addRule appends the Name rules add row's rule and empties the row; a rule checkRule refuses keeps the text and
// shows why. The first change of the defaults stores them all, with the change.
func (u *ui) addRule(gtx layout.Context) {
	s := &u.stg
	r := nameRule{s.ruleAdd[0].ed.Text(), s.ruleAdd[1].ed.Text()} // not trimmed: a space can be part of a pattern
	if _, err := checkRule(r); err != nil {
		s.ruleErr = err.Error()
		return
	}
	s.ruleErr = ""
	s.ruleAdd[0].ed.SetText("")
	s.ruleAdd[1].ed.SetText("")
	next := append(slices.Clone(u.settings.Proc.rules()), r)
	u.setNames(func(st *settings) { st.Proc.Rules = &next })
	gtx.Execute(op.InvalidateCmd{})
}

// protect adds name to the Protected programs and reports whether it did: a blank name or one already listed (any case)
// adds nothing.
func (u *ui) protect(name string) bool {
	v := strings.TrimSpace(name)
	if v == "" || slices.ContainsFunc(u.settings.Protected, func(p string) bool { return strings.EqualFold(p, v) }) {
		return false
	}
	u.settings.set(func(st *settings) { st.Protected = append(st.Protected, v) })
	return true
}

// protState is a Protected entry's line under it, over this computer's list: "N running" (the caller adds when), or a
// warning that it matches nothing or only processes an earlier entry covers.
type protState struct {
	text string
	warn bool
}

// protStates is each entry's state over rows, whose friendly names come from svc as the Processes view's do.
func protStates(entries []string, rows []procRow, svc map[string]string) []protState {
	friendly := make([]string, len(rows))
	for j, r := range rows {
		friendly[j] = friendlyName(r, svc)
	}
	match := func(e string, j int) bool { return protMatches(e, friendly[j], rows[j].Comm, rows[j].Services) }
	out := make([]protState, len(entries))
	for i, e := range entries {
		n, by, covered := 0, i, true // by: the first earlier entry that covers one of its matches
		for j := range rows {
			if !match(e, j) {
				continue
			}
			n++
			if k := slices.IndexFunc(entries[:i], func(p string) bool { return match(p, j) }); k < 0 {
				covered = false
			} else {
				by = min(by, k)
			}
		}
		switch {
		case n == 0:
			out[i] = protState{"no running process matches", true}
		case covered:
			out[i] = protState{"also covered by '" + entries[by] + "'", true}
		default:
			out[i] = protState{strconv.Itoa(n) + " running", false}
		}
	}
	return out
}

// setAlertsDir points this computer's notifications at dir ("": off) and saves; an unchanged folder does nothing.
func (u *ui) setAlertsDir(dir string) {
	if dir == u.settings.AlertsDir {
		return
	}
	if u.notify != nil { // nil in a -shot run
		u.notify.setDir(dir)
	}
	u.settings.set(func(st *settings) { st.AlertsDir = dir })
}

// setOSNotify turns this computer's Windows notifications on or off, saves, and registers or removes the toast's key and
// Start-menu entry (the live window only).
func (u *ui) setOSNotify(on bool) {
	if u.notify != nil { // nil in a -shot run
		u.notify.setOS(on)
	}
	u.settings.set(func(st *settings) { st.OSNotify = on })
	u.syncToastReg()
}

// setLogDays sets the action log's retention (the next daily prune applies it) and saves.
func (u *ui) setLogDays(n int) {
	logDays.Store(int64(n))
	u.settings.set(func(st *settings) { st.ActionLogDays = n })
}

// setPipelineDir stops the pipeline poll for "" and (re)starts it on a folder, and saves; an unchanged folder does nothing.
func (u *ui) setPipelineDir(dir string) {
	if dir == u.settings.PipelineDir {
		return
	}
	u.st.startPipeline(dir)
	u.settings.set(func(st *settings) { st.PipelineDir = dir })
}

// folderErr is why a typed folder is refused; "" (off) and an existing absolute folder pass.
func folderErr(dir string) string {
	if dir == "" {
		return ""
	}
	if !filepath.IsAbs(dir) {
		return "not a full path"
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "not a folder"
	}
	return ""
}

// settingsTab draws the section list and the body. Tab cycles the tab bar, the sections and the body's controls, and
// scrolls the focused control into the body (a focus command does not scroll a list).
func (u *ui) settingsTab(gtx layout.Context) layout.Dimensions {
	s, st := &u.stg, u.settings
	if s.shortFocus { // the frame after the prefill: the Short names title at the top, moved up when the short field would still be below the view
		s.shortFocus = false
		if i := slices.Index(s.tags, event.Tag(&s.shortAdd[1].ed)); i >= 0 {
			s.list.Position.Offset = max(s.shortY, s.spans[i].Max.Y+2*gtx.Dp(12)-s.view.Dy())
			gtx.Execute(key.FocusCmd{Tag: &s.shortAdd[1].ed})
		}
	}
	if !s.seeded {
		s.seeded = true
		s.logDays.min, s.logDays.max, s.logDays.whole = 1, 365, true
		days := int(logDays.Load())
		if days <= 0 {
			days = defaultLogDays
		}
		s.logDays.set(float64(days))
		s.pipeDir.set(st.PipelineDir)
		s.alertsDir.set(st.AlertsDir)
		s.searchURL.set(st.SearchURL)
		s.protAdd.set("")
		for i := range 2 {
			s.shortAdd[i].set("")
			s.ruleAdd[i].set("")
		}
		s.pipeErr, s.alertsErr, s.ruleErr = "", "", ""
		u.seedFlags()
		s.lapAsked, s.procsAsked = false, false
		s.visit++
		if u.pendingShort != "" { // "Set a short name…": the field's place is known once this frame laid it out
			s.shortAdd[0].set(u.pendingShort)
			u.pendingShort, s.shortFocus = "", true
			s.list.Position.Offset = s.secY[2] // Processes, when an earlier visit laid it out
			gtx.Execute(op.InvalidateCmd{})
		}
	}
	u.askRules(u.hosts[1], &s.lapAsked) // this computer's rules: once per visit, once its stream is live
	if len(st.Protected) > 0 {
		u.askProcs() // nothing to match: the collector's request budget is shared with the process poll
	}
	for done := false; !done; {
		select {
		case p := <-s.picked:
			s.choosing = false
			if p.seq != s.seq[b2i(p.alerts)] {
				continue
			}
			f, why, apply, cur := &s.pipeDir, &s.pipeErr, u.setPipelineDir, st.PipelineDir
			if p.alerts {
				f, why, apply, cur = &s.alertsDir, &s.alertsErr, u.setAlertsDir, st.AlertsDir
			}
			switch {
			case p.err == nil:
				*why = ""
				f.set(p.dir)
				apply(p.dir)
			case !errors.Is(p.err, explorer.ErrUserDecline): // Cancel changes nothing
				*why = p.err.Error()
				f.val = cur // the refused text was never applied: committing it again retries
			}
		default:
			done = true
		}
	}
	pad := gtx.Dp(12)
	tabFocus(gtx, s.tags, s.spans, &s.list.Position.Offset, s.view.Dy())
	for i := 1; i < len(s.secBtn); i++ {
		if s.secBtn[i].Clicked(gtx) {
			s.list.Position.Offset = s.secY[i]
		}
	}
	s.sel = 1
	for i := 1; i < len(s.secY); i++ {
		if s.secY[i] > 0 && s.secY[i] <= s.list.Position.Offset { // 0: not laid out yet
			s.sel = i
		}
	}

	s.tags, s.spans = s.tags[:0], s.spans[:0]
	for i := range u.tabBtn {
		if !tabShown(tabNames[i]) {
			continue
		}
		s.tags, s.spans = append(s.tags, &u.tabBtn[i]), append(s.spans, image.Rectangle{})
	}
	size, inset, navW := gtx.Constraints.Max, gtx.Dp(8), gtx.Dp(settingsNavDp)
	func() { // the section list
		defer op.Offset(image.Pt(inset, inset)).Push(gtx.Ops).Pop()
		y := 0
		for i, name := range settingsSections {
			s.tags, s.spans = append(s.tags, &s.secBtn[i]), append(s.spans, image.Rectangle{})
			c := gtx
			c.Constraints = layout.Constraints{Min: image.Pt(navW, 0), Max: image.Pt(navW, gtx.Constraints.Max.Y)}
			t := op.Offset(image.Pt(0, y)).Push(gtx.Ops)
			y += s.secBtn[i].Layout(c, func(gtx layout.Context) layout.Dimensions {
				col := u.tok.Text2
				if i == 0 {
					col = u.overGlass(u.tok.Series[0]) // a link; its arrow marks it over the scrim
				} else if i == s.sel {
					col = u.tok.Text1
				}
				m := op.Record(gtx.Ops)
				d := layout.Inset{Left: 10, Right: 10, Top: 6, Bottom: 6}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					if colSink != nil {
						colSink(name, col)
					}
					l := material.Body2(u.mth, name)
					l.Color, l.MaxLines = col, 2 // 160 dp is narrow for "Red flags & notifications"
					return l.Layout(gtx)
				})
				label := m.Stop()
				r := image.Rect(0, 0, navW, d.Size.Y)
				if i > 0 && i == s.sel {
					paint.FillShape(gtx.Ops, u.tok.Surface3, clip.UniformRRect(r, gtx.Dp(6)).Op(gtx.Ops))
					paint.FillShape(gtx.Ops, u.tok.Series[0], clip.Rect(image.Rect(0, 0, gtx.Dp(2), r.Max.Y)).Op())
				}
				label.Add(gtx.Ops)
				if gtx.Focused(&s.secBtn[i]) {
					chart.InnerStroke(gtx.Ops, r, gtx.Dp(6), gtx.Dp(2), u.tok.Series[0])
				}
				return layout.Dimensions{Size: r.Max}
			}).Size.Y
			t.Pop()
		}
	}()

	s.view = image.Rect(inset+navW+inset, inset, size.X-inset, size.Y-inset)
	defer op.Offset(s.view.Min).Push(gtx.Ops).Pop()
	u.panelGround(gtx, image.Rectangle{Max: s.view.Size()}, gtx.Dp(8), u.tok.Surface1)
	area := clip.Rect{Max: s.view.Size()}.Push(gtx.Ops)
	for { // the body's wheel, what its rows and its list left of it (a list at its end takes none): a gesture on the list
		ev, ok := gtx.Event(pointer.Filter{Target: &s.wheel, Kinds: pointer.Scroll, ScrollY: pointer.ScrollRange{Min: math.MinInt32, Max: math.MaxInt32}})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok && e.Kind == pointer.Scroll {
			u.listScrolled = gtx.Now
		}
	}
	event.Op(gtx.Ops, &s.wheel) // under the list and its rows
	c := gtx
	c.Constraints = layout.Exact(s.view.Size())
	s.list.Axis = layout.Vertical
	at := s.list.Position
	s.list.Layout(c, 1, func(gtx layout.Context, _ int) layout.Dimensions {
		if pos := s.list.Position; pos.First != at.First || pos.Offset != at.Offset { // the list scrolls before its rows
			u.listScrolled = gtx.Now
		}
		return layout.UniformInset(12).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return u.settingsRows(gtx, s.view.Dy()-pad+s.list.Position.Offset)
		})
	})
	area.Pop()
	return layout.Dimensions{Size: size}
}

// settingsRows lays the body out top to bottom; bottom is the body's bottom edge in the rows' coordinates, which gives
// each dropdown its room.
func (u *ui) settingsRows(gtx layout.Context, bottom int) layout.Dimensions {
	s, st := &u.stg, u.settings
	w, y := min(gtx.Constraints.Max.X, gtx.Dp(720)), 0 // a label and its control stay within reading distance
	add := func(gap unit.Dp, row layout.Widget) {
		y += gtx.Dp(gap)
		defer op.Offset(image.Pt(0, y)).Push(gtx.Ops).Pop()
		c := gtx
		c.Constraints = layout.Constraints{Max: image.Pt(w, gtx.Constraints.Max.Y)}
		top, n := y, len(s.tags)
		d := row(c)
		y += d.Size.Y
		for range s.tags[n:] {
			s.spans = append(s.spans, image.Rect(0, top, d.Size.X, y))
		}
	}
	s.drawn, s.labels = s.drawn[:0], s.labels[:0]
	text := func(t string, col color.NRGBA) layout.Widget {
		s.drawn = append(s.drawn, t)
		return func(gtx layout.Context) layout.Dimensions { return u.ctlText(gtx, t, col) }
	}
	// row puts the label left and the control right; where both do not fit, the control goes under its label.
	row := func(label string, ctl layout.Widget) layout.Widget {
		return func(gtx layout.Context) layout.Dimensions {
			s.labels = append(s.labels, label)
			d, _ := pairRow(gtx, w, gtx.Dp(16), true, func(gtx layout.Context) layout.Dimensions { return u.ctlText(gtx, label, u.tok.Text1) }, ctl)
			return d
		}
	}
	dd := func(d *dropdown, labels, vals []string, cur, def string, set func(*settings, string)) layout.Widget {
		return func(gtx layout.Context) layout.Dimensions {
			d.room = bottom - y // the field sits at the top of its row
			if cur == "" {
				cur = def
			}
			sel := max(slices.Index(vals, cur), 0)
			s.tags = append(s.tags, &d.btn)
			dims, n := u.dropdown(gtx, d, labels, sel)
			if n != sel {
				st.set(func(st *settings) { set(st, vals[n]) })
			}
			return dims
		}
	}
	toggle := func(b *widget.Bool, label string, on bool, flip func(on bool)) {
		add(6, func(gtx layout.Context) layout.Dimensions {
			b.Value = on
			if b.Update(gtx) {
				flip(b.Value)
			}
			s.tags, s.labels = append(s.tags, b), append(s.labels, label)
			return u.toggle(gtx, b, label)
		})
	}
	section := func(i int, gap unit.Dp) {
		y += gtx.Dp(gap)
		s.secY[i] = y
		title := material.Subtitle1(u.mth, settingsSections[i])
		title.Color = u.tok.Text1
		add(0, title.Layout)
	}
	folder := func(label string, f *textField, btn *widget.Clickable, why *string, alerts bool, apply func(string)) {
		add(12, text(label, u.tok.Text1))
		add(4, func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.X = w
			s.tags = append(s.tags, &f.ed, btn) // Tab order: the field, then its button
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					dims, v, ok := u.textField(gtx, f, "off")
					switch v = strings.TrimSpace(v); {
					case ok && v == "": // off: nothing to check
						s.seq[b2i(alerts)]++ // an older check or pick no longer applies
						*why = ""
						apply("")
					case ok:
						u.folderJob(alerts, func() (string, error) { // os.Stat can block (a network path): not on this goroutine
							if e := folderErr(v); e != "" {
								return "", errors.New(e)
							}
							return v, nil
						})
					}
					return dims
				}),
				layout.Rigid(layout.Spacer{Width: 8}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					dims, clicked := u.button(gtx, btn, "Choose…", false)
					if clicked && u.chooseFolder != nil && !s.choosing { // the picker is modal: it blocks, so off this goroutine
						s.choosing = true
						choose := u.chooseFolder
						u.folderJob(alerts, func() (string, error) {
							dir, err := choose()
							if err != nil && !errors.Is(err, explorer.ErrUserDecline) {
								err = errors.New("folder picker: " + err.Error())
							}
							return dir, err
						})
					}
					return dims
				}))
		})
		if *why != "" {
			add(2, text(*why, u.tok.Crit))
		}
	}

	section(1, 0)
	add(6, row("Web search", dd(&s.search, searchNames[:], searchKeys[:], st.Search, "ddg",
		func(st *settings, v string) { st.Search = v })))
	if st.Search == "searxng" || st.Search == "custom" {
		label, hint := "SearXNG address (https)", "https://searx.example"
		if st.Search == "custom" {
			label, hint = "Search address, with %s where the name goes (https)", "https://example.com/search?q=%s"
		}
		add(8, text(label, u.tok.Text1))
		add(4, func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.X = w
			s.tags = append(s.tags, &s.searchURL.ed)
			dims, v, ok := u.textField(gtx, &s.searchURL, hint)
			if ok {
				v = strings.TrimSpace(v)
				st.set(func(st *settings) { st.SearchURL = v })
			}
			return dims
		})
		if _, err := searchTemplate(st.Search, st.SearchURL); err != nil {
			add(2, text(err.Error(), u.tok.Crit))
		}
	}
	add(6, text("A search sends only the program's friendly name and company.", u.tok.Text2))
	add(2, text("The first search with each address shows it and asks.", u.tok.Text2))

	section(2, 24)
	add(6, text("Columns", u.tok.Text2))
	on := procColsOn(st.Proc.Columns)
	for c := range nProcCols {
		label := procCols[c].title
		if procCols[c].localOnly {
			label += " (this computer only)"
		}
		toggle(&s.cols[c], label, on[c], func(bool) { toggleCol(st, c) })
	}
	toggle(&s.highlight, "Highlight new and exiting processes", st.Proc.Highlight == nil || *st.Proc.Highlight,
		func(on bool) { st.set(func(st *settings) { st.Proc.Highlight = &on }) })
	add(8, row("Grouping", dd(&s.group, []string{"None", "By name", "By group"}, groupKeys[:], st.Proc.Group, "none",
		func(st *settings, v string) { st.Proc.Group = v })))
	add(6, row("Program names", dd(&s.names, []string{"Friendly", "Technical", "Both"}, namesKeys[:], st.Proc.Names, "both",
		func(st *settings, v string) { st.Proc.Names = v })))
	add(2, text(namesCaption, u.tok.Text2))
	add(8, row("Expand short names", dd(&s.expand, []string{"On click", "On hover"}, []string{"click", "hover"}, st.Proc.Expand, "click",
		func(st *settings, v string) { st.Proc.Expand = v })))
	for _, l := range expandCaption {
		add(2, text(l, u.tok.Text2))
	}
	// entry is a list editor's line: label and its Remove, which runs remove while entry i is still the one drawn
	// (same), asks for the next frame and moves the focus off a vanished last button to the one before it, or to first.
	entry := func(label string, dels []widget.Clickable, i, n int, first event.Tag, same func() bool, remove func()) {
		s.drawn = append(s.drawn, label)
		add(4, row(label, func(gtx layout.Context) layout.Dimensions {
			b := &dels[i]
			s.tags = append(s.tags, b)
			dims, clicked := u.button(gtx, b, "Remove", false)
			if clicked && same() {
				remove()
				gtx.Execute(op.InvalidateCmd{}) // this frame drew the old rows
				if i == n-1 && gtx.Focused(b) {
					to := first
					if i > 0 {
						to = &dels[i-1]
					}
					gtx.Execute(key.FocusCmd{Tag: to})
				}
			}
			return dims
		}))
	}
	// addRow is a list editor's add row: two fields and Add; Enter in either field, or Add, runs commit.
	addRow := func(f *[2]textField, hints [2]string, btn *widget.Clickable, commit func(layout.Context)) {
		add(4, func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.X = w
			s.tags = append(s.tags, &f[0].ed, &f[1].ed, btn)
			field := func(j int) layout.FlexChild {
				return layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					if _, c := editCommit(gtx, &f[j].ed, &f[j].had); c && gtx.Focused(&f[j].ed) {
						commit(gtx) // Enter; leaving the field keeps the text for the button
					}
					return u.editor(gtx, &f[j].ed, hints[j])
				})
			}
			gap := layout.Rigid(layout.Spacer{Width: 8}.Layout)
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, field(0), gap, field(1), gap,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					dims, clicked := u.button(gtx, btn, "Add", false)
					if clicked {
						commit(gtx)
					}
					return dims
				}))
		})
	}

	s.shortY = y + gtx.Dp(12)
	add(12, text("Short names", u.tok.Text1))
	short := st.Proc.Short // replaced on every change, never changed in place
	s.shortDel = append(s.shortDel, make([]widget.Clickable, max(0, len(short)-len(s.shortDel)))...)
	for i, e := range short {
		entry(e.Name+" → "+e.Short, s.shortDel, i, len(short), &s.shortAdd[0].ed,
			func() bool { return i < len(st.Proc.Short) && st.Proc.Short[i] == e },
			func() {
				u.setNames(func(st *settings) { st.Proc.Short = slices.Delete(slices.Clone(st.Proc.Short), i, i+1) })
			})
	}
	addRow(&s.shortAdd, [2]string{"Program name, e.g. Example App", "Short name"}, &s.shortAddBtn, u.addShort)

	add(12, text("Name rules", u.tok.Text1))
	rules := st.Proc.rules()
	s.ruleDel = append(s.ruleDel, make([]widget.Clickable, max(0, len(rules)-len(s.ruleDel)))...)
	for i, r := range rules {
		entry(r.Pattern+" → "+cmp.Or(r.Repl, "(remove)"), s.ruleDel, i, len(rules), &s.ruleAdd[0].ed,
			func() bool { cur := st.Proc.rules(); return i < len(cur) && cur[i] == r },
			func() {
				next := slices.Delete(slices.Clone(st.Proc.rules()), i, i+1) // the last one gone: [], "no rules"
				u.setNames(func(st *settings) { st.Proc.Rules = &next })
			})
	}
	addRow(&s.ruleAdd, [2]string{`Pattern, e.g. \s+Helper$`, "Replacement (empty: remove)"}, &s.ruleAddBtn, u.addRule)
	if s.ruleErr != "" {
		add(2, text(s.ruleErr, u.tok.Crit))
	}
	add(4, text("Go regular expressions; ${1} inserts group 1, $$ a literal $.", u.tok.Text2))
	add(6, func(gtx layout.Context) layout.Dimensions {
		s.tags = append(s.tags, &s.ruleReset)
		dims, clicked := u.button(gtx, &s.ruleReset, "Restore default rules", false)
		if clicked && st.Proc.Rules != nil {
			u.setNames(func(st *settings) { st.Proc.Rules = nil })
			gtx.Execute(op.InvalidateCmd{})
		}
		return dims
	})

	section(3, 24)
	u.flagsSection(add, text, func() int { return bottom - y })

	section(4, 24)
	add(6, text("Every action asks for confirmation. Windows-critical processes can't be ended.", u.tok.Text1))
	add(8, row("Keep the action log", func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Min.X, gtx.Constraints.Max.X = gtx.Dp(120), gtx.Dp(120)
		s.tags = append(s.tags, &s.logDays.ed)
		dims, v, ok := u.numberInput(gtx, &s.logDays, "days")
		if ok {
			u.setLogDays(int(v))
		}
		return dims
	}))
	if s.logDays.err != "" { // under the row at full width: the field is too narrow for it
		add(2, text(s.logDays.err, u.tok.Crit))
	}
	add(12, text("Protected programs", u.tok.Text1))
	add(2, text("Their action confirmations also show their connections and traffic now.", u.tok.Text2))
	prot := slices.Clone(st.Protected) // a Remove changes the setting while its rows are laid out
	if n := len(prot) - len(s.protDel); n > 0 {
		s.protDel = append(s.protDel, make([]widget.Clickable, n)...)
	}
	lst := s.procs.Load()
	if lst != nil && lst.visit != s.visit {
		lst = nil
	}
	var states []protState
	if lst != nil && lst.err == nil {
		states = protStates(prot, lst.rows, lst.svc)
	}
	for i, p := range prot {
		state, col := "checking…", u.tok.Text2
		switch {
		case states != nil && states[i].warn:
			state, col = "▲ "+states[i].text, u.tok.Warn // the flag line's Warning: shape and colour, not grey alone
		case states != nil:
			state = states[i].text + " at " + lst.at.Format(u.clock(false))
		case lst != nil: // the request failed
			state = "could not read this computer's processes"
		case !s.procsAsked: // none was made: this computer's stream is not live
			state = "This computer's daybook is not connected"
		}

		add(4, row(p, func(gtx layout.Context) layout.Dimensions {
			s.tags = append(s.tags, &s.protDel[i])
			dims, clicked := u.button(gtx, &s.protDel[i], "Remove", false)
			if clicked && i < len(st.Protected) && st.Protected[i] == p {
				st.set(func(st *settings) { st.Protected = slices.Delete(st.Protected, i, i+1) })
				gtx.Execute(op.InvalidateCmd{}) // this frame drew the old rows
				// The last entry's button is gone: focus the Remove before it, or the add field.
				if i == len(st.Protected) && gtx.Focused(&s.protDel[i]) {
					var to event.Tag = &s.protAdd.ed
					if i > 0 {
						to = &s.protDel[i-1]
					}
					gtx.Execute(key.FocusCmd{Tag: to})
				}
			}
			return dims
		}))
		add(2, text(state, col))
	}
	add(4, func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Min.X = w
		s.tags = append(s.tags, &s.protAdd.ed, &s.protAddBtn)
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				if _, commit := editCommit(gtx, &s.protAdd.ed, &s.protAdd.had); commit && gtx.Focused(&s.protAdd.ed) {
					u.addProtected(gtx) // Enter; leaving the field keeps the text for the button
				}
				return u.editor(gtx, &s.protAdd.ed, "Program name, e.g. Example App or example.exe")
			}),
			layout.Rigid(layout.Spacer{Width: 8}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				dims, clicked := u.button(gtx, &s.protAddBtn, "Add", false)
				if clicked {
					u.addProtected(gtx)
				}
				return dims
			}))
	})

	section(5, 24)
	u.privacySection(add, text)
	section(6, 24)
	u.collectorsSection(add, text)

	section(7, 24)
	add(6, text("Empty means off. Every optional view is off for a new user.", u.tok.Text2))
	folder("Media pipeline folder", &s.pipeDir, &s.pipeBtn, &s.pipeErr, false, u.setPipelineDir)
	folder("Alerts folder (this computer's red flags)", &s.alertsDir, &s.alertsBtn, &s.alertsErr, true, u.setAlertsDir)

	// Room after the last section, so the section list can bring it to the top.
	y = max(y, s.secY[len(s.secY)-1]+s.view.Dy()-2*gtx.Dp(12))
	return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, y)}
}
