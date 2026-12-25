package main

import (
	"fmt"
	"image"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
)

// pinClock fixes the window's clock for the test, so the axis holds still between frames; it returns now.
func pinClock(t *testing.T) int64 {
	t.Helper()
	now := time.Unix(time.Now().Unix(), 0)
	old := wallNow
	t.Cleanup(func() { wallNow = old })
	wallNow = func() time.Time { return now }
	return now.Unix()
}

// evLapUI is this computer in view on 60 frames whose newest carries evs (and no other frame any).
func evLapUI(t *testing.T, view int, evs []serverEvent) (*ui, *srvTab) {
	t.Helper()
	return lapUI(t, lapView(t, 60, func(f *serverFrame, i int) {
		f.Events = nil
		if i == 59 {
			f.Events = evs
		}
	}), view)
}

// evRemoteUI is evLapUI on the remote tab.
func evRemoteUI(t *testing.T, view int, evs []serverEvent) (*ui, *srvTab) {
	t.Helper()
	n := 0
	return remoteViewUI(t, remoteFrames(60, func(f *serverFrame) {
		if n++; n == 60 {
			f.Events = evs
		}
	}), view)
}

func evTexts(evs []serverEvent) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Text)
	}
	return out
}

// This computer's Events button and -view events open Events on both hosts; Commands still opens on the remote only;
// the action bar's view name never indexes past viewNames.
func TestEventsViewNumbering(t *testing.T) {
	if lvEvents != 7 || lvCommands != 8 || len(viewNames) != 8 || viewNames[lvEvents] != "Events" || len(viewSlots) != lvEvents {
		t.Fatalf("numbering: events %d commands %d names %q slots %d", lvEvents, lvCommands, viewNames, len(viewSlots))
	}
	lu, ls := lapUI(t, ServerView{}, lvOverview)
	drawFrames(lu, 1)
	ls.viewDD.items[lvEvents].Click()
	drawFrames(lu, 1)
	if ls.lview != lvEvents {
		t.Fatalf("local: view %d after Events", ls.lview)
	}
	if len(ls.viewDD.items) != len(viewNames) { // this computer's View offers no Commands
		t.Fatalf("local: %d views offered", len(ls.viewDD.items))
	}
	su, ss := remoteViewUI(t, ServerView{}, lvOverview)
	drawFrames(su, 1)
	ss.viewDD.items[3].Click() // remoteViews: Charts, Processes, Commands, Events
	drawFrames(su, 1)
	if ss.lview != lvEvents {
		t.Fatalf("remote: view %d after Events", ss.lview)
	}
	ss.viewDD.items[2].Click()
	drawFrames(su, 1)
	if ss.lview != lvCommands {
		t.Fatalf("remote: view %d after [Commands]", ss.lview)
	}
	for name, want := range map[string][2]int{"events": {lvEvents, lvEvents}, "Commands": {lvCommands, lvOverview},
		"gpu": {lvOverview, lvGPU}, "processes": {lvProcs, lvProcs}, "nope": {lvOverview, lvOverview}} {
		srv, lap := newSrvTab(3600), newLocalSrvTab(3600)
		if pickView(srv, lap, name); [2]int{srv.lview, lap.lview} != want {
			t.Errorf("-view %s: remote %d, local %d, want %v", name, srv.lview, lap.lview, want)
		}
	}
	for _, v := range []int{lvOverview, lvGPU, lvProcs, lvEvents, lvCommands, lvCommands + 1} {
		ss.lview, ls.lview = v, v
		_ = ls.pointerText(tabLocal)
		p := ss.pointerText("remote")
		if v == lvEvents && !strings.Contains(p, "Events") {
			t.Errorf("server pointer in Events: %q", p)
		}
	}
}

