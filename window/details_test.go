package main

import (
	"encoding/json"
	"image"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

// Synthetic lines only: no real user, host or program.
const (
	maskedLine   = `proc-a.exe --token=*** --out "C:\x y\z"`
	revealedLine = `proc-a.exe --token=` + `zq7-synthetic-secret --out "C:\x y\z"`
)

// drawRouted draws one frame through r, so clipboard writes reach r.WriteClipboard.
func drawRouted(u *ui, r *input.Router) {
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(1920, 1048)), Source: r.Source()}
	u.layout(gtx)
	r.Frame(&ops)
}

// selectFirst waits for the view's first list and selects its first row.
func selectFirst(t *testing.T, u *ui, s *srvTab) procRowView {
	t.Helper()
	for i := 0; i < 200 && len(s.proc.views) == 0; i++ {
		drawFrames(u, 1)
		time.Sleep(10 * time.Millisecond)
	}
	if len(s.proc.views) == 0 {
		t.Fatal("no process list")
	}
	v := s.proc.views[0]
	s.proc.sel = v.ID
	drawFrames(u, 1)
	return v
}

// localLive is this computer's Processes view on demo rows, its commands going to a fake collector.
func localLive(t *testing.T) (*ui, *srvTab, fakeSrv) {
	t.Helper()
	u, s := lapUI(t, ServerView{}, lvProcs)
	c, h := liveClient(t)
	u.hosts[1].client = c
	t.Cleanup(s.proc.stopPoll)
	t.Cleanup(s.proc.det.clear)
	return u, s, h
}

// serveCmd answers the next request, which must be a cmdline for v with reveal as given.
func serveCmd(t *testing.T, h fakeSrv, v procRowView, reveal bool, rest string) {
	t.Helper()
	r := nextReq(t, h)
	if r.Kind != "cmdline" || r.PID != v.ID.PID || r.Start != v.ID.Start || r.Reveal != reveal {
		t.Fatalf("request %+v, want cmdline %+v reveal %v", r, v.ID, reveal)
	}
	replyTo(h, r.ID, rest)
}

// settle draws until no request is in flight.
func settle(t *testing.T, u *ui, s *srvTab) {
	t.Helper()
	for i := 0; i < 300 && s.proc.det.busy; i++ {
		time.Sleep(10 * time.Millisecond)
		drawFrames(u, 1)
	}
	if s.proc.det.busy {
		t.Fatal("the request did not end")
	}
}

// fetchMasked clicks [Command line] and serves the masked line.
func fetchMasked(t *testing.T, u *ui, s *srvTab, h fakeSrv, v procRowView) {
	t.Helper()
	s.proc.det.fetchBtn.Click()
	drawFrames(u, 1)
	serveCmd(t, h, v, false, `,"op":"cmdline","cmdline":`+strconv.Quote(maskedLine)+`,"masked":true`)
	settle(t, u, s)
}

// reveal clicks [Reveal] and serves rest.
func reveal(t *testing.T, u *ui, s *srvTab, h fakeSrv, v procRowView, rest string) {
	t.Helper()
	s.proc.det.revealBtn.Click()
	drawFrames(u, 1)
	serveCmd(t, h, v, true, rest)
	settle(t, u, s)
}

// copied clicks a button and returns what reached the clipboard ("" and false: nothing): a Gio write, or a private one
// once it has come back.
func copied(u *ui, click func()) (string, bool) {
	var r input.Router
	takePrivate()
	click()
	drawRouted(u, &r)
	if _, b, ok := r.WriteClipboard(); ok {
		return string(b), ok
	}
	for i := 0; i < 200 && u.cp.res != nil; i++ {
		time.Sleep(5 * time.Millisecond)
		drawFrames(u, 1)
	}
	return takePrivate()
}

func TestDetailsClearOnIdentityChange(t *testing.T) {
	u, s, h := localLive(t)
	v := selectFirst(t, u, s)
	fetchMasked(t, u, s, h, v)
	reveal(t, u, s, h, v, `,"op":"cmdline","cmdline":`+strconv.Quote(revealedLine))
	if d := &s.proc.det; d.line != revealedLine || !d.revealed {
		t.Fatalf("line %q revealed %v", d.line, d.revealed)
	}
	s.proc.sel = procID{v.ID.PID, v.ID.Start + 1} // the same pid, another process
	drawFrames(u, 1)
	if d := &s.proc.det; d.line != "" || d.revealed || d.masked {
		t.Fatalf("after a new identity: line %q revealed %v masked %v", d.line, d.revealed, d.masked)
	}
}

func TestDetailsClearOnViewAndTab(t *testing.T) {
	u, s, h := localLive(t)
	v := selectFirst(t, u, s)
	fetchMasked(t, u, s, h, v)
	s.lview = lvOverview
	drawFrames(u, 1)
	if s.proc.det.line != "" {
		t.Fatal("a view change kept the line")
	}
	s.lview = lvProcs
	drawFrames(u, 1)
	fetchMasked(t, u, s, h, v)
	u.tab = tabNetwork
	drawFrames(u, 1)
	if s.proc.det.line != "" {
		t.Fatal("a tab change kept the line")
	}
}

