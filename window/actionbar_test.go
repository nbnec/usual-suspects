package main

import (
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const goldenPointer = `Usual Suspects pointer: This computer
Range: 2026-11-07 10:20:05 to 10:25:05 +00:00 (300 s; unix 1794046805 to 1794047105)
View: Processes
Focus: grp-a/proc-a
Note: after the deploy
Processes (pid, start):
  grp-a/proc-a  4242  133800000000000001  12.5 % of one core
  grp-b/proc-b  7  0  0.3 % of one core
Read it (PowerShell 7, no elevation):
& 'C:\Program Files\usualsuspects\whodunit.exe' -timeout 60s -host local range -from 1794046805 -to 1794047105
`

func testPointer() pointerInput {
	return pointerInput{Host: tabLocal, From: 1794046805, To: 1794047105, Loc: time.UTC,
		Chart: "Processes", Focus: "grp-a/proc-a", Note: "after the deploy",
		Rows: []pointerRow{{"grp-a/proc-a", 4242, 133800000000000001, 12.5}, {"grp-b/proc-b", 7, 0, 0.3}}}
}

func TestClaudePointerExact(t *testing.T) {
	if got := claudePointer(testPointer()); got != goldenPointer {
		t.Fatalf("got:\n%s\nwant:\n%s", got, goldenPointer)
	}
}

func TestClaudePointerLongSpan(t *testing.T) {
	p := testPointer()
	p.To = p.From + 3601
	got := claudePointer(p)
	if !strings.HasSuffix(got, "The range is over 1 hour: ask whodunit in spans of at most 1 hour.\n") || strings.Contains(got, "-timeout") || strings.Contains(got, "Read it") {
		t.Fatalf("long span:\n%s", got)
	}
	p.To = p.From + 3600
	if !strings.Contains(claudePointer(p), "whodunit.exe' -timeout 60s") {
		t.Fatal("exactly 1 hour must keep the command")
	}
}

func hasPrefix(l string, ps ...string) bool {
	for _, p := range ps {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	return false
}

func TestClaudePointerNoFrameData(t *testing.T) {
	p := testPointer()
	p.Focus, p.Note, p.Rows = "", "", nil
	got := claudePointer(p)
	for _, l := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		if !hasPrefix(l, "Usual Suspects pointer: ", "Range: ", "View: ", "Processes (pid, start):", "  no per-process rows", "Read it (", "& '") {
			t.Fatalf("unexpected line %q in:\n%s", l, got)
		}
	}
	if strings.Contains(got, "Focus:") || strings.Contains(got, "Note:") || !strings.Contains(got, "  no per-process rows") {
		t.Fatalf("empty fields:\n%s", got)
	}
}

func selectSpan(t *testing.T, mod func(f *serverFrame, i int)) (*ui, *srvTab, ServerView) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	v := lapView(t, 300, mod)
	u, s := lapUI(t, v, lvOverview)
	drawFrames(u, 2)
	s.selA, s.selB = v.Frames[100].T, v.Frames[200].T
	drawFrames(u, 1)
	return u, s, v
}

func TestActionBarOnlyOnSelection(t *testing.T) {
	u, s, _ := selectSpan(t, nil)
	if !strings.Contains(strings.Join(s.sideLines, "\n"), "[Zoom] [Rank] [Note] [Copy details for your AI]") {
		t.Fatalf("no bar on a selection:\n%v", s.sideLines)
	}
	s.escape()
	drawFrames(u, 1)
	if strings.Contains(strings.Join(s.sideLines, "\n"), "[Copy details for your AI]") {
		t.Fatal("bar without a selection")
	}
}

// No frames at all: every button works and the pointer says there are no rows.
func TestActionBarNoData(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u := testUI(t, newServerClientWith(noLaunch, ""), newServerClientWith(noLaunch, ""))
	u.tab = tabRemote
	s := u.hosts[0].tab
	now := time.Now().Unix()
	s.selA, s.selB = now-100, now-50
	drawFrames(u, 2)
	s.noteBtn.Click()
	drawFrames(u, 2)
	s.rankBtn.Click()
	s.copyBtn.Click()
	drawFrames(u, 2)
	if !strings.Contains(s.pointerText("remote"), "no per-process rows") {
		t.Fatal(s.pointerText("remote"))
	}
	s.zoomBtn.Click()
	drawFrames(u, 2)
	s.zoomOff()
}

func TestRankToggle(t *testing.T) {
	u, s, _ := selectSpan(t, nil)
	side := func() string { return strings.Join(s.sideLines, "\n") }
	if !strings.Contains(side(), "Rose in") {
		t.Fatalf("a selection starts with the rank list:\n%s", side())
	}
	s.rankBtn.Click()
	drawFrames(u, 1)
	if strings.Contains(side(), "Rose in") || !strings.Contains(side(), "Latest events") || !strings.Contains(side(), "[Copy details for your AI]") {
		t.Fatalf("[Rank] hides the list, shows the events, keeps the bar:\n%s", side())
	}
	s.rankBtn.Click()
	drawFrames(u, 1)
	if !strings.Contains(side(), "Rose in") {
		t.Fatalf("the second [Rank] shows the list again:\n%s", side())
	}
	s.rankBtn.Click()
	drawFrames(u, 1)
	s.selA, s.selB = s.selA+10, s.selB+10 // a new selection shows the list again
	drawFrames(u, 1)
	if !strings.Contains(side(), "Rose in") {
		t.Fatalf("a new selection must show the list:\n%s", side())
	}
}

