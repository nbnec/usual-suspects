package main

import (
	"context"
	"errors"
	"image"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget/material"
)

func ids(rows []procRow) []procID {
	var out []procID
	for _, r := range rows {
		out = append(out, procID{r.PID, r.Start})
	}
	return out
}

func TestProcDiffKeysOnStart(t *testing.T) {
	t0 := time.Unix(1000, 0)
	marks := map[procID]procMark{}
	prev := diffRows(nil, []procRow{{PID: 5, Start: 1, Comm: "a.exe"}, {PID: 6, Start: 1, Comm: "b.exe"}}, t0, marks)
	cur := []procRow{{PID: 5, Start: 2, Comm: "a.exe"}, {PID: 6, Start: 1, Comm: "b.exe"}}
	t1 := t0.Add(5 * time.Second)
	out := diffRows(prev, cur, t1, marks)
	if got := ids(out); !slices.Equal(got, []procID{{5, 2}, {6, 1}, {5, 1}}) {
		t.Fatalf("rows %v, want the current two then the exiting one", got)
	}
	if marks[procID{5, 2}].Mark != markNew || marks[procID{5, 1}].Mark != markExit || marks[procID{6, 1}].Mark != markNone {
		t.Fatalf("marks %v", marks)
	}
	if out = diffRows(out, cur, t1.Add(4*time.Second), marks); len(out) != 3 {
		t.Fatalf("after 4 s the exit row is gone: %v", ids(out))
	}
	out = diffRows(out, cur, t1.Add(5*time.Second), marks)
	if got := ids(out); !slices.Equal(got, []procID{{5, 2}, {6, 1}}) || len(marks) != 0 {
		t.Fatalf("after 5 s: rows %v marks %v, want the two current rows and no marks", got, marks)
	}
}

func TestFirstListMarksNothing(t *testing.T) {
	marks := map[procID]procMark{}
	rows := []procRow{{PID: 1, Start: 1}, {PID: 2, Start: 1}}
	if out := diffRows(nil, rows, time.Unix(1000, 0), marks); len(out) != 2 || len(marks) != 0 {
		t.Fatalf("first list: %v, marks %v", ids(out), marks)
	}
}