func TestCopyCarriesScreen(t *testing.T) {
	u, s, h := localLive(t)
	v := selectFirst(t, u, s)
	d := &s.proc.det
	if txt, ok := copied(u, d.copyBtn.Click); ok {
		t.Fatalf("nothing fetched, yet a command line was copied: %q", txt)
	}
	fetchMasked(t, u, s, h, v)
	if txt, ok := copied(u, d.copyBtn.Click); !ok || txt != maskedLine || d.line != maskedLine {
		t.Fatalf("masked: copied %q (%v), shown %q", txt, ok, d.line)
	}
	if p := s.pointerText(tabLocal); strings.Contains(p, "Command line") {
		t.Fatalf("a masked line went into the pointer:\n%s", p)
	}
	reveal(t, u, s, h, v, `,"op":"cmdline","cmdline":`+strconv.Quote(revealedLine))
	if txt, ok := copied(u, d.copyBtn.Click); !ok || txt != revealedLine || d.line != revealedLine {
		t.Fatalf("revealed: copied %q (%v), shown %q", txt, ok, d.line)
	}
	if p := s.pointerText(tabLocal); strings.Contains(p, revealedLine) || strings.Contains(p, "Command line") {
		t.Fatalf("the revealed line went into the pointer:\n%s", p)
	}
	if txt, ok := copied(u, d.fieldBtn[fieldTech].Click); !ok || txt != v.Tech {
		t.Fatalf("technical name: copied %q (%v), want %q", txt, ok, v.Tech)
	}
}

func TestRevealRefused(t *testing.T) {
	u, s, h := localLive(t)
	v := selectFirst(t, u, s)
	fetchMasked(t, u, s, h, v)
	reveal(t, u, s, h, v, `,"op":"cmdline","cmdline":`+strconv.Quote(maskedLine)+`,"masked":true`)
	d := &s.proc.det
	if d.line != maskedLine || !d.masked || d.revealed || !strings.Contains(d.note, "service or system account") {
		t.Fatalf("line %q masked %v revealed %v note %q", d.line, d.masked, d.revealed, d.note)
	}
	d.revealBtn.Click() // hidden: a click does nothing
	drawFrames(u, 2)
	noRequest(t, h, 300*time.Millisecond)
}

func TestRevealGone(t *testing.T) {
	u, s, h := localLive(t)
	v := selectFirst(t, u, s)
	fetchMasked(t, u, s, h, v)
	const gone = "cmdline: process gone or identity changed"
	reveal(t, u, s, h, v, `,"op":"cmdline","err":"`+gone+`"`)
	if d := &s.proc.det; d.line != "" || d.revealed || !strings.Contains(d.note, gone) {
		t.Fatalf("line %q revealed %v note %q", d.line, d.revealed, d.note)
	}
}

// A reveal reply landing in the frame of a Copy click: the copy is the line that frame's click saw drawn, the masked one.
func TestCopyBeforeReplyApplied(t *testing.T) {
	u, s, h := localLive(t)
	v := selectFirst(t, u, s)
	fetchMasked(t, u, s, h, v)
	d := &s.proc.det
	d.revealBtn.Click()
	drawFrames(u, 1)
	serveCmd(t, h, v, true, `,"op":"cmdline","cmdline":`+strconv.Quote(revealedLine))
	for i := 0; i < 300 && len(d.res) == 0; i++ { // the reply is queued, not yet applied
		time.Sleep(10 * time.Millisecond)
	}
	if txt, ok := copied(u, d.copyBtn.Click); !ok || txt != maskedLine {
		t.Fatalf("copied %q (%v), want the masked line on screen", txt, ok)
	}
	if d.line != revealedLine {
		t.Fatalf("the reply was not applied after the click: %q", d.line)
	}
}

// A row merged by grouping is many processes: no details.
func TestNoDetailsOnMergedRow(t *testing.T) {
	u, s, _ := localLive(t)
	selectFirst(t, u, s)
	u.settings.Proc.Group = "name"
	drawFrames(u, 1)
	var id procID
	for _, v := range s.proc.views {
		if strings.HasPrefix(v.Tech, "svchost.exe") {
			id = v.ID
			break
		}
	}
	if id == (procID{}) {
		t.Fatal("no svchost row")
	}
	s.proc.sel = id
	drawFrames(u, 1)
	s.proc.det.line = maskedLine
	drawFrames(u, 1)
	if s.proc.det.line != "" || len(s.proc.det.drawn) != 0 {
		t.Fatalf("a merged row shows details: %q", s.proc.det.drawn)
	}
}

