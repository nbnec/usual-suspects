package main

import (
	"image"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

// remoteViewUI shows v on the remote tab (60 min) in the given view, through the demo path so no client runs.
func remoteViewUI(t *testing.T, v ServerView, view int) (*ui, *srvTab) {
	t.Helper()
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	s := u.hosts[0].tab
	s.rangeSec, s.lview, s.byProc = 3600, view, false
	s.demo, s.demoKey = &v, [2]int64{3600, 1}
	u.tab = tabRemote
	return u, s
}

// remoteFrames is n one-second remote frames ending now; mod edits each.
func remoteFrames(n int, mod func(f *serverFrame)) ServerView {
	now := time.Now().Unix()
	v := ServerView{State: "live", AgeSec: 1}
	for i := range n {
		f := serverFrame{T: now - int64(n-1-i), Seq: uint64(i + 1)}
		f.Host.NCPU = 4
		if mod != nil {
			mod(&f)
		}
		v.Frames = append(v.Frames, f)
	}
	v.FrameCount, v.LastSeq = n, uint64(n)
	return v
}

func TestServerChartsSlots(t *testing.T) {
	u, s := remoteViewUI(t, demoView(time.Now().Unix(), 3600, 1), lvOverview)
	drawFrames(u, 2)
	seen := map[int]bool{}
	for _, d := range s.drawn {
		if seen[d.idx] || d.idx < 0 || d.idx >= nCharts {
			t.Errorf("slot %d drawn twice or out of range (nCharts %d)", d.idx, nCharts)
		}
		seen[d.idx] = true
	}
	for _, idx := range []int{chCores, chStorage} {
		if !seen[idx] {
			t.Errorf("slot %d was not drawn", idx)
		}
	}
	if chCores >= chEvents || chStorage >= chEvents {
		t.Error("chCores and chStorage must come before chEvents")
	}
}

func TestServerCoresEmpty(t *testing.T) {
	u, s := remoteViewUI(t, remoteFrames(5, nil), lvOverview)
	drawFrames(u, 2)
	if got := legendOf(s, chCores); !strings.Contains(got, "none set in this range") {
		t.Errorf("cores legend %q", got)
	}
}

func TestBoxChartUnits(t *testing.T) {
	u, s := remoteViewUI(t, remoteFrames(5, func(f *serverFrame) {
		f.Probes.MountFree, f.Probes.MountTotal = 2<<40, 4<<40
	}), lvOverview)
	drawFrames(u, 2)
	got := legendOf(s, chStorage)
	if !strings.Contains(got, "mount free 2.00 TB") || !strings.Contains(got, "mount total 4.00 TB") {
		t.Errorf("box legend %q", got)
	}
	modeRect(t, s, chStorage, "help:storage")
	u, s = remoteViewUI(t, remoteFrames(5, func(f *serverFrame) { f.Probes.MountFree = 2 << 40 }), lvOverview)
	drawFrames(u, 2)
	if got := legendOf(s, chStorage); strings.Contains(got, "total") {
		t.Errorf("a zero total is reported: %q", got)
	}
}

func TestPressureFullLines(t *testing.T) {
	u, s := remoteViewUI(t, remoteFrames(5, func(f *serverFrame) { f.Host.PSI.MemFull, f.Host.PSI.IOFull = 1.5, 2.5 }), lvOverview)
	drawFrames(u, 2)
	got := legendOf(s, chPSI)
	for _, want := range []string{"memory full 1.50", "io full 2.50", "ⓘ"} {
		if !strings.Contains(got, want) {
			t.Errorf("pressure legend lacks %q: %q", want, got)
		}
	}
	if strings.Contains(got, "cpu full") {
		t.Errorf("a cpu full line exists: %q", got)
	}
	modeRect(t, s, chPSI, "help:psi")
}

func TestEventLineKeepsCommand(t *testing.T) {
	text := "probe failed\nexit 1\n/usr/bin/probe --flag"
	if got := sideMaxLines("x  " + text); got < 4 || sideMaxLines(strings.Repeat("\n", 20)) != 6 {
		t.Errorf("sideMaxLines = %d, want >= 4 and capped at 6", got)
	}
	u0 := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Constraints{Max: image.Pt(300, 1000)}}
	h := func(lines int) int { return wrapLabel(u0.th, gtx, "x  "+text, darkTok.Text1, 11, lines).Size.Y }
	if h(sideMaxLines("x  "+text)) <= h(2) {
		t.Errorf("a 3-line event is no taller than under a 2-line cap: %d vs %d", h(sideMaxLines("x  "+text)), h(2))
	}
	u, s := remoteViewUI(t, remoteFrames(5, func(f *serverFrame) {
		f.Events = []serverEvent{{T: f.T, Kind: "probe-error", Text: text}}
	}), lvOverview)
	drawFrames(u, 2)
	if !strings.Contains(strings.Join(s.sideLines, "\n"), "/usr/bin/probe --flag") {
		t.Errorf("event text is not in the side lines: %v", s.sideLines)
	}
}

