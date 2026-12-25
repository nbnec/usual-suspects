package main

import (
	"math"
	"strings"
	"testing"
)

// rowFrame: one local frame at second t with the given processes (none: a second without a process scan).
func rowFrame(t int64, ps ...serverProc) serverFrame {
	return serverFrame{T: t, Win: &serverWin{}, Procs: ps}
}

func rowByPID(rows []spanRow, pid int, start uint64) *spanRow {
	for i := range rows {
		if rows[i].PID == pid && rows[i].Start == start {
			return &rows[i]
		}
	}
	return nil
}

func TestSpanRowsKeepProcessesApart(t *testing.T) {
	var fs []serverFrame
	for i := range 10 {
		fs = append(fs, rowFrame(100+int64(i),
			serverProc{PID: 7, Start: 11, Comm: "worker.exe", Group: "app", User: `H\u`, CPU: 10, RSS: 8 << 20, IO: 100, IOWrite: 40, GPU: 2},
			serverProc{PID: 8, Start: 12, Comm: "worker.exe", Group: "app", User: `H\u`, CPU: float64(i), RSS: 16 << 20, IO: 300, IOWrite: 60}))
	}
	rows, cov := spanRows(fs, nil, 100, 110)
	if len(rows) != 2 || cov != 1 {
		t.Fatalf("%d rows, coverage %v: %+v", len(rows), cov, rows)
	}
	a, b := rowByPID(rows, 7, 11), rowByPID(rows, 8, 12)
	if a == nil || b == nil {
		t.Fatalf("rows %+v", rows)
	}
	if a.CPU != 10 || a.RSS != 8<<20 || a.IO != 100 || a.IOWrite != 40 || a.GPU != 2 || a.Seconds != 10 || a.Comm != "worker.exe" || a.Group != "app" || a.User != `H\u` {
		t.Errorf("pid 7: %+v", *a)
	}
	if b.CPU != 4.5 || b.RSS != 16<<20 || b.IOWrite != 60 || b.GPU != 0 {
		t.Errorf("pid 8: %+v", *b)
	}
}

func TestSpanRowsSamePidNewStart(t *testing.T) {
	var fs []serverFrame
	for i := range 10 {
		st := uint64(1)
		if i >= 5 { // frame 6 on: the pid is reused by a new process
			st = 2
		}
		fs = append(fs, rowFrame(100+int64(i), serverProc{PID: 5, Start: st, Comm: "a.exe", Group: "g", CPU: 20}))
	}
	rows, _ := spanRows(fs, nil, 100, 110)
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	for _, st := range []uint64{1, 2} {
		if r := rowByPID(rows, 5, st); r == nil || r.Seconds != 5 || r.CPU != 10 { // 20 % for 5 of 10 scanned seconds
			t.Errorf("start %d: %+v", st, r)
		}
	}
}

// A process missing from some scanned seconds counts 0 there; an unscanned second is no denominator.
func TestSpanRowsScannedDenominator(t *testing.T) {
	fs := []serverFrame{rowFrame(0, serverProc{PID: 1, Comm: "a", Group: "g", CPU: 100}), rowFrame(1), rowFrame(2), rowFrame(3, serverProc{PID: 2, Comm: "b", Group: "g"})}
	rows, cov := spanRows(fs, nil, 0, 4)
	if cov != 0.5 || rowByPID(rows, 1, 0).CPU != 50 {
		t.Fatalf("coverage %v rows %+v", cov, rows)
	}
	if rows, cov = spanRows(fs, nil, 1, 3); len(rows) != 0 || cov != 0 {
		t.Fatalf("no scan: %+v %v", rows, cov)
	}
	shed := rowFrame(1)
	shed.Other.Count = 5 // no rows, but a scan: a scanned second, with no process in it
	if rows, cov = spanRows([]serverFrame{shed}, nil, 0, 2); len(rows) != 0 || cov != 0.5 {
		t.Fatalf("rows empty, Other.Count > 0: %+v %v", rows, cov)
	}
	if rows, cov = spanRows(fs, nil, 5, 5); len(rows) != 0 || cov != 0 {
		t.Fatalf("empty span: %+v %v", rows, cov)
	}
}

