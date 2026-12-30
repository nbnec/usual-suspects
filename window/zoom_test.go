package main

import (
	"encoding/json"
	"fmt"
	"image"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"weak"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"usualsuspects/ui/chart"
)

const zt0 = int64(1_800_000_000)

// liveZoomClient is a live fake session with no wait between chunks.
func liveZoomClient(t *testing.T) (*ServerClient, fakeSrv) {
	t.Helper()
	c, h := liveClient(t)
	c.rangeGap = time.Millisecond
	return c, h
}

// zoomUI is the remote tab on a fake session, on air: one live frame arrived. The launcher stays in reach for reconnects.
func zoomUI(t *testing.T) (*ui, *srvTab, *ServerClient, fakeSrv, chan fakeSrv) {
	t.Helper()
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.rangeGap = time.Millisecond
	u := testUI(t, c, newServerClientWith(noLaunch, ""))
	u.tab = tabRemote
	u.hosts[0].tab = newSrvTab(3600)
	u.hosts[0].asked = true // these tests pin the zoom's requests: no maskrules among them
	drawFrames(u, 1)
	return u, u.hosts[0].tab, c, goLive(t, c, ch), ch
}

// goLive takes the next stream launch and sends it one live frame.
func goLive(t *testing.T, c *ServerClient, ch chan fakeSrv) fakeSrv {
	t.Helper()
	h := streamLaunch(t, ch)
	nextLine(t, h) // the clock line: stdin is published
	io.WriteString(h.Out, frameLine(c.Status().LastSeq+1, time.Now().Unix()))
	waitFor(t, c, "live", func(v ServerView) bool { return v.State == "live" })
	return h
}

