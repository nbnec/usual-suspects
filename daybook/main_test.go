package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"daybook/flight"
	"daybook/memlock"
	"daybook/sample"
	"daybook/store"
	"daybook/stream"
)

func TestOutEvents(t *testing.T) {
	gate := make(chan struct{})
	st, err := store.Open(t.TempDir(), func() uint64 { <-gate; return 0 }) // writer stalls, then disk is "full"
	if err != nil {
		t.Fatal(err)
	}
	rec := flight.New(t.TempDir(), 300, 50, 7)
	var got []sample.Frame
	out := newOut(st, rec, func(f sample.Frame, _ []sample.Proc) { got = append(got, f) }, nil, "", nil)
	kinds := func(f sample.Frame) []string {
		var k []string
		for _, e := range f.Events {
			k = append(k, e.Kind)
		}
		return k
	}
	const t0 = 1_800_000_000
	seq := uint64(0)
	tick := func() sample.Frame {
		seq++
		f := sample.Frame{Seq: seq, T: t0 + int64(seq)}
		if seq == 1 {
			f.Host.PSI.CPUSome = 50 // fires the flight recorder
		}
		out(f, nil)
		return got[len(got)-1]
	}

	tick()
	if f := tick(); !slices.Contains(kinds(f), "flight-recording") || f.Events[0].Text != "20270115T080001Z.json.z" {
		t.Fatalf("frame 2 events %+v, want the flight recording by name", f.Events)
	}
	for range 300 { // the stalled writer holds frame 1, the queue 300 more: one is dropped
		tick()
	}
	if f := tick(); !slices.Contains(kinds(f), "store-drops") {
		t.Fatalf("events %v, want store-drops", kinds(f))
	}
	n := 0
	for range 60 { // still dropping every tick: one more event a minute later, not 60
		if f := tick(); slices.Contains(kinds(f), "store-drops") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d store-drops events in 60 s, want 1", n)
	}
	close(gate)
	for deadline := time.Now().Add(5 * time.Second); !st.Paused(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("store never paused")
		}
	}
	if f := tick(); !slices.Contains(kinds(f), "recording-paused") || !f.Self.Paused {
		t.Fatalf("events %v paused %v, want recording-paused", kinds(f), f.Self.Paused)
	}
	if f := tick(); len(f.Events) != 0 || !f.Self.Paused { // no state change, no new drops: no events
		t.Fatalf("events %v, want none", kinds(f))
	}
	// The rollups hold the event exactly once (the store adds none of its own).
	tick() // the writer handles frames in order: once LastSeq reaches this one, the ones above are in their buckets
	for deadline := time.Now().Add(5 * time.Second); st.LastSeq() < seq; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("store never caught up")
		}
	}
	bs, err := st.Query(t0, t0+int64(seq), 3600)
	if err != nil {
		t.Fatal(err)
	}
	n = 0
	for _, b := range bs {
		for _, e := range b.Events {
			if e.Kind == "recording-paused" {
				n++
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d recording-paused events in the rollup, want 1", n)
	}
	rec.Close()
	st.Close()
}

// TestRestartSeqResumes: frames 51..60 were streamed but lost with the killed process, so the store's last Seq is 50.
// A client that saw 60 reconnects after the restarted collector has made 20 frames: it must get a reset or all 20.
func TestRestartSeqResumes(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Unix()
	st, err := store.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= 50; i++ {
		st.Append(sample.Frame{Seq: uint64(i), T: now - 100 + i})
	}
	st.Close()
	if st, err = store.Open(dir, nil); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv, err := stream.Listen(filepath.Join(dir, "s.sock"), st)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	defer srv.Close()
	first := restartSeq(st.LastSeq())
	for i := range uint64(20) {
		f := sample.Frame{Seq: first + i, T: now + int64(i)}
		st.Append(f)
		srv.Publish(f)
	}
	for deadline := time.Now().Add(5 * time.Second); st.LastSeq() < first+19; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("store never caught up")
		}
	}
	c, err := net.Dial("unix", filepath.Join(dir, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, `{"fromSeq":60}`+"\n")
	sc := bufio.NewScanner(c)
	sc.Buffer(nil, 1<<24)
	var got []uint64
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for len(got) < 20 && sc.Scan() {
		var m stream.Msg
		json.Unmarshal(sc.Bytes(), &m)
		switch {
		case m.Kind == "reset":
			return
		case m.Kind == "frame":
			got = append(got, m.Frame.Seq)
		}
	}
	if len(got) != 20 || got[0] != first {
		t.Fatalf("after the restart the client got seqs %v, want the 20 from %d or a reset", got, first)
	}
}

