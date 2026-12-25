// The details row under the process table: the selected process's names, path, identity and user, each with a copy
// button, and on this computer its command line, fetched on a click and never on selection. The line lives only in detail:
// clear() drops it on a row, view or tab change and on window close. It is never logged, saved or put into an error text.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gioui.org/io/clipboard"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

const cmdlineCap = 16 << 10 // the collector cuts a line here, on a rune boundary

// detail is the details row's state, the UI goroutine's.
type detail struct {
	id       procID
	line     string // what is on screen, and nothing else
	masked   bool
	revealed bool
	refused  bool   // a reveal came back masked: no second Reveal
	note     string // "reveal refused ...", an error, "cut at 16 KiB"
	busy     bool
	cancel   context.CancelFunc
	res      chan cmdlineReply // the request in flight; clear() drops it, and its reply with it
	drawn    []string          // this frame's text other than the line (tests)

	fieldBtn                     [nFields]widget.Clickable
	fetchBtn, revealBtn, copyBtn widget.Clickable
	list                         widget.List
}

type cmdlineReply struct {
	line           string
	masked, reveal bool
	err            error
}

// clear drops the line and anything in flight; the id stays.
func (d *detail) clear() {
	if d.cancel != nil {
		d.cancel()
	}
	d.line, d.masked, d.revealed, d.refused, d.note, d.busy, d.cancel, d.res = "", false, false, false, "", false, nil, nil
}

// detailsDeadline bounds a details request, the wait behind another call included (a var for tests).
var detailsDeadline = 15 * time.Second

// request asks for d.id's command line in a goroutine; one at a time.
func (d *detail) request(fetch func(ctx context.Context, pid int, start uint64, reveal bool) (string, bool, error), reveal bool) {
	if d.busy {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), detailsDeadline) // the wait on a busy reqSem counts
	res, id := make(chan cmdlineReply, 1), d.id
	d.busy, d.cancel, d.res = true, cancel, res
	go func() {
		line, masked, err := fetch(ctx, id.PID, id.Start, reveal)
		res <- cmdlineReply{line, masked, reveal, err}
	}()
}

// take applies the reply in flight, if it has come.
func (d *detail) take() {
	var r cmdlineReply
	select {
	case r = <-d.res: // a nil res (nothing in flight) never delivers
	default:
		return
	}
	d.cancel()
	d.busy, d.cancel, d.res = false, nil, nil
	if r.err != nil { // gone, identity changed, refused: the line goes with it
		d.line, d.masked, d.revealed, d.note = "", false, false, r.err.Error()
		switch {
		case errors.Is(r.err, context.DeadlineExceeded):
			d.note = "no reply in 15 s"
		case errors.Is(r.err, errNoSession):
			d.note = "connection restarting: click again"
		}
		return
	}
	d.line, d.note = cmdlineShown(r.line, r.masked)
	d.masked, d.revealed, d.refused = r.masked, r.reveal && !r.masked, r.reveal && r.masked
	if d.refused {
		d.note += " · reveal refused: the process runs under a service or system account"
	}
}

// cmdlineShown is a reply as the row shows it: the line itself, and a note that it is masked or was cut.
func cmdlineShown(line string, masked bool) (text, note string) {
	var ns []string
	if masked {
		ns = append(ns, "[masked]")
	}
	if line == "" {
		ns = append(ns, "no command line")
	}
	// shortcut: the reply has no cut flag, so an uncut line in the last 3 bytes reads as cut, and a cut
	// ending in whitespace is trimmed by mask.Ingest and can be missed; upgrade when the reply says it was cut.
	if len(line) > cmdlineCap-utf8.UTFMax {
		ns = append(ns, "may be cut at 16 KiB")
	}
	return line, strings.Join(ns, " · ")
}

// status is the command-line part's heading.
func (d *detail) status(local bool) string {
	switch {
	case !local:
		return "Command line: not sent by " + remoteCfg.label() + "; run the command below"
	case d.busy:
		return "Command line: fetching"
	}
	return "Command line:"
}

