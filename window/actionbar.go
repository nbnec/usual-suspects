// The range action bar: what a selection can do. [Zoom] shows the span at its real resolution, [Rank] hides or shows the
// ranking, [Copy details for your AI] puts a pointer to the span on the clipboard, [Note] pins a short text to it.
package main

import (
	"cmp"
	"fmt"
	"image"
	"math"
	"slices"
	"strings"
	"time"

	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"usualsuspects/ui/chart"
)

const (
	notesMax    = 200
	noteRunes   = 120
	notesKeep   = 35 * 86400 // s; older notes are dropped at load
	pointerTop  = 5          // rows in the pointer when nothing is focused
	pointerSpan = 3600
)

// pointerRow is one process of the span, as the pointer lists it.
type pointerRow struct {
	Name  string
	PID   int
	Start uint64
	CPU   float64
}

// pointerInput is everything Copy details for your AI says: where and when, never the frames themselves.
type pointerInput struct {
	Host               string // "local" or "remote"
	From, To           int64
	Loc                *time.Location
	Chart, Focus, Note string
	Rows               []pointerRow
	ShedSec            int // seconds of the span whose process scan was shed to every 10 s
}

// claudePointer is the pointer text: the span, the view, a few process identities and the command that reads the span back.
func claudePointer(p pointerInput) string {
	var b strings.Builder
	from, to := time.Unix(p.From, 0).In(p.Loc), time.Unix(p.To, 0).In(p.Loc)
	toFmt := "15:04:05"
	if y1, m1, d1 := from.Date(); !sameDay(to, y1, m1, d1) {
		toFmt = "2006-01-02 15:04:05"
	}
	fmt.Fprintf(&b, "Usual Suspects pointer: %s\nRange: %s to %s %s (%d s; unix %d to %d)\nView: %s\n",
		tabLabel(p.Host), from.Format("2006-01-02 15:04:05"), to.Format(toFmt), from.Format("-07:00"), p.To-p.From, p.From, p.To, p.Chart)
	if p.Focus != "" {
		fmt.Fprintf(&b, "Focus: %s\n", p.Focus)
	}
	if p.Note != "" {
		fmt.Fprintf(&b, "Note: %s\n", p.Note)
	}
	if p.ShedSec > 0 {
		fmt.Fprintf(&b, "Note: collector under load: process scan every 10 s for %d s of this range; process CPU and I/O are 10-s averages placed on the seconds they cover\n", p.ShedSec)
	}
	b.WriteString("Processes (pid, start):\n")
	for _, r := range p.Rows {
		fmt.Fprintf(&b, "  %s  %d  %d  %.1f %% of one core\n", r.Name, r.PID, r.Start, r.CPU)
	}
	if len(p.Rows) == 0 {
		b.WriteString("  no per-process rows\n")
	}
	if p.To-p.From > pointerSpan {
		b.WriteString("The range is over 1 hour: ask whodunit in spans of at most 1 hour.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Read it (PowerShell 7, no elevation):\n%s\n", whodunitLine(p))
	return b.String()
}

// whodunitLine is the installed whodunit that reads the span back; the remote's address and key come from the settings.
func whodunitLine(p pointerInput) string {
	line := "& '" + ProgramDir + `\` + QueryClientExe + `' -timeout 60s`
	if p.Host == tabLocal {
		line += " -host local"
	} else {
		c := remoteCfg
		line += " -host remote -remote " + c.StreamUser + "@" + c.Address + " -key '" + c.StreamKey + "'"
		if c.KnownHosts != "" {
			line += " -known-hosts '" + c.KnownHosts + "'"
		}
		if c.HostKeyAlias != "" {
			line += " -host-key-alias " + c.HostKeyAlias
		}
	}
	return fmt.Sprintf("%s range -from %d -to %d", line, p.From, p.To)
}

func sameDay(t time.Time, y int, m time.Month, d int) bool {
	ty, tm, td := t.Date()
	return ty == y && tm == m && td == d
}

// rangeNote is a short text pinned to a span of one host.
type rangeNote struct {
	Host string `json:"host"`
	From int64  `json:"from"`
	To   int64  `json:"to"`
	Text string `json:"text"`
}

// addNote keeps the newest notesMax notes, each cut to noteRunes runes.
func (s *settings) addNote(n rangeNote) {
	if r := []rune(n.Text); len(r) > noteRunes {
		n.Text = string(r[:noteRunes])
	}
	s.set(func(st *settings) {
		st.Notes = append(st.Notes, n)
		if len(st.Notes) > notesMax {
			st.Notes = slices.Clone(st.Notes[len(st.Notes)-notesMax:])
		}
	})
}

// pruneNotes drops the notes that ended more than notesKeep ago.
func (s *settings) pruneNotes(now int64) {
	s.Notes = slices.DeleteFunc(s.Notes, func(n rangeNote) bool { return n.To < now-notesKeep })
}

type drawnNote struct {
	text string
	r    image.Rectangle
}

// barState is the action bar's state, embedded in srvTab.
type barState struct {
	zoomBtn, rankBtn, copyBtn, noteBtn widget.Clickable
	rankOff                            [2]int64 // the selection whose ranking is hidden; a new selection shows it
	editor                             widget.Editor
	noting, focusNote, notesDone       bool
	drawnNotes                         []drawnNote // this frame's notes on the first chart (tests)
}

func (s *srvTab) rankHidden() bool { return s.selB > s.selA && s.rankOff == [2]int64{s.selA, s.selB} }

func (s *srvTab) toggleRank() {
	if s.rankHidden() {
		s.rankOff = [2]int64{}
		return
	}
	s.rankOff = [2]int64{s.selA, s.selB}
}

// cancelNote closes the editor; the selection stays.
func (s *srvTab) cancelNote() {
	s.noting = false
	s.editor.SetText("")
}

// saveNote pins the editor's text to the selection; blank text pins nothing.
func (s *srvTab) saveNote(host string) {
	if t := strings.TrimSpace(s.editor.Text()); t != "" {
		s.cfg.addNote(rangeNote{host, s.selA, s.selB, t})
	}
	s.cancelNote()
}

// pointerText is what [Copy details for your AI] puts on the clipboard. It never carries a command line.
func (s *srvTab) pointerText(host string) string {
	view := "Charts"
	switch {
	case s.lview == lvCommands:
		view = "Commands"
	case (host != tabRemote || s.lview == lvProcs || s.lview == lvEvents) && s.lview < len(viewNames):
		view = viewNames[s.lview]
	}
	p := pointerInput{Host: host, From: s.selA, To: s.selB, Loc: time.Local, Chart: view, Focus: s.sticky}
	group, split := strings.CutPrefix(s.sticky, unlistedPre) // "node (not listed)": its rows are the group's listed processes
	if split {
		p.Focus = techOf(s.sticky, nameProc)
	}
	rows, cov := spanRows(s.shown.Frames, s.shown.Names, s.selA, s.selB)
	last := int64(math.MinInt64)
	for i := range s.shown.Frames {
		if f := &s.shown.Frames[i]; f.T > last && f.T >= s.selA && f.T < s.selB {
			last = f.T
			if f.Self.Shed {
				p.ShedSec++
			}
		}
	}
	if cov > 0 {
		slices.SortFunc(rows, func(a, b spanRow) int { return cmp.Or(cmp.Compare(b.CPU, a.CPU), cmp.Compare(a.PID, b.PID)) })
		for _, r := range rows {
			name := r.Comm
			if r.Group != "" {
				name = r.Group + "/" + name
			}
			if split && r.Group != group || !split && s.stickyKind.entity() && !focusMatch(name, s.sticky, kindProc, s.stickyKind) { // a series or core focus names no process
				continue
			}
			if p.Rows = append(p.Rows, pointerRow{name, r.PID, r.Start, r.CPU}); len(p.Rows) == pointerTop {
				break
			}
		}
	}
	for _, n := range s.cfg.Notes { // the latest overlapping note
		if n.Host == host && n.From < s.selB && n.To > s.selA {
			p.Note = n.Text
		}
	}
	return claudePointer(p)
}

// barClicks runs the bar's buttons. It runs before prepare: [Zoom] of a fetch zoom drops s.data.
func (u *ui) barClicks(gtx layout.Context) {
	s := u.sv
	zoom, rank, cp, note := s.zoomBtn.Clicked(gtx), s.rankBtn.Clicked(gtx), s.copyBtn.Clicked(gtx), s.noteBtn.Clicked(gtx)
	if s.selB <= s.selA {
		s.cancelNote()
		return
	}
	host := u.cur.name
	for s.noting {
		ev, ok := s.editor.Update(gtx)
		if !ok {
			break
		}
		if _, ok := ev.(widget.SubmitEvent); ok {
			s.saveNote(host)
		}
	}
	if cp {
		u.copyMarked(gtx, &s.copyBtn, "Details for your AI", s.pointerText(host), true) // process identities: private
	}
	if note {
		s.noting, s.focusNote = true, true
	}
	if rank {
		s.toggleRank()
	}
	if zoom {
		s.zoomTo(u.srv, s.selA, s.selB, hostNow(u.srv.Status()))
	}
}

// actionBar is the bar at the top of the side panel, and under it the editor.
func (u *ui) actionBar(gtx layout.Context) []layout.FlexChild {
	s := u.sv
	btn := func(c *widget.Clickable, txt string, on bool) layout.FlexChild {
		return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Right: 4}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return u.btnFace(gtx, c, u.copiedMark(gtx, c, txt), u.onFill(on))
			})
		})
	}
	s.sideLines = append(s.sideLines, "[Zoom] [Rank] [Note] [Copy details for your AI]")
	// two rows: as buttons the four overran the side panel at 125 %
	ch := []layout.FlexChild{layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{}.Layout(gtx, btn(&s.zoomBtn, "Zoom", false), btn(&s.rankBtn, "Rank", !s.rankHidden()), btn(&s.noteBtn, "Note", false))
	}), layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		return layout.Inset{Top: 4}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{}.Layout(gtx, btn(&s.copyBtn, "Copy details for your AI", false))
		})
	})}
	if s.noting {
		s.editor.SingleLine, s.editor.Submit, s.editor.MaxLen = true, true, noteRunes
		ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			d := material.Editor(u.mth, &s.editor, "note: Enter saves, Esc cancels").Layout(gtx)
			if s.focusNote {
				gtx.Execute(key.FocusCmd{Tag: &s.editor})
				s.focusNote = false
			}
			return d
		}))
	}
	return ch
}

