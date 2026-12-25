// Processes view, both tabs: [Now] is the collector's full list (the procs request, polled while the view is open);
// [This range] is each process's mean over the selection, the pin's point, the zoom or the whole range, from the frames.
package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

type procID struct {
	PID   int
	Start uint64
}

type rowMark int

const (
	markNone rowMark = iota
	markNew
	markExit
)

// procMark is a row's mark and when it was set; both kinds last markHold.
type procMark struct {
	Mark rowMark
	At   time.Time
}

const markHold = 5 * time.Second

type procCol int

const (
	colFriendly procCol = iota
	colTech
	colGroup
	colPID
	colStart
	colUser
	colCPU
	colMem
	colIO
	colWrite
	colGPU
	colNet
	colConns
	nProcCols
)

// procCols: the stable settings key, the header, the default width in dp, and whether only this computer has the column.
var procCols = [nProcCols]struct {
	key, title string
	width      int
	localOnly  bool
}{
	{"friendly", "Name", 200, false},
	{"technical", "Process", 150, false},
	{"group", "Group", 130, false},
	{"pid", "PID", 60, false},
	{"start", "Started", 130, false},
	{"user", "User", 110, false},
	{"cpu", "CPU %", 60, false},
	{"mem", "Memory MB", 80, false},
	{"io", "I/O MB/s", 70, true},
	{"write", "Write MB/s", 75, true},
	{"gpu", "GPU %", 55, true},
	{"net", "Net (by name)", 100, true},
	{"conns", "Conns", 55, true},
}

// defaultCols are this computer's; those the remote offers are the remote's defaults.
var defaultCols = []procCol{colFriendly, colTech, colGroup, colPID, colUser, colCPU, colMem, colIO, colGPU}

func colByKey(k string) procCol {
	for c := range nProcCols {
		if procCols[c].key == k {
			return c
		}
	}
	return -1
}

type procGroup int

const (
	groupNone procGroup = iota
	groupName
	groupGroup
)

var groupKeys = [...]string{"none", "name", "group"}
var namesKeys = [...]string{"friendly", "technical", "both"}

type procRowView struct {
	ID                            procID
	Count                         int // >1 when merged; 0: merged by name from Top, no process count
	Friendly, Tech, Group, User   string
	Company                       string // the file version info's company, "" when none or ranged
	Start, Path                   string
	CPU, Mem, IO, Write, GPU, Net float64 // NaN: not available here
	Conns                         int     // -1: unknown
	Mark                          rowMark
}

// procSettings is settings.Proc.
type procSettings struct {
	Columns   []string       `json:"columns,omitzero"` // column keys; nil: the defaults
	Widths    map[string]int `json:"widths,omitzero"`
	Group     string         `json:"group,omitzero"` // groupKeys; "": none
	Names     string         `json:"names,omitzero"` // namesKeys; "": both
	Sort      string         `json:"sort,omitzero"`  // a column key; "": auto
	Asc       bool           `json:"asc,omitzero"`
	Highlight *bool          `json:"highlight,omitzero"`   // nil: on
	Rules     *[]nameRule    `json:"name_rules,omitzero"`  // short-name rules; nil: defaultRules, non-nil empty: none
	Short     []shortEntry   `json:"short_names,omitzero"` // own short names, tried before the rules
	Expand    string         `json:"name_expand,omitzero"` // how a legend entry shows its full name: "" or "click", or "hover"
}

// procView is one tab's process table. The poll fields are under mu; everything else is the UI goroutine's.
type procView struct {
	mu     sync.Mutex
	reply  procsReply
	have   bool
	at     time.Time // when reply arrived
	err    error     // the last poll's, nil after a good one
	ver    int       // bumped by every poll
	every  time.Duration
	svc    map[string]string // service display names (local), loaded by the poll; nil until then or on the server
	svcErr error
	// the chart views' one-shot list (chartNames): never reply, have, at, ver or cur, the [Now] list and the action gate
	nameRows []procRow
	nameErr  error
	nameHave bool

	cancel  context.CancelFunc
	done    chan struct{}
	started time.Time // the poll's start: errNoSession is no failure in its first 3 s
	loadSvc bool      // the next poll loads the service names first

	svcNow  map[string]string // svc as this frame read it
	seenVer int
	listAt  time.Time
	cur     []procRow // the last list
	out     []procRow // cur plus the exiting rows held
	marks   map[procID]procMark
	// names is the friendly name per group/comm from every full list, so a span's exited processes keep theirs.
	// shortcut: it only grows (a few thousand names); clear it with the tab if a month-long session shows it in the heap.
	names map[string]string

	drawn      map[string]nameKind // this frame's chart layers whose names the resolver reads; chartNames clears it
	namesTried map[string]bool     // keys a chart fetch asked for: a key no list teaches is asked once
	namesAsk   []string            // the fetch in flight's keys, forgotten again when it fails
	namesBusy  bool
	namesNext  time.Time // the earliest next chart fetch start

	ranged  bool     // [This range]
	spanKey [4]int64 // selA, selB, pinT, zoom start: a change to a span switches to [This range], to none back to [Now]
	rKey    [5]int64
	rAt     time.Time
	rVer    int64
	rRows   []procRow
	rMerged bool
	rWhy    string
	rFrom   int64
	rTo     int64

	listVer  int
	cellsKey string
	rows     [][]cell
	views    []procRowView // the rows shown: the details row reads the selected process here
	markOf   map[procID]rowMark
	sel      procID
	selName  procName // the selected row merged by name, which has no identity: read only while sel is zero
	det      detail
	act      actView // this computer's actions on the selected process
	pm       procMenu
	cols     []procCol
	tbl      *table
	headTag  int // the table header row's tag (table.head): it outlives a table rebuilt by a column toggle
	sortIdx  int
	sortAsc  bool
	sortTxt  string
	status   string
	showCols bool
	filter   widget.Editor // the filter box; not saved, empty each run
	nShown   int           // processes the filter keeps, and of how many (filterNote)
	nAll     int
	nMore    int // [This range]: running processes the filter matches that no row shown is (rangeMore)
	moreBtn  widget.Clickable

	srcBtn   [2]widget.Clickable
	namesBtn [3]widget.Clickable
	groupBtn [3]widget.Clickable
	colsBtn  widget.Clickable
	autoBtn  widget.Clickable
	colBtn   [nProcCols]widget.Clickable
}