func TestAutoSort(t *testing.T) {
	cases := []struct {
		name   string
		local  bool
		series map[string][]float64
		want   procCol
	}{
		{"commit 0.85", true, map[string][]float64{"win.commit.used": rep(85, 60), "win.commit.limit": rep(100, 60), "win.disk.queue": rep(5, 60)}, colMem},
		{"disk queue mean 3", true, map[string][]float64{"win.commit.used": rep(50, 60), "win.commit.limit": rep(100, 60),
			"win.disk.queue": append(rep(0, 30), rep(6, 30)...)}, colIO},
		{"local quiet", true, map[string][]float64{"win.commit.used": rep(84, 60), "win.commit.limit": rep(100, 60), "win.disk.queue": rep(2.9, 60)}, colCPU},
		{"local no data", true, nil, colCPU},
		{"psi mem", false, map[string][]float64{"host.psi.cpu.some": rep(5, 60), "host.psi.mem.some": rep(30, 60), "host.psi.io.some": rep(1, 60)}, colMem},
		{"psi cpu", false, map[string][]float64{"host.psi.cpu.some": rep(40, 60), "host.psi.mem.some": rep(11, 60), "host.psi.io.some": rep(12, 60)}, colCPU},
		{"psi all under 10", false, map[string][]float64{"host.psi.cpu.some": rep(2, 60), "host.psi.mem.some": rep(9, 60), "host.psi.io.some": rep(9.9, 60)}, colCPU},
	}
	for _, c := range cases {
		if got := autoSort(memData(c.series), c.local); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if got := autoSort(nil, true); got != colCPU {
		t.Errorf("nil data: %v", got)
	}
}

func TestGroupRows(t *testing.T) {
	row := func(pid int, tech, group string, cpu, mem, net float64, conns int) procRowView {
		return procRowView{ID: procID{pid, 1}, Count: 1, Friendly: tech, Tech: tech, Group: group, User: "u", Start: "s",
			CPU: cpu, Mem: mem, IO: 1, Write: 0, GPU: math.NaN(), Net: net, Conns: conns}
	}
	rows := []procRowView{row(1, "a.exe", "g", 10, 100, 7, 2), row(2, "b.exe", "g", 1, 5, math.NaN(), 0), row(3, "a.exe", "g", 5, 50, 7, 3)}
	out := groupRows(rows, groupName)
	if len(out) != 2 {
		t.Fatalf("rows %+v", out)
	}
	a := out[0]
	if a.Tech != "a.exe ×2" || a.Friendly != "a.exe" || a.Group != "g" || a.Count != 2 || a.CPU != 15 || a.Mem != 150 || a.IO != 2 || !math.IsNaN(a.GPU) || a.Net != 7 || a.Conns != 5 {
		t.Errorf("merged a: %+v", a)
	}
	cols := []procCol{colFriendly, colPID, colStart, colNet, colConns}
	if c := a.cells(cols, true, false, nil); c[1].text != "" || c[2].text != "" || c[3].text == "" || c[4].text != "5" {
		t.Errorf("merged cells %v: PID and start blank, net and conns kept", c)
	}
	if c := out[1].cells(cols, true, false, nil); c[1].text != "2" {
		t.Errorf("single row cells %v", c)
	}
	g := groupRows(rows, groupGroup)
	if len(g) != 1 || g[0].Count != 3 || g[0].CPU != 16 || g[0].Net != 7 || g[0].Group != "g ×3" || g[0].Friendly != "g ×3" || g[0].Tech != "" {
		t.Errorf("by group: %+v", g)
	}
	// Members with differing names: the merged row claims none of them and is named by its key and count, which shows
	// with Names=friendly (no Process column) and, by group, with the Group column hidden.
	svc := []procRowView{row(10, "svchost.exe", "svcA", 1, 1, math.NaN(), 0), row(11, "svchost.exe", "svcB", 1, 1, math.NaN(), 0)}
	svc[0].Friendly, svc[1].Friendly = "A Service", "B Service"
	friendlyOnly := []procCol{colFriendly, colCPU}
	m := groupRows(svc, groupName)
	if len(m) != 1 || m[0].Group != "" || m[0].Tech != "svchost.exe ×2" || m[0].cells(friendlyOnly, true, false, nil)[0].text != "svchost.exe ×2" {
		t.Errorf("differing names by name: %+v", m)
	}
	svc[0].Group, svc[1].Group = "svc", "svc"
	if m = groupRows(svc, groupGroup); len(m) != 1 || m[0].cells(friendlyOnly, true, false, nil)[0].text != "svc ×2" {
		t.Errorf("differing names by group: %+v", m)
	}
	// Rows merged by name from Top (Count 0) count their members the same way.
	top := []procRowView{row(0, "a.exe", "g", 1, 1, math.NaN(), -1), row(0, "a.exe", "g", 2, 2, math.NaN(), -1)}
	top[0].Count, top[1].Count = 0, 0
	if m = groupRows(top, groupName); len(m) != 1 || m[0].Tech != "a.exe ×2" || m[0].Count != 0 || m[0].CPU != 3 {
		t.Errorf("Top rows: %+v", m)
	}
	if n := groupRows(rows, groupNone); len(n) != 3 || &n[0] != &rows[0] {
		t.Error("groupNone changed the rows")
	}
}

func TestFriendlyName(t *testing.T) {
	svc := map[string]string{"svcA": "A Service", "svcB": "B Service"}
	cases := []struct {
		name string
		r    procRow
		svc  map[string]string
		want string
	}{
		{"one service", procRow{Comm: "svchost.exe", Group: "svcA", Services: []string{"svcA"}}, svc, "A Service"},
		{"two services", procRow{Comm: "svchost.exe", Group: "svcA+svcB", Services: []string{"svcA", "svcB"}}, svc, "A Service +1"},
		{"unknown service", procRow{Comm: "svchost.exe", Group: "svcZ", Services: []string{"svcZ"}}, svc, "svcZ"},
		{"task group", procRow{Comm: "python.exe", Group: "Sample Job", Desc: "Python"}, svc, "Sample Job"},
		{"desc", procRow{Comm: "fooapp.exe", Group: "fooapp", Desc: "Foo App - Installer"}, svc, "Foo App"},
		{"empty desc", procRow{Comm: "fooapp.exe", Group: "fooapp"}, svc, "fooapp.exe"},
		{"interpreter", procRow{Comm: "pwsh.exe", Group: "unattributed"}, svc, "pwsh.exe"},
		{"svc table failed", procRow{Comm: "fooapp.exe", Group: "fooapp", Desc: "Foo App"}, map[string]string{}, "Foo App"},
		{"server", procRow{Comm: "worker", Group: "media"}, nil, "media"},
		{"server no group", procRow{Comm: "worker"}, nil, "worker"},
	}
	for _, c := range cases {
		if got := friendlyName(c.r, c.svc); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// friendlyName has no call into programName or versionString: neither reaches the path.
func TestFriendlyNoFileAccess(t *testing.T) {
	r := procRow{Comm: "y.exe", Group: "y", Exe: `E:\x\y.exe`}
	if got := friendlyName(r, map[string]string{}); got != "y.exe" {
		t.Fatalf("%q, want the comm", got)
	}
}

func TestStartText(t *testing.T) {
	// 133000000000000123 x 100 ns after 1601-01-01 is 1655526400 s (and 12.3 µs) after 1970-01-01.
	if got, want := startText(133000000000000123, true, "15:04:05"), time.Unix(1655526400, 0).Local().Format("Mon 2 Jan 15:04:05"); got != want {
		t.Errorf("FILETIME: %q, want %q", got, want)
	}
	if got := startText(46747480, false, "15:04:05"); got != "ticks 46747480" {
		t.Errorf("server: %q", got)
	}
	if got := startText(0, true, "15:04:05"); got != "" {
		t.Errorf("no start: %q", got)
	}
}

// tableFrame lays t out at 400x300 with source src and returns the frame's ops.
func tableFrame(th *material.Theme, t *table, rows [][]cell, src input.Source) *op.Ops {
	ops := new(op.Ops)
	gtx := layout.Context{Ops: ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(400, 300)), Source: src}
	t.layout(gtx, th, rows)
	return ops
}

func TestTableRowClickAfterSort(t *testing.T) {
	th := material.NewTheme()
	tb := newTable("t", []string{"Name", "CPU"}, []int{100, 60}, 1, false)
	var got any
	tb.onRow = func(id any) { got = id }
	rows := func() [][]cell {
		return [][]cell{{{"small", nil}, {"1", 1.0}, {"", "id-small"}}, {{"big", nil}, {"9", 9.0}, {"", "id-big"}}, {{"mid", nil}, {"5", 5.0}, {"", "id-mid"}}}
	}
	var r input.Router
	r.Frame(tableFrame(th, tb, rows(), r.Source()))
	at := image.Pt(50, 18+9) // row 0, below the 18 px header
	r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(float32(at.X), float32(at.Y))},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(float32(at.X), float32(at.Y))})
	r.Frame(tableFrame(th, tb, rows(), r.Source()))
	if got != "id-big" {
		t.Fatalf("clicked row 0 of a descending CPU sort: %v, want id-big", got)
	}
}

