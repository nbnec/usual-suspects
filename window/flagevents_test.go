package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"usualsuspects/ui/chart"
)

// evalSecs runs the window's evaluation once a second over [from, to].
func evalSecs(u *ui, from, to int64) {
	for now := from; now <= to; now++ {
		u.evalFlags(now)
	}
}

func kindsOf(es []serverEvent) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Kind)
	}
	return out
}

// With default settings (no alert folder, no Windows notification) the notifier sends nothing, and this computer's flags
// still become events: a raise, a rise to Critical and, 200 s after the flag left the list, a clear dated at the first
// evaluation without it. A fall to Warning and a flag back within 200 s are checked on the tracker itself.
func TestFlagEventsWithoutNotifier(t *testing.T) {
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	if u.notify.dir != "" || u.notify.os {
		t.Fatalf("default settings: notifier folder %q, Windows notification %v", u.notify.dir, u.notify.os)
	}
	lap := u.hosts[1]
	lap.client.state = "collector down since 12:00" // the collector flag: Warning past 60 s, Critical past 600 s
	evalSecs(u, 1000, 1700)
	got := lap.tab.flagLog.all()
	if len(got) != 2 || got[0].Kind != "flag-warning" || got[1].Kind != "flag-critical" {
		t.Fatalf("after 700 s down: %v", kindsOf(got))
	}
	if got[0].T != 1061 || !strings.HasPrefix(got[0].Text, "stream not live for 1 min 1 s") {
		t.Errorf("raise %+v", got[0])
	}
	if !strings.HasPrefix(got[1].Text, "raised to Critical: stream not live for 10 min") || got[1].T != 1601 {
		t.Errorf("rise %+v", got[1])
	}
	lap.client.state = "live"
	evalSecs(u, 1701, 1900) // 199 s since the first evaluation without it
	if n := len(lap.tab.flagLog.all()); n != 2 {
		t.Fatalf("cleared before 200 s: %v", kindsOf(lap.tab.flagLog.all()))
	}
	u.evalFlags(1901)
	got = lap.tab.flagLog.all()
	if len(got) != 3 || got[2] != (serverEvent{T: 1701, Kind: "flag-clear", Text: "recovered: " + got[0].Text}) {
		t.Fatalf("clear %+v", got)
	}

	seen := map[string]flagSeen{}
	crit := redFlag{ID: "commit", Level: flagCrit, Since: 50, What: "commit 96 % of limit"}
	warn := redFlag{ID: "commit", Level: flagWarn, Since: 80, What: "commit 88 % of limit"}
	if es := flagEvents(seen, []redFlag{crit}, flagSettings{}, 100, false); len(es) != 1 || es[0] != (serverEvent{50, "flag-critical", "commit 96 % of limit"}) {
		t.Fatalf("critical raise %+v", es)
	}
	if es := flagEvents(seen, []redFlag{warn}, flagSettings{}, 101, false); len(es) != 1 || es[0] != (serverEvent{80, "flag-warning", "lowered to Warning: commit 88 % of limit"}) {
		t.Fatalf("fall %+v", es)
	}
	for now := int64(102); now < 301; now++ { // gone 199 s, then back: flapping is no clear and no second raise
		if es := flagEvents(seen, nil, flagSettings{}, now, false); len(es) != 0 {
			t.Fatalf("at %d, gone since 102: %+v", now, es)
		}
	}
	if es := flagEvents(seen, []redFlag{warn}, flagSettings{}, 301, false); len(es) != 0 {
		t.Fatalf("back within 200 s: %+v", es)
	}
	flagEvents(seen, nil, flagSettings{}, 302, false)
	if es := flagEvents(seen, nil, flagSettings{}, 502, false); len(es) != 1 || es[0] != (serverEvent{302, "flag-clear", "recovered: commit 96 % of limit"}) {
		t.Fatalf("clear after flapping %+v", es)
	}
}

