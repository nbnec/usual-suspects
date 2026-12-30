// The flag line: one line in each host tab's top bar with the host's raised red flags, and the
// once-a-second evaluation that feeds it (and the notifications).
package main

import (
	"image"
	"image/color"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"

	"usualsuspects/ui/chart"
	"usualsuspects/ui/theme"
)

const flagTail = 90 // newest frames the evaluator reads; it keeps its own builder

const pausedGrace = 3 * time.Second // after a stream (re)starts, its time to go live before "flags paused" shows

// flagLine is the line's text, highest level first; none with no flags. Every flag carries its icon and word, never
// colour alone.
func flagLine(fs []redFlag) []span {
	var out []span
	for i, f := range byLevel(fs) {
		t, col := flagText(f), darkTok.Text2
		switch f.Level {
		case flagWarn:
			col = darkTok.Warn
		case flagCrit:
			col = darkTok.Crit
		}
		if i > 0 {
			t = "   ·   " + t
		}
		out = append(out, span{t, col})
	}
	return out
}

// flagText is f with its level's icon and word. It reads no palette: the notifier calls it off the UI goroutine.
func flagText(f redFlag) string {
	switch f.Level {
	case flagWarn:
		return "▲ Warning " + f.What
	case flagCrit:
		return "◆ Critical " + f.What
	}
	return "● Info " + f.What
}

// byLevel is fs, highest level first (a copy).
func byLevel(fs []redFlag) []redFlag {
	fs = slices.Clone(fs)
	slices.SortStableFunc(fs, func(a, b redFlag) int { return int(b.Level - a.Level) })
	return fs
}

// chip is a raised flag as the top bar shows it: icon and word in text, the whole line in full (its tooltip).
type chip struct {
	key, text, full string
	col             color.NRGBA
	level           flagLevel
}

// flagKey is a flag's stable identity across both hosts: the sweeper's key.
func flagKey(host, id string) string { return host + "/" + id }

func flagChip(host string, f redFlag, tok theme.Tokens) chip {
	icon, word, col := "●", "INFO", tok.Text2
	switch f.Level {
	case flagWarn:
		icon, word, col = "▲", "WARN", tok.Warn
	case flagCrit:
		icon, word, col = "◆", "CRIT", tok.Crit
	}
	return chip{flagKey(host, f.ID), icon + " " + word + " " + f.What, flagLine([]redFlag{f})[0].s, col, f.Level}
}

// chips are the host's raised flags as chips, highest level first.
func (u *ui) chips(h *hostTab) []chip {
	var out []chip
	for _, f := range byLevel(h.flagList()) {
		out = append(out, flagChip(h.name, f, u.tok))
	}
	return out
}

const chipPad, chipGap = 8, 6 // dp: the text's side padding, the space between chips

// chipW is chip c's width.
func (u *ui) chipW(gtx layout.Context, c chip) int {
	return natural(u, gtx, hdrItem{c.text, c.col}) + 2*gtx.Dp(chipPad)
}

// flagNeed is the width the flag area wants whole: its chips, or the "flags paused" line.
func (u *ui) flagNeed(gtx layout.Context) int {
	need := 0
	if u.cur.paused.Load() {
		for _, s := range u.cur.flagSpans() {
			need += natural(u, gtx, hdrItem{s.s, s.col})
		}
		return need
	}
	for i, c := range u.chips(u.cur) {
		need += u.chipW(gtx, c) + min(i, 1)*gtx.Dp(chipGap)
	}
	return need
}

// flagList is the host's latest evaluation; the UI goroutine reads what the redraw goroutine stored.
func (h *hostTab) flagList() []redFlag {
	if p := h.flags.Load(); p != nil {
		return *p
	}
	return nil
}

