// The Settings tab's Privacy and Collectors sections: read-only facts per host. The remote's stream is off
// while the tab shows, so its rows are last known, and nothing is sent to the server from here.
package main

import (
	"context"
	"fmt"
	"image/color"
	"math"
	"time"

	"gioui.org/layout"
	"gioui.org/unit"
)

// pointerFields is what [Copy details for your AI] puts on the clipboard: claudePointer and pointerText in actionbar.go.
var pointerFields = []string{
	"the host (this computer or a remote)",
	"the selected range: start, end, UTC offset and Unix seconds",
	"the view and the focused series or process",
	"your latest note on the range",
	"up to 5 processes of the range: name, PID, start, CPU",
	"the whodunit command that reads the range back (ranges up to 1 hour)",
}

const streamOff = ", the stream is off while this tab is open"

// askRules asks h's collector for its masking rules, off the UI goroutine, at most once per *asked and only while its
// stream is live and no rules are held: the request shares the collector's one-per-2-s limit with range and procs, so a
// repeat would hold up the zoom and the process poll.
func (u *ui) askRules(h *hostTab, asked *bool) {
	if m := h.rules.Load(); *asked || h.tab.demo != nil || m != nil && m.err == "" || h.client.Status().State != "live" {
		return
	}
	*asked = true
	c, wake := h.client, u.invalidate
	go func() {
		rules, err := c.MaskRules(context.Background()) // the request's own silence timeout ends it
		m := &maskRead{rules: rules, at: time.Now()}
		if err != nil {
			m.err = err.Error()
		}
		h.rules.Store(m)
		if wake != nil {
			wake()
		}
	}()
}

// protList is this computer's process list the Protected programs' state is matched against, with the service names it
// was read with, or why it could not be read.
type protList struct {
	rows  []procRow
	svc   map[string]string
	at    time.Time
	err   error
	visit int // the Settings visit that took it
}

// keepProcs holds l unless a list from a later visit is held: a reply that comes in after its visit ended never
// replaces the current visit's.
func (s *settingsTabState) keepProcs(l *protList) {
	for old := s.procs.Load(); old == nil || old.visit <= l.visit; old = s.procs.Load() {
		if s.procs.CompareAndSwap(old, l) {
			return
		}
	}
}

// askProcs takes this computer's process list for the Protected programs' state, once per visit: the Processes view's
// own when it is at most 10 s old, else one procs request off the UI goroutine, made only while this computer's stream is
// live and never in -demo or -shot (settingsReadOnly), which read no live processes for this.
func (u *ui) askProcs() {
	s, h := &u.stg, u.hosts[1]
	p := &h.tab.proc
	switch {
	case s.procsAsked:
		return
	case p.cur != nil && time.Since(p.listAt) <= 10*time.Second:
		p.mu.Lock()
		svc := p.svc
		p.mu.Unlock()
		if svc == nil {
			svc = map[string]string{}
		}
		s.procsAsked = true
		s.keepProcs(&protList{rows: p.cur, svc: svc, at: p.listAt, visit: s.visit})
		return
	case settingsReadOnly || h.tab.demo != nil || h.client.Status().State != "live":
		return
	}
	s.procsAsked = true
	c, wake, visit := h.client, u.invalidate, s.visit
	go func() {
		svc, _ := svcNames()
		if svc == nil {
			svc = map[string]string{} // still this computer's names: the raw service names match
		}
		r, err := c.Procs(context.Background()) // the request's own silence timeout ends it
		// tagged with its visit: the drawing reads only the current visit's, and a late one never replaces it
		s.keepProcs(&protList{rows: r.Rows, svc: svc, at: time.Now(), err: err, visit: visit})
		if wake != nil {
			wake()
		}
	}()
}

// infoHosts is the order both sections list the hosts in.
func (u *ui) infoHosts() []*hostTab { return []*hostTab{u.hosts[1], u.hosts[0]} }

// privacySection lists what Copy details for your AI includes and each host's masking rules, by name and description only.
func (u *ui) privacySection(add func(unit.Dp, layout.Widget), text func(string, color.NRGBA) layout.Widget) {
	add(6, text("Copy details for your AI puts on the clipboard:", u.tok.Text1))
	for _, f := range pointerFields {
		add(2, text("·  "+f, u.tok.Text2))
	}
	add(12, text("Masking rules hide secrets in command lines before they are stored. A rule change is not retroactive.",
		u.tok.Text1))
	for _, h := range u.infoHosts() {
		if h.name == tabRemote && !remoteCfg.ok() {
			add(10, text(remoteCfg.state(), u.tok.Text1))
			continue
		}
		m, head := h.rules.Load(), tabLabel(h.name)+": "
		switch {
		case m != nil && m.err != "":
			head += "not read"
		case m != nil && h.name == tabRemote:
			head += "last read " + m.at.Format(u.clock(false)) + streamOff
		case m != nil:
			head += fmt.Sprintf("%d rules", len(m.rules))
		case h.tab.demo != nil:
			head += "none in the demo"
		case h.name == tabRemote:
			head += "not read yet; they are read while its tab shows"
		default:
			head += "asking the collector…"
		}
		add(10, text(head, u.tok.Text1))
		if m == nil {
			continue
		}
		if m.err != "" {
			add(2, text(m.err, u.tok.Crit))
		}
		for _, r := range m.rules {
			name := r.Name
			if !r.Builtin {
				name += " (extra)"
			}
			add(2, text(name+": "+r.Desc, u.tok.Text2))
		}
	}
	u.maskChange(add, text)
}