func TestZoomButton(t *testing.T) {
	u, s, _ := selectSpan(t, nil)
	s.zoomBtn.Click()
	drawFrames(u, 2)
	if s.zoom == nil || s.selB > s.selA {
		t.Fatalf("[Zoom]: zoom %v, selection %d..%d", s.zoom, s.selA, s.selB)
	}
	s.zoomOff()
}

func TestPointerTextRows(t *testing.T) {
	_, s, _ := selectSpan(t, nil)
	got := s.pointerText(tabLocal)
	if n := strings.Count(got, "% of one core"); n < 1 || n > 5 {
		t.Fatalf("top rows: %d\n%s", n, got)
	}
	if !strings.Contains(got, "-from "+strconv.FormatInt(s.selA, 10)+" -to "+strconv.FormatInt(s.selB, 10)) || !strings.Contains(got, "View: Overview") {
		t.Fatalf("pointer:\n%s", got)
	}
	s.sticky, s.stickyKind = "no-such/proc", focusProc
	if g := s.pointerText(tabLocal); !strings.Contains(g, "Focus: no-such/proc") || !strings.Contains(g, "no per-process rows") {
		t.Fatalf("focus without rows:\n%s", g)
	}
	s.sticky, s.stickyKind = "ram.inuse", focusNone // a series names no process: the span's top rows
	if g := s.pointerText(tabLocal); !strings.Contains(g, "Focus: ram.inuse") || strings.Count(g, "% of one core") < 1 || strings.Count(g, "% of one core") > 5 {
		t.Fatalf("series focus:\n%s", g)
	}
	_, s3, _ := selectSpan(t, func(f *serverFrame, i int) { // 8 processes of one name
		p := f.Procs[0]
		f.Procs = nil
		for k := range 8 {
			p.PID = 100 + k
			f.Procs = append(f.Procs, p)
		}
	})
	s3.sticky, s3.stickyKind = s3.shown.Frames[0].Procs[0].Group+"/"+s3.shown.Frames[0].Procs[0].Comm, focusProc
	if n := strings.Count(s3.pointerText(tabLocal), "% of one core"); n != 5 {
		t.Fatalf("a focus matching 8 rows lists %d", n)
	}
	s3.sticky = unlistedPre + s3.shown.Frames[0].Procs[0].Group // a group's unlisted processes: its listed ones are the rows
	if g := s3.pointerText(tabLocal); strings.Count(g, "% of one core") != 5 || !strings.Contains(g, "(not listed)") || strings.Contains(g, unlistedPre) {
		t.Fatalf("unlisted focus:\n%s", g)
	}
	_, s2, _ := selectSpan(t, func(f *serverFrame, i int) { f.Procs, f.Other = nil, serverProcOther{} })
	if g := s2.pointerText(tabLocal); !strings.Contains(g, "no per-process rows") || strings.Contains(g, "% of one core") {
		t.Fatalf("unscanned span:\n%s", g)
	}
}

func TestNoteAddedAndDrawn(t *testing.T) {
	u, s, _ := selectSpan(t, nil)
	s.noting = true
	s.editor.SetText("restart at noon")
	s.saveNote(tabLocal)
	if s.noting || len(u.settings.Notes) != 1 || u.settings.Notes[0] != (rangeNote{tabLocal, s.selA, s.selB, "restart at noon"}) {
		t.Fatalf("noting %v, notes %+v", s.noting, u.settings.Notes)
	}
	if s.selB <= s.selA {
		t.Fatal("saving a note must keep the selection")
	}
	drawFrames(u, 1)
	if len(s.drawnNotes) != 1 { // the first chart of the view only
		t.Fatalf("drawn notes %+v", s.drawnNotes)
	}
	d := s.drawnNotes[0]
	if d.text != "restart at noon" || d.r.Min.X < s.axis.X(s.selA)-1 || d.r.Max.X > max(s.axis.X(s.selB), s.axis.X(s.selA)+1)+1 {
		t.Fatalf("note %+v outside the span %d..%d", d, s.axis.X(s.selA), s.axis.X(s.selB))
	}
	if !strings.Contains(strings.Join(s.sideLines, "\n"), "restart at noon") {
		t.Fatal("the side panel lacks the note")
	}
	if !strings.Contains(s.pointerText(tabLocal), "Note: restart at noon") {
		t.Fatal("the pointer lacks the note")
	}
	// Esc in the editor: the note is dropped, the selection stays.
	a, b := s.selA, s.selB
	s.noting = true
	s.editor.SetText("never saved")
	s.cancelNote()
	if s.noting || s.editor.Text() != "" || s.selA != a || s.selB != b || len(u.settings.Notes) != 1 {
		t.Fatalf("cancelNote: noting %v, text %q, sel %d..%d, notes %d", s.noting, s.editor.Text(), s.selA, s.selB, len(u.settings.Notes))
	}
	s.noting = true
	s.editor.SetText("   ")
	s.saveNote(tabLocal) // blank: nothing saved
	if len(u.settings.Notes) != 1 || s.noting {
		t.Fatalf("blank note saved: %+v", u.settings.Notes)
	}
}

