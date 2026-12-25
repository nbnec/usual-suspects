// The action dialog: every local action (End, End tree, Stop and Restart service, the
// CPU, disk and memory priorities) confirms in a modal over the window instead of in the details row. It names the
// exact target with every line of the confirmation, opens with focus on Cancel and answers only through the modal's
// guards (comp_modal.go). The confirmation itself stays an actConfirm: armed, the run, the elevated retry (take) and
// the result line are actionview.go's; while a run is in flight the dialog shows "running…" with Close only, the result
// then shows as a toast, and a retry opens the dialog again. End's dialog also offers Ask it to close (close_windows.go): after an
// ask Usual Suspects waits for the exit, and a process still running gets a second dialog with Force end now only.
package main

import (
	"errors"
	"slices"
	"strings"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget/material"
)

const (
	forceLabel, askLabel = "Force end now", "Ask it to close"
	prioBtn, restartBtn  = "Set priority", "Restart service"
	runningText          = "running…"
	askText              = "asks its windows to close, as clicking their X does; it may ask you to save first. If it is still running 10 s later, Usual Suspects offers to end it."
)

// askWaitFor is how long after an ask Usual Suspects waits for the process to exit (a var for tests).
var askWaitFor = 10 * time.Second

// waitStale: a wait's result read later than this (its row was not drawn meanwhile) is dropped.
const waitStale = 2 * time.Second

// openEndDialog opens the dialog for c, h's confirmation: Cancel, Ask it to close (End of one process only, never
// Explorer, never after an ask) and Force end now; for an ask Windows refused directly, Cancel and
// Ask it to close; for a service Cancel, Stop service (drawn as the default) and, when End is allowed for its host,
// Force end now, which ends the host process; for a priority Cancel and Set priority, for a restart Cancel and Restart
// service (each drawn as the default). While c runs: Close only, under "running…".
func (u *ui) openEndDialog(h *hostTab, c *actConfirm) {
	a := &h.tab.proc.act
	btns, primary := []string{"Cancel", forceLabel}, -1
	if c.res == nil {
		c.force, c.ask = nil, nil
	}
	switch k := c.req.Kind; {
	case c.res != nil:
		btns = []string{"Close"}
	case k == "cpu" || k == "io" || k == "mem":
		btns, primary = []string{"Cancel", prioBtn}, 1
	case k == "svcrestart":
		btns, primary = []string{"Cancel", restartBtn}, 1
	case k == "close":
		btns = []string{"Cancel", askLabel}
	case k == "end" && !c.asked && normProg(c.req.Target.Tech) != "explorer" && a.prep != nil:
		c.ask = u.newConfirm("close", c.req.Target, 0, "", a.prep)
		c.ask.elevated = c.ask.elevated || c.elevated // End's denied retry: the ask goes elevated too
		btns = []string{"Cancel", askLabel, forceLabel}
	case k == "svcstop":
		btns, primary = []string{"Cancel", "Stop service"}, 1
		if a.prep != nil && a.prep.refusal("end") == "" {
			c.force = u.newConfirm("end", c.req.Target, 0, "", a.prep)
			btns = append(btns, forceLabel)
		}
	}
	a.dlgFor = c
	t := c.req.Target
	// the title names the target too: a long body scrolled down never leaves Force on screen with no target
	title := c.title + " — " + procLabel(t.Friendly, t.PID)
	u.openModalW(&a.dlg, title, func(gtx layout.Context) layout.Dimensions {
		ls := c.text()
		if c.ask != nil {
			ls = append(ls, askLabel+": "+askText)
		}
		if f := c.force; f != nil {
			ls = append(ls, forceLabel+": ends the process at once, not only the service; anything it has not saved is lost.")
			if others := slices.DeleteFunc(slices.Clone(t.Services), func(s string) bool { return s == t.Service }); len(others) > 0 {
				ls = append(ls, forceLabel+": also stops the other services in this process: "+strings.Join(others, ", ")+".")
			}
			ls = append(ls, forceLabel+": "+f.how())
		}
		if c.res != nil {
			ls = append(ls, runningText)
		}
		var ch []layout.FlexChild
		for i, s := range ls {
			col := u.tok.Text2
			if i == 0 {
				col = u.tok.Text1
			}
			a.shown = append(a.shown, s)
			ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				l := material.Body2(u.mth, s)
				l.Color = col
				return l.Layout(gtx)
			}))
		}
		for _, l := range a.dlg.labels {
			a.shown = append(a.shown, "["+l+"]")
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, ch...)
	}, btns, 0, primary)
}