func TestColumnsPersist(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	open := func() (*ui, *srvTab) {
		u, s := lapUI(t, ServerView{}, lvProcs)
		drawFrames(u, 2)
		return u, s
	}
	u, s := open()
	if got := s.proc.cols; !slices.Equal(got, defaultCols) {
		t.Fatalf("local defaults %v", got)
	}
	toggleCol(u.settings, colGroup)
	drawFrames(u, 1)
	i := slices.Index(s.proc.cols, colCPU)
	s.proc.tbl.widths[i] = 77
	s.proc.tbl.save()
	u.settings.save()
	s.proc.stopPoll()

	u2, s2 := open()
	want := slices.DeleteFunc(slices.Clone(defaultCols), func(c procCol) bool { return c == colGroup })
	if !slices.Equal(s2.proc.cols, want) || s2.proc.tbl.widths[slices.Index(s2.proc.cols, colCPU)] != 77 {
		t.Fatalf("reopened: cols %v widths %v", s2.proc.cols, s2.proc.tbl.widths)
	}
	s2.proc.stopPoll()

	u2.settings.set(func(st *settings) { st.Proc.Columns = []string{"bogus", "pid", "cpu"} })
	u2.settings.save()
	_, s3 := open()
	if !slices.Equal(s3.proc.cols, []procCol{colPID, colCPU}) {
		t.Fatalf("unknown key: cols %v", s3.proc.cols)
	}
	s3.proc.stopPoll()

	// The remote offers no I/O, write, GPU, net or connections, whatever the settings hold.
	u4, s4 := remoteViewUI(t, ServerView{}, lvProcs)
	u4.settings.Proc = procSettings{}
	drawFrames(u4, 2)
	if !slices.Equal(s4.proc.cols, []procCol{colFriendly, colTech, colGroup, colPID, colUser, colCPU, colMem}) {
		t.Fatalf("remote cols %v", s4.proc.cols)
	}
	s4.proc.stopPoll()
}

