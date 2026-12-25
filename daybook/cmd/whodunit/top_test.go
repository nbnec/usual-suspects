package main

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"daybook/sample"
)

// topServer answers each range request from frames, as the collector does: [from, to] inclusive.
func topServer(t *testing.T, frames []sample.Frame) (*fakeServer, string) {
	t.Helper()
	return startFake(t, func(n int, line string) string {
		var q struct {
			Kind     string
			From, To int64
		}
		json.Unmarshal([]byte(line), &q)
		if q.Kind != "range" {
			return ""
		}
		var b strings.Builder
		count := 0
		for _, f := range frames {
			if f.T >= q.From && f.T <= q.To {
				j, _ := json.Marshal(f)
				fmt.Fprintf(&b, "{\"kind\":\"rframe\",\"id\":1,\"frame\":%s}\n", j)
				count++
			}
		}
		fmt.Fprintf(&b, `{"kind":"reply","id":1,"op":"range","n":%d}`, count)
		return b.String()
	})
}

// topFrames are 4 s from t0 with the third missing: seconds asked 5 when the range is [t0, t0+4].
func topFrames(t0 int64) []sample.Frame {
	fs := make([]sample.Frame, 4)
	for i, off := range []int64{0, 1, 3, 4} {
		fs[i] = sample.Frame{
			T:     t0 + off,
			Host:  sample.Host{NCPU: 8, CPU: sample.CPUPct{User: 50, Idle: 50}},
			Other: sample.ProcOther{CPU: 40},
			Self:  sample.Self{ScanT: t0 + off},
			Win:   &sample.Win{CommitUsed: 10 << 30, CommitLimit: 40 << 30},
		}
	}
	fs[3].Self.ScanT = fs[3].T - 11
	// "Two.exe": two processes, in two frames only. "steady": every frame. "disk": one frame, most IO.
	two := []sample.Proc{
		{PID: 1, Start: 1, Comm: "Two.exe", Group: "g1", CPU: 100, RSS: 100 << 20},
		{PID: 2, Start: 2, Comm: "two.exe", Group: "g1", CPU: 100, RSS: 100 << 20},
	}
	steady := sample.Proc{PID: 3, Start: 3, Comm: "steady", Group: "unattributed", CPU: 120, RSS: 1 << 30, IO: 10}
	fs[0].Procs = append([]sample.Proc{steady}, two...)
	fs[1].Procs = append([]sample.Proc{steady}, two...)
	fs[2].Procs = []sample.Proc{steady, {PID: 4, Start: 4, Comm: "disk.exe", Group: "g2", CPU: 4, RSS: 1 << 20, IO: 8 << 20}}
	fs[3].Procs = []sample.Proc{steady}
	return fs
}

type topJSON struct {
	Program, Group                              string
	CPUAvg, CPUPeak                             float64
	AvgPrivWsBytes, PeakPrivWsBytes, IOAvg      int64
	Kind, Note                                  string
	Procs                                       int
	From, To, Seconds, Frames, Gaps, LongestGap int64
	StaleFrames, NCPU                           int64
	MachineCPUAvg, MachineCPUPeak, OtherCPUAvg  float64
	CommitAvg, CommitPeak, CommitLimit          int64
}

func topRows(t *testing.T, args ...string) (head topJSON, rows []topJSON) {
	t.Helper()
	code, out, errS := hq(args...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errS)
	}
	for i, l := range strings.Split(strings.TrimSpace(out), "\n") {
		var r topJSON
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("%v: %s", err, l)
		}
		if i == 0 {
			head = r
		} else {
			rows = append(rows, r)
		}
	}
	return head, rows
}

func names(rows []topJSON) string {
	var s []string
	for _, r := range rows {
		s = append(s, r.Program)
	}
	return strings.Join(s, ",")
}

