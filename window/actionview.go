// This computer's action line in the details row: End, End tree, the CPU, disk and memory priority, and
// each service's Stop and Restart. Each opens a confirmation: the target, the consequence, any live activity, and
// whether it needs administrator. Every one confirms in the action dialog over the window (enddialog.go), never in the
// line itself; the priorities are dropdowns whose pick opens it. The checks and the actions run off the UI
// goroutine; every action that runs is logged (actionlog.go). The elevated path is the elevate field.
package main

import (
	"errors"
	"fmt"
	"image/color"
	"maps"
	"slices"
	"strings"
	"time"

	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// actPrep is what the action line needs before a click, read off the UI goroutine for one process and one list.
type actPrep struct {
	end, prot, tree string             // endReason; protReason ("verify", a refusal or ""); the tree's refusal
	members         []procNode         // the tree, deepest first
	memberUsers     []string           // each member's user in the list ("": not listed)
	prio            map[actKind]string // the current CPU, disk and memory priority ("unknown": unreadable)
	svc             map[string]string  // per service, its refusal ("": allowed)
}

// actConfirm is a confirmation, the inline panel's or the End dialog's: what Confirm will run, and the text shown.
type actConfirm struct {
	req      actRequest
	title    string   // "End process", "CPU priority", "Stop service X"
	action   string   // the log's name: "End", "CPU priority", "Stop service X"
	lines    []string // target, consequence, notes, live activity
	extra    string   // why a direct try was refused
	elevated bool
	armed    bool           // its dialog's action button may run it
	res      chan actResult // the run in flight
	force    *actConfirm    // a service's dialog: End of its host process, run by Force end now; nil when End is refused
	ask      *actConfirm    // End's dialog: the ask to close, run by Ask it to close; nil when not offered
	asked    bool           // End after an ask that left the process running: Force end now only
}

// actView is the action line's state, the UI goroutine's.
type actView struct {
	ops     procOps                    // nil: no actions (-demo, -shot)
	elevate func(actRequest) actResult // the elevated helper (runElevated); nil: none (tests)
	user    string                     // the window's token user, DOMAIN\name; "": every action elevates

	prepFor procID
	prepAt  time.Time // the list the checks were made for
	prep    *actPrep
	prepRes chan *actPrep
	prioDD  [3]dropdown // the priority dropdowns, in prioKinds order
	want    actWant     // a row menu's pick, once its row was in view (procmenu.go)
	conf    *actConfirm
	dlg     modal       // the action dialog (enddialog.go)
	dlgFor  *actConfirm // the confirmation the dialog shows; its buttons act on no other
	dlgRow  bool        // actionLine drew the dialog's row this frame (endTake reads and clears it)
	note    string      // the last action's result
	wait    *askWait    // an ask's wait for its process to exit

	showLog bool
	logRows []string
	logList widget.List
	shown   []string // this frame's text (tests)
	btns    map[string]*widget.Clickable
}

// prioLabel is the action line's short name for a priority kind, as the row menu names it.
var prioLabel = map[actKind]string{"cpu": "CPU", "io": "I/O", "mem": "Memory"}

const (
	uacText    = "Needs administrator: one UAC prompt"
	directText = "Runs as you; no administrator prompt."
)

var prioKinds = []struct {
	k     actKind
	label string
	vals  []int // the offered Values, lowest first
}{
	{"cpu", "CPU priority", []int{0, 1, 2, 3, 4}}, {"io", "Disk priority", []int{0, 1, 2}}, {"mem", "Memory priority", []int{1, 2, 3, 4, 5}},
}

// prioEffect is, per kind and offered Value, what the new priority may do, in plain words.
var prioEffect = map[actKind]map[int]string{
	"cpu": {
		0: "It gets CPU time only when no other program wants it, so while the computer is busy it may run much slower or seem to stop.",
		1: "Other programs get the CPU first when they need it, so it may run slower while the computer is busy.",
		2: "It shares the CPU with other programs as usual.",
		3: "It gets the CPU before ordinary programs, so they may run a little slower while it is busy.",
		4: "It gets the CPU before almost everything, so while it is busy it can take CPU from the window, audio and input, and the computer may stutter.",
	},
	"io": {
		0: "It uses the disk only when other programs don't need it, so its reads and writes may run much slower.",
		1: "Other programs' disk work goes first, so its reads and writes may run slower while the disk is busy.",
		2: "It shares the disk with other programs as usual.",
	},
	"mem": {
		1: "When memory runs short, Windows moves its memory out first, so it may pause while it reads it back.",
		2: "When memory runs short, Windows moves its memory out early, so it may pause when it uses it again.",
		3: "When memory runs short, Windows moves its memory out somewhat before ordinary programs'.",
		4: "When memory runs short, Windows moves its memory out a little before ordinary programs'.",
		5: "Windows treats its memory like any other program's.",
	},
}

// desktopText warns before a priority change on a process Windows or the desktop needs (localReason names it).
const desktopText = "Windows needs this process; changing its priority may make the whole desktop slow or unresponsive."

// prioValue is Value v of kind k as the UI shows it.
func prioValue(k actKind, v int) string {
	if k == "cpu" {
		return cpuClasses[v].Name
	}
	return prioName(k, uint32(v))
}

func (a *actView) btn(k string) *widget.Clickable {
	if a.btns == nil {
		a.btns = map[string]*widget.Clickable{}
	}
	if a.btns[k] == nil {
		a.btns[k] = new(widget.Clickable)
	}
	return a.btns[k]
}

// actWant is a row menu's action pick: actionLine opens its confirmation as it would a click, only on the row of id.
type actWant struct {
	id    procID
	k     actKind // "" none
	v     int     // a priority Value
	asked bool    // End after an ask (actConfirm.asked)
}

// askWait is the wait after an ask for id's process to exit; res gets how it ended.
type askWait struct {
	id          procID
	label, text string // the target as procLabel; the toast shown while waiting
	res         chan waitRes
}

func (a *actView) running() bool { return a.conf != nil && a.conf.res != nil }

// how is whether c runs directly or with one UAC prompt.
func (c *actConfirm) how() string {
	if c.elevated {
		return uacText
	}
	return directText
}

// text is c's lines, how it runs, and why a direct try was refused.
func (c *actConfirm) text() []string {
	ls := append(slices.Clone(c.lines), c.how())
	if c.extra != "" {
		ls = append(ls, c.extra)
	}
	return ls
}

// refusal is why kind k is not offered for this process ("" when it is): End's and the tree's own reasons ("verify"
// still offers them, with UAC), and Windows' protection for the priorities.
func (p *actPrep) refusal(k actKind) string {
	why := ""
	switch k {
	case "end":
		why = p.end
	case "tree":
		why = p.tree
	case "cpu", "io", "mem":
		if p.prot == pplText {
			why = pplText
		}
	}
	if why == "verify" {
		return ""
	}
	return why
}

// reset drops the checks, an open priority list, an idle dialog and a pending pick, not a run in flight nor the last
// result. A list opened on one process never picks for another.
func (a *actView) reset() {
	a.prep, a.prepRes, a.prepAt, a.want = nil, nil, time.Time{}, actWant{}
	for i := range a.prioDD {
		a.prioDD[i].open = false
	}
	if !a.running() {
		a.conf, a.dlg.open = nil, false
	}
	a.wait = nil // its process is no longer the one shown: no second dialog
}

// rowTarget is the action target for row, the unmerged procs row: Tech is its comm, never a merged label.
func rowTarget(row procRow, friendly string) actTarget {
	return actTarget{PID: row.PID, Start: row.Start, Friendly: friendly, Tech: row.Comm, Path: row.Exe, User: row.User, Services: row.Services}
}

// targetText is the target as the panel and the log name it.
func targetText(t actTarget, tf string) string {
	s := fmt.Sprintf("%s (%s) PID %d", t.Friendly, t.Tech, t.PID)
	if st := startText(t.Start, true, tf); st != "" {
		s += " started " + st
	}
	if t.Path != "" {
		s += " " + t.Path
	}
	return s
}

// prepare runs the checks for t: End, the tree with each member's own services and users, the priorities, and
// each service.
func prepare(o procOps, t actTarget, rows []procRow) *actPrep {
	p := &actPrep{end: endReason(o, t), prot: protReason(o, t.PID), prio: map[actKind]string{}, svc: map[string]string{}}
	p.members, p.tree = treeMembers(o, t)
	for _, m := range p.members {
		user, listed := "", false
		for _, r := range rows {
			if r.PID != m.PID || r.Start != m.Start {
				continue
			}
			user, listed = r.User, true
			for _, s := range r.Services {
				if why := svcReason(o, s); why != "" && (p.tree == "" || p.tree == "verify") {
					p.tree = procLabel(m.Name, m.PID) + " is in this tree. " + why
				}
			}
		}
		if !listed && (p.tree == "" || p.tree == "verify") { // its services are unknown: fail closed
			p.tree = procLabel(m.Name, m.PID) + " is not in the process list yet, so its services can't be checked; try again in a few seconds."
		}
		p.memberUsers = append(p.memberUsers, user)
	}
	gets := map[actKind]func(int, uint64) (uint32, error){"cpu": o.getCPU, "io": o.getIO, "mem": o.getMem}
	for k, get := range gets {
		p.prio[k] = "unknown"
		if x, err := get(t.PID, t.Start); err == nil {
			p.prio[k] = prioName(k, x)
		}
	}
	for _, s := range t.Services {
		if p.svc[s] = svcNameText(s); serviceRe.MatchString(s) {
			p.svc[s] = svcReason(o, s)
		}
	}
	return p
}

// elevatedFor decides direct or elevated, once per confirmation (a tree once for all its members): direct only for a
// process of the window's own user whose protection can be read, and never for a service.
func elevatedFor(k actKind, t actTarget, self string, p *actPrep) bool {
	if k == "svcstop" || k == "svcrestart" || p.prot == "verify" || self == "" || !strings.EqualFold(t.User, self) {
		return true
	}
	if k == "tree" {
		return p.tree == "verify" || slices.ContainsFunc(p.memberUsers, func(u string) bool { return !strings.EqualFold(u, self) })
	}
	return false
}

// liveIn is what live activity reads: constable's totals now, the list, and the Protected programs setting.
type liveIn struct {
	net       map[string]float64
	rows      []procRow
	connsErr  string
	protected []string
}

func mbit(bps float64) string { return fmt.Sprintf("%.2f Mbit/s", bps*8/1e6) }

// protMatches reports whether entry, one of the Protected programs, names a process: its friendly name (also without the
// " +N" of its other services), its technical name (any case, ".exe" or not, without the " ×N" of a merged row) or a
// service it hosts. A merged row's friendly name keeps its " ×N": when its members differ there it is a label
// ("unattributed ×50"), no program's name.
func protMatches(entry, friendly, tech string, services []string) bool {
	entry, tech = strings.TrimSpace(entry), cutCount(tech, " ×")
	return entry != "" && (strings.EqualFold(entry, friendly) || strings.EqualFold(entry, cutCount(friendly, " +")) ||
		tech != "" && normProg(entry) == normProg(tech) || foldIn(services, entry))
}

// cutCount drops a trailing sep and digits: the " +N" friendlyName adds for a row's other services, or the " ×N"
// groupRows adds for a merged row's members.
func cutCount(s, sep string) string {
	if i := strings.LastIndex(s, sep); i >= 0 && s[i+len(sep):] != "" && strings.Trim(s[i+len(sep):], "0123456789") == "" {
		return s[:i]
	}
	return s
}

// liveLines is t's live activity when it is one of the Protected programs (protMatches): constable's traffic and the open
// connections of its program now; nil for any other process.
func liveLines(t actTarget, in liveIn) []string {
	prog := normProg(t.Tech)
	if !slices.ContainsFunc(in.protected, func(p string) bool { return protMatches(p, t.Friendly, t.Tech, t.Services) }) {
		return nil
	}
	name := t.Friendly
	if name == "" {
		name = t.Tech
	}
	var traffic []string
	for _, n := range slices.Sorted(maps.Keys(in.net)) {
		if focusMatch(n, prog, kindNet, focusProc) {
			traffic = append(traffic, n+" "+mbit(in.net[n]))
		}
	}
	if len(traffic) == 0 {
		traffic = []string{"none measured"}
	}
	conns := 0
	for _, r := range in.rows {
		if normProg(r.Comm) == prog {
			conns += r.Conns
		}
	}
	cl := fmt.Sprintf("Connections: %d", conns)
	if in.connsErr != "" {
		cl = "Connections: unknown (" + in.connsErr + ")"
	}
	return []string{"Live activity: " + name, "Traffic now: " + strings.Join(traffic, ", "), cl}
}

// collectorNote is what restarts a collector the window reads, for End and End tree. It goes by the installed path: any
// program can carry the same file name.
func collectorNote(path string) string {
	switch {
	case strings.EqualFold(path, ProgramDir+`\`+HostCollectorExe):
		return "The scheduled task starts it again within about a minute."
	case strings.EqualFold(path, ProgramDir+`\`+NetCollectorExe):
		return `Nothing restarts it until the next boot. To start it again, in an elevated PowerShell 7: Start-ScheduledTask -TaskPath '` + TaskFolder + `' -TaskName '` + ConstableTask + `'`
	}
	return ""
}

// newConfirm builds the panel for kind k on t (v: a priority Value; svc: a service action's service).
func (u *ui) newConfirm(k actKind, t actTarget, v int, svc string, p *actPrep) *actConfirm {
	s, pv := u.sv, &u.sv.proc
	t.Service = svc
	c := &actConfirm{req: actRequest{Kind: k, Target: t, Value: v}, armed: true, elevated: elevatedFor(k, t, pv.act.user, p)}
	title := map[actKind]string{"end": "End process", "close": "Ask to close", "tree": "End process tree", "svcstop": "Stop service " + svc, "svcrestart": "Restart service " + svc}[k]
	c.action = map[actKind]string{"end": "End", "tree": "End tree"}[k]
	if c.action == "" {
		c.action = title
	}
	for _, pk := range prioKinds {
		if pk.k == k {
			title, c.action = pk.label, pk.label
		}
	}
	c.title = title
	c.lines = []string{"This computer action: " + title, "Target: " + targetText(t, u.clock(true))}
	if t.User != "" {
		c.lines = append(c.lines, "User: "+t.User)
	}
	switch k {
	case "end":
		c.lines = append(c.lines, "Ends the process at once; anything it has not saved is lost.")
	case "close":
		c.lines = append(c.lines, "A"+strings.TrimPrefix(askText, "a"))
	case "tree":
		c.req.Members = p.members
		if len(p.members) == 0 {
			c.lines = append(c.lines, "It has started no processes that are still running.")
		} else {
			var ns []string
			for _, m := range p.members {
				ns = append(ns, procLabel(m.Name, m.PID))
			}
			c.lines = append(c.lines, fmt.Sprintf("Also ends the %d processes it started: %s", len(ns), strings.Join(ns, ", ")))
		}
		c.lines = append(c.lines, "Ends them at once, the deepest first; anything they have not saved is lost.")
	case "cpu", "io", "mem":
		c.lines = append(c.lines, title+": "+p.prio[k]+" → "+prioValue(k, v), prioEffect[k][v], "This lasts until the program exits.")
		if localReason(pv.act.ops, t.PID, t.Tech) != "" && t.PID != pv.act.ops.selfPID() {
			c.lines = append(c.lines, desktopText)
		}
	case "svcstop":
		c.lines = append(c.lines, "Stops the service "+svc+"; it stays stopped until something starts it again.")
	case "svcrestart":
		c.lines = append(c.lines, "Stops the service "+svc+" and starts it again; whatever uses it loses it for a moment.")
	}
	if n := collectorNote(t.Path); n != "" && (k == "end" || k == "tree") {
		c.lines = append(c.lines, n)
	}
	pv.mu.Lock()
	connsErr := pv.reply.ConnsErr
	pv.mu.Unlock()
	c.lines = append(c.lines, liveLines(t, liveIn{net: netNow(s.data), rows: pv.cur, connsErr: connsErr, protected: u.settings.Protected})...)
	return c
}

// run starts c's request off the UI goroutine: directly or through elevate, then logged.
func (a *actView) run(c *actConfirm) {
	ch := make(chan actResult, 1)
	c.armed, c.res = false, ch
	req, elev, o, el, action := c.req, c.elevated, a.ops, a.elevate, c.action
	go func() {
		var r actResult
		switch {
		case !elev:
			r = act(o, req)
		case el == nil:
			r = refuse("Administrator actions are not available in this mode.")
		default:
			r = el(req)
		}
		res := r.Text
		if r.OK && (req.Kind == "cpu" || req.Kind == "io" || req.Kind == "mem") {
			res = r.Before + " → " + r.After
		}
		if elev {
			action += " (as administrator)"
		}
		switch err := appendLog(logEntry{T: time.Now().Unix(), Action: action, Target: targetText(req.Target, "15:04:05"), Result: res}); {
		case errors.Is(err, errLogTrim):
			r.logNote = " (logged; " + err.Error() + ")"
		case err != nil:
			r.logNote = " (not logged: " + err.Error() + ")"
		}
		ch <- r
	}()
}

// psQuote is s as a PowerShell single-quoted string.
func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// take applies a finished run. A direct try that Windows refused stays open, offering the elevated path for the same
// request: keyed on the typed result, never on its text or the log note.
func (a *actView) take(tf string) {
	c := a.conf
	if c == nil || c.res == nil {
		return
	}
	var r actResult
	select {
	case r = <-c.res:
	default:
		return
	}
	c.res = nil
	// A tree that ended any process is not retried: its members changed, so the retry would be refused.
	if !c.elevated && !r.OK && (r.Text == "verify" || r.Denied && r.Ended == 0) {
		c.elevated, c.armed, c.extra = true, true, "Windows refused it without administrator: "+r.Text+r.logNote
		if r.Text == "verify" {
			c.extra = "Windows did not let Usual Suspects check this process without administrator." + r.logNote
		}
		return
	}
	a.conf, a.note, a.prep = nil, r.Text+r.logNote, nil // the process changed: check it again
	if r.OK && c.req.Kind == "close" {
		a.startWait(c.req.Target, r.Text)
	}
	if a.showLog {
		a.loadLog(tf)
	}
}

// actTake applies a's finished run (take): its dialog, up with "running…", closes, and the result shows as a toast (an
// ask's wait shows its own). A direct try Windows refused closes it too, and actionLine opens it again, re-armed.
func (u *ui) actTake(a *actView) {
	c := a.conf
	if c == nil || c.res == nil {
		return
	}
	a.take(u.clock(true))
	if c.res != nil { // still running
		return
	}
	if a.dlgFor == c {
		a.dlg.open = false
	}
	if a.conf == nil && a.wait == nil && a.note != "" {
		u.toast(a.note)
	}
}

func (a *actView) loadLog(tf string) {
	es, err := readLog(50)
	a.logRows = a.logRows[:0]
	if err != nil {
		a.logRows = append(a.logRows, "Action log: "+err.Error())
	}
	for _, e := range es {
		a.logRows = append(a.logRows, time.Unix(e.T, 0).Format("Mon 2 Jan "+tf)+"  "+e.Action+" · "+e.Target+" · "+e.Result)
	}
	if len(es) == 0 && err == nil {
		a.logRows = append(a.logRows, "Action log: no actions yet ("+logPath()+")")
	}
}

// actionLine draws the actions for row (the process in the newest list; zero when it has exited). Every confirmation
// opens the action dialog over the window; the line never shows one.
func (u *ui) actionLine(gtx layout.Context, row procRow) layout.Dimensions {
	p := &u.sv.proc
	a := &p.act
	u.actTake(a)
	u.waitLine(gtx, a)
	var lines [][]layout.FlexChild
	txt := func(l *[]layout.FlexChild, s string, col color.NRGBA) {
		a.shown, *l = append(a.shown, s), append(*l, u.hdrTxt(s, col))
	}
	note := func(s string) layout.Dimensions {
		var l []layout.FlexChild
		txt(&l, s, u.tok.Text2)
		return u.actLines(gtx, append(lines, l))
	}
	if c := a.conf; a.running() { // its dialog shows "running…"; the line says so, whatever is selected
		a.want = actWant{} // a pick made while a run is in flight opens nothing
		return note("Actions: " + c.title + " running…")
	}
	switch {
	case row.PID == 0 && p.ranged: // a range row: its process left, or its PID was reused
		if a.want.k != "" {
			u.toast("process changed")
		}
		u.dlgGone(a)
		a.reset()
		return note("Actions: none, " + liveWhy(p.cur, p.sel) + ".")
	case row.PID == 0:
		if a.want.k != "" {
			u.toast("process changed")
		}
		u.dlgGone(a)
		a.reset()
		return note("Actions: none, the process is no longer in the list.")
	case a.ops == nil:
		return note("Actions: none in this mode (-demo or -shot).")
	}
	id := procID{row.PID, row.Start}
	if a.prepFor != id {
		u.dlgGone(a)
		a.reset()
		a.prepFor = id
	}
	t := rowTarget(row, friendlyName(row, p.svcNow))
	if a.want.k != "" && a.want.id == id {
		a.conf = nil // a row menu's pick replaces an open panel (not a run: that returned above)
	}
	if a.conf == nil {
		if a.prepRes != nil {
			select {
			case pr := <-a.prepRes:
				a.prep, a.prepRes = pr, nil
			default:
			}
		}
		if a.prepRes == nil && (a.prep == nil || a.prepAt != p.listAt) { // again with each new list
			ch, o, rows, wake := make(chan *actPrep, 1), a.ops, p.cur, u.invalidate
			a.prepRes, a.prepAt = ch, p.listAt
			go func() {
				ch <- prepare(o, t, rows)
				if wake != nil { // the line, an open row menu or a pending pick shows the checks at once
					wake()
				}
			}()
		}
	}
	pr := a.prep
	// A row menu's pick: today's confirmation, on this process only, from checks made on the newest list.
	if w := a.want; w.k != "" && pr != nil && a.prepRes == nil && a.prepAt == p.listAt {
		a.want = actWant{}
		switch why := pr.refusal(w.k); {
		case w.id != id:
		case u.mdl != nil && u.mdl.open && u.mdl != &a.dlg: // never replace another open dialog
			u.toast(procLabel(t.Friendly, t.PID) + ": another dialog was open; nothing done")
		case why != "":
			u.toast(why)
		default:
			a.conf = u.newConfirm(w.k, t, w.v, "", pr)
			if w.asked {
				a.conf.asked = true
				a.conf.lines = append(a.conf.lines, "It is still running after it was asked to close.")
			}
		}
	}
	if a.conf == nil && pr != nil { // the clicks of the line drawn last frame
		click := func(k string) bool { return a.btn(k).Clicked(gtx) }
		switch {
		case (pr.end == "" || pr.end == "verify") && click("end"):
			a.conf = u.newConfirm("end", t, 0, "", pr)
		case (pr.tree == "" || pr.tree == "verify") && click("tree"):
			a.conf = u.newConfirm("tree", t, 0, "", pr)
		}
		for _, s := range t.Services {
			for _, k := range []actKind{"svcstop", "svcrestart"} {
				if pr.svc[s] == "" && click(string(k)+"/"+s) {
					a.conf = u.newConfirm(k, t, 0, s, pr)
				}
			}
		}
	}
	if c := a.conf; c != nil { // the dialog over the window names the target; the line waits
		a.dlgRow = true
		if !a.dlg.open && !a.dlg.done || a.dlgFor != c { // an answer waiting for endTake is not a closed dialog
			u.openEndDialog(u.cur, c)
		}
		return layout.Dimensions{}
	}
	button := func(l *[]layout.FlexChild, k, s string) {
		a.shown, *l = append(a.shown, "["+s+"]"), append(*l, u.hdrBtn(a.btn(k), s, false))
	}
	var l1 []layout.FlexChild
	txt(&l1, "Actions: ", u.tok.Text1)
	switch {
	case pr == nil:
		txt(&l1, "checking…", u.tok.Text2)
	default:
		ends := []struct{ k, label, why string }{{"end", "End", pr.end}, {"tree", "End tree", pr.tree}}
		if pr.end == pr.tree && pr.end != "" && pr.end != "verify" { // one refusal for both
			ends = ends[:1]
			ends[0].label = "End/End tree"
		}
		for _, e := range ends {
			if e.why == "" || e.why == "verify" {
				button(&l1, e.k, e.label)
			} else {
				txt(&l1, "◆ "+e.label+": "+e.why+"  ", u.tok.Crit)
			}
		}
		if pr.prot == pplText {
			txt(&l1, "   ◆ Priority: Windows protects this process.", u.tok.Crit)
		} else {
			txt(&l1, "   Priority  ", u.tok.Text1)
			for i, pk := range prioKinds {
				u.prioDropdown(&l1, &a.prioDD[i], pk.k, pk.vals, t, pr)
			}
		}
		if pr.prot == "verify" || pr.end == "verify" || pr.tree == "verify" {
			txt(&l1, "   ▲ "+uacText, u.tok.Warn)
		}
	}
	lines = append(lines, l1)
	if pr != nil {
		for _, s := range t.Services {
			var l []layout.FlexChild
			txt(&l, "Service "+s+": ", u.tok.Text1)
			if why := pr.svc[s]; why != "" {
				txt(&l, "◆ "+why, u.tok.Crit)
			} else {
				button(&l, "svcstop/"+s, "Stop service")
				button(&l, "svcrestart/"+s, "Restart service")
			}
			lines = append(lines, l)
		}
	}
	if a.note != "" {
		var l []layout.FlexChild
		txt(&l, "Last action: "+a.note, u.tok.Text1)
		lines = append(lines, l)
	}
	return u.actLines(gtx, lines)
}

// prioDropdown adds kind k's priority to l: its short name, then a dropdown of the offered values showing the current
// one ("unknown" too, as its first item). A pick of another value opens its confirmation in the dialog at once, on t
// with the checks pr; picking the current value does nothing.
func (u *ui) prioDropdown(l *[]layout.FlexChild, d *dropdown, k actKind, vals []int, t actTarget, pr *actPrep) {
	a := &u.sv.proc.act
	items := make([]string, 0, len(vals)+1)
	for _, v := range vals {
		items = append(items, prioValue(k, v))
	}
	sel := slices.Index(items, pr.prio[k])
	off := 0
	if sel < 0 {
		items, sel, off = append([]string{pr.prio[k]}, items...), 0, 1
	}
	a.shown = append(a.shown, prioLabel[k]+": "+ddLabel(items[sel]))
	*l = append(*l, u.hdrTxt(prioLabel[k]+" ", u.tok.Text2), layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		d.room = 1 // the details row sits at the window's foot: the list opens upward
		dims, n := u.dropdown(gtx, d, items, sel)
		if n != sel && a.conf == nil && !a.running() {
			c := u.newConfirm(k, t, vals[n-off], "", pr)
			a.conf, a.dlgRow = c, true // drawn: its row is this one
			u.openEndDialog(u.cur, c)
		}
		return dims
	}), layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout))
}

// actLines lays out rows of flex children, one under the other.
func (u *ui) actLines(gtx layout.Context, lines [][]layout.FlexChild) layout.Dimensions {
	var ch []layout.FlexChild
	for _, l := range lines {
		ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, l...)
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, ch...)
}

// logPanel is the action log's newest 50 entries, in place of the table.
func (u *ui) logPanel(gtx layout.Context) layout.Dimensions {
	a := &u.sv.proc.act
	a.shown = append(a.shown, a.logRows...)
	a.logList.Axis = layout.Vertical
	return material.List(u.th, &a.logList).Layout(gtx, len(a.logRows), func(gtx layout.Context, i int) layout.Dimensions {
		return wrapLabel(u.th, gtx, a.logRows[i], u.tok.Text1, 11, 1)
	})
}