// diffRows is cur plus the rows of prev gone from it, held markHold as exiting; a row absent from prev is new. Rows are
// keyed by pid and start, so a reused pid is a new process. prev nil is the first list: nothing is marked. marks carries
// each mark and its time from one call to the next.
func diffRows(prev, cur []procRow, now time.Time, marks map[procID]procMark) []procRow {
	if prev == nil {
		clear(marks)
		return cur
	}
	in := make(map[procID]bool, len(cur))
	for _, r := range cur {
		in[procID{r.PID, r.Start}] = true
	}
	was := make(map[procID]bool, len(prev))
	out := slices.Clip(cur) // appending must not write into cur's array
	for _, r := range prev {
		id := procID{r.PID, r.Start}
		was[id] = true
		if in[id] {
			continue
		}
		switch m, ok := marks[id]; {
		case !ok || m.Mark != markExit:
			marks[id] = procMark{markExit, now}
			out = append(out, r)
		case now.Sub(m.At) < markHold:
			out = append(out, r)
		default:
			delete(marks, id)
		}
	}
	for _, r := range cur {
		id := procID{r.PID, r.Start}
		m, ok := marks[id]
		switch {
		case !was[id]:
			marks[id] = procMark{markNew, now}
		case ok && (m.Mark == markExit || now.Sub(m.At) >= markHold):
			delete(marks, id)
		}
	}
	return out
}

// addNaN adds b to a; NaN is no value, so a sum is NaN only when every part is.
func addNaN(a, b float64) float64 {
	switch {
	case math.IsNaN(b):
		return a
	case math.IsNaN(a):
		return b
	}
	return a + b
}

// groupRows merges rows by technical name or by group, in first-seen order: the values add up, the network value counts
// each program once (it is per program already), connections add up unless one is unknown; PID and start go blank, a name
// the members do not share goes blank, and the merged key shows the member count ("svchost.exe ×80"), as does the name
// when the members' names differ. Rows merged by name from Top (Count 0) count as members too.
func groupRows(rows []procRowView, g procGroup) []procRowView {
	if g == groupNone {
		return rows
	}
	idx := map[string]int{}
	nets := map[[2]string]bool{}
	var out []procRowView
	var members []int
	for _, r := range rows {
		k := r.Tech
		if g == groupGroup {
			k = r.Group
		}
		nk := [2]string{k, normProg(r.Tech)}
		j, ok := idx[k]
		if !ok {
			idx[k], nets[nk] = len(out), true
			r.Count = max(r.Count, 0)
			out, members = append(out, r), append(members, 1)
			continue
		}
		members[j]++
		m := &out[j]
		m.Count += max(r.Count, 0)
		m.Start, m.Mark = "", markNone
		m.CPU, m.Mem, m.IO, m.Write, m.GPU = addNaN(m.CPU, r.CPU), addNaN(m.Mem, r.Mem), addNaN(m.IO, r.IO), addNaN(m.Write, r.Write), addNaN(m.GPU, r.GPU)
		for _, f := range [...][2]*string{{&m.Friendly, &r.Friendly}, {&m.Tech, &r.Tech}, {&m.Group, &r.Group}, {&m.User, &r.User}} {
			if *f[0] != *f[1] {
				*f[0] = ""
			}
		}
		if m.Conns >= 0 && r.Conns >= 0 {
			m.Conns += r.Conns
		} else {
			m.Conns = -1
		}
		if !nets[nk] {
			nets[nk] = true
			m.Net = addNaN(m.Net, r.Net)
		}
	}
	for i := range out {
		if m := &out[i]; members[i] > 1 {
			key := &m.Tech
			if g == groupGroup {
				key = &m.Group
			}
			*key += " ×" + strconv.Itoa(members[i])
			if m.Friendly == "" {
				m.Friendly = *key
			}
		}
	}
	return out
}

// autoSort is the column the list sorts by until a header is clicked: on this computer memory when commit is at 85 % of its
// limit, I/O when the disk queue averaged 3 or more, else CPU; on the server memory when its pressure is 10 % or more and above
// CPU's, else CPU (the server has no I/O column). Means over the newest 60 s of d.
func autoSort(d *serverData, local bool) procCol {
	if d == nil || len(d.Ts) == 0 {
		return colCPU
	}
	to := d.Ts[len(d.Ts)-1] + 1
	mean := func(n string) float64 {
		if v, ok := spanMean(d, n, to-60, to); ok {
			return v
		}
		return 0
	}
	if local {
		switch {
		case mean("win.commit.limit") > 0 && mean("win.commit.used")/mean("win.commit.limit") >= 0.85:
			return colMem
		case mean("win.disk.queue") >= 3:
			return colIO
		}
		return colCPU
	}
	if m := mean("host.psi.mem.some"); m >= 10 && m >= mean("host.psi.cpu.some") {
		return colMem
	}
	return colCPU
}