// A flag standing before and after a sleep is one raise: the 30-min gap has no evaluation to count as absence, and the
// list empty for about 180 s after the resume (no flags for 120 s, then a 60-s hold) is under 200 s.
func TestFlagEventsAcrossSleep(t *testing.T) {
	seen := map[string]flagSeen{}
	f := redFlag{ID: "disk.D", Level: flagWarn, Since: 900, What: "disk D: 8 % free"}
	if es := flagEvents(seen, []redFlag{f}, flagSettings{}, 1000, false); len(es) != 1 {
		t.Fatalf("raise %+v", es)
	}
	f2 := f
	f2.Since = 2800 // the evaluator raises it anew after the resume
	if es := flagEvents(seen, []redFlag{f2}, flagSettings{}, 2800, false); len(es) != 0 {
		t.Fatalf("listed across a 30-min gap: %+v", es)
	}
	for now := int64(2801); now < 2981; now++ {
		if es := flagEvents(seen, nil, flagSettings{}, now, false); len(es) != 0 {
			t.Fatalf("at %d after the resume: %+v", now, es)
		}
	}
	f2.Since = 2981
	if es := flagEvents(seen, []redFlag{f2}, flagSettings{}, 2981, false); len(es) != 0 {
		t.Fatalf("back after the resume hold: %+v", es)
	}
}

// Info flags are not events; a flag turned off in Settings is forgotten without a "recovered".
func TestFlagEventsSkipInfoAndOff(t *testing.T) {
	seen := map[string]flagSeen{}
	info := redFlag{ID: "offline", Level: flagInfo, Since: 10, What: "no internet"}
	commit := redFlag{ID: "commit", Level: flagWarn, Since: 10, What: "commit 84 % of limit"}
	if es := flagEvents(seen, []redFlag{info, commit}, flagSettings{}, 20, false); len(es) != 1 || es[0].Kind != "flag-warning" {
		t.Fatalf("info and warning: %+v", es)
	}
	off := flagSettings{Off: []string{"commit"}}
	for now := int64(21); now < 400; now++ {
		if es := flagEvents(seen, nil, off, now, false); len(es) != 0 {
			t.Fatalf("turned off, at %d: %+v", now, es)
		}
	}
	if len(seen) != 0 {
		t.Fatalf("still tracked: %+v", seen)
	}
}

// The log keeps the newest 1,000 events, and every add moves its version.
func TestFlagEventsBounded(t *testing.T) {
	var l flagLog
	for i := range 1005 {
		l.add(serverEvent{T: int64(i), Kind: "flag-warning", Text: "x"})
	}
	got := l.all()
	if len(got) != 1000 {
		t.Fatalf("len %d, ver %d", len(got), l.ver.Load())
	}
	if got[0].T != 5 || got[999].T != 1004 || l.ver.Load() != 1005 {
		t.Fatalf("len %d first %d last %d ver %d", len(got), got[0].T, got[len(got)-1].T, l.ver.Load())
	}
	got[0].T = -1
	if l.all()[0].T != 5 {
		t.Fatal("all shares the log")
	}
}

// Only this computer's tab has a flag log (started on the injected clock); its events join this computer's data after every
// build, and a new event rebuilds it; the server's data never carries them.
func TestFlagEventsLocalOnly(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	old := wallNow
	wallNow = func() time.Time { return at }
	t.Cleanup(func() { wallNow = old })
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	srv, lap := u.hosts[0].tab, u.hosts[1].tab
	if srv.flagLog != nil || lap.flagLog == nil || !lap.flagLog.start.Equal(at) {
		t.Fatalf("server log %v, local log %v", srv.flagLog, lap.flagLog)
	}
	v := lapView(t, 10, nil)
	e1 := serverEvent{T: v.Frames[2].T, Kind: "flag-warning", Text: "commit 84 % of limit"}
	lap.flagLog.add(e1)
	lap.prepare(v, chart.Axis{})
	srv.prepare(v, chart.Axis{})
	if !hasEvent(lap.data.Events, e1) || hasKindPrefix(srv.data.Events, "flag-") {
		t.Fatalf("local events %v, the server events %v", kindsOf(lap.data.Events), kindsOf(srv.data.Events))
	}
	if srv.key.flags != 0 {
		t.Fatalf("server key carries a flag version %d", srv.key.flags)
	}
	e2 := serverEvent{T: v.Frames[1].T, Kind: "flag-clear", Text: "recovered: commit 84 % of limit"}
	lap.flagLog.add(e2)
	lap.prepare(v, chart.Axis{}) // no new frame: the log's version alone rebuilds
	if !hasEvent(lap.data.Events, e2) || lap.key.flags != 2 {
		t.Fatalf("after a second event: %v, key %+v", lap.data.Events, lap.key)
	}
	for i := 1; i < len(lap.data.Events); i++ {
		if lap.data.Events[i].T < lap.data.Events[i-1].T {
			t.Fatalf("events not sorted: %+v", lap.data.Events)
		}
	}
}

