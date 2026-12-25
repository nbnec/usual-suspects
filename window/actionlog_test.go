package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLogAppendRead(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	if es, err := readLog(50); err != nil || len(es) != 0 {
		t.Fatalf("no log yet: %v, %v", es, err)
	}
	for i := range 3 {
		if err := appendLog(logEntry{T: int64(100 + i), Action: "End", Target: "Example app (exampleapp.exe) PID " + strconv.Itoa(i), Result: "Ended."}); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(logPath(), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"t":200,"action":"End","tar`) // a write torn by a kill
	f.Close()
	es, err := readLog(2)
	if err != nil || len(es) != 2 || es[0].T != 102 || es[1].T != 101 {
		t.Fatalf("newest 2: %+v, %v", es, err)
	}
	if es, _ := readLog(50); len(es) != 3 || es[2].Target != "Example app (exampleapp.exe) PID 0" {
		t.Fatalf("all: %+v", es)
	}
	if err := appendLog(logEntry{T: 300, Action: "End", Result: "Ended."}); err != nil { // after the torn line, on a line of its own
		t.Fatal(err)
	}
	if es, _ := readLog(1); len(es) != 1 || es[0].T != 300 {
		t.Fatalf("the entry after a torn line: %+v", es)
	}
	if es, _ := readLog(50); len(es) != 4 {
		t.Fatalf("%d entries, want 4", len(es))
	}
}

func TestLogCapLines(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	for i := range 5 { // the first appends make the file
		if err := appendLog(logEntry{T: int64(i), Action: "CPU priority", Result: "Normal → Below normal"}); err != nil {
			t.Fatal(err)
		}
	}
	var full strings.Builder // then a full log, written at once (2000 appends take long on a scanned disk)
	for i := range logMaxLines {
		full.WriteString(`{"t":` + strconv.Itoa(i) + `,"action":"CPU priority","target":"","result":"Normal → Below normal"}` + "\n")
	}
	if err := os.WriteFile(logPath(), []byte(full.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := logMaxLines; i < logMaxLines+10; i++ {
		if err := appendLog(logEntry{T: int64(i), Action: "CPU priority", Result: "Normal → Below normal"}); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(logPath())
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "\n"); n > logMaxLines {
		t.Fatalf("%d lines, cap %d", n, logMaxLines)
	}
	es, _ := readLog(logMaxLines + 10)
	if len(es) == 0 || es[0].T != logMaxLines+9 || es[len(es)-1].T < 10 {
		t.Fatalf("kept %d entries, newest %d, oldest %d: want the newest kept", len(es), es[0].T, es[len(es)-1].T)
	}
}

// An action on a row whose command line is on screen: the log holds the target, never the line.
func TestLogHasNoCmdline(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	f := newFake()
	u, s := actUI(t, ServerView{}, f)
	row := fakeRow(f, 100)
	s.proc.det.line = revealedLine // the details row shows it
	actReady(t, u, row)
	s.proc.act.btn("end").Click()
	drawAct(u, row)
	answer(t, u, row, forceLabel)
	actSettle(t, u, row)
	b, err := os.ReadFile(logPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"zq7-synthetic-secret", "--token", "--out"} {
		if strings.Contains(string(b), part) {
			t.Fatalf("the log holds %q: %s", part, b)
		}
	}
	if !strings.Contains(string(b), "exampleapp.exe") || !strings.Contains(string(b), "PID 100") {
		t.Fatalf("the log does not name the target: %s", b)
	}
}

// [Log] on this computer's Processes view shows the newest 50 entries, newest first.
func TestLogPanelShowsNewest(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	for i := range 60 {
		appendLog(logEntry{T: int64(1000 + i), Action: "End", Target: "entry " + strconv.Itoa(i), Result: "Ended."})
	}
	u, s, _ := localLive(t)
	drawFrames(u, 1)
	s.proc.act.btn("log").Click()
	drawFrames(u, 2)
	a := &s.proc.act
	if !a.showLog || len(a.logRows) != 50 || !strings.Contains(a.logRows[0], "entry 59") || !strings.Contains(a.logRows[49], "entry 10") {
		t.Fatalf("log rows %d: %q", len(a.logRows), a.logRows)
	}
}

// A trim that fails after the entry was written reports the trim, not a lost entry.
func TestLogTrimFailureIsDistinct(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	appendLog(logEntry{T: 1, Action: "End"})
	var full strings.Builder
	for i := range logMaxLines {
		full.WriteString(`{"t":` + strconv.Itoa(i) + `,"action":"End","target":"","result":""}` + "\n")
	}
	os.WriteFile(logPath(), []byte(full.String()), 0o644)
	os.MkdirAll(logPath()+".tmp", 0o755) // the temp file can't be written
	err := appendLog(logEntry{T: 9999, Action: "End"})
	if !errors.Is(err, errLogTrim) {
		t.Fatalf("err %v, want errLogTrim", err)
	}
	if es, _ := readLog(1); len(es) != 1 || es[0].T != 9999 {
		t.Fatalf("the entry was not written: %+v", es)
	}
}

func TestActionLogDays(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	for _, ageDays := range []int{40, 31, 29, 1} {
		if err := appendLog(logEntry{T: now.Unix() - int64(ageDays)*86400, Action: "End", Result: "Ended."}); err != nil {
			t.Fatal(err)
		}
	}
	if err := pruneLog(30, now); err != nil {
		t.Fatal(err)
	}
	es, _ := readLog(10)
	if len(es) != 2 || es[0].T != now.Unix()-86400 || es[1].T != now.Unix()-29*86400 {
		t.Fatalf("kept %+v", es)
	}
	if err := pruneLog(0, now); err != nil { // 0: the default of 30
		t.Fatal(err)
	}
	if es, _ := readLog(10); len(es) != 2 {
		t.Errorf("default days dropped entries: %+v", es)
	}
}

func TestLogConcurrentAppendAndPrune(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	now := time.Now()
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := appendLog(logEntry{T: now.Unix(), Action: "End", Target: strconv.Itoa(i), Result: "Ended."}); err != nil {
				t.Error(err)
			}
		}()
		if i%20 == 0 {
			wg.Add(1)
			go func() { defer wg.Done(); pruneLog(30, now) }()
		}
	}
	wg.Wait()
	if es, _ := readLog(500); len(es) != 200 {
		t.Errorf("%d entries, want 200", len(es))
	}
}

func TestPruneKeepsUnparseableLines(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	now := time.Now()
	old := `{"t":5,"action":"End","target":"","result":"x"}`
	os.MkdirAll(filepath.Dir(logPath()), 0o755)
	os.WriteFile(logPath(), []byte(old+"\n"+`{"t":9,"action":"End","tar`+"\n"+`{"action":"End"}`+"\n"), 0o644)
	if err := pruneLog(30, now); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(logPath())
	if strings.Contains(string(b), `"t":5`) || !strings.Contains(string(b), `"tar`) || !strings.Contains(string(b), `{"action":"End"}`) {
		t.Errorf("%q", b)
	}
}