// evalFlags evaluates both hosts at unix second now: this computer always (its stream stays on), the remote only while its
// stream is live. Called from the redraw goroutine once a second; h.ev is touched only there.
func (u *ui) evalFlags(now int64) {
	u.settings.mu.Lock()
	fs, tf := u.settings.Flags, clockLayout(u.settings.Clock, false) // evalFlags runs off the UI goroutine
	u.settings.mu.Unlock()
	for _, h := range u.hosts {
		if h.ev == nil {
			path := "" // the remote's job runs are not kept: jobruns.json is this computer's
			if h.name == tabLocal {
				path = jobRunsPath()
			}
			h.ev, h.seen = newFlagEval(path), map[string]flagSeen{}
		}
		v := h.client.TailView(flagTail)
		var out []redFlag
		paused := false
		switch {
		case h.name == tabLocal:
			out = h.ev.local(v, now, fs)
		case v.State == "live":
			out = h.ev.remote(v, hostNow(v), fs)
		default: // skipped: forget pending holds and raised levels, so nothing raises on show without its 60-s hold
			clear(h.ev.cand)
			clear(h.ev.state)
			paused = true
		}
		h.flags.Store(&out)
		h.paused.Store(paused)
		var raised []string // Info flags are not alerts: no sweep
		for _, f := range out {
			if f.Level >= flagWarn {
				raised = append(raised, flagKey(h.name, f.ID))
			}
		}
		u.sweep.newFlags(raised, time.Now())
		if h.name == tabLocal {
			if l := h.tab.flagLog; l != nil {
				for _, e := range flagEvents(h.seen, out, fs, now, h.ev.blind(now)) {
					l.add(e)
				}
			}
			u.notify.update(tabLocal, out, fs, time.Unix(now, 0), tf, h.ev.blind(now)) // queues its writes; never blocks
		}
	}
}

// flagSpans is the host's flag line; a remote whose stream is not live has no evaluation and says so.
func (h *hostTab) flagSpans() []span {
	if h.paused.Load() {
		return []span{{"flags paused: stream not live", darkTok.Text2}}
	}
	return flagLine(h.flagList())
}

// flagRow draws the visible host's flag line in the top bar (at most two lines, then an ellipsis); no flags take no
// line. "flags paused" keeps its line (the remote's status row already truncates at 150 %), but not
// within pausedGrace of the stream's last Start (a tab open or a range change), nor once the stream is live and the next
// evaluation has yet to clear it: a stream connecting must not show the line and then move the charts up.
func (u *ui) flagRow(gtx layout.Context) layout.Dimensions {
	if h := u.cur; h.paused.Load() {
		end := h.client.started().Add(pausedGrace)
		if gtx.Now.Before(end) {
			gtx.Execute(op.InvalidateCmd{At: end}) // the line shows then if the stream is still not live
			return layout.Dimensions{}
		}
		if h.client.Status().State == "live" {
			return layout.Dimensions{}
		}
	}
	h := u.cur
	if h.paused.Load() {
		var items []hdrItem
		for _, s := range h.flagSpans() {
			items = append(items, hdrItem{s.s, s.col})
		}
		u.backingItems(items) // the top bar: over Acrylic, Text1
		return u.truncRow(gtx, items)
	}
	cs := u.chips(h)
	if len(cs) == 0 {
		return layout.Dimensions{}
	}
	for len(u.chipTip) < len(cs)+1 { // one more for the "+N" chip
		u.chipTip = append(u.chipTip, new(tipArea))
	}
	w := gtx.Constraints.Max.X
	shown, plus := u.chipsFit(gtx, cs, w)
	x, y, sweeping := 0, 0, false
	put := func(i int, c chip, room int, sweep bool) {
		g := gtx
		g.Constraints = layout.Constraints{Max: image.Pt(room, gtx.Constraints.Max.Y)}
		p, run := u.sweep.phase(c.key, gtx.Now)
		run = run && sweep && !u.reduceMotion()
		sweeping = sweeping || run
		m := op.Record(gtx.Ops)
		d := u.tipIn(g, u.th, u.chipTip[i], nil, c.full, func(gtx layout.Context) layout.Dimensions { return u.drawChip(gtx, c, p, run) })
		call := m.Stop()
		st := op.Offset(image.Pt(x, 0)).Push(gtx.Ops)
		call.Add(gtx.Ops)
		st.Pop()
		x, y = x+d.Size.X+gtx.Dp(chipGap), max(y, d.Size.Y)
	}
	for i, c := range cs[:shown] {
		room := w - x
		if plus != nil && i == shown-1 && shown == 1 { // a lone chip too long for the bar is cut, leaving the "+N" its room
			room = loneRoom(room, w, u.chipW(gtx, *plus), gtx.Dp(chipGap))
		}
		put(i, c, room, true)
	}
	if plus != nil {
		put(len(cs), *plus, w-x, false)
	}
	if sweeping {
		gtx.Execute(op.InvalidateCmd{}) // a frame per step, only while a sweep runs
	}
	return layout.Dimensions{Size: image.Pt(w, y)}
}