// spanFallbackData is 6 h of 1-min points whose Top lists hold one process name twice (cpu and rss) and another once.
func spanFallbackData(from int64) *serverData {
	d := &serverData{Series: map[string]*seriesCol{}}
	for t := from; t < from+6*3600; t += 60 {
		d.Ts, d.Step, d.N, d.Scanned = append(d.Ts, t), append(d.Step, 60), append(d.N, 60), append(d.Scanned, 60)
		d.Top = append(d.Top, map[string][]serverTopEntry{
			"cpu": {{Name: "g/a.exe", Group: "g", Sum: 600}, {Name: "h/b.exe", Group: "h", Sum: 60}},
			"rss": {{Name: "g/a.exe", Group: "g", Sum: 60 << 20}}})
	}
	return d
}

func TestSpanRowsFallBackMerged(t *testing.T) {
	const from = 1_000_020
	d := spanFallbackData(from)
	rows, merged, why := spanList(d, nil, nil, from, from+6*3600)
	if !merged || !strings.Contains(why, "range over 1 h") || len(rows) != 2 {
		t.Fatalf("6 h: merged %v %q rows %+v", merged, why, rows)
	}
	a := rows[slices.IndexFunc(rows, func(r procRow) bool { return r.Comm == "a.exe" })]
	if a.Group != "g" || a.CPU != 10 || a.RSS != 1<<20 || a.PID != 0 {
		t.Errorf("a.exe %+v", a)
	}
	// 30 min with per-second frames for 10 min of it: coverage 1/3, so the Top means, merged.
	var fs []serverFrame
	for i := range 600 {
		fs = append(fs, rowFrame(from+int64(i), serverProc{PID: 9, Start: 1, Comm: "a.exe", Group: "g", CPU: 50}))
	}
	if _, merged, why = spanList(d, fs, nil, from, from+1800); !merged || !strings.Contains(why, "under half") {
		t.Errorf("coverage 1/3: merged %v %q", merged, why)
	}
	if rows, merged, _ = spanList(d, fs, nil, from, from+600); merged || len(rows) != 1 || rows[0].PID != 9 || rows[0].CPU != 50 {
		t.Errorf("full coverage: merged %v rows %+v", merged, rows)
	}
	// A span's rows take the friendly name a full list gave their group/comm, though the process has exited.
	mrows, _, _ := spanList(d, nil, nil, from, from+6*3600)
	p := procView{ranged: true, rMerged: true, rRows: mrows, names: map[string]string{"g/a.exe": "A App"}, svcNow: map[string]string{}}
	if v := p.viewRows(true, true, "15:04:05", func(string) float64 { return math.NaN() }); v[0].Friendly != "A App" || v[0].Count != 0 {
		t.Errorf("merged row %+v", v[0])
	}
	// The view's status line says so.
	u, s := lapUI(t, ServerView{Frames: fs, FrameCount: len(fs), LastSeq: 1}, lvProcs)
	s.proc.ranged = true
	s.selA, s.selB = from, from+6*3600
	s.proc.spanKey = [4]int64{s.selA, s.selB}
	drawFrames(u, 1)
	if !strings.Contains(s.proc.status, "Merged by name: range over 1 h") {
		t.Errorf("status %q", s.proc.status)
	}
	s.proc.stopPoll()
}