func TestNotesLatestAndStacked(t *testing.T) {
	u, s, _ := selectSpan(t, nil)
	if s.rankOff = [2]int64{0, 0}; s.rankHidden() {
		t.Fatal("no hidden ranking without a hidden selection")
	}
	s.selA, s.selB = 0, 0
	s.rankOff = [2]int64{}
	if s.rankHidden() {
		t.Fatal("rankHidden without a selection")
	}
	v := s.shown
	s.selA, s.selB = v.Frames[100].T, v.Frames[200].T
	for _, txt := range []string{"first", "second"} {
		s.cfg.addNote(rangeNote{tabLocal, s.selA, s.selB, txt})
	}
	drawFrames(u, 1)
	if g := s.pointerText(tabLocal); !strings.Contains(g, "Note: second\n") || strings.Contains(g, "first") {
		t.Fatalf("latest note only:\n%s", g)
	}
	if len(s.drawnNotes) != 2 || s.drawnNotes[0].r.Overlaps(s.drawnNotes[1].r) {
		t.Fatalf("labels overprint: %+v", s.drawnNotes)
	}
}

func TestNotesCapped(t *testing.T) {
	now := time.Now().Unix()
	st := &settings{}
	for i := range 201 {
		st.addNote(rangeNote{"remote", now + int64(i), now + int64(i) + 1, "n"})
	}
	if len(st.Notes) != 200 || st.Notes[0].From != now+1 {
		t.Fatalf("%d notes, first from %d", len(st.Notes), st.Notes[0].From-now)
	}
	st.addNote(rangeNote{"remote", now, now + 1, strings.Repeat("é", 121)})
	if got := st.Notes[len(st.Notes)-1].Text; utf8.RuneCountInString(got) != 120 {
		t.Fatalf("%d runes", utf8.RuneCountInString(got))
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	old := &settings{Notes: []rangeNote{{"remote", now - 36*86400, now - 36*86400 + 60, "old"}, {"remote", now - 34*86400, now - 34*86400 + 60, "new"}}}
	old.save()
	if got := loadSettings().Notes; len(got) != 1 || got[0].Text != "new" {
		t.Fatalf("after load: %+v", got)
	}
}

func TestNotesSurviveReload(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	now := time.Now().Unix()
	st := loadSettings()
	st.addNote(rangeNote{tabLocal, now - 100, now - 50, "kept"})
	st.save()
	if got := loadSettings().Notes; len(got) != 1 || got[0] != (rangeNote{tabLocal, now - 100, now - 50, "kept"}) {
		t.Fatalf("%+v", got)
	}
}

func TestPointerNotesShed(t *testing.T) {
	p := testPointer()
	p.ShedSec = 30
	want := "Note: after the deploy\nNote: collector under load: process scan every 10 s for 30 s of this range; process CPU and I/O are 10-s averages placed on the seconds they cover\nProcesses (pid, start):\n"
	if got := claudePointer(p); !strings.Contains(got, want) {
		t.Fatalf("got:\n%s", got)
	}
	_, s, _ := selectSpan(t, func(f *serverFrame, i int) { f.Self.Shed = i >= 150 && i < 180 })
	if got := s.pointerText(tabLocal); !strings.Contains(got, "for 30 s of this range") {
		t.Fatalf("pointer:\n%s", got)
	}
}

// Over a shed span the pointer's process CPU is the back-dated one: each 10-s scan on the seconds it covers, its copies
// not counted. Frames 0..299; a scan at every i%10 == 0 covers the 10 s before it, with CPU i/10. The selection, frames
// 100..199 (selectSpan), is covered by the scan of 100 (1 s), those of 110..190 (10 s each) and that of 200 (9 s, delivered
// after the span): (10 + 10*(11+...+19) + 9*20) / 100 = 15.4. The copies would read 14.5.
func TestPointerProcsUseBackdated(t *testing.T) {
	var t0 int64
	_, s, v := selectSpan(t, func(f *serverFrame, i int) {
		if i == 0 {
			t0 = f.T
		}
		sc := i - i%10 // the newest scan delivered at i
		f.Self.Shed = true
		f.Self.ScanT, f.Self.ScanFromT = t0+int64(sc), t0+int64(sc)-10
		f.Procs = f.Procs[:1]
		f.Procs[0].CPU = float64(sc / 10)
	})
	if v.Frames[100].T != t0+100 {
		t.Fatal("frames are not consecutive")
	}
	got := s.pointerText(tabLocal)
	if !strings.Contains(got, " 15.4 % of one core") {
		t.Fatalf("want the back-dated mean 15.4:\n%s", got)
	}
}