// startText: on this computer a FILETIME (100 ns since 1601) as local time; on the server the boot-relative ticks as they are.
func startText(start uint64, local bool, tf string) string {
	if !local {
		return "ticks " + strconv.FormatUint(start, 10)
	}
	const unixEpoch = 116444736000000000 // 1970-01-01 as a FILETIME
	if start <= unixEpoch {
		return ""
	}
	return time.Unix(0, int64(start-unixEpoch)*100).Local().Format("Mon 2 Jan " + tf)
}

// shortFriendly is the row's friendly name as drawn: shortened by sh unless it is only a technical fallback.
func (r procRowView) shortFriendly(sh *shortener) string {
	return sh.shortName(r.Friendly, r.techFallback())
}

// techFallback reports that the row's friendly name is only its technical name (also without a merged row's " ×N")
// or its group.
func (r procRowView) techFallback() bool {
	return r.Friendly == r.Tech || r.Friendly == cutCount(r.Tech, " ×") || r.Friendly == r.Group
}

// cells is the row's text and sort keys for cols, then its id; sh shortens the friendly name (nil: as it is). A blank
// value sorts lowest.
func (r procRowView) cells(cols []procCol, local, marks bool, sh *shortener) []cell {
	blank := cell{"", math.Inf(-1)}
	num := func(v float64, f string, scale float64) cell {
		if math.IsNaN(v) {
			return blank
		}
		return cell{fmt.Sprintf(f, v*scale), v}
	}
	out := make([]cell, 0, len(cols)+1)
	for _, c := range cols {
		var x cell
		switch c {
		case colFriendly:
			x = cell{r.shortFriendly(sh), nil}
		case colTech:
			x = cell{r.Tech, nil}
		case colGroup:
			x = cell{r.Group, nil}
		case colUser:
			x = cell{r.User, nil}
		case colPID:
			x = blank
			if r.Count == 1 {
				x = cell{strconv.Itoa(r.ID.PID), float64(r.ID.PID)}
			}
		case colStart:
			x = blank
			if r.Count == 1 && r.Start != "" {
				x = cell{r.Start, float64(r.ID.Start)}
			}
		case colCPU:
			x = num(r.CPU, "%.1f", 1)
		case colMem:
			x = num(r.Mem, "%.0f", 1.0/(1<<20))
		case colIO:
			x = num(r.IO, "%.2f", 1/1e6)
		case colWrite:
			x = num(r.Write, "%.2f", 1/1e6)
		case colGPU:
			x = num(r.GPU, "%.1f", 1)
		case colNet:
			x = num(r.Net, "%.2f Mbit/s", 8/1e6)
		case colConns:
			x = blank
			if r.Conns >= 0 {
				x = cell{strconv.Itoa(r.Conns), float64(r.Conns)}
			}
		}
		out = append(out, x)
	}
	if marks && len(out) > 0 && r.Mark != markNone {
		out[0].text = map[rowMark]string{markNew: "+ ", markExit: "- "}[r.Mark] + out[0].text
	}
	if r.Count == 0 { // merged by name from Top: no process identity, so its name keys it
		return append(out, cell{"", procName{r.Group, r.Tech, r.Friendly}})
	}
	return append(out, cell{"", r.ID})
}

// spanList is [This range]'s rows over [from, to): each process's mean from the frames, or, over 1 h or with process data
// for under half the span, the Top lists' means merged by name (pid 0). why names the fallback.
func spanList(d *serverData, frames []serverFrame, names []string, from, to int64) (rows []procRow, merged bool, why string) {
	why = "range over 1 h"
	if to-from <= 3600 {
		srs, cov := spanRows(frames, names, from, to)
		if cov >= 0.5 {
			rows = make([]procRow, len(srs))
			for i, r := range srs {
				rows[i] = procRow{PID: r.PID, Start: r.Start, Comm: r.Comm, Group: r.Group, User: r.User, CPU: r.CPU, RSS: uint64(r.RSS),
					IO: r.IO, IOWrite: r.IOWrite, GPU: r.GPU}
			}
			return rows, false, ""
		}
		why = "process data for under half the range"
	}
	if d == nil {
		return nil, true, why
	}
	cs, _ := RangeQuery(d, from, to)
	idx := map[string]int{}
	for _, c := range cs {
		if c.Resource == "net" || c.Resource == "gpumem" {
			continue
		}
		j, ok := idx[c.Name]
		if !ok {
			j = len(rows)
			idx[c.Name] = j
			rows = append(rows, procRow{Comm: strings.TrimPrefix(c.Name, c.Group+"/"), Group: c.Group})
		}
		switch r := &rows[j]; c.Resource {
		case "cpu":
			r.CPU = c.Value
		case "rss":
			r.RSS = uint64(c.Value)
		case "io":
			r.IO = c.Value
		case "io_write":
			r.IOWrite = c.Value
		case "gpu":
			r.GPU = c.Value
		}
	}
	return rows, true, why
}

// svcNames is serviceDisplayNames; tests replace it.
var svcNames = serviceDisplayNames