func TestEventsViewFilters(t *testing.T) {
	now := pinClock(t)
	evs := []serverEvent{{T: now - 100, Kind: "reboot", Text: "boot one"}, {T: now - 90, Kind: "task-start", Text: "Sample Bot"},
		{T: now - 80, Kind: "sleep-resume", Text: "resumed after 2 h"}, {T: now - 70, Kind: "reboot", Text: "boot two"}}
	u, s := evLapUI(t, lvEvents, evs)
	drawFrames(u, 2)
	check := func(what, count string, want ...string) {
		t.Helper()
		if len(s.ev.lines) == 0 || !strings.HasPrefix(s.ev.lines[0], count) {
			t.Errorf("%s: count line %q, want prefix %q", what, s.ev.lines, count)
		}
		if got := evTexts(s.ev.rows); !slices.Equal(got, want) {
			t.Errorf("%s: rows %q, want %q", what, got, want)
		}
	}
	check("unfiltered", "4 events, ", "boot two", "resumed after 2 h", "Sample Bot", "boot one")
	if !slices.Equal(s.ev.kinds, []string{"reboot", "sleep-resume", "task-start"}) {
		t.Errorf("kinds %q", s.ev.kinds)
	}
	if !slices.ContainsFunc(s.ev.lines, func(l string) bool { return strings.HasPrefix(l, "Flag events since ") }) {
		t.Errorf("local: no flag-log note in %q", s.ev.lines)
	}
	s.ev.kind = "reboot"
	drawFrames(u, 1)
	check("kind", "2 of 4 events, ", "boot two", "boot one")
	s.ev.kind = ""
	s.ev.filter.SetText("SAMPLE bot")
	drawFrames(u, 1)
	check("text", "1 of 4 events, ", "Sample Bot")
	s.ev.filter.SetText("task-start") // the kind
	drawFrames(u, 1)
	check("kind text", "1 of 4 events, ", "Sample Bot")
	s.ev.filter.SetText(time.Unix(now-100, 0).Format("Mon " + u.clock(true))) // the time as shown
	drawFrames(u, 1)
	check("time", "1 of 4 events, ", "boot one")

	su, ss := evRemoteUI(t, lvEvents, evs)
	drawFrames(su, 2)
	if len(ss.ev.rows) != 4 || slices.ContainsFunc(ss.ev.lines, func(l string) bool { return strings.HasPrefix(l, "Flag events") }) {
		t.Errorf("remote: rows %d, lines %q", len(ss.ev.rows), ss.ev.lines)
	}
}

// Every number equals the events in range (the axis, not the data window) or the rows drawn.
func TestEventsCountsHonest(t *testing.T) {
	now := pinClock(t)
	var evs []serverEvent
	for i := range 47 {
		evs = append(evs, serverEvent{T: now - 200 + int64(i), Kind: "task-start", Text: fmt.Sprint("job ", i)})
	}
	evs = append(evs, serverEvent{T: now - 10, Kind: "reboot", Text: "a"}, serverEvent{T: now - 11, Kind: "sleep-resume", Text: "b"},
		serverEvent{T: now - 12, Kind: "power-state", Text: "c"}, serverEvent{T: now - 5400, Kind: "reboot", Text: "the hour before"})
	u, s := evLapUI(t, lvOverview, evs)
	drawFrames(u, 2)
	side := strings.Join(s.sideLines, "\n")
	if !strings.Contains(side, "\n3 of 50 events · task events hidden · all events →\n") || strings.Contains(side, "the hour before") ||
		strings.Contains(side, "job ") {
		t.Fatalf("side panel:\n%s", side)
	}
	s.lview = lvEvents
	drawFrames(u, 1)
	if s.ev.total != 50 || len(s.ev.rows) != 50 || !strings.HasPrefix(s.ev.lines[0], "50 events, ") {
		t.Fatalf("view: total %d rows %d lines %q", s.ev.total, len(s.ev.rows), s.ev.lines)
	}
	u, s = evLapUI(t, lvOverview, []serverEvent{{T: now - 5400, Kind: "reboot", Text: "the hour before"}})
	drawFrames(u, 2)
	if side := strings.Join(s.sideLines, "\n"); !strings.Contains(side, "\nNo events in this range · all events →") {
		t.Fatalf("N = 0:\n%s", side)
	}
	s.lview = lvEvents
	drawFrames(u, 1)
	if !slices.Contains(s.ev.lines, "No events in this range.") {
		t.Fatalf("empty view: %q", s.ev.lines)
	}
}