// loneRoom is the room left to a lone chip that must leave the "+N" chip (plusW wide) its place: never negative, however
// narrow the bar.
func loneRoom(room, w, plusW, gap int) int { return max(min(room, w-plusW-gap), 0) }

// plusChip is the "+N" chip for the hidden flags: the icon of the most severe of them, the full text of each in its tooltip.
func plusChip(hidden []chip) chip {
	top, lines := hidden[0], make([]string, len(hidden))
	for i, c := range hidden {
		if c.level > top.level {
			top = c
		}
		lines[i] = c.full
	}
	icon := map[flagLevel]string{flagCrit: "◆", flagWarn: "▲"}[top.level]
	if icon == "" {
		icon = "●"
	}
	return chip{text: icon + " +" + strconv.Itoa(len(hidden)), full: strings.Join(lines, "\n"), col: top.col, level: top.level}
}

// chipsFit decides how many of cs show in w: all of them, or the most that leave room for the "+N" chip (returned). The
// first chip always shows (cut if it must be), so a flag is never hidden without a count.
func (u *ui) chipsFit(gtx layout.Context, cs []chip, w int) (shown int, plus *chip) {
	gap, used := gtx.Dp(chipGap), 0
	ws := make([]int, len(cs))
	for i, c := range cs {
		ws[i] = u.chipW(gtx, c)
		used += ws[i] + min(i, 1)*gap
	}
	if used <= w {
		return len(cs), nil
	}
	shown = 1
	for k, sum := 1, ws[0]; k < len(cs); k++ {
		if p := plusChip(cs[k:]); sum+gap+u.chipW(gtx, p) <= w {
			shown = k
		}
		sum += gap + ws[k]
	}
	p := plusChip(cs[shown:])
	return shown, &p
}

// drawChip is one chip: a rounded pill with a 1 dp border and the text in the flag's colour over the same colour at
// alpha 15; while its sweep runs (p, 0..1) a pale band crosses it.
func (u *ui) drawChip(gtx layout.Context, c chip, p float32, sweeping bool) layout.Dimensions {
	m := op.Record(gtx.Ops)
	d := layout.Inset{Left: unit.Dp(chipPad), Right: unit.Dp(chipPad), Top: unit.Dp(2), Bottom: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return label(u.th, gtx, c.text, c.col, bodySp)
	})
	text := m.Stop()
	r, rr := image.Rectangle{Max: d.Size}, gtx.Dp(6)
	fill := c.col
	fill.A = 15
	if u.acrylic { // the pill's tint alone over the Acrylic backing leaves Warn text at 4.09:1 over a white desktop
		paint.FillShape(gtx.Ops, u.tok.Bg, clip.UniformRRect(r, rr).Op(gtx.Ops))
	}
	paint.FillShape(gtx.Ops, fill, clip.UniformRRect(r, rr).Op(gtx.Ops))
	if sweeping {
		st := clip.UniformRRect(r, rr).Push(gtx.Ops)
		paintSweep(gtx, d.Size, p, u.tok.Crit)
		st.Pop()
	}
	chart.InnerStroke(gtx.Ops, r, rr, gtx.Dp(1), c.col)
	text.Add(gtx.Ops)
	return d
}