// startPoll polls fetch now and then every interval (set by the UI through every) until stopPoll, after loading the service
// names when loadSvc is set. It starts from an empty list, so its first list marks nothing. A failure keeps the last list;
// no session yet (straight after Start) retries in 1 s.
func (p *procView) startPoll(fetch func(context.Context) (procsReply, error), every time.Duration) {
	if p.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	p.cancel, p.done, p.started, p.out = cancel, done, time.Now(), nil
	clear(p.marks)
	load := p.loadSvc
	p.mu.Lock()
	p.every = every
	p.mu.Unlock()
	go func() {
		defer close(done)
		if load { // off the UI goroutine
			svc, err := svcNames()
			if svc == nil {
				svc = map[string]string{} // still a local table: the raw service names show
			}
			p.mu.Lock()
			p.svc, p.svcErr = svc, err
			p.mu.Unlock()
		}
		for {
			r, err := fetch(ctx)
			if ctx.Err() != nil {
				return
			}
			p.mu.Lock()
			if err == nil {
				p.reply, p.have, p.at = r, true, time.Now()
			}
			p.err = err
			p.ver++
			wait := p.every
			p.mu.Unlock()
			if errors.Is(err, errNoSession) {
				wait = time.Second
			}
			if !sleepCtx(ctx, wait) {
				return
			}
		}
	}()
}

// stopPoll cancels the poll, a request in flight included, and waits for its goroutine.
func (p *procView) stopPoll() {
	if p.cancel == nil {
		return
	}
	p.cancel()
	<-p.done
	p.cancel, p.done = nil, nil
}

// learnNames adds rows' friendly names to the cache; UI goroutine only.
func (p *procView) learnNames(rows []procRow, svc map[string]string) {
	if p.names == nil {
		p.names = map[string]string{}
	}
	for _, r := range rows {
		p.names[r.Group+"/"+r.Comm] = friendlyName(r, svc)
	}
}

// noteDrawn records a chart layer drawn this frame, for chartNames; UI goroutine only.
func (p *procView) noteDrawn(key string, kind nameKind) {
	if p.drawn == nil {
		p.drawn = map[string]nameKind{}
	}
	p.drawn[key] = kind
}

// nameSrc is the current host tab's names; this computer's service table is never nil, not even before its first list.
func (u *ui) nameSrc() nameSrc {
	p := &u.sv.proc
	if u.cur.name != tabLocal {
		return nameSrc{names: p.names}
	}
	if p.svcNow == nil {
		return nameSrc{names: p.names, svc: map[string]string{}}
	}
	return nameSrc{names: p.names, svc: p.svcNow}
}

// chartNames fills the name cache for a local chart view that never opened Processes: one procs request when a drawn
// layer's name is missing and not asked for yet, one in flight at most, starts 60 s apart, never in -demo or -shot or
// during a range load (one request at a time per client). Its reply has fields of its own: the [Now] list, its marks
// and the action gate (listed(p.cur, id)) never see it.
func (u *ui) chartNames(h *hostTab, gtx layout.Context) {
	if h.name != tabLocal {
		return
	}
	p := &h.tab.proc
	drawn := p.drawn
	p.drawn = nil
	p.mu.Lock()
	svc, svcErr := p.svc, p.svcErr
	rows, err, have := p.nameRows, p.nameErr, p.nameHave
	p.nameRows, p.nameErr, p.nameHave = nil, nil, false
	p.mu.Unlock()
	loadSvc := svc == nil || svcErr != nil
	if svc == nil {
		svc = map[string]string{} // not loaded yet: still a local name
	}
	p.svcNow = svc
	if have {
		p.namesBusy = false
		if err == nil {
			p.learnNames(rows, svc)
		} else {
			for _, k := range p.namesAsk {
				delete(p.namesTried, k)
			}
		}
		p.namesAsk = nil
		return
	}
	if u.settings.Proc.Names == "technical" || p.namesBusy || gtx.Now.Before(p.namesNext) ||
		settingsReadOnly || h.tab.demo != nil || h.client.Status().State != "live" || h.tab.rangeLoading() {
		return
	}
	src := nameSrc{names: p.names, svc: svc}
	var ask []string
	for k, kind := range drawn {
		if !p.namesTried[k] && nameMissing(k, kind, src) {
			ask = append(ask, k)
		}
	}
	if len(ask) == 0 {
		return
	}
	if p.namesTried == nil {
		p.namesTried = map[string]bool{}
	}
	for _, k := range ask {
		p.namesTried[k] = true
	}
	p.namesAsk, p.namesBusy, p.namesNext = ask, true, gtx.Now.Add(time.Minute)
	c, wake := h.client, u.invalidate
	go func() {
		if loadSvc { // off the UI goroutine, as startPoll
			s, err := svcNames()
			if s == nil {
				s = map[string]string{}
			}
			p.mu.Lock()
			p.svc, p.svcErr = s, err
			p.mu.Unlock()
		}
		r, err := c.Procs(context.Background()) // the request's own silence timeout ends it
		p.mu.Lock()
		p.nameRows, p.nameErr, p.nameHave = r.Rows, err, true
		p.mu.Unlock()
		if wake != nil {
			wake()
		}
	}()
}