func TestProcViewEmpty(t *testing.T) {
	for _, local := range []bool{true, false} {
		u, s := lapUI(t, ServerView{}, lvProcs)
		if !local {
			u, s = remoteViewUI(t, ServerView{}, lvProcs)
		}
		s.demo = nil // a real client with no session: every Procs is errNoSession
		drawFrames(u, 2)
		deadline := time.Now().Add(8 * time.Second) // errNoSession shows once it outlasts the first 3 s
		for !strings.Contains(s.proc.status, errNoSession.Error()) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
			drawFrames(u, 1)
		}
		if !strings.HasPrefix(s.proc.status, "Now: ") || !strings.Contains(s.proc.status, errNoSession.Error()) {
			t.Errorf("local %v: status %q", local, s.proc.status)
		}
		s.proc.stopPoll()
	}
}

func TestProcPollStopsOnLeave(t *testing.T) {
	u, s := lapUI(t, ServerView{}, lvProcs)
	s.demo = nil
	drawFrames(u, 2)
	done := s.proc.done
	if done == nil {
		t.Fatal("the view did not start polling")
	}
	leave := func(what string, f func()) {
		f()
		start := time.Now()
		drawFrames(u, 1)
		select {
		case <-done:
		default:
			t.Fatalf("%s: the poll goroutine is still running", what)
		}
		if s.proc.done != nil || time.Since(start) > time.Second {
			t.Fatalf("%s: done %v after %v", what, s.proc.done, time.Since(start))
		}
	}
	leave("view change", func() { s.lview = lvOverview })
	s.lview = lvProcs
	drawFrames(u, 1)
	if done = s.proc.done; done == nil {
		t.Fatal("reopening did not start polling")
	}
	leave("tab hidden", func() { u.tab = tabNetwork })
}