func waitZoom(t *testing.T, z *zoom, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		z.mu.Lock()
		yes := ok()
		z.mu.Unlock()
		if yes {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// serve answers a request with one frame per second of [a, b] and its reply.
func serve(h fakeSrv, id uint32, a, b int64) {
	for x := a; x <= b; x++ {
		io.WriteString(h.Out, rframeLine(id, 1, x))
	}
	replyTo(h, id, fmt.Sprintf(`,"op":"range","n":%d`, b-a+1))
}

func noRequest(t *testing.T, h fakeSrv, d time.Duration) {
	t.Helper()
	for end := time.After(d); ; {
		select {
		case l := <-h.Lines:
			if !strings.Contains(l, `"clock"`) {
				t.Fatalf("unexpected request %q", l)
			}
		case <-end:
			return
		}
	}
}

func viewTs(z *zoom) []int64 {
	var ts []int64
	for _, f := range z.view().Frames {
		ts = append(ts, f.T)
	}
	return ts
}

// ringData: 6 h of 1-min buckets, then the last hour at 1 s, ending at now.
func ringData(now int64) *serverData {
	d := &serverData{}
	for t := now - 21600; t < now-3600; t += 60 {
		d.Ts, d.Step = append(d.Ts, t), append(d.Step, 60)
	}
	for t := now - 3600; t <= now; t++ {
		d.Ts, d.Step = append(d.Ts, t), append(d.Step, 1)
	}
	return d
}

func TestChooseZoom(t *testing.T) {
	now := zt0
	d := ringData(now)
	for _, c := range []struct {
		name     string
		d        *serverData
		from, to int64
		want     zoomMode
	}{
		{"300 s in the ring", d, now - 600, now - 300, zoomCrop},
		{"the ring's oldest second", d, now - 3600, now - 3000, zoomCrop},
		{"300 s from yesterday", d, now - 86400, now - 86100, zoomFetch},
		{"2 h", d, now - 9000, now - 1800, zoomCrop},
		{"8 d old", d, now - 8*86400, now - 8*86400 + 300, zoomCrop},
		{"3600 s partly in the ring", d, now - 5000, now - 1400, zoomFetch},
		{"3601 s", d, now - 86400, now - 86400 + 3601, zoomCrop},
		{"at the age limit", d, now - zoomMaxAge, now - zoomMaxAge + 300, zoomFetch},
		{"past the age limit", d, now - zoomMaxAge - 1, now - zoomMaxAge + 299, zoomCrop},
		{"no data yet", nil, now - 600, now - 300, zoomFetch},
		{"empty data", &serverData{}, now - 600, now - 300, zoomFetch},
	} {
		if got := chooseZoom(c.d, c.from, c.to, now); got != c.want {
			t.Errorf("%s: mode %d, want %d", c.name, got, c.want)
		}
	}
}

func TestZoomChunks(t *testing.T) {
	check := func(from, to int64, n int) {
		t.Helper()
		cs := zoomChunks(from, to)
		if len(cs) != n {
			t.Fatalf("%d..%d: %d chunks %v, want %d", from, to, len(cs), cs, n)
		}
		want := from
		for _, c := range cs {
			if c[0] != want || c[1] <= c[0] || c[1]-c[0] > zoomChunk {
				t.Fatalf("%d..%d: chunk %v after %d", from, to, c, want)
			}
			want = c[1] + 1
		}
		if want != to+1 {
			t.Fatalf("%d..%d: chunks end at %d", from, to, want-1)
		}
	}
	check(zt0, zt0+3600, 12)
	check(zt0, zt0+90, 1)
	check(zt0, zt0+300, 1)
	check(zt0, zt0+299, 1)
	check(zt0, zt0+301, 2)
	check(zt0, zt0+1, 1)
	check(zt0, zt0+600, 2) // the tail of the 2nd chunk folds
}

func TestZoomAxis(t *testing.T) {
	for _, c := range []struct {
		from, to int64
		w        int
		step     int64
	}{{zt0 + 7, zt0 + 307, 1500, 1}, {zt0 + 1, zt0 + 3601, 1500, 1}, {zt0 + 13, zt0 + 7213, 1500, 60}, {zt0 + 3, zt0 + 3003, 1500, 1}, {zt0, zt0 + 1, 1500, 1}, {zt0, zt0 + 300, 1500, 1}, {zt0, zt0 + 7200, 1500, 60}} {
		a := zoomAxis(c.from, c.to, 56, 56+c.w, c.step)
		span := c.to - c.from
		if a.T0 > c.from || a.T1 < c.to || a.T0%a.Bin != 0 || a.T1%a.Bin != 0 || a.Bin%c.step != 0 {
			t.Errorf("%+v: axis %+v", c, a)
		}
		if a.T1-a.T0 >= span+2*a.Bin {
			t.Errorf("%+v: axis %+v is 2 bins over the span", c, a)
		}
		if a.T1-a.T0 > int64(c.w)*a.Bin {
			t.Errorf("%+v: axis %+v has two bin starts in a column", c, a)
		}
		if x := a.BinCol(c.to); x < 0 || x >= c.w {
			t.Errorf("%+v: the frame at to is off screen, column %d", c, x)
		}
		if a.T1-a.T0 >= int64(c.w) { // X(T(x)) == x needs a second per column; a narrower span is the other round trip
			for x := a.X0; x < a.X1; x++ {
				if got := a.X(a.T(x)); got != x {
					t.Fatalf("%+v: X(T(%d)) = %d", c, x, got)
				}
			}
		} else {
			for s := a.T0; s < a.T1; s++ {
				if got := a.T(a.X(s)); got != s {
					t.Fatalf("%+v: T(X(%d)) = %d", c, s, got)
				}
			}
		}
	}
	if a := zoomAxis(zt0, zt0+60, 56, 56, 1); a.T1 <= a.T0 {
		t.Fatalf("no width: %+v", a)
	}
}

func TestZoomFetchFillsView(t *testing.T) {
	c, h := liveZoomClient(t)
	io.WriteString(h.Out, frameLine(5, zt0+5000))
	before := waitFor(t, c, "a live frame", func(v ServerView) bool { return len(v.Frames) == 1 })
	s := newSrvTab(3600)
	s.zoomTo(c, zt0, zt0+599, zt0+5000) // 2 chunks
	z := s.zoom
	if z == nil || z.mode != zoomFetch {
		t.Fatalf("zoom %+v", z)
	}
	r := nextReq(t, h)
	if r.Kind != "range" || r.From != zt0 || r.To != zt0+299 {
		t.Fatalf("first chunk %+v", r)
	}
	serve(h, r.ID, zt0, zt0+1)
	r = nextReq(t, h)
	if r.From != zt0+300 || r.To != zt0+599 {
		t.Fatalf("second chunk %+v", r)
	}
	serve(h, r.ID, zt0+300, zt0+301)
	waitZoom(t, z, "done", func() bool { return z.done && !z.running })
	if ts := viewTs(z); !slices.Equal(ts, []int64{zt0, zt0 + 1, zt0 + 300, zt0 + 301}) {
		t.Fatalf("view %v", ts)
	}
	v := z.view()
	if v.FrameCount != 4 || v.Frames[0].pre == nil {
		t.Fatalf("view %+v", v)
	}
	if a := c.Snapshot(); len(a.Frames) != 1 || a.LastSeq != before.LastSeq || a.FrameCount != before.FrameCount {
		t.Fatalf("the ring moved: %d frames, seq %d", len(a.Frames), a.LastSeq)
	}
	if z.progress() != "" {
		t.Fatalf("progress %q", z.progress())
	}
}

func TestZoomFetchEmptyChunkAdvances(t *testing.T) {
	c, h := liveZoomClient(t)
	s := newSrvTab(3600)
	s.zoomTo(c, zt0, zt0+599, zt0+5000)
	z := s.zoom
	serve(h, nextReq(t, h).ID, 1, 0) // n 0
	waitZoom(t, z, "next", func() bool { return z.next == zt0+300 })
	r := nextReq(t, h)
	serve(h, r.ID, zt0+400, zt0+400)
	waitZoom(t, z, "done", func() bool { return z.done })
	if z.err != "" || len(viewTs(z)) != 1 || z.progress() != "" {
		t.Fatalf("err %q, frames %v, progress %q", z.err, viewTs(z), z.progress())
	}
	s.zoomTo(c, zt0+1000, zt0+1599, zt0+5000) // not inside the first: a new zoom
	z = s.zoom
	serve(h, nextReq(t, h).ID, 1, 0)
	serve(h, nextReq(t, h).ID, 1, 0)
	waitZoom(t, z, "done", func() bool { return z.done })
	if got := z.progress(); got != "no data in this span" {
		t.Fatalf("progress %q", got)
	}
}

func TestZoomResumesAfterStop(t *testing.T) {
	u, s, c, h, ch := zoomUI(t)
	now := time.Now().Unix()
	from := now - 3000
	s.zoomTo(c, from, from+599, now)
	z := s.zoom
	serve(h, nextReq(t, h).ID, from, from+299)
	r := nextReq(t, h) // chunk 2 is out when the session ends
	h.Out.Close()
	waitZoom(t, z, "the pause", func() bool { return !z.running })
	if z.done || z.err != "" || z.next != from+300 || r.From != from+300 {
		t.Fatalf("done %v err %q next %d", z.done, z.err, z.next-from)
	}
	h = goLive(t, c, ch)
	z.tried = time.Now()
	drawFrames(u, 1)
	noRequest(t, h, 50*time.Millisecond) // 5 s since the last attempt have not passed
	z.tried = time.Time{}
	drawFrames(u, 1)
	r = nextReq(t, h)
	if r.From != from+300 || r.To != from+599 {
		t.Fatalf("resumed at %+v", r)
	}
	serve(h, r.ID, from+300, from+599)
	waitZoom(t, z, "done", func() bool { return z.done && !z.running })
	if ts := viewTs(z); len(ts) != 600 || ts[0] != from || ts[599] != from+599 {
		t.Fatalf("%d frames", len(ts))
	}
}

func TestZoomNoRestartWithoutLiveClient(t *testing.T) {
	c := newServerClientWith(noLaunch, "")
	s := newSrvTab(3600)
	s.zoomTo(c, zt0, zt0+599, zt0+5000)
	z := s.zoom
	waitZoom(t, z, "the pause", func() bool { return !z.running })
	z.tried = time.Time{}
	z.resume(c, false)
	if !z.tried.IsZero() {
		t.Fatal("restarted without a live client")
	}
	z.resume(c, true)
	if z.tried.IsZero() {
		t.Fatal("not restarted on a live client")
	}
}

func TestZoomRefusalStops(t *testing.T) {
	c, h := liveZoomClient(t)
	s := newSrvTab(3600)
	s.zoomTo(c, zt0, zt0+599, zt0+5000)
	z := s.zoom
	serve(h, nextReq(t, h).ID, zt0, zt0+9)
	const text = "range: outside the 7-day per-second history"
	replyTo(h, nextReq(t, h).ID, `,"op":"range","err":"`+text+`"`)
	waitZoom(t, z, "done", func() bool { return z.done && !z.running })
	if z.progress() != text {
		t.Fatalf("progress %q", z.progress())
	}
	if len(viewTs(z)) != 10 {
		t.Fatalf("the chart lost what it had: %d frames", len(viewTs(z)))
	}
	z.tried = time.Time{}
	z.resume(c, true)
	noRequest(t, h, 50*time.Millisecond)
}

// Silence ends the fetch with the reason shown, and nothing asks again.
func TestZoomNoReplyEndsIt(t *testing.T) {
	if c := newServerClientWith(noLaunch, ""); c.rangeWait != 60*time.Second {
		t.Fatalf("rangeWait %v", c.rangeWait)
	}
	c, h := liveZoomClient(t)
	c.rangeWait = 30 * time.Millisecond
	s := newSrvTab(3600)
	s.zoomTo(c, zt0, zt0+599, zt0+5000)
	z := s.zoom
	nextReq(t, h)
	waitZoom(t, z, "done", func() bool { return z.done && !z.running })
	const text = "no reply from the collector (overloaded, or an older build)"
	if z.progress() != text || !strings.Contains(s.zoomNote(), text) {
		t.Fatalf("progress %q, note %q", z.progress(), s.zoomNote())
	}
	z.tried = time.Time{}
	z.resume(c, true)
	noRequest(t, h, 50*time.Millisecond)
}

// A collector busy past the retries pauses the fetch: no error, and resume asks for the same chunk.
func TestZoomBusyPauses(t *testing.T) {
	c, h := liveZoomClient(t)
	s := newSrvTab(3600)
	s.zoomTo(c, zt0, zt0+599, zt0+5000)
	z := s.zoom
	for range 6 {
		replyTo(h, nextReq(t, h).ID, `,"op":"range","err":"busy: one request at a time"`)
	}
	waitZoom(t, z, "the pause", func() bool { return !z.running })
	if z.done || z.err != "" || z.next != zt0 {
		t.Fatalf("done %v err %q next %d", z.done, z.err, z.next-zt0)
	}
	z.tried = time.Time{}
	z.resume(c, true)
	if r := nextReq(t, h); r.From != zt0 {
		t.Fatalf("resumed at %+v", r)
	}
}

func TestZoomPausesOnTabHide(t *testing.T) {
	u, s, c, h, ch := zoomUI(t)
	now := time.Now().Unix()
	from := now - 3000
	s.zoomTo(c, from, from+599, now)
	z := s.zoom
	r := nextReq(t, h)
	io.WriteString(h.Out, rframeLine(r.ID, 1, from))
	waitZoom(t, z, "a frame", func() bool { return len(z.frames) == 1 })
	u.tab = tabNetwork
	drawFrames(u, 1)
	waitZoom(t, z, "the pause", func() bool { return !z.running })
	if z.done || z.err != "" || z.next != from {
		t.Fatalf("done %v err %q next %d", z.done, z.err, z.next-from)
	}
	if s.zoom != z {
		t.Fatal("a tab hide discarded the zoom")
	}
	u.tab = tabRemote
	drawFrames(u, 1)
	h = goLive(t, c, ch)
	z.tried = time.Time{}
	u.hosts[0].asked = true // the hide reset it
	drawFrames(u, 1)
	r = nextReq(t, h)
	if r.From != from {
		t.Fatalf("resumed at %+v", r)
	}
	serve(h, r.ID, from, from+299)
	r = nextReq(t, h)
	serve(h, r.ID, from+300, from+599)
	waitZoom(t, z, "done", func() bool { return z.done })
	if len(viewTs(z)) != 600 {
		t.Fatalf("%d frames: the second that arrived twice must replace", len(viewTs(z)))
	}
}

// A tab hide between chunks ends the wait too: only the cancel can, no request is in flight to fail.
func TestZoomPausesDuringTheGap(t *testing.T) {
	u, s, c, h, _ := zoomUI(t)
	c.rangeGap = time.Hour
	now := time.Now().Unix()
	s.zoomTo(c, now-3000, now-2401, now)
	z := s.zoom
	serve(h, nextReq(t, h).ID, now-3000, now-3000)
	waitZoom(t, z, "chunk 1", func() bool { return z.next == now-2700 })
	u.tab = tabNetwork
	drawFrames(u, 1)
	waitZoom(t, z, "the pause", func() bool { return !z.running })
}

// TestZoomHoldsSlimLists: a slim frame's kept lists are filled from the frames before it, so the series run on.
func TestZoomHoldsSlimLists(t *testing.T) {
	z := &zoom{comp: newLapCompactor(), next: 0}
	base := (zt0/60 + 1) * 60
	z.sink(&serverFrame{T: base, Win: &serverWin{Known: []serverKnown{{Name: "hiberfil", Bytes: 7}}}})
	z.sink(&serverFrame{T: base + 1, Win: &serverWin{}})
	d := buildData(z.view(), false)
	c := d.Series["win.known.hiberfil"]
	if c == nil || len(c.Mean) != 2 || c.Mean[1] != 7 {
		t.Fatalf("series %+v", c)
	}
}

// TestZoomWaitsOutTheRateLimit: the next chunk leaves only after the gap, which runs from the previous reply.
func TestZoomWaitsOutTheRateLimit(t *testing.T) {
	if c := newServerClientWith(noLaunch, ""); c.rangeGap != 2*time.Second {
		t.Fatalf("rangeGap %v", c.rangeGap)
	}
	c, h := liveClient(t)
	c.rangeGap = 150 * time.Millisecond
	s := newSrvTab(3600)
	s.zoomTo(c, zt0, zt0+599, zt0+5000)
	r := nextReq(t, h)
	start := time.Now()
	replyTo(h, r.ID, `,"op":"range","n":0`)
	nextReq(t, h)
	if d := time.Since(start); d < 140*time.Millisecond {
		t.Fatalf("next chunk after %v", d)
	}
}

func TestZoomSinkRules(t *testing.T) {
	z := &zoom{comp: newLapCompactor(), next: zt0 + 300}
	add := func(ts int64, cpu float64) {
		f := serverFrame{T: ts}
		f.Self.CPU = cpu
		z.sink(&f)
	}
	add(zt0+299, 1) // before next: a resume's leftover
	add(zt0+300, 1)
	add(zt0+302, 1)
	add(zt0+301, 1)
	add(zt0+300, 2) // a duplicate replaces
	ts := viewTs(z)
	if !slices.Equal(ts, []int64{zt0 + 300, zt0 + 301, zt0 + 302}) {
		t.Fatalf("frames %v", ts)
	}
	if z.frames[0].Self.CPU != 2 {
		t.Fatalf("the duplicate did not replace: %v", z.frames[0].Self.CPU)
	}
}

// TestZoomViewIsASnapshot: a frame replaced by the sink never reaches a view the UI already holds, and the view holds
// its frames and name table from one moment.
func TestZoomViewIsASnapshot(t *testing.T) {
	z := &zoom{comp: newLapCompactor(), next: zt0}
	z.sink(&serverFrame{T: zt0})
	v := z.view()
	if a := z.view(); &a.Frames[0] != &v.Frames[0] {
		t.Fatal("view not cached by len(frames)")
	}
	if len(v.Names) != len(z.comp.names) || cap(v.Names) != len(v.Names) {
		t.Fatalf("names %d cap %d, table %d", len(v.Names), cap(v.Names), len(z.comp.names))
	}
	f := serverFrame{T: zt0}
	f.Self.CPU = 9
	z.sink(&f)
	if v.Frames[0].Self.CPU != 0 {
		t.Fatal("the sink wrote into a view the UI holds")
	}
}

func TestEscLeavesZoom(t *testing.T) {
	c, h := liveZoomClient(t)
	s := newSrvTab(3600)
	s.zoomTo(c, zt0, zt0+599, zt0+5000)
	z := s.zoom
	nextReq(t, h)
	s.pinT, s.selA, s.selB, s.sticky, s.stickyKind, s.help, s.helpKept = 1, 2, 3, "a", focusProc, "psi", "psi"
	s.escape()
	if s.zoom != nil || s.pinT != 0 || s.selB != 0 || s.sticky != "" || s.help != "" || s.helpKept != "" {
		t.Fatalf("after Esc: zoom %v pin %d sel %d sticky %q help %q", s.zoom, s.pinT, s.selB, s.sticky, s.help)
	}
	waitZoom(t, z, "the cancel", func() bool { return !z.running })
}

// cropTab is a tab zoomed in crop mode on 300 s of the ring.
func cropTab(now int64) *srvTab {
	s := newSrvTab(3600)
	s.data = ringData(now)
	s.zoomTo(nil, now-600, now-300, now)
	s.axis = s.timeAxis(now, 56, 1556)
	return s
}

func TestDoubleClickLeavesZoom(t *testing.T) {
	now := zt0
	const ms = time.Millisecond
	press := func(s *srvTab, x int, at time.Duration) {
		s.pressX, s.pressY, s.pressChart = x, 20, chCPU
		s.release(layout.Context{}, x, at)
	}
	s := cropTab(now)
	press(s, 600, 1000*ms)
	if s.pinT == 0 || s.zoom == nil {
		t.Fatalf("first click: pin %d zoom %v", s.pinT, s.zoom)
	}
	press(s, 603, 1400*ms)
	if s.zoom != nil || s.pinT != 0 || s.selB != 0 || s.sticky != "" {
		t.Fatalf("double click: zoom %v pin %d", s.zoom, s.pinT)
	}
	s = cropTab(now)
	press(s, 600, 0) // a first click at time 0 is no double click of nothing
	if s.zoom == nil {
		t.Fatal("one click left the zoom")
	}
	press(s, 600, 401*ms)
	if s.zoom == nil {
		t.Fatal("401 ms apart")
	}
	press(s, 605, 500*ms)
	if s.zoom == nil {
		t.Fatal("5 px apart")
	}
}

func TestRangeButtonLeavesZoom(t *testing.T) {
	for _, same := range []bool{true, false} {
		now := time.Now().Unix()
		u, s := remoteViewUI(t, remoteFrames(600, nil), lvOverview)
		drawFrames(u, 2)
		s.zoomTo(u.srv, now-300, now-100, now)
		drawFrames(u, 1)
		if s.zoom == nil || s.zoom.mode != zoomCrop {
			t.Fatalf("zoom %+v", s.zoom)
		}
		i := 3 // 60 min, the tab's range
		if !same {
			i = 0
		}
		s.rangeDD.items[i].Click() // every range is shown: the item index is the serverRanges index
		drawFrames(u, 1)
		if s.zoom != nil {
			t.Fatalf("same=%v: still zoomed", same)
		}
		if a := s.axis; a.T1-a.T0 != serverRanges[i].sec {
			t.Fatalf("same=%v: axis %+v", same, a)
		}
	}
}

func TestAxisHeldInZoom(t *testing.T) {
	s := cropTab(zt0)
	a := s.timeAxis(zt0, 56, 1556)
	if b := s.timeAxis(zt0+500, 56, 1556); a != b || a.T0 > zt0-600 || a.T1 < zt0-300 {
		t.Fatalf("%+v then %+v", a, b)
	}
}

// TestCropKeepsPerSecondBins: the chart's data also holds 1-min buckets, outside the span: they do not coarsen the axis.
func TestCropKeepsPerSecondBins(t *testing.T) {
	s := cropTab(zt0)
	if s.maxStep = 60; s.axis.Bin != 1 || s.timeAxis(zt0, 56, 1556).Bin != 1 {
		t.Fatalf("axis %+v", s.axis)
	}
	s.zoomOff()
	s.data = ringData(zt0)
	s.zoomTo(nil, zt0-9000, zt0-1800, zt0) // 2 h of 1-min buckets
	if a := s.timeAxis(zt0, 56, 1556); a.Bin%60 != 0 {
		t.Fatalf("axis %+v", a)
	}
}

func TestDragInsideZoom(t *testing.T) {
	c, h := liveZoomClient(t)
	s := newSrvTab(3600)
	s.zoomTo(c, zt0, zt0+299, zt0+5000)
	z := s.zoom
	serve(h, nextReq(t, h).ID, zt0, zt0+299)
	waitZoom(t, z, "done", func() bool { return z.done })
	s.axis = s.timeAxis(zt0+5000, 56, 1556)
	s.pressX, s.pressChart = 356, chCPU
	s.release(layout.Context{}, 656, time.Second)
	if s.selB <= s.selA {
		t.Fatalf("selection %d..%d", s.selA, s.selB)
	}
	from, to := s.selA, s.selB
	s.zoomTo(c, from, to, zt0+5000)
	a := s.timeAxis(zt0+5000, 56, 1556)
	if s.zoom != z || z.from != from || z.to != to || a.T1-a.T0 >= 299 {
		t.Fatalf("zoom %d..%d axis %+v", z.from-zt0, z.to-zt0, a)
	}
	if s.selB != 0 {
		t.Fatal("the selection the zoom took stayed")
	}
	if len(viewTs(z)) != 300 {
		t.Fatalf("%d frames", len(viewTs(z)))
	}
	noRequest(t, h, 50*time.Millisecond)
}

// A span outside the fetch zoom is judged without the zoom's data, which says nothing of what the tab holds there.
func TestZoomAwayFromAFetch(t *testing.T) {
	c, h := liveZoomClient(t)
	s := newSrvTab(3600)
	s.zoomTo(c, zt0, zt0+299, zt0+5000)
	z := s.zoom
	serve(h, nextReq(t, h).ID, zt0, zt0+299)
	waitZoom(t, z, "done", func() bool { return z.done })
	s.prepare(z.view(), chart.Axis{})
	s.zoomTo(c, zt0+1000, zt0+1299, zt0+5000)
	if s.zoom == z || s.zoom.mode != zoomFetch {
		t.Fatalf("zoom %+v", s.zoom)
	}
	if r := nextReq(t, h); r.From != zt0+1000 {
		t.Fatalf("request %+v", r)
	}
}

// The first frame after a fetch zoom bins a long range by its own step, not the zoom's 1 s.
func TestLeavingZoomKeepsLiveBins(t *testing.T) {
	now := time.Now().Unix()
	u, s := remoteViewUI(t, ServerView{}, lvOverview)
	s.rangeSec = 21600
	drawFrames(u, 2)
	if s.maxStep != 60 || s.axis.Bin%60 != 0 {
		t.Fatalf("before: step %d axis %+v", s.maxStep, s.axis)
	}
	s.zoomTo(u.srv, now-7500, now-7200, now)
	if s.zoom == nil || s.zoom.mode != zoomFetch {
		t.Fatalf("zoom %+v", s.zoom)
	}
	drawFrames(u, 2)
	s.escape()
	drawFrames(u, 1)
	if s.axis.Bin%60 != 0 {
		t.Fatalf("first live frame: axis %+v", s.axis)
	}
}

// A crop over nothing says so instead of promising per-second data.
func TestCropWithNoDataSaysSo(t *testing.T) {
	s := newSrvTab(3600)
	s.data = ringData(zt0)
	s.data.Ts, s.data.Step = slices.Delete(s.data.Ts, len(s.data.Ts)-400, len(s.data.Ts)-100), slices.Delete(s.data.Step, len(s.data.Step)-400, len(s.data.Step)-100) // a hole
	s.zoomTo(nil, zt0-350, zt0-150, zt0)
	if s.zoom == nil || s.zoom.mode != zoomCrop {
		t.Fatalf("zoom %+v", s.zoom)
	}
	if got := s.zoomNote(); got != "no data in this span" {
		t.Fatalf("note %q", got)
	}
	s.zoomOff()
	s.zoomTo(nil, zt0-600, zt0-150, zt0)
	if got := s.zoomNote(); got != "per-second · Esc returns" {
		t.Fatalf("note %q", got)
	}
}

// columnsHit counts the columns of [x0, x1) that hit something at height y.
func columnsHit(s *srvTab, idx, x0, x1, y int) int {
	n := 0
	for x := x0; x < x1; x++ {
		if s.hit[idx](x, y) != "" {
			n++
		}
	}
	return n
}

// anyHit finds a row of chart idx that hits at a bin's own column.
func anyHit(t *testing.T, s *srvTab, idx, x int) int {
	t.Helper()
	for y := range 1048 {
		if s.hit[idx](x, y) != "" {
			return y
		}
	}
	t.Fatalf("chart %d: nothing at column %d", idx, x)
	return 0
}

// Only bin-start columns hold data: on a narrow span the columns between them must still hit, stack and line alike.
func TestFocusOnEveryColumn(t *testing.T) {
	check := func(name string, s *srvTab, idx int, t0, t1 int64) {
		t.Helper()
		a := s.axis
		x0, x1 := a.X(t0), a.X(t1)
		y := anyHit(t, s, idx, x0)
		if n := columnsHit(s, idx, x0, x1, y); n != x1-x0 {
			t.Errorf("%s: %d of %d columns hit", name, n, x1-x0)
		}
	}
	u, s, _, from := zoomedLocal(t, lvOverview)
	drawFrames(u, 2)
	check("zoom, stack", s, ovCPU, from, from+118)
	u, s, _, from = zoomedLocal(t, lvWait)
	drawFrames(u, 2)
	check("zoom, line", s, waitQueues, from, from+118)

	v := lapView(t, 300, nil)
	u, s = lapUI(t, v, lvOverview)
	s.rangeSec, s.demoKey = 300, [2]int64{300, 1} // the live 5-min range
	drawFrames(u, 2)
	check("5 min", s, ovCPU, v.Frames[10].T, v.Frames[280].T)
}

// A fetch still running keeps going when a drag narrows the view, so the rest of its plan still arrives.
func TestDragInsideRunningZoom(t *testing.T) {
	c, h := liveZoomClient(t)
	s := newSrvTab(3600)
	s.zoomTo(c, zt0, zt0+599, zt0+5000)
	z := s.zoom
	serve(h, nextReq(t, h).ID, zt0, zt0+299)
	s.zoomTo(c, zt0+10, zt0+60, zt0+5000)
	if s.zoom != z {
		t.Fatal("a new zoom")
	}
	if r := nextReq(t, h); r.From != zt0+300 {
		t.Fatalf("request %+v", r)
	}
}

// zoomedLocal is the local tab (demo path, live data) zoomed on a past span fed straight to the sink.
func zoomedLocal(t *testing.T, view int) (*ui, *srvTab, ServerView, int64) {
	t.Helper()
	live := lapView(t, 60, nil)
	live.Latest = live.Frames[59].Win
	u, s := lapUI(t, live, view)
	drawFrames(u, 2)
	now := time.Now().Unix()
	from := now - 3000
	s.zoomTo(u.hosts[1].client, from, from+119, now)
	old := lapView(t, 120, nil)
	for i := range old.Frames {
		old.Frames[i].T = from + int64(i)
		s.zoom.sink(&old.Frames[i])
	}
	return u, s, live, from
}

func TestFetchZoomDrawsItsOwnData(t *testing.T) {
	u, s, live, from := zoomedLocal(t, lvGPU)
	z := s.zoom
	liveB := s.builder
	drawFrames(u, 2)
	if s.data.Ts[0] != from || len(s.data.Ts) != 120 {
		t.Fatalf("data %d points from %d", len(s.data.Ts), s.data.Ts[0])
	}
	if liveB == nil || s.builder != nil || z.builder == nil || s.data != z.builder.d {
		t.Fatal("the zoom must draw its own builder, the live one dropped (R-12)")
	}
	// gpuKindNote reads Frames with Names: they must come from one table.
	if s.shown.FrameCount != 120 || len(s.shown.Names) != len(z.comp.names) {
		t.Fatalf("shown %d frames, %d names", s.shown.FrameCount, len(s.shown.Names))
	}
	if s.shown.Latest != live.Latest {
		t.Fatal("R-11: the zoom's view lost the live Latest")
	}
	if a := s.axis; a.T0 > from || a.T1 <= from+119 || a.T1-a.T0 > 121 {
		t.Fatalf("axis %+v", a)
	}
	s.escape()
	drawFrames(u, 1)
	if n := len(s.data.Ts); n != 60 || s.data.Ts[0] == from {
		t.Fatalf("after the zoom: %d points", n)
	}
	if s.builder == nil || s.builder == liveB {
		t.Fatal("the live builder is rebuilt after a fetch zoom (R-12)")
	}
	if s.shown.FrameCount != 60 {
		t.Fatalf("shown %d", s.shown.FrameCount)
	}
}

func TestFetchZoomPerProcessToggle(t *testing.T) {
	u, s, _, _ := zoomedLocal(t, lvOverview)
	drawFrames(u, 2)
	n := len(s.data.Series)
	s.byProc = !s.byProc
	drawFrames(u, 2)
	if len(s.data.Series) <= n || len(s.data.Ts) != 120 {
		t.Fatalf("%d series, was %d", len(s.data.Series), n)
	}
}

// The header is live in a zoom: its own CPU reading comes from the newest live frame, not from the span shown.
func TestHeaderSelfCPULive(t *testing.T) {
	u, s, live, _ := zoomedLocal(t, lvOverview)
	drawFrames(u, 1)
	// a copy: the live builder is rebuilt after a fetch zoom and would read a frame changed in place
	live.Frames = slices.Clone(live.Frames)
	live.Frames[59].Self.CPU = 42.5
	if got := s.selfCPU(live); got != "42.5 %" {
		t.Fatalf("zoomed: %q", got)
	}
	s.escape()
	drawFrames(u, 1)
	if got := s.selfCPU(live); strings.HasPrefix(got, "42.5") {
		t.Fatalf("live: %q comes from the chart's own newest column", got)
	}
}

func TestZoomNote(t *testing.T) {
	now := zt0
	note := func(from, to int64) string {
		s := newSrvTab(3600)
		s.data = ringData(now)
		s.zoomTo(newServerClientWith(noLaunch, ""), from, to, now)
		return s.zoom.note()
	}
	for _, c := range []struct {
		from, to int64
		want     string
	}{
		{now - 600, now - 300, "per-second · Esc returns"},
		{now - 9000, now - 1800, "crop only: select at most 1 h for per-second data"},
		{now - 8*86400, now - 8*86400 + 300, "older than 7 days: stored as 1-min or 1-h points"},
		{now - 8*86400, now - 7*86400 + 300, "older than 7 days: stored as 1-min or 1-h points"},
		{now - 86400, now - 86400 + 3600, "per-second · loading 1 of 12 · Esc returns"},
	} {
		if got := note(c.from, c.to); got != c.want {
			t.Errorf("%d..%d: %q, want %q", c.from-now, c.to-now, got, c.want)
		}
	}
	z := &zoom{mode: zoomFetch, comp: newLapCompactor(), chunks: zoomChunks(zt0, zt0+3600), next: zt0 + 600}
	if got := z.progress(); got != "loading 3 of 12" {
		t.Fatalf("progress %q", got)
	}
	z.err, z.done = "range: outside the 7-day per-second history", true
	if got := z.note(); got != "per-second · range: outside the 7-day per-second history · Esc returns" {
		t.Fatalf("note %q", got)
	}
}

// Zooming with no data at all: a fetch with nothing back yet or ever, and a crop over an empty client, in every view.
func TestZoomDrawsWithNoData(t *testing.T) {
	now := time.Now().Unix()
	for _, host := range []string{tabRemote, tabLocal} {
		for view := range viewSlots {
			for name, span := range map[string][2]int64{"fetch": {now - 3000, now - 2700}, "crop": {now - 9000, now - 1800}} {
				t.Run(fmt.Sprintf("%s/view%d/%s", host, view, name), func(t *testing.T) {
					u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")))
					u.tab = host
					i := map[string]int{tabRemote: 0, tabLocal: 1}[host]
					s := u.hosts[i].tab
					s.lview = view
					drawFrames(u, 1)
					s.zoomTo(u.hosts[i].client, span[0], span[1], now)
					s.hoverX, s.hoverY, s.hoverChart = 900, 20, chCPU
					drawFrames(u, 2)
					if s.zoom == nil || s.zoom.mode != map[string]zoomMode{"fetch": zoomFetch, "crop": zoomCrop}[name] {
						t.Fatalf("zoom %+v", s.zoom)
					}
					s.escape()
					drawFrames(u, 1)
				})
			}
		}
	}
}

// A window squeezed to almost nothing still gets an axis, at once.
func TestZoomAxisNarrowWindow(t *testing.T) {
	a := zoomAxis(zt0, zt0+30*86400, 0, 1, 1)
	if a.T1-a.T0 > a.Bin {
		t.Fatalf("axis %+v", a)
	}
}

// TestZoomStripOnlyWhileZoomed: the strip takes its 14 dp in a zoom and nothing otherwise.
func TestZoomStripOnlyWhileZoomed(t *testing.T) {
	u, s := remoteViewUI(t, remoteFrames(600, nil), lvOverview)
	drawFrames(u, 2)
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(1900, 900))}
	if d := u.zoomStrip(gtx, time.Now().Unix()); d.Size.Y != 0 {
		t.Fatalf("no zoom: %v", d.Size)
	}
	now := time.Now().Unix()
	s.zoomTo(u.srv, now-300, now-100, now)
	if d := u.zoomStrip(gtx, now); d.Size.Y != gtx.Dp(14) {
		t.Fatalf("zoom: %v", d.Size)
	}
}