// rangeLoading: a zoom's range request is running, which a procs request would queue behind.
func (s *srvTab) rangeLoading() bool {
	z := s.fetching()
	if z == nil {
		return false
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.running
}

// procFetch is what the view polls: the client, or in -demo the synthetic list.
func (u *ui) procFetch() func(context.Context) (procsReply, error) {
	if u.sv.demo != nil {
		local := u.cur.name == tabLocal
		return func(context.Context) (procsReply, error) { return demoProcs(local, wallNow().Unix()), nil }
	}
	return u.srv.Procs
}

// procOpen keeps the poll running while the visible tab shows the Processes view, in [Now] or [This range]: a range
// row acts on its live process and the filter counts the live matches, both from the newest list.
func (u *ui) procOpen(v ServerView) {
	s := u.sv
	p := &s.proc
	if s.lview != lvProcs {
		p.det.clear()
		p.pm.goThen = nil // a go to process ends with its view
	}
	if s.lview != lvProcs {
		p.stopPoll()
		return
	}
	every := max(5*time.Second, time.Duration(procScanSec(v))*time.Second)
	if p.cancel == nil {
		p.mu.Lock()
		p.loadSvc = u.cur.name == tabLocal && (p.svc == nil || p.svcErr != nil) // once, and again on the next open after a failure
		p.mu.Unlock()
		p.startPoll(u.procFetch(), every)
	}
	p.mu.Lock()
	p.every = every
	p.mu.Unlock()
}

// netNow is each constable program's network total at the newest point of d.
func netNow(d *serverData) map[string]float64 {
	out := map[string]float64{}
	if d == nil || len(d.Ts) == 0 {
		return out
	}
	for n := range d.Series {
		if p, ok := strings.CutPrefix(n, "net."); ok && strings.HasSuffix(p, ".total") {
			if v, has := d.newest(n); has {
				out[strings.TrimSuffix(p, ".total")] = v
			}
		}
	}
	return out
}

// procTable draws the Processes view: its controls, the status line and the table.
func (u *ui) procTable(gtx layout.Context) layout.Dimensions {
	s := u.sv
	p := &s.proc
	local := u.cur.name == tabLocal
	now := time.Now()

	for i := range p.srcBtn {
		if p.srcBtn[i].Clicked(gtx) {
			p.ranged = i == 1
		}
	}
	for i := range p.namesBtn {
		if p.namesBtn[i].Clicked(gtx) {
			u.settings.set(func(st *settings) { st.Proc.Names = namesKeys[i] })
		}
	}
	for i := range p.groupBtn {
		if p.groupBtn[i].Clicked(gtx) {
			u.settings.set(func(st *settings) { st.Proc.Group = groupKeys[i] })
		}
	}
	if p.moreBtn.Clicked(gtx) {
		u.showNow(u.cur, p.filter.Text(), procID{})
	}
	if p.colsBtn.Clicked(gtx) {
		p.showCols = !p.showCols
	}
	if local && p.act.btn("log").Clicked(gtx) {
		p.act.showLog = !p.act.showLog
		if p.act.showLog {
			p.act.loadLog(u.clock(true))
		}
	}
	if p.autoBtn.Clicked(gtx) {
		u.settings.set(func(st *settings) { st.Proc.Sort, st.Proc.Asc = "", false })
	}
	for c := range p.colBtn {
		if p.colBtn[c].Clicked(gtx) {
			toggleCol(u.settings, procCol(c))
		}
	}
	cfg := u.settings.Proc

	// A new selection, pin or zoom shows its span; Esc (none of them) returns to the full list.
	if k := s.spanNow(); k != p.spanKey {
		p.spanKey, p.ranged = k, k != [4]int64{}
	}

	// [Now]: a new list is diffed against the last; marks run out after markHold.
	p.mu.Lock()
	ver, rep, have, at, perr, svc := p.ver, p.reply, p.have, p.at, p.err, p.svc
	p.mu.Unlock()
	if local && svc == nil {
		svc = map[string]string{} // not loaded yet: still a local row
	}
	p.svcNow = svc
	if p.marks == nil {
		p.marks = map[procID]procMark{}
	}
	if ver != p.seenVer {
		p.seenVer = ver
		if have && at != p.listAt {
			p.listAt, p.cur = at, rep.Rows
			p.out = diffRows(p.out, rep.Rows, now, p.marks)
			p.learnNames(rep.Rows, svc)
			p.listVer++
		}
	}
	for _, m := range p.marks {
		if now.Sub(m.At) >= markHold {
			p.out = diffRows(p.out, p.cur, now, p.marks)
			p.listVer++
			break
		}
	}

	// [This range]: recomputed on a new span, else at most every 5 s as data arrives.
	if p.ranged {
		from, to := s.procSpan()
		k := [5]int64{p.spanKey[0], p.spanKey[1], p.spanKey[2], p.spanKey[3], s.rangeSec}
		if k != p.rKey || s.dataVer != p.rVer && now.Sub(p.rAt) >= 5*time.Second {
			p.rKey, p.rVer, p.rAt, p.rFrom, p.rTo = k, s.dataVer, now, from, to
			p.rRows, p.rMerged, p.rWhy = spanList(s.data, s.shown.Frames, s.shown.Names, from, to)
			p.listVer++
		}
	}

	// Columns: the set in the settings, as this host offers them and the names choice shows them.
	on := procColsOn(cfg.Columns)
	var cols []procCol
	for c := range nProcCols {
		if on[c] && (local || !procCols[c].localOnly) && !(c == colTech && cfg.Names == "friendly") && !(c == colFriendly && cfg.Names == "technical") {
			cols = append(cols, c)
		}
	}
	if p.tbl == nil || !slices.Equal(cols, p.cols) {
		p.cols = cols
		titles, widths := make([]string, len(cols)), make([]int, len(cols))
		for i, c := range cols {
			titles[i], widths[i] = procCols[c].title, procCols[c].width
			if w, ok := cfg.Widths[procCols[c].key]; ok && w >= 30 {
				widths[i] = w
			}
		}
		t := newTable("procs", titles, widths, len(cols), false)
		t.onSave = func() {
			ws := map[string]int{}
			for i, c := range cols {
				ws[procCols[c].key] = t.widths[i]
			}
			key, sorted := "", t.sortBy != p.sortIdx || t.asc != p.sortAsc
			if t.sortBy < len(cols) {
				key = procCols[cols[t.sortBy]].key
			}
			u.settings.set(func(st *settings) {
				w := map[string]int{}
				maps.Copy(w, st.Proc.Widths)
				maps.Copy(w, ws)
				st.Proc.Widths = w
				if sorted {
					st.Proc.Sort, st.Proc.Asc = key, t.asc
				}
			})
		}
		t.onRow = func(id any) { p.sel, _ = id.(procID); p.selName, _ = id.(procName) }
		selKey := func() any {
			if p.sel == (procID{}) && p.selName != (procName{}) {
				return p.selName
			}
			return p.sel
		}
		t.sel = selKey
		t.onMenu = func(id any, at image.Point) { u.openRowMenu(u.cur, id, at) }
		t.onShown = func(id any) {
			pid, _ := id.(procID)
			p.shown(pid)
		}
		t.head, t.headCol = &p.headTag, u.tok.Series[0]
		t.onHead = func(at image.Point) { u.openMenu(at, "Process table", u.headMenu(), &p.headTag) }
		t.rowBG = func(id any) color.NRGBA {
			pid, _ := id.(procID)
			switch {
			case id == selKey() && id != any(procID{}):
				return u.tok.Surface3
			case p.markOf[pid] == markNew:
				return withAlpha(u.tok.Series[2], 48)
			case p.markOf[pid] == markExit:
				return withAlpha(u.tok.Crimson, 90)
			}
			return color.NRGBA{}
		}
		p.tbl = t
	}

	// Sort: the clicked column, else the automatic one (descending).
	sortCol, asc, isAuto := autoSort(s.recentData(), local), false, true
	if c := colByKey(cfg.Sort); c >= 0 && slices.Contains(cols, c) {
		sortCol, asc, isAuto = c, cfg.Asc, false
	}
	if !slices.Contains(cols, sortCol) { // hidden: the first value column shown, or none
		sortCol = -1
		for _, c := range cols {
			if c >= colCPU {
				sortCol = c
				break
			}
		}
	}
	p.sortIdx, p.sortAsc, p.sortTxt = len(cols), asc, "Sort: none"
	if sortCol >= 0 {
		p.sortIdx, p.sortTxt = slices.Index(cols, sortCol), "Sort: "+procCols[sortCol].title
		if isAuto {
			p.sortTxt += " (auto)"
		}
	}
	p.tbl.sortBy, p.tbl.asc = p.sortIdx, p.sortAsc

	// Rows, rebuilt only when the list, the span or a choice changes.
	highlight := cfg.Highlight == nil || *cfg.Highlight
	group := procGroup(max(slices.Index(groupKeys[:], cfg.Group), 0))
	netVer := int64(0) // the net column reads the newest point
	if local && !p.ranged && slices.Contains(cols, colNet) {
		netVer = s.dataVer
	}
	for { // Ctrl+Backspace: Gio v0.10.3 treats Ctrl as its shortcut key on Windows and drops the word delete
		ev, ok := gtx.Event(key.Filter{Focus: &p.filter, Name: key.NameDeleteBackward, Required: key.ModCtrl})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			from, to := p.filter.Selection()
			txt, c := deleteWordBack(p.filter.Text(), from, to)
			p.filter.SetText(txt)
			p.filter.SetCaret(c, c)
		}
	}
	for { // apply this frame's keystrokes before reading, so the table follows the box in the same frame
		if _, ok := p.filter.Update(gtx); !ok {
			break
		}
	}
	filter := strings.TrimSpace(p.filter.Text())
	if ck := fmt.Sprint(p.listVer, p.ranged, cols, group, highlight, netVer, u.short.ver, cfg.Names, strconv.Quote(filter)); ck != p.cellsKey {
		p.cellsKey = ck
		net, netBy := netNow(s.data), map[string]float64{}
		netOf := func(comm string) float64 { // per program, matched by comm as a net focus matches a process
			if v, ok := netBy[comm]; ok {
				return v
			}
			v := math.NaN()
			for prog, x := range net {
				if focusMatch(prog, comm, kindNet, focusProc) {
					v = x
					break
				}
			}
			netBy[comm] = v
			return v
		}
		all := p.viewRows(local, rep.ConnsErr == "", u.clock(true), netOf)
		fsh := u.short // Technical draws no short name, so its filter finds none
		if cfg.Names == "technical" {
			fsh = nil
		}
		shown := filterRows(all, filter, fsh) // before grouping: a merged count is its matching members
		if filter != "" {
			p.sel = keepSel(p.sel, shown)
		}
		p.nShown, p.nAll, p.nMore = len(shown), len(all), 0
		if p.ranged && filter != "" {
			p.nMore = p.rangeMore(shown, filter, fsh)
		}
		p.views = groupRows(shown, group)
		if filter != "" && !slices.ContainsFunc(p.views, func(v procRowView) bool { // after grouping: its key has the " ×N"
			return v.Count == 0 && procName{v.Group, v.Tech, v.Friendly} == p.selName
		}) {
			p.selName = procName{}
		}
		p.rows, p.markOf = make([][]cell, len(p.views)), map[procID]rowMark{}
		for i, v := range p.views {
			p.rows[i] = v.cells(cols, local, highlight, u.short)
			if highlight && v.Mark != markNone {
				p.markOf[v.ID] = v.Mark
			}
		}
	}

	// Status: one line, always.
	var st []string
	pinned := s.selB <= s.selA && s.pinT != 0 // procSpan's pin branch: one instant, not a mean
	switch {
	case p.ranged && p.rMerged && pinned: // a pin older than the frame ring: merged, but still one instant
		st = append(st, "At "+time.Unix(p.rFrom, 0).Format(u.clock(true))+" (pinned) · Merged by name: "+p.rWhy)
	case p.ranged && p.rMerged:
		st = append(st, "Merged by name: "+p.rWhy)
	case p.ranged && pinned:
		st = append(st, "At "+time.Unix(p.rFrom, 0).Format(u.clock(true))+" (pinned)")
	case p.ranged:
		tf := u.clock(false)
		if p.rTo-p.rFrom < 300 {
			tf = u.clock(true)
		}
		st = append(st, fmt.Sprintf("Mean over %s - %s, top processes only", time.Unix(p.rFrom, 0).Format(tf), time.Unix(p.rTo, 0).Format(tf)))
	case !have:
		st = append(st, "Now: no list yet")
	default:
		st = append(st, fmt.Sprintf("Now: %d processes, about %s", len(rep.Rows), time.Unix(rep.T, 0).Format(u.clock(true))))
		if rep.DetailsPartial {
			st = append(st, "details partial")
		}
		if rep.Truncated {
			st = append(st, fmt.Sprintf("list cut at %d rows", len(rep.Rows)))
		}
		if local && rep.ConnsErr != "" {
			st = append(st, "connections unknown: "+rep.ConnsErr)
		}
	}
	if filter != "" {
		st = slices.Insert(st, 1, filterNote(p.nShown, p.nAll))
		if p.ranged { // before the count: the label is one line, so a narrow window clips the count first
			st = slices.Insert(st, 1, rangeFilterNote)
		}
	}
	if errors.Is(perr, errNoSession) && now.Sub(p.started) < 3*time.Second { // the session takes requests once its first line is out
		perr = nil
	}
	if perr != nil { // [This range] acts on the newest list too, so its age shows there as well
		age := ""
		if have {
			age = fmt.Sprintf("list %.0f s old: ", now.Sub(at).Seconds())
		}
		st = append(st, age+perr.Error())
	}
	if local && p.act.note != "" {
		st = append(st, "last action: "+p.act.note)
	}
	if why := s.spanWhy(); p.ranged && why != "" { // what put the table in [This range], and the way back
		st = append(slices.Insert(st, 0, "This range ("+why+")"), "Esc or Now: all processes")
	}
	p.status = strings.Join(st, " · ")

	// Details: the selected process, found in the list shown; a merged row (by grouping, or from Top) is no one process.
	var sel *procRowView
	p.det.drawn, p.act.shown = p.det.drawn[:0], p.act.shown[:0]
	for i := range p.views {
		if p.views[i].ID == p.sel && p.views[i].Count == 1 {
			sel = &p.views[i]
			break
		}
	}
	if sel == nil && p.act.running() { // a run whose row is hidden (filter, exit) is still applied and logged now
		u.actTake(&p.act)
	}
	if sel == nil || p.det.id != p.sel {
		p.det.clear()
		p.det.id = p.sel
		u.cp.mark = nil // the details buttons are reused for the new row
	}
	if sel == nil {
		p.act.want = actWant{} // a row menu's pick opens only on its row, drawn
		// merged, filtered or gone: the wait's result must never open a dialog later
		if w := p.act.wait; w != nil {
			p.act.wait = nil
			u.toast(w.label + ": the process list changed; not waiting")
		}
	}
	u.procMenuFrame(gtx, p)

	// Controls.
	ctl := []layout.FlexChild{u.hdrTxt("Show: ", u.tok.Text1), u.hdrBtn(&p.srcBtn[0], "Now", !p.ranged), u.hdrBtn(&p.srcBtn[1], "This range", p.ranged),
		u.hdrTxt("    Names: ", u.tok.Text1)}
	for i, n := range namesKeys {
		ctl = append(ctl, u.hdrBtn(&p.namesBtn[i], n, cfg.Names == n || cfg.Names == "" && n == "both"))
	}
	ctl = append(ctl, u.hdrTxt("    Group: ", u.tok.Text1))
	for i, n := range [...]string{"none", "by name", "by group"} {
		ctl = append(ctl, u.hdrBtn(&p.groupBtn[i], n, group == procGroup(i)))
	}
	// beside the filter box: as buttons the one row overran the window at 150 %
	ctl2 := []layout.FlexChild{u.hdrTxt("    ", u.tok.Text1), u.hdrBtn(&p.colsBtn, "Columns", p.showCols), u.hdrTxt("    "+p.sortTxt+" ", u.tok.Text1)}
	if !isAuto {
		ctl2 = append(ctl2, u.hdrBtn(&p.autoBtn, "auto sort", false))
	}
	if local {
		ctl2 = append(ctl2, u.hdrTxt("    ", u.tok.Text1), u.hdrBtn(p.act.btn("log"), "Log", p.act.showLog))
	}
	ch := []layout.FlexChild{layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx, ctl...)
	})}
	if p.showCols {
		var tg []layout.FlexChild
		for c := range nProcCols {
			if local || !procCols[c].localOnly {
				tg = append(tg, u.hdrBtn(&p.colBtn[c], procCols[c].title, on[c]))
			}
		}
		ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, tg...)
		}))
	}
	stCol, stText := u.tok.Text2, p.status
	if perr != nil {
		stCol, stText = u.tok.Crit, "◆ "+stText
	}
	p.filter.SingleLine = true
	ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions { return label(u.th, gtx, stText, stCol, 11) }),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, append([]layout.FlexChild{layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(320))
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				ed := material.Editor(u.mth, &p.filter, "Filter processes")
				ed.TextSize = u.isp(bodySp)
				return layout.Inset{Top: 2, Bottom: 2}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return widget.Border{Color: u.tok.Text2, Width: 1}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return layout.UniformInset(3).Layout(gtx, ed.Layout)
					})
				})
			})}, ctl2...)...)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions { // a filter that misses running processes here
			if !p.ranged || filter == "" || p.nMore == 0 {
				return layout.Dimensions{}
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, u.hdrTxt(rangeMoreText(p.nShown, p.nMore)+"  ", u.tok.Text1),
				u.hdrBtn(&p.moreBtn, "Show", false))
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			if local && p.act.showLog {
				return u.logPanel(gtx)
			}
			return p.tbl.layout(gtx, u.th, p.rows)
		}))
	if sel != nil {
		v := *sel
		var row procRow // the process in the newest list; zero when it has exited
		for _, r := range p.cur {
			if (procID{r.PID, r.Start}) == v.ID {
				row = r
				break
			}
		}
		h := gtx.Dp(300) // the action line or its confirmation above the command line
		if !local {
			h = gtx.Dp(380) // the constructor's commands scroll inside it
		}
		ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = h, h
			return u.detailsRow(gtx, v, row, local)
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, ch...)
}