// A row shows the event's full text, every line, wrapped.
func TestEventsViewFullText(t *testing.T) {
	now := pinClock(t)
	long := strings.Repeat("word ", 200) + strings.Repeat("\nanother line", 11) + "\n/usr/bin/probe --flag=end" // 13 lines and more
	u, s := evLapUI(t, lvEvents, []serverEvent{{T: now - 5, Kind: "probe-error", Text: long}, {T: now - 6, Kind: "reboot", Text: "short"}})
	drawFrames(u, 2)
	if len(s.ev.rowH) != 2 || !slices.ContainsFunc(s.ev.lines, func(l string) bool { return strings.HasSuffix(l, long) }) {
		t.Fatalf("rows %v, lines %q", s.ev.rowH, s.ev.lines)
	}
	if s.ev.rowH[0] < 10*s.ev.rowH[1] { // a cap like the side panel's (6 lines) would stop far below
		t.Errorf("the long row is %d px, the one-line row %d px: its text is cut", s.ev.rowH[0], s.ev.rowH[1])
	}
}

// Thousands of events: one filter pass per key change, and only the rows on screen are laid out.
func TestEventsViewLarge(t *testing.T) {
	now := pinClock(t)
	var evs []serverEvent
	for i := range 5000 {
		evs = append(evs, serverEvent{T: now - 3000 + int64(i/2), Kind: "probe-error", Text: fmt.Sprint("event ", i)})
	}
	u, s := evLapUI(t, lvEvents, evs)
	drawFrames(u, 3)
	if s.ev.total != 5000 || len(s.ev.rows) != 5000 || s.ev.passes != 1 {
		t.Fatalf("total %d rows %d passes %d", s.ev.total, len(s.ev.rows), s.ev.passes)
	}
	if n := len(s.ev.rowH); n == 0 || n > 200 || len(s.ev.tags) != n {
		t.Fatalf("%d rows laid out, %d tags", n, len(s.ev.tags))
	}
	s.ev.filter.SetText("event 49")
	drawFrames(u, 2)
	if s.ev.passes != 2 || len(s.ev.rows) != 111 {
		t.Fatalf("filtered: passes %d rows %d", s.ev.passes, len(s.ev.rows))
	}
}

func TestSidePanelOpensEventsView(t *testing.T) {
	now := pinClock(t)
	evs := []serverEvent{{T: now - 10, Kind: "reboot", Text: "boot"}}
	for host, mk := range map[string]func(*testing.T, int, []serverEvent) (*ui, *srvTab){tabLocal: evLapUI, tabRemote: evRemoteUI} {
		u, s := mk(t, lvOverview, evs)
		drawFrames(u, 2)
		if !slices.Contains(s.sideLines, "1 of 1 event · all events →") {
			t.Errorf("%s: side panel %q", host, s.sideLines)
		}
		s.evBtn.Click()
		drawFrames(u, 1)
		if s.lview != lvEvents {
			t.Errorf("%s: view %d after the events line", host, s.lview)
		}
	}
}