// TestZoomHeapBudget: an hour of realistic frames in a zoom costs what the local ring does, and zoomOff gives it all back,
// its builder and what the charts cached from it too.
func TestZoomHeapBudget(t *testing.T) {
	live := lapView(t, 60, func(f *serverFrame, i int) { f.T = zt0 + 10000 + int64(i) }) // newer than the span: nothing of it in the ring
	live.Latest = live.Frames[59].Win
	u, s := lapUI(t, live, lvOverview)
	drawFrames(u, 2)
	heap := func() float64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return float64(m.HeapAlloc) / (1 << 20)
	}
	base := heap()
	const n = serverRingMax
	s.zoomTo(u.hosts[1].client, zt0, zt0+n, zt0+n+60)
	z := s.zoom
	for i := range n {
		b, err := json.Marshal(serverMsg{Kind: "frame", Frame: new(realLapFrame(i, 60))})
		if err != nil {
			t.Fatal(err)
		}
		var m serverMsg
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		z.sink(m.Frame)
	}
	z.view()
	held := heap() - base
	t.Logf("%d frames hold %.1f MiB", n, held)
	if held > 75 { // 68.5 before the unlisted-CPU series, 73 with it
		t.Errorf("zoom frames %.1f MiB, budget 75 MiB", held)
	}
	drawFrames(u, 2)
	if len(s.data.Ts) != n {
		t.Fatalf("%d points", len(s.data.Ts))
	}
	drawn := heap() - base
	wz, wd := weak.Make(z), weak.Make(s.data) // the heap's level alone would hide a leak behind what the test run frees
	s.zoomOff()
	if s.yHold != ([nCharts]yHold{}) {
		t.Fatal("yHold survives the zoom")
	}
	z = nil
	runtime.GC()
	if wz.Value() != nil || wd.Value() != nil {
		t.Errorf("zoomOff left the zoom (%v) or its data (%v) reachable", wz.Value() != nil, wd.Value() != nil)
	}
	drawFrames(u, 1)
	after := heap() - base
	t.Logf("drawn %.1f MiB, after zoomOff %.1f MiB", drawn, after)
	if after > 5 {
		t.Errorf("%.1f MiB stayed after zoomOff", after)
	}
}