// The commands that change the masking rules, for the user to run: the window runs none. Extra rules load once at the
// collector's start, so each host has two steps, edit then restart. Notepad is packaged on Windows 11 (the launched process
// hands off and exits), so there is no -Wait: the restart is its own step. This computer's restart is daybook's restartTask.
const (
	maskFile          = DaybookDir + `\mask-extra.conf`
	maskOpenLocal     = `Start-Process "$env:SystemRoot\System32\notepad.exe" '` + maskFile + `'`
	maskRestartWin    = `Stop-ScheduledTask ` + collectorTask + `; Start-ScheduledTask ` + collectorTask
	maskOpenRemote    = `sudoedit /etc/daybook/mask-extra.conf`
	maskRestartRemote = `sudo systemctl restart daybook`
)

// maskChange shows the commands read-only, each with a Copy (not private: no process details in them).
func (u *ui) maskChange(add func(unit.Dp, layout.Widget), text func(string, color.NRGBA) layout.Widget) {
	s := &u.stg
	line := func(gap unit.Dp, t string, col color.NRGBA) {
		s.drawn = append(s.drawn, t)
		add(gap, func(gtx layout.Context) layout.Dimensions { return wrapLabel(u.mth, gtx, t, col, u.mth.TextSize, 0) })
	}
	step := func(i int, head, body string) {
		line(10, head, u.tok.Text1)
		line(2, body, u.tok.Text2)
		add(4, func(gtx layout.Context) layout.Dimensions {
			s.tags = append(s.tags, &s.maskBtn[i])
			dims, clicked := u.button(gtx, &s.maskBtn[i], u.copiedMark(gtx, &s.maskBtn[i], "Copy"), false)
			if clicked {
				u.copyMarked(gtx, &s.maskBtn[i], "Command", body, false)
			}
			return dims
		})
	}
	add(12, text("To change the masking rules, run these yourself; this window runs nothing.", u.tok.Text1))
	line(2, "One rule per line: name<TAB>description<TAB>regexp. Rules only add to the built-in ones; at most 32 rules, "+
		"each pattern at most 256 bytes. A change applies to new data only.", u.tok.Text2)
	line(10, "This computer (default path of the rules file; the collector's mask_extra_file setting can move it):", u.tok.Text1)
	step(0, "Step 1. Open the rules file (PowerShell 7, run as administrator):", maskOpenLocal)
	step(1, "Step 2. After you saved and closed Notepad, restart the collector (same window):", maskRestartWin)
	if !remoteCfg.ok() {
		line(10, remoteCfg.state(), u.tok.Text1)
		return
	}
	line(10, "Remote: run on "+remoteCfg.label()+" yourself, in bash (default path):", u.tok.Text1)
	step(2, "Step 1. Open the rules file:", maskOpenRemote)
	step(3, "Step 2. After you saved and closed the editor, restart the collector:", maskRestartRemote)
}

// collectorsSection shows what the window knows of each collector; the remote's from its last frame.
func (u *ui) collectorsSection(add func(unit.Dp, layout.Widget), text func(string, color.NRGBA) layout.Widget) {
	for _, h := range u.infoHosts() {
		if h.name == tabRemote && !remoteCfg.ok() {
			add(10, text(remoteCfg.state(), u.tok.Text1))
			continue
		}
		v := h.client.TailView(1)
		n := len(v.Frames)
		head := tabLabel(h.name) + ": " + v.State
		if h.name == tabRemote {
			head = tabLabel(h.name) + ": not read yet"
			if n > 0 {
				at := time.Unix(v.Frames[n-1].T-int64(math.Round(v.OffsetMs/1000)), 0) // The server's clock to this computer's
				head = tabLabel(h.name) + ": last read " + at.Format(u.clock(false)) + streamOff
			}
		}
		add(10, text(head, u.tok.Text1))
		if n > 0 {
			f := &v.Frames[n-1]
			line := fmt.Sprintf("collector CPU %.1f %%", f.Self.CPU)
			if h.name != tabRemote { // a stopped stream's age only grows: "last read" says it
				line = fmt.Sprintf("data %.0f s old   ·   ", v.AgeSec) + line
			}
			if f.Self.ProcScanSec > 0 {
				line += fmt.Sprintf("   ·   process scan every %d s", f.Self.ProcScanSec)
			}
			if c := capLine(f.Self, f.Host.NCPU); c != "" {
				line += "   ·   " + c
			}
			add(2, text(line, u.tok.Text2))
		}
		if h.name == tabRemote {
			add(2, text("commands: "+remoteCfg.label()+" › Commands", u.tok.Text2))
		}
	}
}

// capLine is the collector's hard CPU cap in % of one core: "CPU cap 15–50 % of one core, now 50 %" when it adapts, the
// one figure when it is fixed, "" without a cap rate (the server, or a collector older than capRate) or a CPU count.
// CpuRate is 1/100 % of the whole machine: rate x ncpu / 100 (daybook capctl.Pct; window cannot import it).
func capLine(s serverSelf, ncpu int) string {
	if s.CapRate == 0 || ncpu <= 0 {
		return ""
	}
	pct := func(r uint32) float64 { return float64(r) * float64(ncpu) / 100 }
	var lo, hi uint32
	if _, err := fmt.Sscanf(s.Limits, "limits: ok cpu_rate adaptive %d..%d", &lo, &hi); err == nil {
		return fmt.Sprintf("CPU cap %.0f–%.0f %% of one core, now %.0f %%", pct(lo), pct(hi), pct(s.CapRate))
	}
	return fmt.Sprintf("CPU cap %.1f %% of one core", pct(s.CapRate))
}
