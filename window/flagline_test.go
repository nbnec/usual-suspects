package main

import (
	"image"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

// After a switch to Network the remote client is stopped and the local client keeps streaming; the hidden local tab
// still pauses its zoom and stops its process poll.
func TestLocalStreamStaysOnWhenHidden(t *testing.T) {
	sl, _ := fakeLauncher(t, nil)
	ll, lch := fakeLauncher(t, nil)
	u := testUI(t, testClient(t, sl), newServerClientWith(ll, ""))
	u.tab = tabLocal
	drawFrames(u, 1)
	streamLaunch(t, lch)
	paused := false
	u.hosts[1].tab.zoom = &zoom{cancel: func() { paused = true }}
	polled := false
	u.hosts[1].tab.proc.cancel, u.hosts[1].tab.proc.done = func() { polled = true }, make(chan struct{})
	close(u.hosts[1].tab.proc.done)
	u.tab = tabNetwork
	drawFrames(u, 1)
	if st := u.hosts[1].client.Status().State; st == "stopped" {
		t.Fatalf("hidden local client state %q", st)
	}
	if st := u.hosts[0].client.Status().State; st != "stopped" {
		t.Fatalf("hidden remote client state %q", st)
	}
	if !paused || !polled {
		t.Fatalf("hidden local tab: zoom paused %v, process poll stopped %v", paused, polled)
	}
}

// The launch path starts the local client on 60 min at 1 s whatever tab was saved.
func TestLocalStreamStartsOnNetworkLaunch(t *testing.T) {
	sl, _ := fakeLauncher(t, nil)
	ll, lch := fakeLauncher(t, nil)
	u := testUI(t, testClient(t, sl), newServerClientWith(ll, ""))
	u.tab = tabNetwork
	u.startLocalAtLaunch()
	next(t, lch)
	c := u.hosts[1].client
	if st := c.Status().State; st == "stopped" {
		t.Fatalf("local client state %q after launch", st)
	}
	if c.rangeSec != 3600 || c.stepSec != 1 {
		t.Fatalf("range %d step %d", c.rangeSec, c.stepSec)
	}
	if st := u.hosts[0].client.Status().State; st != "stopped" {
		t.Fatalf("remote client state %q", st)
	}
}

func TestFlagLineOrderAndWords(t *testing.T) {
	if got := flagLine(nil); len(got) != 0 {
		t.Fatalf("empty: %+v", got)
	}
	got := flagLine([]redFlag{
		{ID: "commit", Level: flagWarn, What: "commit 84 % of limit"},
		{ID: "disk.D", Level: flagCrit, What: "disk D: 4 % free"},
		{ID: "offline", Level: flagInfo, What: "no internet"},
	})
	if len(got) != 3 {
		t.Fatalf("got %d spans", len(got))
	}
	want := []struct{ icon, word string }{{"◆", "Critical"}, {"▲", "Warning"}, {"●", "Info"}}
	for i, w := range want {
		if !strings.Contains(got[i].s, w.icon+" "+w.word+" ") {
			t.Errorf("span %d = %q, want %s %s", i, got[i].s, w.icon, w.word)
		}
	}
	if got[0].col != darkTok.Crit || got[1].col != darkTok.Warn {
		t.Errorf("colours: critical %v warning %v", got[0].col, got[1].col)
	}
	if !strings.HasSuffix(got[1].s, "▲ Warning commit 84 % of limit") {
		t.Errorf("warning text %q", got[1].s)
	}
}

func TestTailCopies(t *testing.T) {
	c := newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key"))
	c.frames = []serverFrame{{T: 1}, {T: 2}, {T: 3}}
	got := c.Tail(2)
	if len(got) != 2 || got[0].T != 2 || got[1].T != 3 {
		t.Fatalf("tail %+v", got)
	}
	got[0].T = 99
	if c.frames[1].T != 2 {
		t.Fatal("Tail shares the ring")
	}
	if n := len(c.Tail(10)); n != 3 {
		t.Fatalf("Tail(10) of 3 frames has %d", n)
	}
}

// A remote whose stream is not live says its flags are paused, and its evaluator forgets pending holds and raised levels:
// nothing raises right on show without its 60-s hold. Only this computer's evaluator keeps job runs in jobruns.json.
func TestServerFlagsPausedWhenNotLive(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	srv, lap := u.hosts[0], u.hosts[1]
	srv.ev = newFlagEval("")
	srv.ev.cand["root"] = flagState{flagWarn, 900}
	srv.ev.state["mount"] = flagState{flagWarn, 800}
	u.evalFlags(1000)
	if len(srv.ev.cand) != 0 || len(srv.ev.state) != 0 {
		t.Fatalf("skipped evaluation kept cand %v state %v", srv.ev.cand, srv.ev.state)
	}
	if got := srv.flagSpans(); len(got) != 1 || got[0].s != "flags paused: stream not live" || got[0].col != darkTok.Text2 {
		t.Fatalf("remote line %+v", got)
	}
	if got := lap.flagSpans(); len(got) != 0 {
		t.Fatalf("local line %+v", got)
	}

	u2 := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	u2.evalFlags(1000)
	if u2.hosts[0].ev.path != "" || u2.hosts[1].ev.path != jobRunsPath() {
		t.Fatalf("job-runs paths: remote %q local %q", u2.hosts[0].ev.path, u2.hosts[1].ev.path)
	}
}

// evalFlags stores each host's list for the UI; the remote only while its stream is live.
func TestEvalFlagsStoresPerHost(t *testing.T) {
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	u.evalFlags(1000)
	for _, h := range u.hosts {
		if h.flags.Load() == nil {
			t.Fatalf("%s: nothing stored", h.name)
		}
		if got := h.flagList(); len(got) != 0 {
			t.Fatalf("%s: flags %+v with no data", h.name, got)
		}
	}
}

// No flags, no flag line. The line now sits in the top bar, so a raised flag moves no chart;
// with none the line is empty. A remote whose flags are paused keeps the line that says so.
func TestNoFlagsNoLine(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	lap := u.hosts[1]
	none := chartOrigin(t, u, s, r, ovCPU)
	lap.flags.Store(&[]redFlag{{ID: "commit", Level: flagWarn, What: "commit 84 % of limit"}})
	drawRouted(u, r)
	raised := chartOrigin(t, u, s, r, ovCPU)
	if raised.Y != none.Y || len(lap.flagSpans()) == 0 {
		t.Fatalf("chart top %d with no flags, %d with one (spans %d): the flag line took a row of its own", none.Y, raised.Y, len(lap.flagSpans()))
	}

	gtx := layout.Context{Ops: new(op.Ops), Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Constraints{Max: image.Pt(1900, 1000)}}
	lap.flags.Store(&[]redFlag{})
	if d := u.flagRow(gtx); d.Size.Y != 0 {
		t.Fatalf("no flags: a flag line %d px tall", d.Size.Y)
	}
	u.cur = u.hosts[0]
	u.cur.paused.Store(true)
	if d := u.flagRow(gtx); d.Size.Y < 10 {
		t.Fatalf("paused remote: a flag line %d px tall", d.Size.Y)
	}
}

// A bar narrower than the "+N" chip: the lone shown chip's room is clamped at 0, so nothing gets a negative size or panics.
func TestFlagRowNarrowerThanPlusChip(t *testing.T) {
	u, _, _ := chartUI(t, lapView(t, 300, nil))
	lap := u.hosts[1]
	lap.flags.Store(&[]redFlag{{ID: "commit", Level: flagWarn, What: "commit 84 % of limit"}, {ID: "disk", Level: flagCrit, What: "disk 97 % full"}, {ID: "root", Level: flagWarn, What: "root 91 % full"}})
	u.cur = lap
	if got := loneRoom(30, 30, 50, 6); got != 0 {
		t.Fatalf("a bar narrower than the +N chip: room %d, want 0", got)
	}
	if got := loneRoom(100, 100, 40, 6); got != 54 {
		t.Fatalf("room %d, want 54", got)
	}
	for _, w := range []int{0, 5, 20, 40} {
		gtx := layout.Context{Ops: new(op.Ops), Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Constraints{Max: image.Pt(w, 1000)}}
		if d := u.flagRow(gtx); d.Size.X < 0 || d.Size.Y < 0 {
			t.Fatalf("width %d: size %v", w, d.Size)
		}
	}
}

// After a stream (re)starts, a tab open or a range change, it has a 3-s grace before "flags paused" shows, with one timed
// wakeup at the grace's end: a stream that goes live within it never shows the line and the charts never move; one still
// not live after it shows the line.
func TestPausedLineGraceOnOpen(t *testing.T) {
	stubKeys(t)
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	srv := u.hosts[0]
	srv.paused.Store(true) // as evalFlags leaves a hidden remote
	r := new(input.Router)
	u.tabBtn[1].Click()
	drawRouted(u, r)
	drawRouted(u, r)
	if u.tab != tabRemote || srv.client.started().IsZero() {
		t.Fatalf("tab %q, stream started %v", u.tab, srv.client.started())
	}
	row := func(now time.Time) int {
		r.WakeupTime()
		gtx := layout.Context{Ops: new(op.Ops), Now: now, Source: r.Source(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Constraints{Max: image.Pt(1900, 1000)}}
		return u.flagRow(gtx).Size.Y
	}
	grace := func(what string, start time.Time) {
		t.Helper()
		end := start.Add(pausedGrace)
		if h := row(start.Add(time.Second)); h != 0 {
			t.Fatalf("%s, in the grace: a flag line %d px tall", what, h)
		}
		if at, ok := r.WakeupTime(); !ok || !at.Equal(end) {
			t.Fatalf("%s: wakeup (%v, %v), want one at the grace's end %v", what, at, ok, end)
		}
		if h := row(end.Add(100 * time.Millisecond)); h < 10 {
			t.Fatalf("%s, after the grace, still not live: a flag line %d px tall", what, h)
		}
	}
	grace("tab open", srv.client.started())

	srv.client.mu.Lock()
	srv.client.startedAt = srv.client.startedAt.Add(-time.Hour) // the tab opened long ago
	srv.client.mu.Unlock()
	if h := row(time.Now()); h < 10 {
		t.Fatalf("long after the start, not live: a flag line %d px tall", h)
	}
	srv.client.Start(86400, 60) // a range click restarts the stream
	grace("range change", srv.client.started())

	srv.client.Stop()
	srv.client.mu.Lock()
	srv.client.state = "live" // live after the grace; the next evaluation has not cleared paused yet
	srv.client.mu.Unlock()
	if h := row(srv.client.started().Add(pausedGrace + time.Second)); h != 0 {
		t.Fatalf("live, paused not yet cleared: a flag line %d px tall", h)
	}
}