func TestServerProcsViewDrawsWithNoData(t *testing.T) {
	for _, v := range []ServerView{{}, remoteFrames(5, nil)} {
		u, s := remoteViewUI(t, v, lvProcs)
		drawFrames(u, 2)
		if len(s.drawn) != 1 || s.drawn[0].idx != chEvents {
			t.Errorf("Processes view drew %v, want only the events lane", s.drawn)
		}
	}
}

// The media sessions lane holds one 16-sp row per user under its legend row, at any text size.
func TestSessionLanesFitTheirRows(t *testing.T) {
	for _, text := range []int{0, 125} {
		u, s := remoteViewUI(t, demoView(time.Now().Unix(), 3600, 1), lvOverview)
		u.settings.TextSize = text
		drawFrames(u, 2)
		users := map[string]bool{}
		for _, sp := range s.data.Sessions {
			if sp.End > s.axis.T0 {
				users[sp.User] = true
			}
		}
		if len(users) == 0 {
			t.Fatal("the demo has no media sessions in range")
		}
		rowH := int(16*u.settings.textScale() + 0.5)
		if got, want := s.plot[chSessions].Dy(), len(users)*rowH; got < want {
			t.Errorf("text %d: the lane's plot is %d px for %d rows of %d", text, got, len(users), rowH)
		}
	}
}

// plainRemote turns the loaded data into a plain server's: no mount probes, no watcher ping, watcher traffic
// present but zero (frames always carry it), no watcher peer events and no media sessions. The held y tops go too,
// so no chart keeps a top sized for a line no longer drawn.
func plainRemote(s *srvTab) {
	for n, c := range s.data.Series {
		switch {
		case n == "probe.watcher_rx" || n == "probe.watcher_tx":
			clear(c.Mean)
			clear(c.Min)
			clear(c.Max)
		case strings.HasPrefix(n, "probe.mount_") || strings.HasPrefix(n, "probe.space_") || strings.HasPrefix(n, "probe.watcher_"):
			delete(s.data.Series, n)
		}
	}
	s.data.Events = slices.DeleteFunc(s.data.Events, func(e serverEvent) bool {
		return (e.Kind == "peer-offline" || e.Kind == "peer-online") && e.Text == "watcher"
	})
	s.data.Sessions, s.yHold = nil, [nCharts]yHold{}
}

// The storage, watcher traffic and sessions rows and the watcher and mount latency lines show only when their data exists.
func TestServerRowsHideWithoutData(t *testing.T) {
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	for _, h := range u.hosts {
		demoHost(h, time.Now().Unix())
	}
	u.tab = tabRemote
	s := u.hosts[0].tab
	drawFrames(u, 2)
	for _, idx := range []int{chStorage, chNet, chSessions} {
		if drawnOf(s, idx).idx < 0 {
			t.Errorf("demo: slot %d not drawn", idx)
		}
	}
	if lat := legendOf(s, chLatency); !strings.Contains(lat, "watcher") || !strings.Contains(lat, "mount") {
		t.Errorf("demo latency legend %q", lat)
	}
	if _, ok := s.data.Series["probe.watcher_rx"]; !ok {
		t.Fatal("the demo has no local traffic series to zero-fill")
	}
	plainRemote(s)
	if _, ok := s.data.Series["probe.watcher_rx"]; !ok {
		t.Fatal("plainRemote dropped the zero-filled local traffic")
	}
	drawFrames(u, 1)
	for _, idx := range []int{chStorage, chNet, chSessions} {
		if drawnOf(s, idx).idx >= 0 {
			t.Errorf("plain: slot %d drawn", idx)
		}
	}
	if lat := legendOf(s, chLatency); !strings.Contains(lat, "internet") || strings.Contains(lat, "watcher") || strings.Contains(lat, "mount") {
		t.Errorf("plain latency legend %q", lat)
	}
}
