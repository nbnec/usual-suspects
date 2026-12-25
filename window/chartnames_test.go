package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

// namesHarness is the local tab's Overview on a live fake collector session, no demo: its charts draw the golden
// Windows frame's processes, and a chart fetch reaches h as a procs request. now is the frame clock.
type namesHarness struct {
	u     *ui
	s     *srvTab
	p     *procView
	c     *ServerClient
	h     fakeSrv
	r     *input.Router
	wakes *atomic.Int32
	now   time.Time
	t1    int64 // the newest frame's time
}

// goldenReply is the fetch's list: firefox's file description and two group names, every one unlike its comm.
const goldenReply = `,"op":"procs","t":1,"procs":[` +
	`{"pid":1,"start":1,"comm":"firefox.exe","group":"firefox","desc":"Firefox"},` +
	`{"pid":2,"start":2,"comm":"jellyfin.exe","group":"JellyfinServer"},` +
	`{"pid":3,"start":3,"comm":"pwsh.exe","group":"Sample Bot"}]`

func newNamesHarness(t *testing.T, svc map[string]string, svcErr error) *namesHarness {
	t.Helper()
	stubKeys(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	oldSvc := svcNames
	t.Cleanup(func() { svcNames = oldSvc })
	svcNames = func() (map[string]string, error) { return svc, svcErr }
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.lap = newLapCompactor()
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), c)
	n := &namesHarness{u: u, s: u.hosts[1].tab, c: c, r: new(input.Router), wakes: new(atomic.Int32), now: time.Now()}
	n.p = &n.s.proc
	u.invalidate = func() { n.wakes.Add(1) }
	n.s.lview, n.s.byProc = lvOverview, false
	u.tab = tabLocal
	n.draw() // starts the session, and the bands' own fetch on a second launch
	for n.h.Out == nil {
		if h := next(t, ch); readReq(t, h).Series == nil {
			n.h = h
		}
	}
	_, raw := readGolden(t, "series-golden-win.json")
	var g struct {
		Frame map[string]any `json:"frame"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	n.t1 = now
	for i := range 5 {
		g.Frame["t"], g.Frame["seq"] = now-4+int64(i), i+1
		b, _ := json.Marshal(map[string]any{"kind": "frame", "frame": g.Frame})
		fmt.Fprintf(n.h.Out, "%s\n", b)
	}
	for i := 0; ; i++ {
		if v := c.Status(); v.State == "live" && v.FrameCount >= 5 {
			break
		}
		if i == 300 {
			t.Fatalf("session never live: %q", c.Status().State)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return n
}

func (n *namesHarness) draw() {
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: n.now, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(1920, 1048)), Source: n.r.Source()}
	n.u.layout(gtx)
	n.r.Frame(&ops)
}

// charts draws one frame and checks the harness: the I/O stack shows the golden processes.
func (n *namesHarness) charts(t *testing.T) {
	t.Helper()
	n.draw()
	if l := legendOf(n.s, ovIO); !strings.Contains(l, "firefox") {
		t.Fatalf("I/O legend %q: the golden frame is not drawn", l)
	}
}

// fetches is the procs requests the session gets within d.
func (n *namesHarness) fetches(d time.Duration) []reqLine {
	var out []reqLine
	end := time.After(d)
	for {
		select {
		case l := <-n.h.Lines:
			var r reqLine
			if json.Unmarshal([]byte(l), &r) == nil && r.Kind == "procs" {
				out = append(out, r)
			}
		case <-end:
			return out
		}
	}
}

// fetch waits for one procs request.
func (n *namesHarness) fetch(t *testing.T) reqLine {
	t.Helper()
	end := time.After(3 * time.Second)
	for {
		select {
		case l := <-n.h.Lines:
			var r reqLine
			if json.Unmarshal([]byte(l), &r) == nil && r.Kind == "procs" {
				return r
			}
		case <-end:
			t.Fatal("no procs request")
		}
	}
}

// answer replies to r and waits for the fetch's redraw request; it draws nothing.
func (n *namesHarness) answer(t *testing.T, r reqLine, rest string) {
	t.Helper()
	w := n.wakes.Load()
	replyTo(n.h, r.ID, rest)
	for i := 0; n.wakes.Load() == w; i++ {
		if i == 300 {
			t.Fatal("no redraw after the reply")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (n *namesHarness) noFetch(t *testing.T, what string) {
	t.Helper()
	if n.p.namesBusy || len(n.p.namesTried) > 0 || !n.p.namesNext.IsZero() {
		t.Errorf("%s: a fetch started (busy %v, tried %v)", what, n.p.namesBusy, n.p.namesTried)
	}
	if rs := n.fetches(100 * time.Millisecond); len(rs) > 0 {
		t.Errorf("%s: %d procs requests", what, len(rs))
	}
}

// A charts-only session asks for the list once, fills the cache on the UI goroutine and redraws once.
func TestNamesFetchedForCharts(t *testing.T) {
	n := newNamesHarness(t, map[string]string{}, nil)
	n.charts(t)
	r := n.fetch(t)
	w := n.wakes.Load()
	n.answer(t, r, goldenReply)
	if _, ok := n.p.names["firefox/firefox.exe"]; ok {
		t.Fatal("the fetch's goroutine wrote the cache")
	}
	n.draw()
	if got := n.p.names["firefox/firefox.exe"]; got != "Firefox" {
		t.Fatalf("cached %q, want Firefox", got)
	}
	if got := n.u.nameSrc(); got.names["firefox/firefox.exe"] != "Firefox" || got.svc == nil {
		t.Fatalf("nameSrc %+v", got)
	}
	if d := n.wakes.Load() - w; d != 1 {
		t.Fatalf("%d redraws, want 1", d)
	}
	for range 3 {
		n.now = n.now.Add(time.Minute)
		n.draw()
	}
	if rs := n.fetches(200 * time.Millisecond); len(rs) > 0 {
		t.Fatalf("%d more fetches", len(rs))
	}
}

// 50 frames under a moving mouse while the reply is out make no second request, even past the floor with a new key.
func TestNamesFetchOneInFlight(t *testing.T) {
	n := newNamesHarness(t, map[string]string{}, nil)
	n.charts(t)
	r := n.fetch(t)
	for i := range 50 {
		n.now = n.now.Add(2 * time.Second)
		n.p.noteDrawn("New/new.exe", nameProc)
		n.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(300+10*i), 200)})
		n.draw()
	}
	if rs := n.fetches(200 * time.Millisecond); len(rs) > 0 || n.p.namesTried["New/new.exe"] {
		t.Fatalf("%d fetches while one was in flight; the new key asked for: %v", len(rs), n.p.namesTried["New/new.exe"])
	}
	n.answer(t, r, goldenReply)
	n.draw()
}

// Names that no list can teach ("other", "exited", unattributed, a process gone from the list) cost one fetch, none
// after, and the idle window gets no wakeup.
func TestNamesFetchOnceWithSyntheticKeys(t *testing.T) {
	n := newNamesHarness(t, map[string]string{}, nil)
	for _, k := range []string{"other", "exited", "unattributed/x", "Gone/gone.exe"} {
		n.p.noteDrawn(k, nameProc)
	}
	n.charts(t)
	r := n.fetch(t)
	n.answer(t, r, goldenReply)
	n.draw()
	for _, k := range []string{"other", "exited", "unattributed/x"} {
		if n.p.namesTried[k] {
			t.Errorf("synthetic %q was asked for", k)
		}
	}
	if !n.p.namesTried["Gone/gone.exe"] {
		t.Error("the gone process was not asked for")
	}
	n.r.WakeupTime()
	for _, d := range []time.Duration{61 * time.Second, 10 * time.Minute, time.Hour} {
		n.now = n.now.Add(d)
		n.p.noteDrawn("Gone/gone.exe", nameProc)
		n.draw()
		if at, ok := n.r.WakeupTime(); ok {
			t.Fatalf("a wakeup at %v", at)
		}
	}
	if rs := n.fetches(200 * time.Millisecond); len(rs) > 0 {
		t.Fatalf("%d more fetches", len(rs))
	}
}

// A key first drawn 10 s after a fetch waits for the 60-s floor.
func TestNamesFetchTimeFloor(t *testing.T) {
	n := newNamesHarness(t, map[string]string{}, nil)
	n.charts(t)
	t0 := n.now
	n.answer(t, n.fetch(t), goldenReply)
	for _, d := range []time.Duration{10 * time.Second, 59 * time.Second} {
		n.now = t0.Add(d)
		n.p.noteDrawn("New/new.exe", nameProc)
		n.draw()
		if n.p.namesTried["New/new.exe"] {
			t.Fatalf("asked at +%v", d)
		}
	}
	if rs := n.fetches(100 * time.Millisecond); len(rs) > 0 {
		t.Fatalf("%d fetches before the floor", len(rs))
	}
	n.now = t0.Add(60 * time.Second)
	n.p.noteDrawn("New/new.exe", nameProc)
	n.draw()
	n.fetch(t)
	if !n.p.namesTried["New/new.exe"] {
		t.Fatal("the new key was not asked for")
	}
}

// A failed fetch forgets its keys, so they are asked for again once the floor passes.
func TestNamesFetchFailureRetries(t *testing.T) {
	n := newNamesHarness(t, map[string]string{}, nil)
	n.charts(t)
	t0 := n.now
	n.answer(t, n.fetch(t), `,"err":"boom"`)
	n.draw()
	if n.p.namesBusy || n.p.namesTried["firefox/firefox.exe"] {
		t.Fatalf("after the failure: busy %v, tried %v", n.p.namesBusy, n.p.namesTried)
	}
	n.now = t0.Add(30 * time.Second)
	n.draw()
	if rs := n.fetches(100 * time.Millisecond); len(rs) > 0 {
		t.Fatalf("retried at +30 s")
	}
	n.now = t0.Add(60 * time.Second)
	n.draw()
	n.fetch(t)
	if !n.p.namesTried["firefox/firefox.exe"] {
		t.Fatal("the key was not asked for again")
	}
}

// A chart fetch never touches the [Now] list, its diff marks or the action gate.
func TestChartFetchLeavesTable(t *testing.T) {
	n := newNamesHarness(t, map[string]string{}, nil)
	at := time.Unix(1_700_000_000, 0)
	cur := []procRow{{PID: 9, Comm: "nine.exe"}}
	n.p.mu.Lock()
	n.p.reply, n.p.have, n.p.at, n.p.ver = procsReply{T: 7}, true, at, 3
	n.p.mu.Unlock()
	n.p.cur = cur
	n.charts(t)
	n.answer(t, n.fetch(t), goldenReply)
	n.draw()
	n.p.mu.Lock()
	rep, have, gotAt, ver := n.p.reply, n.p.have, n.p.at, n.p.ver
	n.p.mu.Unlock()
	if rep.T != 7 || rep.Rows != nil || !have || !gotAt.Equal(at) || ver != 3 || len(n.p.cur) != 1 || n.p.cur[0].PID != 9 {
		t.Fatalf("table state changed: reply %+v have %v at %v ver %d cur %+v", rep, have, gotAt, ver, n.p.cur)
	}
	if n.p.names["firefox/firefox.exe"] != "Firefox" {
		t.Fatal("the fetch taught nothing")
	}
}

// A failed service-name load keeps its error, so the Processes view still reloads them on its next open.
func TestChartFetchKeepsSvcErr(t *testing.T) {
	errSCM := errors.New("scm closed")
	n := newNamesHarness(t, nil, errSCM)
	n.charts(t)
	n.answer(t, n.fetch(t), goldenReply)
	n.draw()
	n.p.mu.Lock()
	svc, err := n.p.svc, n.p.svcErr
	n.p.mu.Unlock()
	if svc == nil || err != errSCM {
		t.Fatalf("svc %v, err %v", svc, err)
	}
}

func TestNoFetchTechnical(t *testing.T) {
	n := newNamesHarness(t, map[string]string{}, nil)
	n.u.settings.Proc.Names = "technical"
	n.charts(t)
	n.draw()
	n.noFetch(t, "technical")
}

// The window never fetches for the server: its charts note no key, and its tab never runs the hook.
func TestNoFetchOnSrv(t *testing.T) {
	n := newNamesHarness(t, map[string]string{}, nil)
	hel := n.u.hosts[0]
	v := lapView(t, 300, nil)
	hel.tab.demo, hel.tab.demoKey = &v, [2]int64{3600, 1}
	n.u.tab = tabRemote
	n.draw()
	n.draw()
	if len(hel.tab.drawn) == 0 || len(hel.tab.proc.drawn) > 0 {
		t.Fatalf("server: %d charts, noted %v", len(hel.tab.drawn), hel.tab.proc.drawn)
	}
	hel.client = n.c // live, so only the host stops it
	hel.tab.demo = nil
	hel.tab.proc.noteDrawn("firefox/firefox.exe", nameProc)
	var ops op.Ops
	n.u.chartNames(hel, layout.Context{Ops: &ops, Now: n.now})
	if p := &hel.tab.proc; p.namesBusy || len(p.namesTried) > 0 || p.svcNow != nil {
		t.Fatalf("server fetch: busy %v tried %v svc %v", p.namesBusy, p.namesTried, p.svcNow)
	}
	if rs := n.fetches(100 * time.Millisecond); len(rs) > 0 {
		t.Fatalf("%d procs requests", len(rs))
	}
}

func TestNoFetchInDemoOrShot(t *testing.T) {
	t.Run("demo", func(t *testing.T) {
		n := newNamesHarness(t, map[string]string{}, nil)
		v := lapView(t, 300, nil)
		n.s.demo, n.s.demoKey = &v, [2]int64{3600, 1}
		n.charts(t)
		n.draw()
		n.noFetch(t, "demo")
	})
	t.Run("shot", func(t *testing.T) {
		old := settingsReadOnly
		t.Cleanup(func() { settingsReadOnly = old })
		n := newNamesHarness(t, map[string]string{}, nil)
		settingsReadOnly = true
		n.charts(t)
		n.draw()
		n.noFetch(t, "shot")
	})
}

// A side-panel row's name menu on a chart view copies and protects the name the chart fetch taught (Search the web
// reads the same name).
func TestNameMenuUsesLearnedName(t *testing.T) {
	n := newNamesHarness(t, map[string]string{}, nil)
	n.charts(t)
	n.answer(t, n.fetch(t), goldenReply)
	n.now = time.Now()
	n.draw()
	n.s.pinT = n.t1 // the pin makes the side panel list the processes
	n.draw()
	i := sideRowMenu(t, n.u, n.s, n.r, focusProc)
	key := n.s.rowName[i]
	_, comm := cutKind(key)
	want := n.p.names[key]
	if want == "" || want == comm {
		t.Fatalf("row %q: learned %q", key, want)
	}
	if h := rowMenuHeader(procRowView{Friendly: want, Tech: comm}); n.u.mn.header != h {
		t.Fatalf("header %q, want %q", n.u.mn.header, h)
	}
	items := n.u.mn.levels[0].items
	takePrivate()
	pickItem(t, n.u, n.r, "Copy name")
	if got := waitPrivate(t, n.u, n.r); got != want {
		t.Fatalf("Copy name copied %q, want %q", got, want)
	}
	pickOf(t, items, "Add to protected programs").Do()
	if p := n.u.settings.Protected; len(p) != 1 || p[0] != want {
		t.Fatalf("protected %q, want %q", p, want)
	}
}