// The view replaces the charts and the side panel; the header stays, the stream's step and the axis do not move, the
// Remote's [Charts] is not lit, and a drag over the list starts no selection.
func TestEventsViewLayout(t *testing.T) {
	now := pinClock(t)
	stubKeys(t)
	evs := []serverEvent{{T: now - 10, Kind: "reboot", Text: "boot"}, {T: now - 20, Kind: "sleep-resume", Text: "resumed"}}
	for host, mk := range map[string]func(*testing.T, int, []serverEvent) (*ui, *srvTab){tabLocal: evLapUI, tabRemote: evRemoteUI} {
		u, s := mk(t, lvOverview, evs)
		r := new(input.Router)
		drawRouted(u, r)
		drawRouted(u, r)
		top, axis, key, demo := u.dp.top, s.axis, s.demoKey, s.demo
		if len(s.drawn) == 0 || len(s.sideLines) == 0 {
			t.Fatalf("%s overview: %d charts, %d side lines", host, len(s.drawn), len(s.sideLines))
		}
		s.lview = lvEvents
		drawRouted(u, r)
		drawRouted(u, r)
		if len(s.drawn) != 0 || len(s.sideLines) != 0 || len(s.ev.rows) != 2 {
			t.Errorf("%s events: %d charts, side %q, %d rows", host, len(s.drawn), s.sideLines, len(s.ev.rows))
		}
		if u.dp.top != top || s.axis != axis || s.demoKey != key || s.demo != demo {
			t.Errorf("%s: header %d→%d, axis %v→%v, stream key %v→%v", host, top, u.dp.top, axis, s.axis, key, s.demoKey)
		}
		bare := s.ev.bodyH
		u.cur.flags.Store(&[]redFlag{{ID: "commit", Level: flagWarn, What: "commit 84 % of limit"}})
		drawRouted(u, r)
		if s.ev.bodyH != bare || len(u.cur.flagSpans()) == 0 { // the flag line sits in the top bar, in no row of its own
			t.Errorf("%s: with a flag the view is %d px tall, without %d (flag spans %d)", host, s.ev.bodyH, bare, len(u.cur.flagSpans()))
		}
		u.cur.flags.Store(&[]redFlag{})
		r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(700, 600)},
			pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(1300, 600)},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(1300, 600)})
		drawRouted(u, r)
		drawRouted(u, r)
		if s.selA != 0 || s.selB != 0 || s.pinT != 0 || s.pressing {
			t.Errorf("%s: a drag over the list selected %d..%d, pin %d, pressing %v", host, s.selA, s.selB, s.pinT, s.pressing)
		}
	}
	if remoteViewOn(lvEvents, lvOverview) || !remoteViewOn(lvOverview, lvOverview) || !remoteViewOn(lvEvents, lvEvents) || remoteViewOn(lvCommands, lvOverview) {
		t.Error("the remote's [Charts] must be lit on the chart views only")
	}
}