// viewRows is the list shown before grouping: the last list with its marks, or the span's rows.
func (p *procView) viewRows(local, connsKnown bool, tf string, netOf func(comm string) float64) []procRowView {
	src := p.out
	if p.ranged {
		src, connsKnown = p.rRows, false
	}
	views := make([]procRowView, len(src))
	for i, r := range src {
		id := procID{r.PID, r.Start}
		v := procRowView{ID: id, Count: 1, Tech: r.Comm, Group: r.Group, User: r.User, Start: startText(r.Start, local, tf), Path: r.Exe, Company: r.Company,
			CPU: r.CPU, Mem: float64(r.RSS), IO: math.NaN(), Write: math.NaN(), GPU: math.NaN(), Net: math.NaN(), Conns: -1}
		if p.ranged {
			v.Friendly = p.names[r.Group+"/"+r.Comm]
		}
		if v.Friendly == "" {
			v.Friendly = friendlyName(r, p.svcNow)
		}
		if local {
			v.IO, v.Write, v.GPU = r.IO, r.IOWrite, r.GPU
			if !p.ranged { // a now value
				v.Net = netOf(r.Comm)
			}
			if connsKnown {
				v.Conns = r.Conns
			}
		}
		switch {
		case p.ranged && p.rMerged:
			v.Count = 0
		case !p.ranged:
			v.Mark = p.marks[id].Mark
		}
		views[i] = v
	}
	return views
}