const (
	fieldFriendly = iota
	fieldTech
	fieldPath
	fieldPID
	fieldStart
	fieldUser
	nFields
)

type detailField struct{ name, value string }

// detailFields are the row's values in field order, as displayed; an empty value gets no button.
func detailFields(v procRowView) [nFields]detailField {
	return [nFields]detailField{{"Name", v.Friendly}, {"Process", v.Tech}, {"Path", v.Path}, {"PID", strconv.Itoa(v.ID.PID)},
		{"Started", v.Start}, {"User", v.User}}
}

// privateWrite is the Win32 private write (a seam: tests replace it, so no test reaches the real clipboard).
var privateWrite = writePrivate

const copiedHold = 1500 * time.Millisecond

// clipState is the private copy in flight and the button showing "✓ Copied", the UI goroutine's.
type clipState struct {
	res  chan error // the private copy in flight; nil when none
	kind string
	n    int
	btn  *widget.Clickable // marked when res succeeds
	mark *widget.Clickable // the button whose copy succeeded last, at at
	at   time.Time
}

// copyOut is the only clipboard write. A private copy (process details, command lines) goes through the Win32 write off
// the UI goroutine and copies nothing if the clipboard can't be opened; any other copy goes through Gio. The toast names
// kind and the length, never the text.
func (u *ui) copyOut(gtx layout.Context, kind, text string, private bool) {
	u.copyMarked(gtx, nil, kind, text, private)
}

// copyMarked is copyOut from button b, which shows "✓ Copied" once the copy succeeded.
func (u *ui) copyMarked(gtx layout.Context, b *widget.Clickable, kind, text string, private bool) {
	n := utf8.RuneCountInString(text)
	if !private {
		gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(text))})
		u.copied(gtx.Now, b, kind, n)
		return
	}
	if u.cp.res != nil { // one at a time: a second open would fail on the first and read as busy
		return
	}
	res, wake := make(chan error, 1), u.invalidate
	u.cp.res, u.cp.kind, u.cp.n, u.cp.btn = res, kind, n, b
	go func() {
		runtime.LockOSThread() // the clipboard is open per thread
		defer runtime.UnlockOSThread()
		res <- privateWrite(mainHWND.Load(), text)
		if wake != nil {
			wake()
		}
	}()
}

// clipTake applies the private copy's result, if it has come; it never waits.
func (u *ui) clipTake(gtx layout.Context) {
	select {
	case err := <-u.cp.res: // a nil res (nothing in flight) never delivers
		u.cp.res = nil
		if err != nil {
			u.toast("Clipboard busy, nothing copied")
			return
		}
		u.copied(gtx.Now, u.cp.btn, u.cp.kind, u.cp.n)
	default:
	}
}

func (u *ui) copied(now time.Time, b *widget.Clickable, kind string, n int) {
	u.toast(kind + " copied · " + strconv.Itoa(n) + " characters")
	u.cp.mark, u.cp.at = b, now
}

// copiedMark is b's label: "✓ Copied" for 1.5 s after b's copy succeeded, else label.
func (u *ui) copiedMark(gtx layout.Context, b *widget.Clickable, label string) string {
	if b == nil || u.cp.mark != b || gtx.Now.Sub(u.cp.at) >= copiedHold {
		return label
	}
	gtx.Execute(op.InvalidateCmd{At: u.cp.at.Add(copiedHold)})
	return "✓ Copied"
}