// The poller keeps the last list on a failure and names the error and its age.
func TestProcPollKeepsLastList(t *testing.T) {
	var p procView
	calls := 0
	p.startPoll(func(ctx context.Context) (procsReply, error) {
		calls++
		if calls == 1 {
			return procsReply{T: 5, Rows: []procRow{{PID: 1, Start: 1, Comm: "a.exe"}}}, nil
		}
		return procsReply{}, errors.New("collector busy")
	}, 10*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	p.stopPoll()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.have || len(p.reply.Rows) != 1 || p.err == nil {
		t.Fatalf("have %v rows %d err %v", p.have, len(p.reply.Rows), p.err)
	}
}

// The sort in force is a visible column: a hidden auto column falls back to the first visible value column.
func TestSortHiddenColumn(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u, s := lapUI(t, ServerView{}, lvProcs)
	u.settings.Proc.Columns = []string{"friendly", "pid", "mem", "gpu"} // auto sort is CPU on no data
	drawFrames(u, 2)
	if got := s.proc.tbl.sortBy; got != 2 || s.proc.tbl.asc || s.proc.sortTxt != "Sort: Memory MB (auto)" {
		t.Errorf("sortBy %d asc %v %q, want 2 (Memory) descending", got, s.proc.tbl.asc, s.proc.sortTxt)
	}
	u.settings.Proc.Sort = "cpu" // a clicked column hidden later
	drawFrames(u, 1)
	if got := s.proc.tbl.sortBy; got != 2 {
		t.Errorf("hidden manual sort: sortBy %d, want 2", got)
	}
	u.settings.Proc.Columns = []string{"friendly", "user"}
	drawFrames(u, 1)
	if s.proc.tbl.sortBy != 2 || s.proc.sortTxt != "Sort: none" {
		t.Errorf("no value column: sortBy %d %q", s.proc.tbl.sortBy, s.proc.sortTxt)
	}
	s.proc.stopPoll()
}

// A new poll starts from nothing: the first list after a reopen marks nothing.
func TestStartPollClearsMarks(t *testing.T) {
	p := procView{out: []procRow{{PID: 1, Start: 1}}, marks: map[procID]procMark{{1, 1}: {markNew, time.Now()}}}
	p.startPoll(func(ctx context.Context) (procsReply, error) { <-ctx.Done(); return procsReply{}, ctx.Err() }, time.Hour)
	defer p.stopPoll()
	if p.out != nil || len(p.marks) != 0 {
		t.Fatalf("out %v marks %v after startPoll", p.out, p.marks)
	}
}

// The network value is a now value: a span's rows leave it blank.
func TestRangeNetBlank(t *testing.T) {
	p := procView{ranged: true, rRows: []procRow{{PID: 1, Start: 1, Comm: "a.exe", Group: "a"}}}
	if v := p.viewRows(true, true, "15:04:05", func(string) float64 { return 7 }); !math.IsNaN(v[0].Net) {
		t.Fatalf("range net %v, want NaN", v[0].Net)
	}
	p.ranged, p.out = false, p.rRows
	if v := p.viewRows(true, true, "15:04:05", func(string) float64 { return 7 }); v[0].Net != 7 {
		t.Fatalf("now net %v, want 7", v[0].Net)
	}
}

// errNoSession straight after a poll starts is the session's start, not a failure.
func TestNoSessionGrace(t *testing.T) {
	u, s := lapUI(t, ServerView{}, lvProcs)
	s.demo = nil
	drawFrames(u, 2)
	for i := 0; i < 100 && func() bool { s.proc.mu.Lock(); defer s.proc.mu.Unlock(); return s.proc.err == nil }(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	drawFrames(u, 1)
	if strings.Contains(s.proc.status, errNoSession.Error()) {
		t.Errorf("status %q in the first 3 s", s.proc.status)
	}
	s.proc.stopPoll()
}

// The service table loads in the poll goroutine: a slow service manager never holds a frame.
func TestServiceNamesOffUIGoroutine(t *testing.T) {
	release := make(chan struct{})
	svcNames = func() (map[string]string, error) { <-release; return map[string]string{"svcA": "A Service"}, nil }
	t.Cleanup(func() { svcNames = serviceDisplayNames })
	u, s := lapUI(t, ServerView{}, lvProcs)
	drew := make(chan struct{})
	go func() { drawFrames(u, 2); close(drew) }()
	select {
	case <-drew:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("a frame waited for the service manager")
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.proc.mu.Lock()
		got := s.proc.svc["svcA"]
		s.proc.mu.Unlock()
		if got == "A Service" {
			s.proc.stopPoll()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.proc.stopPoll()
	t.Fatal("the service names never arrived")
}

// [This range] keeps the poll (its rows act on the live list, its filter counts it); leaving the view stops it.
func TestPollRunsInRange(t *testing.T) {
	u, s := lapUI(t, ServerView{}, lvProcs)
	s.demo = nil
	drawFrames(u, 2)
	if s.proc.done == nil {
		t.Fatal("no poll in [Now]")
	}
	s.proc.ranged = true
	drawFrames(u, 1)
	if s.proc.done == nil {
		t.Fatal("no poll in [This range]")
	}
	s.lview = lvOverview
	drawFrames(u, 1)
	if s.proc.done != nil {
		t.Fatal("still polling off the Processes view")
	}
	s.proc.stopPoll()
}

// Sort, direction, grouping, names and highlight survive a restart.
func TestProcSettingsRoundTrip(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u := newUI(newStore())
	off := false
	u.settings.set(func(st *settings) {
		st.Proc.Sort, st.Proc.Asc, st.Proc.Group, st.Proc.Names, st.Proc.Highlight = "mem", true, "group", "technical", &off
	})
	u.settings.save()
	got := newUI(newStore()).settings.Proc
	if got.Sort != "mem" || !got.Asc || got.Group != "group" || got.Names != "technical" || got.Highlight == nil || *got.Highlight {
		t.Fatalf("reloaded %+v", got)
	}
}

// A pin's span is one instant, so the status says so; a selection keeps its mean over a span. The status starts with
// what switched the table to [This range] (selection, pin or zoom) and ends with the way back.
func TestPinStatusExplains(t *testing.T) {
	pin := time.Date(2026, 11, 17, 17, 15, 44, 0, time.Local).Unix()
	var fs []serverFrame
	for i := range 20 {
		fs = append(fs, rowFrame(pin-10+int64(i), serverProc{PID: 9, Start: 1, Comm: "a.exe", Group: "g", CPU: 50}))
	}
	u, s := lapUI(t, ServerView{Frames: fs, FrameCount: len(fs), LastSeq: 1}, lvProcs)
	t.Cleanup(s.proc.stopPoll)
	s.pinT = pin
	drawFrames(u, 1)
	const back = " · Esc or Now: all processes"
	if want := "This range (pin) · At " + time.Unix(pin, 0).Format("15:04:05") + " (pinned)"; !strings.HasPrefix(s.proc.status, want) || !strings.HasSuffix(s.proc.status, back) || strings.Contains(s.proc.status, "Mean over") {
		t.Errorf("pin status %q, want %q ... %q", s.proc.status, want, back)
	}
	s.pinT = pin - 7200 // older than the frames: merged by name, still a pinned instant
	drawFrames(u, 1)
	if st := s.proc.status; !strings.HasPrefix(st, "This range (pin) · ") || !strings.Contains(st, "(pinned) · Merged by name") || !strings.HasSuffix(st, back) {
		t.Errorf("merged pin status %q", st)
	}
	s.pinT, s.selA, s.selB = 0, pin-5, pin+5
	drawFrames(u, 1)
	if st := s.proc.status; !strings.HasPrefix(st, "This range (selection on the charts) · Mean over") || strings.Contains(st, "(pinned)") || !strings.HasSuffix(st, back) {
		t.Errorf("selection status %q", st)
	}
	s.selA, s.selB, s.zoom = 0, 0, &zoom{from: pin - 10, to: pin + 10}
	drawFrames(u, 1)
	if st := s.proc.status; !s.proc.ranged || !strings.HasPrefix(st, "This range (zoom) · ") || !strings.HasSuffix(st, back) {
		t.Errorf("zoom status %q (ranged %v)", st, s.proc.ranged)
	}
	s.zoom = nil // Esc: none of them, so [Now] and no range words
	drawFrames(u, 1)
	if st := s.proc.status; s.proc.ranged || strings.Contains(st, "This range") || strings.Contains(st, "Esc or Now") {
		t.Errorf("after Esc: ranged %v status %q", s.proc.ranged, st)
	}
}

// [This range] acts on the newest list, so a failing poll shows in its status too.
func TestRangedStatusShowsPollError(t *testing.T) {
	u, s := lapUI(t, ServerView{}, lvProcs)
	t.Cleanup(s.proc.stopPoll)
	s.pinT = time.Now().Unix()
	drawFrames(u, 1)
	s.proc.mu.Lock()
	s.proc.err, s.proc.started = errors.New("procs: test failure"), time.Now().Add(-time.Minute)
	s.proc.mu.Unlock()
	drawFrames(u, 1)
	if !s.proc.ranged || !strings.Contains(s.proc.status, "procs: test failure") {
		t.Fatalf("ranged %v status %q, want the poll error", s.proc.ranged, s.proc.status)
	}
}