// rangeMore counts the newest list's processes that filter f matches (procMatch, names as [Now] shows them) and no
// row of shown is: by identity, or by group and name when the range is merged by name (its rows have no PID).
func (p *procView) rangeMore(shown []procRowView, f string, sh *shortener) int {
	in := map[any]bool{}
	for _, v := range shown {
		in[v.ID], in[v.Group+"/"+v.Tech] = true, true
	}
	n := 0
	for _, r := range p.cur {
		v := procRowView{ID: procID{r.PID, r.Start}, Count: 1, Tech: r.Comm, Group: r.Group, User: r.User, Friendly: friendlyName(r, p.svcNow)}
		var k any = v.ID
		if p.rMerged {
			k = v.Group + "/" + v.Tech
		}
		if !in[k] && procMatch(v, f, sh) {
			n++
		}
	}
	return n
}

// rangeMoreText is the line under the filter in [This range] when running processes match it that no row shown is.
func rangeMoreText(shown, more int) string {
	if shown == 0 {
		return fmt.Sprintf("No match among this range's top processes · %d running now", more)
	}
	return fmt.Sprintf("Some matches are not among this range's top processes · %d more running now", more)
}

// procColsOn is the column set the settings hold; unknown keys are skipped.
func procColsOn(keys []string) (on [nProcCols]bool) {
	if keys == nil {
		for _, c := range defaultCols {
			on[c] = true
		}
		return on
	}
	for _, k := range keys {
		if c := colByKey(k); c >= 0 {
			on[c] = true
		}
	}
	return on
}