// Flag events never enter the client's frames or ring: the flags (and startError) read those, so an event the window
// made can't feed back into an evaluation.
func TestFlagEventsDontFeedFlags(t *testing.T) {
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	lap := u.hosts[1]
	v := lapView(t, 10, nil)
	lap.client.frames = v.Frames
	lap.tab.flagLog.add(serverEvent{T: v.Frames[3].T, Kind: "flag-critical", Text: "disk D: 2 % free"})
	lap.tab.prepare(lap.client.TailView(flagTail), chart.Axis{})
	if !hasKindPrefix(lap.tab.data.Events, "flag-") {
		t.Fatalf("not merged: %v", kindsOf(lap.tab.data.Events))
	}
	for _, f := range lap.client.TailView(flagTail).Frames {
		if hasKindPrefix(f.Events, "flag-") {
			t.Fatalf("frame %d holds %v", f.T, kindsOf(f.Events))
		}
	}
	for _, f := range v.Frames {
		if hasKindPrefix(f.Events, "flag-") {
			t.Fatalf("view frame %d holds %v", f.T, kindsOf(f.Events))
		}
	}
}

// Flag events are status, not data: fixed status colours, not hashed ones.
func TestFlagEventColours(t *testing.T) {
	for kind, want := range map[string]any{"flag-warning": darkTok.Warn, "flag-critical": darkTok.Crit, "flag-clear": darkTok.Text3} {
		if got := ColourFor(kind); got != want {
			t.Errorf("%s: %v, want %v", kind, got, want)
		}
	}
}

func hasEvent(es []serverEvent, e serverEvent) bool {
	for _, x := range es {
		if x == e {
			return true
		}
	}
	return false
}

func hasKindPrefix(es []serverEvent, p string) bool {
	for _, e := range es {
		if strings.HasPrefix(e.Kind, p) {
			return true
		}
	}
	return false
}

// lapRig drives the window's evaluation on the local client's own frames, one frame and one evaluation a second.
type lapRig struct {
	*flagRig
	u   *ui
	now int64
}

func newLapRig(t *testing.T) *lapRig {
	r := &lapRig{flagRig: newFlagRig(t, true)}
	r.u = testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	r.u.hosts[1].client.state = "live"
	r.now = r.t0 - 1
	return r
}

// live adds secs frames shaped by mod, evaluating after each.
func (r *lapRig) live(secs int, mod func(f *serverFrame, sec int)) {
	c := r.u.hosts[1].client
	c.state = "live"
	for range secs {
		r.now++
		r.skip = r.now - r.t0 - int64(len(r.frames))
		f := r.base(len(r.frames))
		if mod != nil {
			mod(&f, len(r.frames))
		}
		r.frames = append(r.frames, f)
		c.frames = r.frames
		r.u.evalFlags(r.now)
	}
}

// gap evaluates secs seconds in state with no frames (a stream down); state "" evaluates nothing (a sleep).
func (r *lapRig) gap(secs int, state string) {
	if state == "" {
		r.now += int64(secs)
		return
	}
	r.u.hosts[1].client.state = state
	for range secs {
		r.now++
		r.u.evalFlags(r.now)
	}
}

func (r *lapRig) events() []serverEvent { return r.u.hosts[1].tab.flagLog.all() }

