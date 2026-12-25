// The remote command constructor UI: the details row's commands for a remote process and the remote's Commands view. Each line
// is drawn as the text it copies; the window runs none of them.
package main

import (
	"fmt"
	"image/color"
	"strconv"
	"strings"

	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// remoteView is the constructor's state, the UI goroutine's. The details row and the Commands view share it: only one
// of them is drawn at a time.
type remoteView struct {
	btns   map[string]*widget.Clickable // "<entry>/<role>", stable while the list is the same
	open   map[string]bool              // a word list open, by the entry's shown title
	capGiB int                          // the chosen memory cap; 0: the smallest offered
	capBtn [3]widget.Clickable          // remoteCaps
	list   widget.List
	shown  []string // this frame's list, one string per row (tests)
}

var remoteCaps = [3]int{1, 2, 4}

func bashHead() string { return "On " + remoteCfg.label() + " (bash):" }
func rootText() string {
	return "Runs as " + remoteCfg.AdminUser + " on " + remoteCfg.label() + "; no sudo needed."
}

const (
	psHead       = "PowerShell 7 (not elevated):"
	identityText = "First checks that the target is still the one you selected, and stops if not."
	rangeText    = "Commands: in [Now] only; a range row is a mean, not a live process."
)

func (h *remoteView) btn(k string) *widget.Clickable {
	if h.btns == nil {
		h.btns = map[string]*widget.Clickable{}
	}
	b := h.btns[k]
	if b == nil {
		b = new(widget.Clickable)
		h.btns[k] = b
	}
	return b
}

// remoteCommands lays cmds out as one scrolling list. Every copy button copies the line drawn under or beside it.
func (u *ui) remoteCommands(gtx layout.Context, cmds []remoteCmd) layout.Dimensions {
	h := &u.sv.cmds
	if h.open == nil {
		h.open = map[string]bool{}
	}
	for i, c := range cmds { // before the rows are built, so a toggle shows in this frame
		if h.btn(strconv.Itoa(i) + "/words").Clicked(gtx) {
			h.open[c.Title] = !h.open[c.Title]
		}
	}
	h.shown = h.shown[:0]
	var rows []layout.Widget
	add := func(s string, w layout.Widget) { h.shown, rows = append(h.shown, s), append(rows, w) }
	text := func(s string, col color.NRGBA, size unit.Sp, left unit.Dp) {
		add(s, func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Left: left}.Layout(gtx, func(gtx layout.Context) layout.Dimensions { return wrapLabel(u.th, gtx, s, col, size, 0) })
		})
	}
	button := func(head string, b *widget.Clickable, bt, kind, copies string, left unit.Dp) {
		add(head, func(gtx layout.Context) layout.Dimensions {
			if b.Clicked(gtx) {
				u.copyMarked(gtx, b, kind, copies, kind == "Command") // the line drawn in this frame; a command names a process: private
			}
			return layout.Inset{Left: left}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx, u.hdrVal(head+" ", u.tok.Text2), u.hdrBtn(b, u.copiedMark(gtx, b, bt), false))
			})
		})
	}
	stepRows := func(i int, role string, st step) {
		k := strconv.Itoa(i) + "/" + role
		text(st.Label+":", u.tok.Text1, bodySp, 12)
		ps := psLine(st.Bash)
		button(psHead, h.btn(k+"/ps"), "Copy", "Command", ps, 24)
		text(ps, u.tok.Text1, 11, 36)
		button(bashHead(), h.btn(k+"/sh"), "Copy", "Command", st.Bash, 24)
		text(st.Bash, u.tok.Text1, 11, 36)
	}
	for i, c := range cmds {
		text(c.Title, u.tok.Text1, 13, 0)
		if c.Refused != "" {
			text("◆ "+c.Refused, u.tok.Crit, bodySp, 12)
			continue
		}
		text(c.Changes, u.tok.Text1, bodySp, 12)
		text(rootText(), u.tok.Text2, 11, 12)
		for j, st := range c.Steps {
			stepRows(i, "s"+strconv.Itoa(j), st)
		}
		if c.Undo != nil {
			stepRows(i, "u", *c.Undo)
		}
		tb, open := h.btn(strconv.Itoa(i)+"/words"), h.open[c.Title]
		add("[What each word means]", func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Left: 12}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{}.Layout(gtx, u.hdrBtn(tb, "What each word means", open))
			})
		})
		if !open {
			continue
		}
		// The identity prefix is one sentence, not word by word; host commands have none.
		if len(c.Steps) > 0 && strings.Contains(c.Steps[0].Bash, `{ echo "refused: `) {
			text(identityText, u.tok.Text1, 11, 24)
		}
		for j, w := range c.Words {
			text(w+": "+words[w].Means, u.tok.Text1, 11, 24)
			button(words[w].Doc, h.btn(strconv.Itoa(i)+"/w"+strconv.Itoa(j)), "Copy link", "Link", words[w].Doc, 36)
		}
	}
	h.list.Axis = layout.Vertical
	return material.List(u.th, &h.list).Layout(gtx, len(rows), func(gtx layout.Context, i int) layout.Dimensions { return rows[i](gtx) })
}