func TestCutNote(t *testing.T) {
	long := strings.Repeat("a", 16382)
	if txt, note := cmdlineShown(long, false); txt != long || note != "may be cut at 16 KiB" {
		t.Fatalf("16382 bytes: note %q", note)
	}
	if txt, note := cmdlineShown(strings.Repeat("a", 100), false); len(txt) != 100 || note != "" {
		t.Fatalf("100 bytes: note %q", note)
	}
	if _, note := cmdlineShown("a.exe", true); note != "[masked]" {
		t.Fatalf("masked: note %q", note)
	}
}

func TestServerHasNoCmdlineRequest(t *testing.T) {
	u, s := remoteViewUI(t, ServerView{}, lvProcs)
	c, h := liveClient(t)
	u.hosts[0].client = c
	t.Cleanup(s.proc.stopPoll)
	selectFirst(t, u, s)
	d := &s.proc.det
	d.fetchBtn.Click()
	d.revealBtn.Click()
	drawFrames(u, 2)
	noRequest(t, h, 300*time.Millisecond)
	if !slices.Contains(d.drawn, "Command line: not sent by box1; run the command below") {
		t.Fatalf("drawn %q", d.drawn)
	}
}

func TestNothingInSettings(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u, s, h := localLive(t)
	v := selectFirst(t, u, s)
	fetchMasked(t, u, s, h, v)
	reveal(t, u, s, h, v, `,"op":"cmdline","cmdline":`+strconv.Quote(revealedLine))
	u.settings.dirty = true
	u.settings.save()
	b, err := json.Marshal(u.settings)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.ReadFile(settingsPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"zq7-synthetic-secret", "--token", "proc-a.exe"} {
		if strings.Contains(string(b), part) || strings.Contains(string(f), part) {
			t.Fatalf("settings hold %q", part)
		}
	}
}

func TestRateRefusalShown(t *testing.T) {
	u, s, h := localLive(t)
	v := selectFirst(t, u, s)
	d := &s.proc.det
	d.fetchBtn.Click()
	drawFrames(u, 1)
	serveCmd(t, h, v, false, `,"op":"cmdline","err":"rate limited: retry in 0 s"`) // retried by the client
	serveCmd(t, h, v, false, `,"op":"cmdline","cmdline":`+strconv.Quote(maskedLine)+`,"masked":true`)
	settle(t, u, s)
	if d.line != maskedLine || d.note != "[masked]" {
		t.Fatalf("after one refusal: line %q note %q", d.line, d.note)
	}
	d.fetchBtn.Click()
	drawFrames(u, 1)
	for range maxRetries + 1 {
		serveCmd(t, h, v, false, `,"op":"cmdline","err":"rate limited: retry in 0 s"`)
	}
	settle(t, u, s)
	if d.line != "" || d.note != errBusy.Error() {
		t.Fatalf("still refused: line %q note %q", d.line, d.note)
	}
}

func TestEmptyPathNoCopy(t *testing.T) {
	u, s := remoteViewUI(t, ServerView{}, lvProcs)
	t.Cleanup(s.proc.stopPoll)
	v := selectFirst(t, u, s)
	d := &s.proc.det
	if txt, ok := copied(u, d.fieldBtn[fieldPath].Click); ok {
		t.Fatalf("server has no path, yet %q was copied", txt)
	}
	if txt, ok := copied(u, d.fieldBtn[fieldPID].Click); !ok || txt != strconv.Itoa(v.ID.PID) {
		t.Fatalf("PID: copied %q (%v)", txt, ok)
	}
	if f := detailFields(procRowView{Path: `C:\x\a.exe`}); f[fieldPath].value != `C:\x\a.exe` {
		t.Fatalf("local path %+v", f[fieldPath])
	}
}

// With no list the selection finds no row: no panel, nothing held.
func TestDetailsNoData(t *testing.T) {
	u, s := lapUI(t, ServerView{}, lvProcs)
	s.demo = nil
	t.Cleanup(s.proc.stopPoll)
	s.proc.sel = procID{1, 1}
	s.proc.det.line = maskedLine
	drawFrames(u, 2)
	if s.proc.det.line != "" {
		t.Fatal("a selection with no row kept a line")
	}
}

// A Reveal waiting behind another call ends at the deadline, not at that call's end.
func TestRevealDeadlineBehindBusyClient(t *testing.T) {
	old := detailsDeadline
	detailsDeadline = 100 * time.Millisecond
	t.Cleanup(func() { detailsDeadline = old })
	u, s, h := localLive(t)
	v := selectFirst(t, u, s)
	fetchMasked(t, u, s, h, v)
	c := u.hosts[1].client
	c.reqSem <- struct{}{} // another call holds the client
	t.Cleanup(func() { <-c.reqSem })
	s.proc.det.revealBtn.Click()
	drawFrames(u, 1)
	start := time.Now()
	settle(t, u, s)
	if d := &s.proc.det; d.note != "no reply in 15 s" || time.Since(start) > 2*time.Second {
		t.Fatalf("note %q after %v", d.note, time.Since(start))
	}
}