// rowAIText is the row menu's text for an AI: the process's identity and the values it has, never a command line or the
// range. A merged row has no PID, start, path or company: they are one member's.
func rowAIText(row procRowView, host string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Usual Suspects process: %s\nName: %s", tabLabel(host), row.Friendly)
	if row.Tech != "" && row.Tech != row.Friendly {
		fmt.Fprintf(&b, " (%s)", row.Tech)
	}
	b.WriteString("\n")
	line := func(cols ...procCol) {
		for i, c := range row.cells(cols, host == tabLocal, false, nil)[:len(cols)] {
			if c.text != "" {
				fmt.Fprintf(&b, "%s: %s\n", procCols[cols[i]].title, c.text)
			}
		}
	}
	line(colPID, colStart, colUser)
	for _, f := range [...][2]string{{"Path", row.Path}, {"Company", row.Company}} {
		if f[1] != "" && row.Count == 1 {
			fmt.Fprintf(&b, "%s: %s\n", f[0], f[1])
		}
	}
	line(colCPU, colMem, colIO, colWrite, colGPU, colNet, colConns)
	return b.String()
}

// detailsRow draws the row for v: two lines of fields, the command-line controls, then on this computer the actions for row
// (v's process in the newest list), the line in a list and the warning, on the server the constructor's commands for row.
func (u *ui) detailsRow(gtx layout.Context, v procRowView, row procRow, local bool) layout.Dimensions {
	d := &u.sv.proc.det
	fs := detailFields(v)
	for i := range fs {
		if d.fieldBtn[i].Clicked(gtx) && fs[i].value != "" {
			u.copyMarked(gtx, &d.fieldBtn[i], fs[i].name, fs[i].value, true)
		}
	}
	fetch, reveal, cp := d.fetchBtn.Clicked(gtx), d.revealBtn.Clicked(gtx), d.copyBtn.Clicked(gtx)
	canReveal := local && d.masked && !d.refused
	switch {
	case !local: // The server sends no command lines
	case fetch:
		d.request(u.srv.Cmdline, false)
	case reveal && canReveal:
		d.request(u.srv.Cmdline, true)
	}
	if cp && d.line != "" {
		u.copyMarked(gtx, &d.copyBtn, "Command line", d.line, true)
	}
	d.take() // after the clicks: a click acts on the line drawn when it was made
	canReveal = local && d.masked && !d.refused

	fieldRow := func(which ...int) layout.FlexChild {
		var ch []layout.FlexChild
		for _, i := range which {
			if fs[i].value != "" {
				ch = append(ch, u.hdrVal(fs[i].name+": "+fs[i].value, u.tok.Text1), u.hdrBtn(&d.fieldBtn[i], u.copiedMark(gtx, &d.fieldBtn[i], "Copy"), false), u.hdrVal("   ", u.tok.Text1))
			}
		}
		return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, ch...)
		})
	}
	ctl := []layout.FlexChild{u.hdrVal(d.status(local)+" ", u.tok.Text1)}
	if local && !d.busy {
		ctl = append(ctl, u.hdrBtn(&d.fetchBtn, "Command line", false))
		if canReveal {
			ctl = append(ctl, u.hdrBtn(&d.revealBtn, "Reveal", false))
		}
	}
	if d.line != "" {
		ctl = append(ctl, u.hdrBtn(&d.copyBtn, u.copiedMark(gtx, &d.copyBtn, "Copy command line"), false))
	}
	if d.note != "" {
		ctl = append(ctl, u.hdrVal(" ▲ "+d.note, u.tok.Warn))
	}
	const warning = "Masking is best effort: check before you share this."
	d.drawn = append(d.drawn[:0], d.status(local), d.note)
	d.list.Axis = layout.Vertical
	head := []layout.FlexChild{
		fieldRow(fieldFriendly, fieldTech, fieldPID, fieldStart, fieldUser),
		fieldRow(fieldPath),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, ctl...)
		}),
	}
	if !local {
		return layout.Inset{Top: unit.Dp(4), Left: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, append(head,
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions { return u.remoteRowCmds(gtx, row) }))...)
		})
	}
	d.drawn = append(d.drawn, warning)
	return layout.Inset{Top: unit.Dp(4), Left: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, append(head,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions { return u.actionLine(gtx, row) }),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return material.List(u.th, &d.list).Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
					return wrapLabel(u.th, gtx, d.line, u.tok.Text1, 11, 0)
				})
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return label(u.th, gtx, warning, u.tok.Text2, 11)
			}))...)
	})
}