func TestParseZoom(t *testing.T) {
	if a, b, err := parseZoom("7500, 7200"); err != nil || a != 7500 || b != 7200 {
		t.Fatalf("%d %d %v", a, b, err)
	}
	for _, bad := range []string{"", "7200", "7200,7500", "5,5", "-5,-9", "a,b", "9,-1"} {
		if _, _, err := parseZoom(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A zoom into a span the client's ring holds is served from the ring: no request, per-second points, even where the tab's
// own data is rolled into 1-min points.
func TestZoomLiveHourUsesRing(t *testing.T) {
	u, tab, c, now := rollTab(t)
	u.tab = tabLocal
	drawFrames(u, 2)
	if tab.data == nil || !tab.data.Rolled {
		t.Fatal("fixture: the 6 h tab is not rolled")
	}
	tab.zoomTo(c, now-600, now-1, now)
	z := tab.fetching()
	if z == nil || !z.ring || !z.done {
		t.Fatalf("zoom %+v: want a finished ring zoom", z)
	}
	drawFrames(u, 2)
	if n := len(tab.data.Ts); n < 599 || n > 601 {
		t.Fatalf("%d points in the zoom, want 600", n)
	}
	for _, st := range tab.data.Step {
		if st != 1 {
			t.Fatalf("step %d in a ring zoom", st)
		}
	}
	c.mu.Lock()
	pending := len(c.pending)
	c.mu.Unlock()
	if p := z.progress(); p != "" || pending != 0 || z.running {
		t.Fatalf("progress %q, %d pending, running %v: a ring zoom sends no request", p, pending, z.running)
	}
	tab.zoomTo(c, now-300, now-200, now)
	if tab.zoom != z || z.from != now-300 || z.to != now-200 {
		t.Fatalf("an inner zoom did not narrow: %d..%d", z.from, z.to)
	}
	drawFrames(u, 1)
	u.tab = tabNetwork
	drawFrames(u, 1)
	u.tab = tabLocal
	drawFrames(u, 2)
	if n := len(tab.data.Ts); n < 599 || n > 601 {
		t.Fatalf("%d points after hide and show, want 600 rebuilt from the frames", n)
	}
	tab.zoomOff()
	drawFrames(u, 2)
	if tab.zoom != nil || tab.data == nil || !tab.data.Rolled {
		t.Fatalf("zoomOff: zoom %v, data %v: want the live rolled data back", tab.zoom, tab.data != nil)
	}
	tab.zoomTo(c, now-3700, now-3200, now) // starts before the ring's oldest frame, now-3599
	if z := tab.fetching(); z == nil || z.ring {
		t.Fatalf("a span %v: want a fetch", z)
	}
	// A span that reaches the right edge (a drag clamped to the axis end, a running session) is served by a fresh ring...
	tab.zoomOff()
	tab.zoomTo(c, now-600, now+30, now)
	if z := tab.fetching(); z == nil || !z.ring || len(z.frames) != 601 {
		t.Fatalf("an edge span: zoom %+v, want a ring zoom of 601 frames", z)
	}
	// ...but not by a stale one: the newest frame is older than now-5, so the collector has newer data.
	tab.zoomOff()
	tab.zoomTo(c, now-600, now+30, now+10)
	if z := tab.fetching(); z == nil || z.ring {
		t.Fatalf("a stale ring: zoom %+v, want a fetch", z)
	}
}

// A selection inside a rolled minute is not a crop: the rolled point cannot show it per second.
func TestChooseZoomRolledNotCrop(t *testing.T) {
	d := buildData(ServerView{Buckets: rollBuckets(10), Frames: cpuFrames(rollB, 61)}, false)
	if !d.Rolled || d.Step[len(d.Step)-1] != 1 {
		t.Fatalf("fixture: rolled %v, steps %v", d.Rolled, d.Step[10:])
	}
	for _, s := range [][2]int64{{rollB + 10, rollB + 20}, {rollB + 60, rollB + 70}} {
		if m := chooseZoom(d, s[0], s[1], rollB+100); m != zoomFetch {
			t.Errorf("span %v: mode %v, want a fetch", s, m)
		}
	}
}