// endTake applies the End dialog's answer; ui.layout calls it after the modal layer. It acts only on the confirmation
// the dialog shows, and only when actionLine drew that confirmation's row this frame: a dialog whose row was not drawn
// closes and its confirmation goes, so nothing acts off a hidden row.
func (u *ui) endTake() {
	for _, h := range u.hosts {
		a := &h.tab.proc.act
		drawn := a.dlgRow
		a.dlgRow = false
		btn, done := u.modalResult(&a.dlg)
		c := a.conf
		if c == nil || c != a.dlgFor {
			a.dlg.open = false // its confirmation went or was replaced
			continue
		}
		if c.res != nil { // it runs: its dialog shows "running…", and Close or Esc only closes that (actTake toasts the result)
			continue
		}
		if !drawn {
			if a.dlg.open || done {
				u.toastGone(c)
				a.dlg.open, a.conf = false, nil
			}
			continue
		}
		if !done || !c.armed {
			continue
		}
		switch a.dlg.labels[btn] {
		case forceLabel:
			if c.force != nil { // a service's Force ends its host: a separate request, logged as End
				a.conf, a.dlgFor, c = c.force, c.force, c.force
			}
			a.run(c)
		case askLabel:
			if c.ask != nil { // End's ask: a separate request, logged as Ask to close
				a.conf, a.dlgFor, c = c.ask, c.ask, c.ask
			}
			a.run(c)
		case "Stop service", prioBtn, restartBtn:
			a.run(c)
		default: // Cancel, Esc
			a.conf = nil
			continue
		}
		u.openEndDialog(h, a.conf) // "running…" in the dialog until actTake has the result
	}
}

// toastGone says the End dialog for c closed because its row went undrawn (exited, merged by grouping, another view),
// not by the user's answer.
func (u *ui) toastGone(c *actConfirm) {
	u.toast(procLabel(c.req.Target.Friendly, c.req.Target.PID) + ": the process list changed; nothing done")
}

// dlgGone is toastGone for actionLine's resets: only while the dialog shows a confirmation that is not running.
func (u *ui) dlgGone(a *actView) {
	if c := a.conf; c != nil && c == a.dlgFor && a.dlg.open && c.res == nil {
		u.toastGone(c)
	}
}

// waitRes is how an ask's wait ended, and when.
type waitRes struct {
	end int // askExited, askRunning or askUnchecked
	at  time.Time
}

const (
	askExited    = iota // the snapshot no longer has the process, or the PID has another start
	askRunning          // it was seen running, and was at the last successful check
	askUnchecked        // no check succeeded
)

// startWait follows an ask that reached a window: a goroutine checks every tenth of askWaitFor whether t's process
// has exited, then reports whether it still runs. The toast says the ask was made.
func (a *actView) startWait(t actTarget, text string) {
	w := &askWait{id: procID{t.PID, t.Start}, label: procLabel(t.Friendly, t.PID), text: text, res: make(chan waitRes, 1)}
	a.wait = w
	o, step := a.ops, askWaitFor/10
	go func() {
		end := askUnchecked
		for range 10 {
			time.Sleep(step)
			switch st, err := o.createTime(t.PID); {
			case errors.Is(err, errNotRunning) || err == nil && st != t.Start:
				w.res <- waitRes{askExited, time.Now()}
				return
			case err == nil:
				end = askRunning
			} // a failed snapshot proves nothing: check again
		}
		w.res <- waitRes{end, time.Now()}
	}()
}

// waitLine keeps the ask's toast up and asks for a frame each second while it waits; when the wait ends it toasts an
// exit, or, for a process still running, asks for End's dialog again (Force end now only) on its row, with fresh
// checks, as a row menu's pick does.
func (u *ui) waitLine(gtx layout.Context, a *actView) {
	w := a.wait
	if w == nil {
		return
	}
	select {
	case r := <-w.res:
		a.wait = nil
		if u.tst.text == w.text {
			u.tst = toastState{}
		}
		switch {
		case time.Since(r.at) > waitStale: // it sat unread (the tab was hidden): no dialog out of the blue
		case r.end == askRunning:
			a.want = actWant{id: w.id, k: "end", asked: true}
		case r.end == askExited:
			u.toast(w.label + " has closed.")
		default:
			u.toast("couldn't check whether " + w.label + " closed")
		}
	default:
		if u.tst.text == "" || u.tst.text == w.text {
			u.tst = toastState{text: w.text, start: gtx.Now}
		}
		gtx.Execute(op.InvalidateCmd{At: gtx.Now.Add(time.Second)})
	}
}