// startLocalAtLaunch connects the local client before any tab is shown: its flags run while the window runs.
func (u *ui) startLocalAtLaunch() {
	for _, h := range u.hosts {
		if h.name == tabLocal {
			h.client.Start(3600, 1) // a range up to 60 min is 1-s frames (srvTab.step); the first local layout keeps or changes it
		}
	}
}

const flagLogMax = 1000

// flagLog holds this computer's flag events while the window runs (oldest dropped past flagLogMax): the redraw goroutine
// adds, the UI goroutine merges all of it into every build, keyed by ver.
type flagLog struct {
	mu    sync.Mutex
	ev    []serverEvent
	ver   atomic.Uint64
	start time.Time // the window's start on the injected clock: no flag event is older
}

func (l *flagLog) add(e serverEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.ev) == flagLogMax { // a dropped event stays in already-built data until the next fresh builder (accepted)
		l.ev = slices.Delete(l.ev, 0, 1)
	}
	l.ev = append(l.ev, e)
	l.ver.Add(1)
}

func (l *flagLog) all() []serverEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.ev)
}

// flagSeen is a raised flag as the event tracker knows it.
type flagSeen struct {
	lv   flagLevel
	what string // the What at raise: the clear's text
	gone int64  // the first evaluation that no longer listed it; 0: listed
}

// flagEvents turns one evaluation of this computer's flags into events: a raise, a level change, and a clear once the flag
// has been off the list for notifyClearAfter, counted from the first evaluation without it (as the notifier does), so a
// sleep with a standing flag gives no false "recovered". Absence is not counted while the data can't show a flag: stale
// (flagEval.blind: the stream down, so only the collector verdict is listed, or flags held back after a sleep-resume), or a job flag while the offline flag stands. Independent of
// the notifier and its settings, except that a flag turned off in Settings is forgotten without a clear. Info flags are
// not events.
func flagEvents(seen map[string]flagSeen, active []redFlag, fs flagSettings, now int64, stale bool) []serverEvent {
	var out []serverEvent
	listed := map[string]bool{}
	offline := false
	for _, f := range active {
		offline = offline || f.ID == "offline"
		if f.Level < flagWarn {
			continue
		}
		listed[f.ID] = true
		r, had := seen[f.ID]
		switch {
		case !had:
			out = append(out, serverEvent{T: f.Since, Kind: flagKind(f.Level), Text: f.What})
			r.what = f.What
		case f.Level > r.lv:
			out = append(out, serverEvent{T: f.Since, Kind: flagKind(f.Level), Text: "raised to Critical: " + f.What})
		case f.Level < r.lv:
			out = append(out, serverEvent{T: f.Since, Kind: flagKind(f.Level), Text: "lowered to Warning: " + f.What})
		}
		r.lv, r.gone = f.Level, 0
		seen[f.ID] = r
	}
	for _, id := range slices.Sorted(maps.Keys(seen)) { // sorted: clears in a fixed order
		r := seen[id]
		switch {
		case listed[id]:
		case fs.off(id):
			delete(seen, id)
		case stale || offline && strings.HasPrefix(id, "job."):
			r.gone = 0 // absence counts again from the first evaluation that can show the flag
			seen[id] = r
		case r.gone == 0:
			r.gone = now
			seen[id] = r
		case now-r.gone >= int64(notifyClearAfter/time.Second):
			out = append(out, serverEvent{T: r.gone, Kind: "flag-clear", Text: "recovered: " + r.what})
			delete(seen, id)
		}
	}
	return out
}

func flagKind(l flagLevel) string {
	if l == flagCrit {
		return "flag-critical"
	}
	return "flag-warning"
}
