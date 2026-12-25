package stream

import (
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"daybook/sample"
	"daybook/store"
)

// TestHistoryReadEvent: each history read (a first line's catch-up, a range request, a backfill) gives exactly one
// note when it ends, with its size, wall time, process CPU and the client's first-line seq.
func TestHistoryReadEvent(t *testing.T) {
	now := time.Now().Unix()
	src := &fakeSrc{buckets: []store.Bucket{{T: now - 120, Step: 60}, {T: now - 60, Step: 60}}}
	for i := range 100 {
		src.add(sample.Frame{Seq: uint64(i + 1), T: now - 200 + int64(i)})
	}
	srv, p := start(t, src)
	notes := make(chan string, 10)
	srv.SetReadNote(func(s string) { notes <- s })
	var cpu atomic.Int64
	srv.SetCPU(func() time.Duration { return time.Duration(cpu.Add(int64(4 * time.Millisecond))) })
	next := func(prefix string) {
		t.Helper()
		select {
		case s := <-notes:
			if !strings.HasPrefix(s, prefix) || !strings.Contains(s, " wall=") || !strings.Contains(s, " proc_cpu=4.0 ") || !strings.HasSuffix(s, " client=0") {
				t.Fatalf("note %q, want %q...", s, prefix)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no note %q", prefix)
		}
	}

	c := dial(t, p, `{"fromSeq":0,"range":3600,"step":1}`)
	c.frames(1, 100)
	next("catch-up frames=100 ")
	resetLimits(srv)
	c.send(rangeLine(3, now-200, now-151))
	if frames, r := c.reply(3); r.Err != "" || len(frames) != 50 {
		t.Fatalf("range: %d frames, reply %s", len(frames), r.raw)
	}
	next("range frames=50 ")

	b := dial(t, p, `{"fromSeq":0,"range":3600,"step":60}`)
	if m := b.next(); m.Kind != "backfill" || len(m.Buckets) != 2 {
		t.Fatalf("backfill %+v", m)
	}
	next("backfill buckets=2 ")
	select {
	case s := <-notes:
		t.Fatalf("extra note %q", s)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestHistoryReadEventPaced: a paced read that gives the history slot up between batches (a 700-frame catch-up and
// range, a 250-bucket backfill in three chunks) still gives exactly one note per request.
func TestHistoryReadEventPaced(t *testing.T) {
	now := time.Now().Unix()
	src := &fakeSrc{}
	for i := range 250 {
		src.buckets = append(src.buckets, store.Bucket{T: now - 250*60 + int64(i)*60, Step: 60})
	}
	for i := range 700 {
		src.add(sample.Frame{Seq: uint64(i + 1), T: now - 800 + int64(i)})
	}
	srv, p := start(t, src)
	notes := make(chan string, 10)
	srv.SetReadNote(func(s string) { notes <- s })
	f := newFakePace(0.15)
	f.perRead, f.tick = 10*time.Millisecond, 30*time.Millisecond
	srv.SetPacer(f.pacer())
	next := func(prefix string) {
		t.Helper()
		select {
		case s := <-notes:
			if !strings.HasPrefix(s, prefix) {
				t.Fatalf("note %q, want %q...", s, prefix)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no note %q", prefix)
		}
	}

	c := dial(t, p, `{"fromSeq":1}`)
	c.frames(2, 700)
	next("catch-up frames=699 ")
	resetLimits(srv)
	c.send(rangeLine(3, now-800, now))
	if frames, r := c.reply(3); r.Err != "" || len(frames) != 700 {
		t.Fatalf("range: %d frames, reply %s", len(frames), r.raw)
	}
	next("range frames=700 ")

	b := dial(t, p, `{"fromSeq":0,"range":86400,"step":60}`)
	for n := 0; n < 250; {
		m := b.next()
		if m.Kind != "backfill" {
			t.Fatalf("got %+v, want backfill", m)
		}
		n += len(m.Buckets)
	}
	next("backfill buckets=250 ")
	if _, n := f.slept(); n == 0 {
		t.Fatal("the reads never paced")
	}
	select {
	case s := <-notes:
		t.Fatalf("extra note %q", s)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestPacedCatchUpKeepsUp: at the longest sleep after every 10-frame record, a catch-up still runs at
// paceFloor (45) frames/s or faster: sleep per record is capped at 10/45 s, under maxSleep (250 ms).
func TestPacedCatchUpKeepsUp(t *testing.T) {
	src := &fakeSrc{}
	for i := uint64(1); i <= 900; i++ {
		src.add(fr(i))
	}
	srv, p := start(t, src)
	f := newFakePace(0.15)
	f.perRead, f.tick = time.Second, 30*time.Millisecond // every Pause is far over the share
	srv.SetPacer(f.pacer())
	dial(t, p, `{"fromSeq":1}`).frames(2, 900)
	total, n := f.slept()
	if n < 899/fakeRecord {
		t.Fatalf("%d sleeps, want one per record", n)
	}
	if rate := 899 / total.Seconds(); rate < paceFloor { // the sleep alone; decode time is not pacing's
		t.Fatalf("899 frames in %v of sleep: %.2f frames/s, want >= %d", total, rate, paceFloor)
	}
}

// TestRangeAnsweredBehindPacedCatchUp: a range queued behind a paced 3600-frame catch-up (which alone takes ~80 s at
// the floor rate) is handed its first batch within the window's rangeWait (60 s, remoteclient.go), on the fake clock:
// the catch-up gives the slot up between batches.
func TestRangeAnsweredBehindPacedCatchUp(t *testing.T) {
	now := time.Now().Unix()
	src := &fakeSrc{}
	for i := range 3600 {
		src.add(sample.Frame{Seq: uint64(i + 1), T: now - 3600 + int64(i)})
	}
	srv, p := start(t, src)
	f := newFakePace(0.15)
	f.perRead, f.tick = time.Second, 30*time.Millisecond
	srv.SetPacer(f.pacer())
	started, cont := make(chan struct{}), make(chan struct{})
	src.hook = func() { close(started); <-cont } // inside A's catch-up, holding the slot
	var first time.Time
	var once sync.Once
	src.onFrames = func() { once.Do(func() { f.mu.Lock(); first = f.now; f.mu.Unlock() }) }

	a := dial(t, p, `{"fromSeq":1}`)
	go io.Copy(io.Discard, a.c) // A reads whatever it is sent
	b := dial(t, p, `{"fromSeq":0}`)
	b.barrier()
	<-started
	resetLimits(srv) // B's range runs beside A's catch-up
	b.send(rangeLine(5, now-3600, now))
	b.barrier() // B's request is running: it waits for the slot
	f.mu.Lock()
	queued := f.now
	f.mu.Unlock()
	close(cont)
	if frames, r := b.reply(5); r.Err != "" || len(frames) != 3600 {
		t.Fatalf("range: %d frames, reply %s", len(frames), r.raw)
	}
	if _, n := f.slept(); n < 3600/fakeRecord {
		t.Fatalf("%d sleeps: the reads were not paced", n)
	}
	if wait := first.Sub(queued); wait > 60*time.Second {
		t.Fatalf("the range's first batch came %v after it was queued, over rangeWait 60 s", wait)
	}
}

// TestPacedCatchUpStopsWhenClientGoes: a client that goes away during a pace ends the catch-up there: no ring frames
// and no error line follow, the session just ends.
func TestPacedCatchUpStopsWhenClientGoes(t *testing.T) {
	src := &fakeSrc{}
	for i := uint64(1); i <= 50; i++ {
		src.add(fr(i))
	}
	srv, p := start(t, src)
	for i := uint64(1000); i < 1005; i++ { // in the ring, sent after the store's frames
		srv.Publish(fr(i))
	}
	f := newFakePace(0.15)
	f.perRead, f.tick, f.hold = time.Second, 30*time.Millisecond, true
	srv.SetPacer(f.pacer())
	c := dial(t, p, `{"fromSeq":1}`)
	if err := c.c.(*net.UnixConn).CloseWrite(); err != nil { // the server's reader sees EOF: done closes mid-pause
		t.Fatal(err)
	}
	c.c.SetReadDeadline(time.Now().Add(10 * time.Second))
	for c.sc.Scan() {
		t.Fatalf("line after the client went: %s", c.sc.Text())
	}
	if err := c.sc.Err(); err != nil {
		t.Fatalf("session did not end: %v", err)
	}
}
