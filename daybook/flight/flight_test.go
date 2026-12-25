package flight

import (
	"compress/flate"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"daybook/sample"
)

const t0 = 1_800_000_000

func fr(seq uint64, busy, psi float64) sample.Frame {
	var f sample.Frame
	f.Seq, f.T = seq, t0+int64(seq)
	f.Host.CPU = sample.CPUPct{User: busy, Idle: 100 - busy}
	f.Host.PSI.IOSome = psi
	return f
}

// feed runs Add+Check per frame and returns the paths scheduled.
func feed(r *Recorder, from, to uint64, busy, psi float64) (saved []string) {
	for s := from; s < to; s++ {
		f := fr(s, busy, psi)
		r.Add(f, []sample.Proc{{PID: 1, Start: 1, Comm: "x", Cmdline: "x --secret"}})
		if p, _ := r.Check(f); p != "" {
			saved = append(saved, p)
		}
	}
	return
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, "flight", "*"))
	return m
}

func TestTriggerOnPSI(t *testing.T) {
	dir := t.TempDir()
	r := New(dir, 300, 50, 7)
	if s := feed(r, 1, 11, 5, 19.9); len(s) != 0 {
		t.Fatalf("saved below threshold: %v", s)
	}
	s := feed(r, 11, 12, 5, 20.1)
	r.Close()
	if len(s) != 1 {
		t.Fatalf("want 1 save, got %v", s)
	}
	b, err := os.Open(s[0])
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var rec struct {
		Trigger string
		T       int64
		Frames  []sample.Frame
	}
	if err := json.NewDecoder(flate.NewReader(b)).Decode(&rec); err != nil {
		t.Fatal(err)
	}
	if rec.Trigger == "" || len(rec.Frames) != 11 || rec.T != t0+11 {
		t.Fatalf("bad record: %q %d frames t=%d", rec.Trigger, len(rec.Frames), rec.T)
	}
	if p := rec.Frames[0].Procs; len(p) != 1 || p[0].Cmdline != "x --secret" {
		t.Fatalf("cmdline not reattached: %+v", p)
	}
	if strings.Contains(filepath.Base(s[0]), ":") {
		t.Fatal("colon in file name")
	}
}

func TestTriggerOnSustainedCPUOnly(t *testing.T) {
	r := New(t.TempDir(), 300, 50, 7)
	if s := feed(r, 1, 30, 95, 0); len(s) != 0 { // 29 frames
		t.Fatalf("saved after 29 s: %v", s)
	}
	if s := feed(r, 30, 31, 95, 0); len(s) != 1 {
		t.Fatalf("30th second should save: %v", s)
	}
	r.Close()
}

func TestSeqGapResetsCPUCount(t *testing.T) {
	r := New(t.TempDir(), 300, 50, 7)
	feed(r, 1, 20, 95, 0)
	if s := feed(r, 25, 45, 95, 0); len(s) != 0 { // gap at 20..24, only 20 since
		t.Fatalf("gap did not reset: %v", s)
	}
	r.Close()
}

func TestIOWaitNotBusy(t *testing.T) {
	r := New(t.TempDir(), 300, 50, 7)
	var got string
	for s := uint64(1); s < 60; s++ {
		f := fr(s, 0, 0)
		f.Host.CPU = sample.CPUPct{User: 5, IOWait: 94, Idle: 1}
		r.Add(f, nil)
		if p, _ := r.Check(f); p != "" {
			got = p
		}
	}
	if got != "" {
		t.Fatal("iowait counted as busy")
	}
}

func TestCooldownTenMinutes(t *testing.T) {
	r := New(t.TempDir(), 300, 50, 7)
	if s := feed(r, 1, 2, 5, 50); len(s) != 1 {
		t.Fatal("first trigger")
	}
	r.Close()
	if s := feed(r, 2, 600, 5, 50); len(s) != 0 {
		t.Fatalf("saved inside cooldown: %v", s)
	}
	if s := feed(r, 601, 602, 5, 50); len(s) != 1 { // T = seq+t0, 600 s after seq 1
		t.Fatalf("no save after cooldown: %v", s)
	}
	r.Close()
}

func TestCapFiftyFilesAndAge(t *testing.T) {
	dir := t.TempDir()
	fd := filepath.Join(dir, "flight")
	os.MkdirAll(fd, 0o700)
	now := time.Unix(t0+1, 0).UTC()
	mk := func(name string) { os.WriteFile(filepath.Join(fd, name), []byte("x"), 0o600) }
	for i := 1; i <= 60; i++ { // 60 recent, hourly
		mk(now.Add(-time.Duration(i)*time.Hour).Format(nameLayout) + ".json.z")
	}
	old := now.Add(-8*24*time.Hour).Format(nameLayout) + ".json.z"
	mk(old)
	mk("notes.txt")
	r := New(dir, 300, 50, 7)
	feed(r, 1, 2, 5, 50)
	r.Close()
	fs := files(t, dir)
	n := 0
	for _, f := range fs {
		if strings.HasSuffix(f, ".json.z") {
			n++
		}
	}
	if n != 50 {
		t.Fatalf("want 50 recordings, got %d", n)
	}
	if _, err := os.Stat(filepath.Join(fd, old)); err == nil {
		t.Fatal("old file kept")
	}
	if _, err := os.Stat(filepath.Join(fd, "notes.txt")); err != nil {
		t.Fatal("foreign file removed")
	}
	if _, err := os.Stat(filepath.Join(fd, now.Format(nameLayout)+".json.z")); err != nil {
		t.Fatal("newest recording removed")
	}
}