// The view's Copy event text goes through the private clipboard path (an event can carry a command line); a row is a
// Tab stop whose Shift+F10 opens its menu.
func TestEventsViewMenu(t *testing.T) {
	now := pinClock(t)
	stubKeys(t)
	takePrivate()
	u, s := evLapUI(t, lvEvents, []serverEvent{{T: now - 5, Kind: "probe-error", Text: clipSecret}})
	r := new(input.Router)
	drawRouted(u, r)
	drawRouted(u, r)
	for y := 0; y < 1048 && !u.mn.open; y += 4 {
		rightClickAt(r, image.Pt(600, y))
		drawRouted(u, r)
		drawRouted(u, r)
	}
	if !u.mn.open || !strings.Contains(u.mn.header, "probe-error") {
		t.Fatalf("event menu %v header %q", u.mn.open, u.mn.header)
	}
	pickItem(t, u, r, "Copy event text")
	drawRouted(u, r)
	for i := 0; i < 200 && u.cp.res != nil; i++ {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if got, ok := takePrivate(); !ok || got != clipSecret {
		t.Fatalf("private copy %q (%v)", got, ok)
	}
	if _, got, ok := r.WriteClipboard(); ok {
		t.Fatalf("copied through Gio: %q", got)
	}
	if want := fmt.Sprintf("Event text copied · %d characters", len(clipSecret)); u.tst.text != want {
		t.Fatalf("toast %q, want %q", u.tst.text, want)
	}
	rowFocused := func() bool {
		for _, tag := range s.ev.tags {
			if r.Source().Focused(tag) {
				return true
			}
		}
		return false
	}
	for i := 0; i < 80 && !rowFocused(); i++ {
		r.WakeupTime()
		r.Queue(input.SystemEvent{Event: key.Event{Name: key.NameTab, State: key.Press}})
		if _, handled := r.WakeupTime(); !handled {
			r.MoveFocus(key.FocusForward)
		}
		drawRouted(u, r)
	}
	if !rowFocused() {
		t.Fatal("Tab never reached an event row")
	}
	pressKey(r, key.NameF10, key.ModShift)
	drawRouted(u, r)
	drawRouted(u, r)
	if !u.mn.open || !strings.Contains(u.mn.header, "probe-error") {
		t.Fatalf("Shift+F10 on the row: menu %v header %q", u.mn.open, u.mn.header)
	}
}

// A picked kind stays listed when the range no longer holds it, so the dropdown still names it.
func TestEventsKindStaysSelected(t *testing.T) {
	evs := []serverEvent{{T: 100, Kind: "reboot", Text: "a"}, {T: 200, Kind: "task-start", Text: "b"}, {T: 250, Kind: "clock-step", Text: "c"}}
	at := func(t int64) string { return fmt.Sprint(t) }
	rows, kinds, total := evFilter(evs, 150, 300, "reboot", "", at)
	if len(rows) != 0 || total != 2 || !slices.Equal(kinds, []string{"clock-step", "reboot", "task-start"}) {
		t.Fatalf("rows %v kinds %q total %d", rows, kinds, total)
	}
	if rows, kinds, _ := evFilter(evs, 0, 300, "", "", at); len(rows) != 3 || rows[0].T != 250 || len(kinds) != 3 {
		t.Fatalf("all: rows %v kinds %q", rows, kinds)
	}
}

// In a zoom the range is the zoom's axis: the count names it and an event outside it is not counted. Esc in the open kind
// list closes the list, Esc in the filter clears the filter, and neither drops the zoom.
func TestEventsViewZoom(t *testing.T) {
	now := pinClock(t)
	stubKeys(t)
	u, s := evLapUI(t, lvEvents, []serverEvent{{T: now - 55, Kind: "reboot", Text: "before"},
		{T: now - 35, Kind: "reboot", Text: "inside"}, {T: now - 5, Kind: "reboot", Text: "after"}})
	r := new(input.Router)
	drawRouted(u, r)
	drawRouted(u, r)
	s.zoomTo(u.hosts[1].client, now-50, now-20, now)
	drawRouted(u, r)
	drawRouted(u, r)
	if s.zoom == nil || s.zoom.mode != zoomCrop || s.axis.T1-s.axis.T0 > 60 {
		t.Fatalf("zoom %+v, axis %+v", s.zoom, s.axis)
	}
	if want := "1 event, " + u.rangeText(s.axis.T0, s.axis.T1); s.ev.total != 1 || len(s.ev.lines) == 0 || s.ev.lines[0] != want ||
		!slices.Equal(evTexts(s.ev.rows), []string{"inside"}) {
		t.Fatalf("total %d, lines %q (want %q first), rows %q", s.ev.total, s.ev.lines, want, evTexts(s.ev.rows))
	}
	s.ev.kindDD.btn.Click()
	drawRouted(u, r)
	drawRouted(u, r)
	if !s.ev.kindDD.open {
		t.Fatal("the kind list did not open")
	}
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if s.ev.kindDD.open || s.zoom == nil {
		t.Fatalf("Esc in the kind list: open %v, zoom %v", s.ev.kindDD.open, s.zoom != nil)
	}
	s.ev.filter.SetText("inside")
	for i := 0; i < 40 && !r.Source().Focused(&s.ev.filter); i++ {
		r.WakeupTime()
		r.Queue(input.SystemEvent{Event: key.Event{Name: key.NameTab, State: key.Press}})
		if _, handled := r.WakeupTime(); !handled {
			r.MoveFocus(key.FocusForward)
		}
		drawRouted(u, r)
	}
	if !r.Source().Focused(&s.ev.filter) {
		t.Fatal("Tab never reached the filter")
	}
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if s.ev.filter.Text() != "" || s.zoom == nil {
		t.Fatalf("Esc in the filter: text %q, zoom %v", s.ev.filter.Text(), s.zoom != nil)
	}
}

// A filter that matches nothing while the range has events says so (not a blank list, not "No events in this range.").
func TestEventsViewNoMatch(t *testing.T) {
	now := pinClock(t)
	u, s := evLapUI(t, lvEvents, []serverEvent{{T: now - 10, Kind: "reboot", Text: "a"}, {T: now - 20, Kind: "reboot", Text: "b"}})
	drawFrames(u, 2)
	s.ev.filter.SetText("no such text")
	drawFrames(u, 1)
	if !strings.HasPrefix(s.ev.lines[0], "0 of 2 events, ") || !slices.Contains(s.ev.lines, "No events match the filter.") ||
		slices.Contains(s.ev.lines, "No events in this range.") {
		t.Fatalf("lines %q", s.ev.lines)
	}
}