// The window's own evaluation across a sleep: the flag stands before it, the resume event empties the list for 120 s
// and the hold brings it back 60 s later. One raise, no clear.
func TestFlagEventsAcrossSleepEvaluated(t *testing.T) {
	r := newLapRig(t)
	r.live(100, commitPct(95))
	if es := r.events(); len(es) != 1 || es[0].Kind != "flag-critical" {
		t.Fatalf("before the sleep: %+v", es)
	}
	r.gap(1800, "")
	resumed := false
	r.live(400, func(f *serverFrame, sec int) {
		commitPct(95)(f, sec)
		if !resumed {
			f.Events, resumed = []serverEvent{{T: f.T, Kind: "sleep-resume", Text: "resumed"}}, true
		}
	})
	if f := findFlag(r.u.hosts[1].flagList(), "commit"); f == nil {
		t.Fatal("the flag never came back after the resume")
	}
	if es := r.events(); len(es) != 1 {
		t.Fatalf("across the sleep: %+v", es)
	}
}

// While the data can't show a flag (the stream down: only the collector verdict is listed), its absence is not counted:
// 300 s down is no "recovered" and no second raise; the collector flag itself raises and clears as any flag.
func TestFlagEventsFrozenWhileStale(t *testing.T) {
	r := newLapRig(t)
	disk := func(f *serverFrame, sec int) { f.Win.Drives = []serverDrive{{Root: `D:\`, Free: 4e9, Total: 100e9}} }
	r.live(100, disk)
	es := r.events()
	if len(es) != 1 || es[0].Kind != "flag-critical" {
		t.Fatalf("raise %+v", es)
	}
	raise := es[0]
	r.gap(300, "collector down since 12:00")
	r.live(400, disk)
	if f := findFlag(r.u.hosts[1].flagList(), "disk.D"); f == nil {
		t.Fatal("the disk flag never came back")
	}
	for _, e := range r.events() {
		if e != raise && (strings.Contains(e.Text, raise.Text) || e.Kind == "flag-critical" && !strings.Contains(e.Text, "stream not live")) {
			t.Fatalf("disk flag across 300 s down: %+v", r.events())
		}
	}

	seen := map[string]flagSeen{}
	d := redFlag{ID: "disk.D", Level: flagCrit, Since: 10, What: "disk D: 4 % free"}
	flagEvents(seen, []redFlag{d}, flagSettings{}, 10, false)
	for now := int64(11); now < 400; now++ {
		if es := flagEvents(seen, nil, flagSettings{}, now, true); len(es) != 0 {
			t.Fatalf("stale at %d: %+v", now, es)
		}
	}
	for now := int64(400); now < 599; now++ { // absence counts from the first evaluation that can show it
		if es := flagEvents(seen, nil, flagSettings{}, now, false); len(es) != 0 {
			t.Fatalf("live again at %d: %+v", now, es)
		}
	}
	if es := flagEvents(seen, nil, flagSettings{}, 600, false); len(es) != 1 || es[0].T != 400 {
		t.Fatalf("clear after 200 live s: %+v", es)
	}
}

// Job flags are not evaluated while the internet is down (the offline Info flag is listed): no "recovered" for them then.
func TestFlagEventsJobsFrozenOffline(t *testing.T) {
	seen := map[string]flagSeen{}
	job := redFlag{ID: "job.backup", Level: flagWarn, Since: 10, What: "backup running 3x its usual time"}
	disk := redFlag{ID: "disk.D", Level: flagWarn, Since: 10, What: "disk D: 8 % free"}
	offline := redFlag{ID: "offline", Level: flagInfo, Since: 20, What: "no internet; job flags are paused"}
	flagEvents(seen, []redFlag{job, disk}, flagSettings{}, 10, false)
	var got []serverEvent
	for now := int64(11); now < 400; now++ {
		got = append(got, flagEvents(seen, []redFlag{offline}, flagSettings{}, now, false)...)
	}
	if len(got) != 1 || got[0].Text != "recovered: disk D: 8 % free" {
		t.Fatalf("offline 390 s: %+v", got)
	}
	if _, ok := seen["job.backup"]; !ok {
		t.Fatal("job flag forgotten while offline")
	}
}