func TestSpanRowsRingEqualsWhole(t *testing.T) {
	var whole, ring []serverFrame
	c := newLapCompactor()
	for i := range 30 {
		f := realLapFrame(i, 8)
		for k := range f.Procs {
			f.Procs[k].Start, f.Procs[k].CPU, f.Procs[k].IOWrite = uint64(1e17+k), float64(k)*0.37+float64(i)/7, float64(k*i)*13.3
		}
		if i%4 == 3 {
			f.Procs, f.Other = nil, serverProcOther{} // an unscanned second
		}
		whole = append(whole, f)
		ring = append(ring, c.compact(f))
	}
	want, wc := spanRows(whole, nil, 1_800_000_000, 1_800_000_030)
	got, gc := spanRows(ring, c.names, 1_800_000_000, 1_800_000_030)
	if len(want) != 100 || len(got) != len(want) || wc != gc || wc != 23.0/30 {
		t.Fatalf("%d vs %d rows, coverage %v vs %v", len(got), len(want), gc, wc)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1e-5*math.Max(1, math.Abs(a)) }
	for _, w := range want {
		g := rowByPID(got, w.PID, w.Start)
		if g == nil || g.Comm != w.Comm || g.Group != w.Group || g.User != w.User || g.Seconds != w.Seconds || g.RSS != w.RSS ||
			!near(g.CPU, w.CPU) || !near(g.IO, w.IO) || !near(g.IOWrite, w.IOWrite) || !near(g.GPU, w.GPU) {
			t.Fatalf("pid %d: ring %+v, whole %+v", w.PID, g, w)
		}
	}
}

// A service shown at 164 against 215 because the divisor counted seconds
// without a process scan. Synthetic data: 100 s, 77 with a scan, one process at 100 % in each of those.
func TestRangeQueryScannedDenominator(t *testing.T) {
	var fs []serverFrame
	for i := range 100 {
		if i < 77 {
			fs = append(fs, serverFrame{T: int64(i), Procs: []serverProc{{PID: 1, Comm: "svc.exe", Group: "svc", CPU: 100}}})
		} else {
			fs = append(fs, serverFrame{T: int64(i)})
		}
	}
	d := buildData(ServerView{Frames: fs}, false)
	got, frames := RangeQuery(d, 0, 100)
	if frames != 77 || len(got) == 0 || got[0].Name != "svc/svc.exe" || got[0].Value != 100 {
		t.Fatalf("frames %v, %+v", frames, got)
	}
	if got, frames = RangeQuery(d, 80, 100); len(got) != 0 || frames != 0 {
		t.Fatalf("a span without a scan: %v %+v", frames, got)
	}
}

func TestRoseUsesScannedSeconds(t *testing.T) {
	var fs []serverFrame
	for i := range 40 { // the 20 s before: 10 scanned; the 20 s of the rose: 20 scanned
		if i < 20 && i%2 == 1 {
			fs = append(fs, serverFrame{T: int64(i)})
			continue
		}
		fs = append(fs, serverFrame{T: int64(i), Procs: []serverProc{{PID: 1, Comm: "a", Group: "g", CPU: 10 + float64(i/20)*10}}})
	}
	got, cur, before, bf := RoseVersusBefore(buildData(ServerView{Frames: fs}, false), 20, 40)
	if cur != 20 || bf != 20 || before != 10 || got[0].Value != 20 || got[0].Before != 10 || got[0].Delta != 10 {
		t.Fatalf("before %v, %+v", before, got)
	}
}

func TestBucketScanned(t *testing.T) {
	b := func(t0 int64, s map[string]serverAgg) serverBucket {
		s["host.cpu.user"] = serverAgg{Count: 60}
		return serverBucket{T: t0, Step: 60, Series: s}
	}
	d := buildData(ServerView{Buckets: []serverBucket{b(0, map[string]serverAgg{"host.procs.other.cpu": {Count: 40}}), b(60, map[string]serverAgg{})}}, false)
	if len(d.Scanned) != 2 || d.Scanned[0] != 40 || d.Scanned[1] != 0 || d.N[0] != 60 {
		t.Fatalf("scanned %v, N %v", d.Scanned, d.N)
	}
	d = buildData(ServerView{Buckets: []serverBucket{b(0, map[string]serverAgg{"host.procs.other.cpu": {Count: 40}})}, Frames: []serverFrame{rowFrame(60), rowFrame(61, serverProc{PID: 1, Comm: "a", Group: "g"})}}, false)
	// both frames roll into one 60-s point: 1 of its 2 frames had a scan
	if len(d.Scanned) != 2 || d.Scanned[1] != 1 || d.N[1] != 2 {
		t.Fatalf("scanned with frames %v, N %v", d.Scanned, d.N)
	}
}