// TestHelperService is the child of the service tests: it serves on DAYBOOK_HELPER_DIR until killed.
func TestHelperService(t *testing.T) {
	dir := os.Getenv("DAYBOOK_HELPER_DIR")
	if dir == "" {
		t.Skip("helper process only")
	}
	cfg := defaultConfig()
	cfg.DataDir, cfg.SocketPath = filepath.Join(dir, "data"), filepath.Join(dir, "s.sock")
	cfg.CPURate, _ = strconv.Atoi(os.Getenv("DAYBOOK_HELPER_CPU_RATE"))
	cfg.WSMinMB = 0                                                       // test runs never pin a working set
	cfg.MemLockMB, _ = strconv.Atoi(os.Getenv("DAYBOOK_HELPER_MEM_LOCK")) // unset: 0, test runs lock no memory
	if cfg.MemLockMB > 0 {
		memlock.SetFirstDelayForTest(0)      // the first slice in the first 10-s slot, not 10 s after the start
		memlock.SetSliceForTest(time.Second) // 1-s slices: the first pass takes seconds, not minutes
	}
	os.Exit(serve(context.Background(), cfg))
}

// startService runs serve in a child process (the Job Object must not capture the test binary) and returns
// it with a live-frame reader on its socket.
func startService(t *testing.T, cpuRate int) (*exec.Cmd, string, *frameReader) {
	t.Helper()
	return startServiceLock(t, cpuRate, 0)
}

// startServiceLock is startService with mem_lock_mb lockMB (0: off).
func startServiceLock(t *testing.T, cpuRate, lockMB int) (*exec.Cmd, string, *frameReader) {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperService$")
	cmd.Env = append(os.Environ(), "DAYBOOK_HELPER_DIR="+dir, "DAYBOOK_HELPER_CPU_RATE="+strconv.Itoa(cpuRate),
		"DAYBOOK_HELPER_MEM_LOCK="+strconv.Itoa(lockMB))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() }) // before TempDir's cleanup: the child holds files there
	var c net.Conn
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var err error
		if c, err = net.Dial("unix", filepath.Join(dir, "s.sock")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no socket:", err)
		}
	}
	t.Cleanup(func() { c.Close() })
	if _, err := io.WriteString(c, `{"fromSeq":0}`+"\n"); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(c)
	sc.Buffer(nil, 1<<24)
	return cmd, filepath.Join(dir, "data"), &frameReader{c, sc}
}

type frameReader struct {
	c  net.Conn
	sc *bufio.Scanner
}

// nextFrame returns the next frame; a stream silent for 5 s fails the test.
func nextFrame(t *testing.T, r *frameReader) sample.Frame {
	t.Helper()
	r.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for r.sc.Scan() {
		var m stream.Msg
		if err := json.Unmarshal(r.sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		if m.Kind == "frame" && m.Frame != nil {
			return *m.Frame
		}
	}
	t.Fatal("stream ended:", r.sc.Err())
	return sample.Frame{}
}

func TestRunServiceSmokeWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows samplers")
	}
	_, data, sc := startService(t, 10000)
	deadline := time.Now().Add(5 * time.Second)
	var cgs, filled bool // filled: something only WinFiller.Extra writes (per-core load from WinShared)
	for n := 0; n < 2 || !cgs || !filled; n++ {
		if time.Now().After(deadline) {
			t.Fatalf("%d frames in 5 s, cgroups seen %v, per-core load seen %v", n, cgs, filled)
		}
		f := nextFrame(t, sc)
		if !strings.HasPrefix(f.Self.Limits, "limits: ok cpu_rate 10000 mem 300 MiB") {
			t.Fatalf("frame %d: self.limits %q", n, f.Self.Limits)
		}
		if f.Win == nil || len(f.Procs) == 0 {
			t.Fatalf("frame %d: win %v, %d procs", n, f.Win != nil, len(f.Procs))
		}
		cgs = cgs || len(f.Cgroups) > 0
		filled = filled || f.Win.RunQueue > 0 || slices.ContainsFunc(f.Win.Cores, func(c sample.Core) bool { return c.Util > 0 })
		t.Logf("frame %d: %d procs, %d groups, run queue %v, sat %q, gpu %q", n, len(f.Procs), len(f.Cgroups), f.Win.RunQueue, f.Win.SatState, f.Win.GPUState)
	}
	b, err := os.ReadFile(filepath.Join(data, "health.json"))
	if err != nil {
		t.Fatal(err)
	}
	var h health
	if err := json.Unmarshal(b, &h); err != nil || !strings.HasPrefix(h.Limits, "limits: ok cpu_rate 10000 mem 300 MiB") {
		t.Fatalf("health %s (%v)", b, err)
	}
}

type fullSink struct {
	fullT int64
	pub   []sample.Frame
}

func (s *fullSink) SetFull(t int64, _ []sample.Proc) { s.fullT = t }
func (s *fullSink) Publish(f sample.Frame)           { s.pub = append(s.pub, f) }

// TestSetFullGetsScanTime: the stream's full list is dated by its scan, not by the frame that carries a copy of it.
func TestSetFullGetsScanTime(t *testing.T) {
	var s fullSink
	publishTo(&s)(sample.Frame{T: 120, Self: sample.Self{ScanT: 110}}, []sample.Proc{{PID: 1}})
	if s.fullT != 110 || len(s.pub) != 1 || s.pub[0].T != 120 {
		t.Fatalf("SetFull got %d, published %d frames; want 110 and one", s.fullT, len(s.pub))
	}
}