// titled prefixes each entry's title with what it acts on ("Process jellyfin: ").
func titled(cs []remoteCmd, what string) []remoteCmd {
	for i := range cs {
		cs[i].Title = what + ": " + cs[i].Title
	}
	return cs
}

// remoteRowCmds is the details row's part for a server process in [Now]: its own commands, then its service's or container's.
// row is the process in the newest list; a zero row (it has exited) gets none.
func (u *ui) remoteRowCmds(gtx layout.Context, row procRow) layout.Dimensions {
	s, h, d := u.sv, &u.sv.cmds, &u.sv.proc.det
	note := func(t string) layout.Dimensions {
		h.shown, d.drawn = h.shown[:0], append(d.drawn, t)
		return label(u.th, gtx, t, u.tok.Text2, bodySp)
	}
	switch {
	case s.proc.ranged:
		return note(rangeText)
	case row.PID == 0:
		return note("Commands: none, the process is no longer in the list.")
	}
	proc, group, cg, why := targetsFor(row, s.cgNow) // the only way a process target is built: its Comm is the comm
	cmds := titled(procCmds(proc, lockedGroup(group, row.Group)), "Process "+row.Comm)
	var head []layout.FlexChild
	if why != "" {
		t := "Service or container: " + why
		d.drawn, head = append(d.drawn, t), []layout.FlexChild{u.hdrVal(t, u.tok.Text2)}
	} else {
		memAnon := cg.MemAnon
		for i := range h.capBtn {
			if h.capBtn[i].Clicked(gtx) {
				h.capGiB = remoteCaps[i]
			}
		}
		var offered []int // indexes into remoteCaps above the current use
		capGiB := 0
		for i, c := range remoteCaps {
			if uint64(c)<<30 > memAnon {
				offered = append(offered, i)
				if capGiB == 0 || c == h.capGiB {
					capGiB = c
				}
			}
		}
		var names []string
		head = []layout.FlexChild{u.hdrTxt("Memory cap: ", u.tok.Text2)}
		for _, i := range offered {
			names = append(names, fmt.Sprintf("%d GiB", remoteCaps[i]))
			head = append(head, u.hdrBtn(&h.capBtn[i], names[len(names)-1], remoteCaps[i] == capGiB))
		}
		t := "Memory cap (uses about " + gibText(float64(memAnon)) + " now): " + strings.Join(names, ", ")
		if len(offered) == 0 {
			t, capGiB = "Memory cap: none offered above the current use (about "+gibText(float64(memAnon))+")", remoteCaps[2] // groupCmds refuses it
			head = append(head, u.hdrTxt("none above the current use", u.tok.Text2))
		}
		d.drawn = append(d.drawn, t)
		what := "Service " + cg.Name
		if group.Kind == tContainer {
			what = "Container " + cg.Name
		}
		cmds = append(cmds, titled(groupCmds(group, selSpan{s.selA, s.selB}, capGiB, memAnon), what)...)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, head...)
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions { return u.remoteCommands(gtx, cmds) }))
}

// hostCommands is the remote's Commands view: the host-wide commands.
func (u *ui) hostCommands(gtx layout.Context) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return label(u.th, gtx, "Commands verified on Ubuntu 26.04 with docker. Read each line before you run it.", u.tok.Text2, bodySp)
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions { return u.remoteCommands(gtx, hostCmds()) }))
}