func TestFrameTopIOWrite(t *testing.T) {
	f := rowFrame(1,
		serverProc{PID: 1, Comm: "a.exe", Group: "g", IOWrite: 5},
		serverProc{PID: 2, Comm: "b.exe", Group: "g", IOWrite: 50},
		serverProc{PID: 3, Comm: "b.exe", Group: "g", IOWrite: 20})
	l := frameTop(&f)["io_write"]
	if len(l) != 2 || l[0].Name != "g/b.exe" || l[0].Sum != 70 || l[1].Sum != 5 {
		t.Fatalf("io_write top %+v", l)
	}
	h, _ := readGolden(t, "series-golden.json")
	if _, ok := frameTop(&h.Frame)["io_write"]; ok {
		t.Fatal("server frame ranks io_write")
	}
}

// A zero-row second (a local second without a scan) must not break the ring: no rows, no panic.
func TestFrameRowsRing(t *testing.T) {
	c := newLapCompactor()
	f := c.compact(rowFrame(1))
	if r := frameRows(&f, c.names); len(r) != 0 {
		t.Fatalf("rows %+v", r)
	}
}

// A selection over half-scanned seconds says so under its title, and this computer ranks bytes written.
func TestSideShowsScanCoverageAndWritten(t *testing.T) {
	v := lapView(t, 300, func(f *serverFrame, i int) {
		if i%2 == 1 {
			f.Procs, f.Other = nil, serverProcOther{}
		}
	})
	u, s := lapUI(t, v, lvOverview)
	drawFrames(u, 1)
	s.selA, s.selB = v.Frames[100].T, v.Frames[200].T
	drawFrames(u, 1)
	side := strings.Join(s.sideLines, "\n")
	for _, w := range []string{"process data for 50 of 100 s", "Written in this span"} {
		if !strings.Contains(side, w) {
			t.Fatalf("side panel lacks %q:\n%s", w, side)
		}
	}
	if sideValue("io_write", 5e5, 600) != "300.0 MB" || sideValue("io_write", 2e6, 600) != "1.20 GB" {
		t.Fatal(sideValue("io_write", 5e5, 600), sideValue("io_write", 2e6, 600))
	}
}

// A before span with frames but no scan (a shed span) keeps the net list and does not claim "no data before".
func TestSideShedBeforeKeepsNet(t *testing.T) {
	v := lapView(t, 300, func(f *serverFrame, i int) {
		if i < 100 {
			f.Procs, f.Other = nil, serverProcOther{}
		}
	})
	u, s := lapUI(t, v, lvOverview)
	drawFrames(u, 1)
	s.selA, s.selB = v.Frames[100].T, v.Frames[200].T
	drawFrames(u, 1)
	side := strings.Join(s.sideLines, "\n")
	if strings.Contains(side, "no data before") || !strings.Contains(side, "Network") || !strings.Contains(side, "jellyfin.exe") {
		t.Fatalf("side panel:\n%s", side)
	}
}

// Frames with scan times: each scan counts once over the seconds it covers; a scan with no start counts its own second,
// and its copies nothing (the next scan covers them). Scan 100 (no start) copied to 109, scan 110 (from 100) copied to
// 119: in [100, 120) that is 1 + 10 scanned seconds, never more than the span.
func TestSpanRowsScanIntervals(t *testing.T) {
	var fs []serverFrame
	for i := range 20 {
		ts := int64(100 + i)
		f := rowFrame(ts, serverProc{PID: 1, Comm: "a", Group: "g", CPU: 10, RSS: 100})
		f.Self.ScanT = 100
		if ts >= 110 {
			f.Self.ScanT, f.Self.ScanFromT = 110, 100
			f.Procs[0].CPU, f.Procs[0].RSS = 21, 400
		}
		fs = append(fs, f)
	}
	rows, cov := spanRows(fs, nil, 100, 120)
	if cov != 11.0/20 || len(rows) != 1 || math.Abs(rows[0].CPU-(10+10*21)/11.0) > 1e-9 || rows[0].Seconds != 11 ||
		rows[0].RSS != 250 { // RSS is a level: the two scans' readings, once each
		t.Fatalf("coverage %v rows %+v", cov, rows)
	}
}