func TestWhodunitTopAggregates(t *testing.T) {
	t0 := time.Now().Unix() - 1000
	_, p := topServer(t, topFrames(t0))
	base := []string{"-sock", p, "top", "-json", "-from", fmt.Sprint(t0), "-to", fmt.Sprint(t0 + 4)}
	head, rows := topRows(t, base...)
	want := topJSON{From: t0, To: t0 + 4, Seconds: 5, Frames: 4, Gaps: 1, LongestGap: 1, StaleFrames: 1, NCPU: 8,
		Note: lowerBound, MachineCPUAvg: 4, MachineCPUPeak: 4, OtherCPUAvg: 0.4, CommitAvg: 10 << 30, CommitPeak: 10 << 30, CommitLimit: 40 << 30}
	if head != want {
		t.Fatalf("header %+v, want %+v", head, want)
	}
	if names(rows) != "steady,two,disk" {
		t.Fatalf("cpu order %s", names(rows))
	}
	two := topJSON{Program: "two", Group: "g1", CPUAvg: 1, CPUPeak: 2, AvgPrivWsBytes: 100 << 20, PeakPrivWsBytes: 200 << 20, Procs: 2}
	if rows[1] != two {
		t.Fatalf("two %+v, want %+v", rows[1], two)
	}
	if r := rows[0]; math.Abs(r.CPUAvg-1.2) > 1e-9 || r.Group != "unattributed" || r.IOAvg != 10 || r.Procs != 1 {
		t.Fatalf("steady %+v", r)
	}
	for by, order := range map[string]string{"mem": "steady,two,disk", "io": "disk,steady,two"} {
		if _, rows := topRows(t, append(base, "-by", by)...); names(rows) != order {
			t.Fatalf("-by %s: %s", by, names(rows))
		}
	}
	if _, rows := topRows(t, append(base, "-n", "1")...); names(rows) != "steady" {
		t.Fatalf("-n 1: %s", names(rows))
	}
	if _, rows := topRows(t, append(base, "-n", "0")...); len(rows) != 3 {
		t.Fatalf("-n 0: %s", names(rows))
	}
}