// toggleCol shows or hides column c in the settings (the Processes view and the Settings tab).
func toggleCol(cfg *settings, c procCol) {
	cfg.set(func(st *settings) {
		on := procColsOn(st.Proc.Columns)
		on[c] = !on[c]
		keys := []string{}
		for k := range nProcCols {
			if on[k] {
				keys = append(keys, procCols[k].key)
			}
		}
		st.Proc.Columns = keys
	})
}

// spanNow is what decides [Now] or [This range]: the selection, the pin and the zoom's start.
func (s *srvTab) spanNow() [4]int64 {
	zk := int64(0)
	if s.zoom != nil {
		zk = s.zoom.from
	}
	return [4]int64{s.selA, s.selB, s.pinT, zk}
}

// spanWhy is what puts the table in [This range], in procSpan's order: "" with no selection, pin or zoom.
func (s *srvTab) spanWhy() string {
	switch {
	case s.selB > s.selA:
		return "selection on the charts"
	case s.pinT != 0:
		return "pin"
	case s.zoom != nil:
		return "zoom"
	}
	return ""
}

// procSpan is [This range]'s span: the selection, the pinned point, the zoom, else the whole range.
func (s *srvTab) procSpan() (from, to int64) {
	switch {
	case s.selB > s.selA:
		return s.selA, s.selB
	case s.pinT != 0:
		if i := s.data.at(s.pinT); i >= 0 {
			return s.data.Ts[i], s.data.Ts[i] + max(s.data.Step[i], 1)
		}
		return s.pinT, s.pinT + 1
	case s.zoom != nil:
		return s.zoom.from, s.zoom.to
	}
	return s.axis.T0, s.axis.T1 + 1
}