// drawNotes draws this host's notes in view as a thin line over the span with the text clipped to it.
func (u *ui) drawNotes(gtx layout.Context, r image.Rectangle) {
	s := u.sv
	a := s.axis
	host := u.cur.name
	for i, n := range s.cfg.Notes {
		if n.Host != host || n.To <= a.T0 || n.From >= a.T1 {
			continue
		}
		row := 0 // notes on the same span stack their labels
		for _, m := range s.cfg.Notes[:i] {
			if m.Host == host && m.From == n.From && m.To == n.To {
				row++
			}
		}
		x0, x1 := max(a.X(n.From), r.Min.X), min(max(a.X(n.To), a.X(n.From)+1), r.Max.X)
		if x1 <= x0 {
			continue
		}
		chart.FillRect(gtx.Ops, image.Rect(x0, r.Min.Y, x1, r.Min.Y+2), u.tok.Text2)
		rc := image.Rect(x0, r.Min.Y+2+row*gtx.Sp(14), x1, r.Min.Y+2+(row+1)*gtx.Sp(14))
		s.drawnNotes = append(s.drawnNotes, drawnNote{n.Text, rc})
		cl := clip.Rect(rc).Push(gtx.Ops)
		off := op.Offset(rc.Min).Push(gtx.Ops)
		g := gtx
		g.Constraints = layout.Constraints{Max: rc.Size()}
		label(u.th, g, "✎ "+n.Text, u.tok.Text2, 10)
		off.Pop()
		cl.Pop()
	}
}