func TestCmdlineMapShrinks(t *testing.T) {
	r := New(t.TempDir(), 300, 50, 7)
	for i := 1; i <= 400; i++ { // a fresh identity every frame
		r.Add(fr(uint64(i), 0, 0), []sample.Proc{{PID: i, Start: 1, Cmdline: "c"}, {PID: 0, Start: 9, Cmdline: "k"}})
	}
	if len(r.cmd) != 301 { // 300 unique + the one constant identity
		t.Fatalf("cmd map %d, want 301", len(r.cmd))
	}
	for i := 401; i <= 700; i++ { // constant identity only: the unique ones must all age out
		r.Add(fr(uint64(i), 0, 0), []sample.Proc{{PID: 0, Start: 9, Cmdline: "k"}})
	}
	if len(r.cmd) != 1 {
		t.Fatalf("cmd map %d, want 1", len(r.cmd))
	}
	for _, e := range r.ring {
		for _, p := range e.procs {
			if p.Cmdline != "" {
				t.Fatal("ring holds a cmdline")
			}
		}
	}
}

func TestSaveInProgressDropsSecondTrigger(t *testing.T) {
	r := New(t.TempDir(), 300, 50, 7)
	gate := make(chan struct{})
	r.beforeWrite = func() { <-gate }
	if s := feed(r, 1, 2, 5, 50); len(s) != 1 {
		t.Fatal("first save not scheduled")
	}
	r.cooldown = 0 // so only the busy writer can refuse
	if s := feed(r, 2, 3, 5, 50); len(s) != 0 {
		t.Fatal("second trigger accepted while writer busy")
	}
	close(gate)
	r.Close()
	if n := len(files(t, r.dir)); n != 1 {
		t.Fatalf("want 1 file, got %d", n)
	}
}

func TestSkipWhenDiskLow(t *testing.T) {
	r := New(t.TempDir(), 300, 50, 7)
	r.Skip(func() bool { return true })
	if s := feed(r, 1, 5, 5, 50); len(s) != 0 {
		t.Fatalf("saved while paused: %v", s)
	}
	r.Skip(func() bool { return false })
	if s := feed(r, 5, 6, 5, 50); len(s) != 1 {
		t.Fatal("no save after recovery")
	}
	r.Close()
}

func TestZeroCPUFrameIsNoData(t *testing.T) {
	r := New(t.TempDir(), 300, 50, 7)
	var got []string
	for s := uint64(1); s <= 40; s++ {
		f := fr(s, 95, 0)
		if s == 15 {
			f.Host.CPU = sample.CPUPct{}
		}
		r.Add(f, nil)
		if p, _ := r.Check(f); p != "" {
			got = append(got, p)
		}
	}
	r.Close()
	if len(got) != 0 { // 25 busy frames after the gap
		t.Fatalf("gap frame counted as busy: %v", got)
	}
}

func TestPruneRemovesStaleTmp(t *testing.T) {
	dir := t.TempDir()
	fd := filepath.Join(dir, "flight")
	os.MkdirAll(fd, 0o700)
	old, fresh := filepath.Join(fd, "tmp-old"), filepath.Join(fd, "tmp-new")
	os.WriteFile(old, nil, 0o600)
	os.WriteFile(fresh, nil, 0o600)
	h := time.Now().Add(-2 * time.Hour)
	os.Chtimes(old, h, h)
	New(dir, 300, 50, 7).prune(time.Now())
	if _, err := os.Stat(old); err == nil {
		t.Fatal("stale tmp kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("fresh tmp removed")
	}
}

func TestPruneAtStartAndHourly(t *testing.T) {
	dir := t.TempDir()
	fd := filepath.Join(dir, "flight")
	os.MkdirAll(fd, 0o700)
	mk := func(at time.Time) string {
		p := filepath.Join(fd, at.UTC().Format(nameLayout)+".json.z")
		os.WriteFile(p, []byte("x"), 0o600)
		return p
	}
	gone := func(p string) bool {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(p); err != nil {
				return true
			}
		}
		return false
	}
	stale := mk(time.Now().Add(-8 * 24 * time.Hour))
	hourly := mk(time.Unix(t0+3600, 0).Add(-8 * 24 * time.Hour)) // stale only by the frames' clock (t0 is in the future)
	r := New(dir, 300, 50, 7)
	if !gone(stale) {
		t.Fatal("a recording past 7 days survived New")
	}
	if _, err := os.Stat(hourly); err != nil {
		t.Fatal("pruned before its time")
	}
	r.Check(fr(3599, 5, 0)) // within the hour: no prune yet
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(hourly); err != nil {
		t.Fatal("pruned without an hour boundary")
	}
	r.Check(fr(3600, 5, 0))
	if !gone(hourly) {
		t.Fatal("the hour boundary did not prune")
	}
	r.Close()
}