func TestWhodunitTopText(t *testing.T) {
	t0 := time.Now().Unix() - 1000
	fake, p := topServer(t, topFrames(t0))
	code, out, errS := hq("-sock", p, "top", "-from", fmt.Sprint(t0), "-to", fmt.Sprint(t0+4))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errS)
	}
	for _, want := range []string{"UTC", "(5s)", "4 frames of 5 s, 1 gaps (longest 1 s), 1 with a process list older than 10 s",
		"CPU avg 4.00 peak 4.00 of 8 cores", "commit avg 10.0 GB peak 10.0 GB of 40.0 GB", "0.40 cores",
		"program", "unattributed", "avg ws", "peak ws", lowerBound} {
		if !strings.Contains(out, want) {
			t.Fatalf("lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "2.0 MB/s") || strings.Contains(out, "%") {
		t.Fatalf("io units or percent:\n%s", out)
	}
	if !strings.Contains(errS, "frames=4 ") {
		t.Fatalf("summary %s", errS)
	}
	if !strings.Contains(fake.got()[0], `"slim":true`) {
		t.Fatalf("local first line %s", fake.got()[0])
	}
	if l := firstLine("remote", "top", 0, true); strings.Contains(l, "slim") {
		t.Fatalf("slim to the remote: %s", l)
	}
}

func TestWhodunitTopNoCommitOnLinux(t *testing.T) {
	t0 := time.Now().Unix() - 1000
	_, p := topServer(t, []sample.Frame{{T: t0}})
	code, out, errS := hq("-sock", p, "top", "-from", fmt.Sprint(t0), "-to", fmt.Sprint(t0+1))
	if code != 0 || strings.Contains(out, "commit") {
		t.Fatalf("exit %d: %s %s", code, errS, out)
	}
}

func TestWhodunitTopLongRangeInSteps(t *testing.T) {
	now := time.Now().Unix()
	var frames []sample.Frame
	for i := now - 7300; i <= now; i++ {
		frames = append(frames, sample.Frame{T: i})
	}
	fake, p := topServer(t, frames)
	head, _ := topRows(t, "-sock", p, "top", "-json", "-last", "2h")
	lines := fake.got()
	if len(lines) != 3 {
		t.Fatalf("server saw %v", lines)
	}
	var a, b struct{ From, To int64 }
	json.Unmarshal([]byte(lines[1]), &a)
	json.Unmarshal([]byte(lines[2]), &b)
	if a.To-a.From+1 != 3600 || b.To-b.From+1 != 3600 || b.From != a.To+1 || b.To < now-2 {
		t.Fatalf("requests %+v %+v", a, b)
	}
	if head.From != a.From || head.To != b.To || head.Frames != 7200 || head.Gaps != 0 {
		t.Fatalf("header %+v", head)
	}
}

func TestWhodunitTopUsage(t *testing.T) {
	fake, p := startFake(t, nil)
	for _, args := range [][]string{
		{},
		{"-last", "10m", "-from", "1", "-to", "5"},
		{"-from", "1"},
		{"-last", "10m", "-by", "gpu"},
		{"-last", "10m", "-per", "proc"},
		{"-last", "10m", "-n", "-1"},
		{"-last", "200h"},
		{"-last", "-1m"},
		{"-from", "5", "-to", "5"},
	} {
		code, out, errS := hq(append([]string{"-sock", p, "top"}, args...)...)
		if code != 2 || out != "" {
			t.Fatalf("%v: exit %d, out %q, err %q", args, code, out, errS)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(fake.got()); n != 0 {
		t.Fatalf("server saw %d lines, want 0", n)
	}
}

func TestWhodunitTopRefusedOrEmpty(t *testing.T) {
	now := time.Now().Unix()
	_, p := topServer(t, nil)
	if code, out, errS := hq("-sock", p, "top", "-last", "1m"); code != 1 || out != "" || !strings.Contains(errS, "no frames") {
		t.Fatalf("empty: exit %d: %s %s", code, errS, out)
	}
	_, p = startFake(t, func(n int, line string) string {
		if n != 2 {
			return ""
		}
		return fmt.Sprintf(`{"kind":"rframe","id":1,"frame":{"t":%d}}`, now-30) + "\n" + `{"kind":"reply","id":1,"op":"range","err":"range: boom"}`
	})
	if code, out, errS := hq("-sock", p, "top", "-last", "1m"); code != 1 || out != "" || !strings.Contains(errS, "partial") {
		t.Fatalf("partial: exit %d: %s %s", code, errS, out)
	}
}

// groupFrames are two seconds: the idle group "claude" holds memory and io but has no process in Procs (below the top N).
func groupFrames(t0 int64) []sample.Frame {
	busy := sample.Cgroup{ID: "app/busy", Name: "busy", Kind: "app", CPU: 200, MemAnon: 1 << 30}
	rest := sample.Cgroup{ID: "other", Name: "other", Kind: "app", CPU: 1, MemAnon: 2 << 30}
	idle := func(gb uint64) sample.Cgroup {
		return sample.Cgroup{ID: "app/claude", Name: "claude", Kind: "app", CPU: 2, MemAnon: gb << 30, IORead: 100, IOWrite: 200}
	}
	procs := []sample.Proc{{PID: 1, Start: 1, Comm: "busy.exe", Group: "busy", CPU: 200, RSS: 1 << 30}}
	return []sample.Frame{
		{T: t0, Procs: procs, Cgroups: []sample.Cgroup{busy, idle(6), rest}},
		{T: t0 + 1, Procs: procs, Cgroups: []sample.Cgroup{busy, idle(8), rest}},
	}
}

func TestWhodunitTopPerGroup(t *testing.T) {
	t0 := time.Now().Unix() - 1000
	_, p := topServer(t, groupFrames(t0))
	base := []string{"-sock", p, "top", "-from", fmt.Sprint(t0), "-to", fmt.Sprint(t0 + 1), "-per", "group", "-by", "mem"}
	head, rows := topRows(t, append(base, "-json")...)
	if head.Note != "" || len(rows) != 3 {
		t.Fatalf("header %+v rows %+v", head, rows)
	}
	want := topJSON{Group: "claude", Kind: "app", CPUAvg: 0.02, CPUPeak: 0.02, AvgPrivWsBytes: 7 << 30, PeakPrivWsBytes: 8 << 30, IOAvg: 300}
	if rows[0] != want {
		t.Fatalf("claude %+v, want %+v", rows[0], want)
	}
	if rows[1].Group != "other (the rest)" || rows[2].Group != "busy" {
		t.Fatalf("mem order %+v", rows)
	}
	code, out, errS := hq(base...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errS)
	}
	for _, want := range []string{"group", "kind", "avg ws", "peak ws", "7.0 GB", "8.0 GB", "other (the rest)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "procs") || strings.Contains(out, lowerBound) || strings.Contains(out, "no group totals") {
		t.Fatalf("group text:\n%s", out)
	}
}

func TestWhodunitTopPerGroupWithoutGroups(t *testing.T) {
	t0 := time.Now().Unix() - 1000
	frames := groupFrames(t0)
	frames[1].Cgroups = nil
	_, p := topServer(t, frames)
	code, out, errS := hq("-sock", p, "top", "-per", "group", "-from", fmt.Sprint(t0), "-to", fmt.Sprint(t0+1))
	if code != 0 || !strings.Contains(out, "1 frames had no group totals") {
		t.Fatalf("some: exit %d: %s %s", code, errS, out)
	}
	frames[0].Cgroups = nil
	_, p = topServer(t, frames)
	code, out, errS = hq("-sock", p, "top", "-per", "group", "-from", fmt.Sprint(t0), "-to", fmt.Sprint(t0+1))
	if code != 1 || out != "" || !strings.Contains(errS, "no group totals") {
		t.Fatalf("none: exit %d: %s %s", code, errS, out)
	}
}
