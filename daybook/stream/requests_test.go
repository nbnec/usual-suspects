package stream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"daybook/mask"
	"daybook/sample"
	"daybook/store"
)

// rline is any server line, as a request client sees it.
type rline struct {
	Kind           string        `json:"kind"`
	ID             uint32        `json:"id"`
	Op             string        `json:"op"`
	Err            string        `json:"err"`
	N              int           `json:"n"`
	Frame          *sample.Frame `json:"frame"`
	Rules          []mask.Rule   `json:"rules"`
	Procs          []ProcRow     `json:"procs"`
	Truncated      bool          `json:"truncated"`
	DetailsPartial bool          `json:"detailsPartial"`
	ConnsErr       string        `json:"connsErr"`
	Cmdline        string        `json:"cmdline"`
	Masked         bool          `json:"masked"`
	T              int64         `json:"t"`
	raw            string
}

// line reads the next server line. No request may ever produce a session error.
func (c *conn) line() rline {
	c.t.Helper()
	c.c.SetReadDeadline(time.Now().Add(30 * time.Second))
	if !c.sc.Scan() {
		c.t.Fatalf("session ended: %v", c.sc.Err())
	}
	var m rline
	if err := json.Unmarshal(c.sc.Bytes(), &m); err != nil {
		c.t.Fatalf("%v: %s", err, c.sc.Bytes())
	}
	m.raw = c.sc.Text()
	if m.Kind == "error" {
		c.t.Fatalf("kind error: %s", m.raw)
	}
	return m
}

// reply returns the rframes of request id and its reply, skipping live frames and pings.
func (c *conn) reply(id uint32) ([]rline, rline) {
	c.t.Helper()
	var frames []rline
	for {
		switch m := c.line(); {
		case m.Kind == "rframe" && m.ID == id:
			frames = append(frames, m)
		case m.Kind == "reply" && m.ID == id:
			return frames, m
		case m.Kind == "rframe" || m.Kind == "reply":
			c.t.Fatalf("waiting for id %d: %s", id, m.raw)
		}
	}
}

// barrier returns once the server has handled everything sent so far; a reply on the way fails the test.
func (c *conn) barrier() {
	c.t.Helper()
	c.send(`{"kind":"clock","c":7}`)
	for {
		switch m := c.line(); m.Kind {
		case "ping":
			return
		case "reply", "rframe":
			c.t.Fatalf("unexpected line %s", m.raw)
		}
	}
}

// resetLimits clears the server-wide rate limits, for tests that run requests on several connections on purpose.
func resetLimits(s *Server) {
	s.limits.mu.Lock()
	clear(s.limits.next)
	s.limits.cmdline = nil
	s.limits.mu.Unlock()
}

func rangeLine(id uint32, from, to int64) string {
	return fmt.Sprintf(`{"kind":"range","id":%d,"from":%d,"to":%d}`, id, from, to)
}

// fill appends fs and waits until the store's readers see them (the queue is finite, so it paces itself).
func fill(t *testing.T, st *store.Store, fs []sample.Frame) {
	t.Helper()
	for i, f := range fs {
		if err := st.Append(f); err != nil {
			t.Fatal(err)
		}
		if i%100 != 99 && i != len(fs)-1 {
			continue
		}
		for deadline := time.Now().Add(30 * time.Second); !inStore(st, f); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("store never caught up")
			}
		}
	}
	if d := st.Dropped(); d != 0 {
		t.Fatalf("store dropped %d frames", d)
	}
}

// inStore says whether the store's readers see f (the writer takes frames in order, so all before it too).
func inStore(st *store.Store, f sample.Frame) bool {
	n := 0
	st.FramesEach(f.T, f.T, 1, nil, func(fs []sample.Frame) bool { n += len(fs); return false })
	return n > 0
}

func openStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	st, err := store.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func seqsOf(frames []rline) []uint64 {
	out := make([]uint64, len(frames))
	for i, m := range frames {
		out[i] = m.Frame.Seq
	}
	return out
}

func TestRangeFrames(t *testing.T) {
	st := openStore(t, t.TempDir())
	t0 := time.Now().Unix() - 2000
	fs := make([]sample.Frame, 900)
	for i := range fs {
		fs[i] = sample.Frame{Seq: uint64(i + 1), T: t0 + int64(i), Procs: []sample.Proc{{PID: 9, Start: 3, Comm: "p", User: "u1", Cmdline: "p --secret"}}}
	}
	fill(t, st, fs)
	srv, p := start(t, st)

	for _, slim := range []bool{false, true} {
		resetLimits(srv) // one range per connection
		c := dial(t, p, fmt.Sprintf(`{"fromSeq":0,"slim":%v}`, slim))
		c.barrier()
		c.send(rangeLine(5, t0+100, t0+399))
		frames, r := c.reply(5)
		if r.Err != "" || r.Op != "range" || r.N != 300 || len(frames) != 300 {
			t.Fatalf("slim %v: %d frames, reply %s", slim, len(frames), r.raw)
		}
		for i, m := range frames {
			if m.Frame.T != t0+100+int64(i) {
				t.Fatalf("frame %d has T %d, want %d", i, m.Frame.T, t0+100+int64(i))
			}
			if strings.Contains(m.raw, "secret") {
				t.Fatalf("command line in %s", m.raw)
			}
			if got := strings.Contains(m.raw, `"ui":1`) && strings.Contains(m.raw, `"users":["u1"]`); got != slim {
				t.Fatalf("slim %v: frame line %s", slim, m.raw)
			}
			if !slim && !strings.Contains(m.raw, `"user":"u1"`) {
				t.Fatalf("full frame line %s", m.raw)
			}
		}
	}
}

func TestRangeIncludesRingAndDayBoundary(t *testing.T) {
	dir := t.TempDir()
	st := openStore(t, dir)
	m := time.Now().Truncate(24 * time.Hour).Unix()
	fs := make([]sample.Frame, 121)
	for i := range fs {
		fs[i] = sample.Frame{Seq: uint64(i + 1), T: m - 60 + int64(i)}
	}
	fill(t, st, fs[:101]) // the newest 20 never reach the store
	st.Close()            // writes the open minute, so the frames after midnight are in their own day file
	st = openStore(t, dir)
	if days, _ := filepath.Glob(filepath.Join(dir, "t0", "*.frames")); len(days) != 2 {
		t.Fatalf("%v: want one file on each side of midnight", days)
	}
	srv, p := start(t, st)
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	for _, f := range fs[90:] { // ten of them are in the store as well
		srv.Publish(f)
	}
	c.send(rangeLine(1, m-60, m+60))
	frames, r := c.reply(1)
	if r.Err != "" || r.N != 121 {
		t.Fatalf("reply %s", r.raw)
	}
	want := make([]uint64, 121)
	for i := range want {
		want[i] = uint64(i + 1)
	}
	if got := seqsOf(frames); !slices.Equal(got, want) {
		t.Fatalf("seqs %v", got)
	}
}

func TestRangeLimits(t *testing.T) {
	src := &fakeSrc{}
	_, p := start(t, src)
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	now := time.Now().Unix()
	for i, tc := range []struct {
		from, to int64
		want     string
	}{
		{now - 100, now - 100, "range: to-from must be 1..3600 s"},
		{now - 4000, now - 399, "range: to-from must be 1..3600 s"},
		{now - 50, now - 100, "range: to-from must be 1..3600 s"},
		{-1 << 63, 1<<63 - 1, "range: to-from must be 1..3600 s"},
		{now - 8*86400, now - 8*86400 + 60, "range: outside the 7-day per-second history"},
	} {
		c.send(rangeLine(uint32(i+1), tc.from, tc.to))
		if _, r := c.reply(uint32(i + 1)); r.Err != tc.want || r.Op != "range" {
			t.Fatalf("from %d to %d: %s", tc.from, tc.to, r.raw)
		}
	}
	// None of those counted: the first valid range runs and the next one is limited.
	c.send(rangeLine(10, now-3600, now))
	if _, r := c.reply(10); r.Err != "" {
		t.Fatalf("valid range: %s", r.raw)
	}
	c.send(rangeLine(11, now-60, now))
	if _, r := c.reply(11); r.Err != "rate limited: retry in 2 s" && r.Err != "rate limited: retry in 1 s" {
		t.Fatalf("second range: %s", r.raw)
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.batch != sinceBatch {
		t.Fatalf("batch %d", src.batch)
	}
}

// TestRateLimitsShared: the limits are the server's, so a second connection (a reconnect loop) cannot bypass them.
func TestRateLimitsShared(t *testing.T) {
	_, p := start(t, &fakeSrc{})
	now := time.Now().Unix()
	a := dial(t, p, `{"fromSeq":0}`)
	a.barrier()
	a.send(rangeLine(1, now-60, now))
	if _, r := a.reply(1); r.Err != "" {
		t.Fatalf("first range: %s", r.raw)
	}
	b := dial(t, p, `{"fromSeq":0}`)
	b.barrier()
	b.send(rangeLine(1, now-60, now))
	if _, r := b.reply(1); !strings.HasPrefix(r.Err, "rate limited: retry in ") {
		t.Fatalf("range on a second connection: %s", r.raw)
	}
}

// TestFirstLineHistoryIsARange: a first line's 1-s history (up to 3600 frames) is charged as a range.
func TestFirstLineHistoryIsARange(t *testing.T) {
	_, p := start(t, &fakeSrc{})
	now := time.Now().Unix()
	c := dial(t, p, `{"fromSeq":0,"range":60,"step":1}`)
	c.barrier()
	c.send(rangeLine(1, now-60, now))
	if _, r := c.reply(1); !strings.HasPrefix(r.Err, "rate limited: retry in ") {
		t.Fatalf("range right after a first-line history: %s", r.raw)
	}
}

// TestRequestsKeepLiveAndPings: the range is held open by the gate, not by a sleep, so it is certainly in flight for
// every measurement. The margin is 500 ms.
func TestRequestsKeepLiveAndPings(t *testing.T) {
	gate := make(chan struct{})
	src := &fakeSrc{gate: gate}
	srv, p := start(t, src)
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	now := time.Now().Unix()
	src.add(sample.Frame{Seq: 1, T: now - 10})
	c.send(rangeLine(1, now-100, now))
	c.barrier() // the request is running from here on

	seq := uint64(100)
	for begin := time.Now(); time.Since(begin) < 2100*time.Millisecond; time.Sleep(100 * time.Millisecond) {
		seq++
		sent := time.Now()
		srv.Publish(sample.Frame{Seq: seq, T: now + 10}) // past the range's end
		for {
			m := c.line()
			if m.Kind == "reply" {
				t.Fatalf("range ended early: %s", m.raw)
			}
			if m.Kind == "frame" && m.Frame.Seq == seq {
				break
			}
		}
		if d := time.Since(sent); d > 500*time.Millisecond {
			close(gate)
			t.Fatalf("live frame %d took %v during a range", seq, d)
		}
	}
	sent := time.Now()
	c.barrier()
	d := time.Since(sent)
	close(gate)
	if d > 500*time.Millisecond {
		t.Fatalf("ping took %v during a range", d)
	}
	frames, r := c.reply(1)
	if r.N != 1 || len(frames) != 1 {
		t.Fatalf("reply %s", r.raw)
	}
	// The range ran over 2 s, so a limit measured from its start would have passed by now.
	c.send(rangeLine(2, now-100, now))
	if _, r := c.reply(2); !strings.HasPrefix(r.Err, "rate limited: retry in ") {
		t.Fatalf("limit is not measured from the end: %s", r.raw)
	}
}

func TestBadRequestLines(t *testing.T) {
	gate := make(chan struct{})
	src := &fakeSrc{gate: gate}
	_, p := start(t, src)
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	now := time.Now().Unix()
	src.add(sample.Frame{Seq: 1, T: now - 10})

	pad := func(n int) string { return strings.Repeat("x", n) }
	for _, line := range []string{
		"garbage",
		"",
		"null",
		`[1,2]`,
		pad(2 << 10),
		pad(70 << 10),
		`{"kind":"range","id":9,"pad":"` + pad(70<<10) + `"}`, // over maxLine: the id is past saving
		`{"kind":"range"}`,
		`{"kind":"range","id":0,"from":1,"to":2}`,
		`{"kind":"nope"}`,
		`{"kind":"range","id":-1}`,
		`{"kind":"range","id":4} {"kind":"range"}`,
	} {
		c.send(line)
		c.barrier()
	}
	for _, tc := range []struct {
		line   string
		id     uint32
		prefix string
	}{
		{`{"kind":"range","id":1,"pad":"` + pad(2<<10) + `"}`, 1, "bad request: line over 1024 bytes"},
		{`{"kind":"range","id":2,"form":0}`, 2, "bad request: "},
		{`{"kind":"range","id":3,"from":"x"}`, 3, "bad request: "},
		{`{"kind":"nope","id":6}`, 6, `unknown request kind "nope"`},
	} {
		c.send(tc.line)
		if _, r := c.reply(tc.id); !strings.HasPrefix(r.Err, tc.prefix) || r.Op != "?" {
			t.Fatalf("%.60s: %s", tc.line, r.raw)
		}
	}

	c.send(rangeLine(20, now-100, now))
	c.send(rangeLine(21, now-100, now)) // readClock took the flag before it read this line
	if _, r := c.reply(21); r.Err != "busy: one request at a time" {
		t.Fatalf("second range: %s", r.raw)
	}
	c.send(`{"kind":"maskrules","id":22}`)
	if _, r := c.reply(22); r.Err != "busy: one request at a time" {
		t.Fatalf("maskrules during a range: %s", r.raw)
	}
	close(gate)
	if frames, r := c.reply(20); r.N != 1 || len(frames) != 1 {
		t.Fatalf("slow range: %s", r.raw)
	}
	for id := uint32(30); ; id++ { // retry past the rate limit, which starts at the slow range's end
		c.send(rangeLine(id, now-100, now))
		frames, r := c.reply(id)
		if r.Err == "" && len(frames) == 1 {
			return
		}
		if !strings.HasPrefix(r.Err, "rate limited") || id > 200 {
			t.Fatalf("after the bad lines: %s", r.raw)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestFirstLineTooLong(t *testing.T) {
	_, p := start(t, &fakeSrc{})
	c := dial(t, p, strings.Repeat("x", 70<<10))
	if m := c.next(); m.Kind != "error" || m.Msg != "no request" {
		t.Fatalf("got %+v", m)
	}
}

func TestRequestsNoClientSlot(t *testing.T) {
	gate := make(chan struct{})
	src := &fakeSrc{gate: gate}
	srv, p := start(t, src)
	now := time.Now().Unix()
	src.add(sample.Frame{Seq: 1, T: now - 10})
	var cs []*conn
	for id := range uint32(maxClients) {
		c := dial(t, p, `{"fromSeq":0}`)
		c.barrier()
		resetLimits(srv) // four ranges in flight at once
		c.send(rangeLine(id+1, now-100, now))
		c.barrier()
		cs = append(cs, c)
	}
	fifth := dial(t, p, `{"fromSeq":0}`)
	m := fifth.next()
	close(gate)
	if m.Kind != "error" || m.Msg != "too many clients" {
		t.Fatalf("fifth client got %+v", m)
	}
	for i, c := range cs {
		if frames, r := c.reply(uint32(i + 1)); r.N != 1 || len(frames) != 1 {
			t.Fatalf("client %d: %s", i, r.raw)
		}
	}
}

// TestRangeClientGone: a client that goes away mid-range stops its request, whether it runs or waits for the history
// slot, and Close then finds no goroutine left.
func TestRangeClientGone(t *testing.T) {
	gate := make(chan struct{})
	src := &fakeSrc{gate: gate}
	p := sockPath(t)
	srv, err := Listen(p, src)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	now := time.Now().Unix()
	for i := range 3000 {
		src.add(sample.Frame{Seq: uint64(i + 1), T: now - 3000 + int64(i)})
	}
	running := dial(t, p, `{"fromSeq":0}`)
	waiting := dial(t, p, `{"fromSeq":0}`)
	running.barrier()
	waiting.barrier()
	running.send(rangeLine(1, now-3000, now))
	running.barrier()
	resetLimits(srv) // the second range runs beside the first
	waiting.send(rangeLine(2, now-3000, now))
	waiting.barrier()
	waiting.c.Close()
	running.c.Close()
	for { // both sessions noticed
		srv.mu.Lock()
		n := len(srv.clients)
		srv.mu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(gate)
	closed := make(chan error, 1)
	go func() { closed <- srv.Close() }()
	select {
	case <-closed:
	case <-time.After(30 * time.Second):
		t.Fatal("Close hangs: a request goroutine outlived its client")
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.handed > 1 {
		t.Fatalf("%d batches read after the client left", src.handed)
	}
}

// TestRangeMemoryBounded: an hour of full-detail Windows frames costs one batch's live heap, not the hour's.
func TestRangeMemoryBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("builds an hour of local history")
	}
	end := time.Now().Unix()
	st, _ := localStore(t, t.TempDir(), end, 3600, 60)
	defer st.Close()
	_, p := start(t, st)
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	base := ms.HeapAlloc
	var peak atomic.Uint64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		var ms runtime.MemStats
		for {
			runtime.GC()
			runtime.ReadMemStats(&ms)
			peak.Store(max(peak.Load(), ms.HeapAlloc))
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	})
	c.send(rangeLine(1, end-3599, end))
	n := 0
	for {
		c.c.SetReadDeadline(time.Now().Add(60 * time.Second))
		if !c.sc.Scan() {
			t.Fatal(c.sc.Err())
		}
		if bytes.HasPrefix(c.sc.Bytes(), []byte(`{"kind":"rframe"`)) {
			n++
		} else if bytes.HasPrefix(c.sc.Bytes(), []byte(`{"kind":"reply"`)) {
			break
		}
	}
	close(stop)
	wg.Wait()
	t.Logf("%d frames, peak live heap %.1f MiB over a base of %.1f MiB", n, float64(peak.Load()-base)/(1<<20), float64(base)/(1<<20))
	if n != 3600 {
		t.Errorf("%d frames, want 3600", n)
	}
	if rise := peak.Load() - base; rise > 40<<20 {
		t.Errorf("peak live heap rose %d MiB, want <= 40", rise>>20)
	}
}

// bigFrames adds n frames of about 16 KiB ending now, so one batch is far more than a socket buffers and a client that
// stops reading stops the range inside a batch. It returns now.
func bigFrames(src *fakeSrc, n int) int64 {
	now := time.Now().Unix()
	procs := []sample.Proc{{PID: 1, Comm: strings.Repeat("x", 16<<10)}}
	for i := range n {
		src.add(sample.Frame{Seq: uint64(i + 1), T: now - int64(n-1-i), Procs: procs})
	}
	return now
}

// readToYield reads rframes after seqs, and at each batch boundary short of total stops reading to give first time to
// close: the range cannot pass a boundary until this client reads on, so a close here is another client getting in
// mid-range. It returns true at the first such close, false if the range reached total without one.
func (c *conn) readToYield(first <-chan struct{}, seqs []uint64, total int) ([]uint64, bool) {
	c.t.Helper()
	for len(seqs) < total {
		m := c.line()
		if m.Kind != "rframe" {
			c.t.Fatalf("got %.200s", m.raw)
		}
		seqs = append(seqs, m.Frame.Seq)
		if len(seqs)%sinceBatch == 0 && len(seqs) < total {
			select {
			case <-first:
				return seqs, true
			case <-time.After(5 * time.Second): // generous: a boundary with nobody queued yet only costs this wait
			}
		}
	}
	return seqs, false
}

// TestRangeYieldsHistorySlot: a reconnecting client's first line must not wait for another client's whole range. A
// reads slowly; B connects mid-range and gets its first line while A is still short of the end, and A's range then
// completes with every frame once, in order.
func TestRangeYieldsHistorySlot(t *testing.T) {
	const total = 1200
	src := &fakeSrc{}
	now := bigFrames(src, total)
	_, p := start(t, src)
	a := dial(t, p, `{"fromSeq":0}`)
	a.barrier()
	a.send(rangeLine(1, now-total+1, now))
	seqs := []uint64{a.line().Frame.Seq} // the range holds the slot from here

	b := dial(t, p, `{"fromSeq":0,"range":600,"step":1}`)
	first := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for b.c.SetReadDeadline(time.Now().Add(60 * time.Second)); b.sc.Scan(); {
			select {
			case <-first:
			default:
				close(first)
			}
			if strings.Contains(b.sc.Text(), fmt.Sprintf(`"seq":%d,`, total)) {
				return
			}
		}
	})
	seqs, yielded := a.readToYield(first, seqs, total)
	if !yielded {
		t.Fatalf("client B got no line during A's %d-frame range", total)
	}
	frames, r := a.reply(1)
	seqs = append(seqs, seqsOf(frames)...)
	want := make([]uint64, total)
	for i := range want {
		want[i] = uint64(i + 1)
	}
	if !slices.Equal(seqs, want) || r.N != total || r.Err != "" {
		t.Fatalf("%d frames, reply %s", len(seqs), r.raw)
	}
	wg.Wait()
}

// TestRangeCancelledWhileRetaking: a client that leaves while its range waits to retake the slot ends the request
// without taking the slot back from the client that holds it.
func TestRangeCancelledWhileRetaking(t *testing.T) {
	const total = 1200
	src := &fakeSrc{}
	now := bigFrames(src, total)
	p := sockPath(t)
	srv, err := Listen(p, src)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	a := dial(t, p, `{"fromSeq":0}`)
	b := dial(t, p, `{"fromSeq":0}`)
	a.barrier()
	b.barrier()
	a.send(rangeLine(1, now-total+1, now))
	seqs := []uint64{a.line().Frame.Seq}
	resetLimits(srv) // the second range runs beside the first
	b.send(rangeLine(2, now-total+1, now))
	b.barrier() // B's request runs and waits for the slot: A has not read enough to pass its first batch

	first := make(chan struct{})
	go func() { // one line and no more: B now holds the slot, blocked on its own socket
		b.c.SetReadDeadline(time.Now().Add(60 * time.Second))
		if b.sc.Scan() {
			close(first)
		}
	}()
	if _, yielded := a.readToYield(first, seqs, total); !yielded {
		t.Fatal("B never got the slot")
	}
	a.c.Close()
	for { // A's session noticed, so its request's done is closed while B holds the slot
		srv.mu.Lock()
		n := len(srv.clients)
		srv.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if frames, r := b.reply(2); r.N != total || r.Err != "" || len(frames) != total-1 {
		t.Fatalf("%d frames after the first, reply %s", len(frames), r.raw)
	}
	if n := len(srv.hist); n != 0 {
		t.Fatalf("the slot is still held (%d) after both ranges", n)
	}
	closed := make(chan error, 1)
	go func() { closed <- srv.Close() }()
	select {
	case <-closed:
	case <-time.After(30 * time.Second):
		t.Fatal("Close hangs: a request goroutine is stuck on the slot")
	}
}

// TestRangeStoreError: a failing read is a reply, not a session error, and it frees the client for the next request.
func TestRangeStoreError(t *testing.T) {
	src := &fakeSrc{framesErr: errors.New("boom")}
	_, p := start(t, src)
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	now := time.Now().Unix()
	c.send(rangeLine(1, now-100, now))
	if _, r := c.reply(1); r.Err != "range: boom" {
		t.Fatalf("reply %s", r.raw)
	}
	c.send(`{"kind":"maskrules","id":2}`)
	if _, r := c.reply(2); r.Err != "" {
		t.Fatalf("after a failed range: %s", r.raw)
	}
}

// TestProcsRateLimit: procs is rate limited like the other kinds.
func TestProcsRateLimit(t *testing.T) {
	_, p := start(t, &fakeSrc{})
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"procs","id":1}`)
	if _, r := c.reply(1); r.Err != "no process scan yet" {
		t.Fatal(r.raw)
	}
	c.send(`{"kind":"procs","id":2}`)
	if _, r := c.reply(2); !strings.HasPrefix(r.Err, "rate limited: retry in ") {
		t.Fatal(r.raw)
	}
}

const cmdlineReq = `{"kind":"cmdline","id":%d,"pid":1,"start":2,"reveal":false}`

// TestCmdlineOpLinux: without the hook the reply says so, and the session goes on.
func TestCmdlineOpLinux(t *testing.T) {
	_, p := start(t, &fakeSrc{})
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(fmt.Sprintf(cmdlineReq, 1))
	_, r := c.reply(1)
	if r.Op != "cmdline" || r.Err != "command lines are not served by this collector (only the Windows collector serves them)" || r.Cmdline != "" {
		t.Fatal(r.raw)
	}
	c.send(`{"kind":"maskrules","id":2}`)
	if _, r := c.reply(2); r.Err != "" {
		t.Fatalf("after the refusal: %s", r.raw)
	}
}

// TestCmdlineHook: the hook gets the request's pid, start and reveal; the line and Masked come back in the reply only.
func TestCmdlineHook(t *testing.T) {
	srv, p := start(t, &fakeSrc{})
	srv.SetHooks(Hooks{Cmdline: func(pid int, start uint64, reveal bool) (string, bool, error) {
		if (pid != 7 && pid != 9) || start != 99 {
			return "", false, fmt.Errorf("process %d with start %d is gone", pid, start)
		}
		return fmt.Sprint("line reveal=", reveal), !reveal || pid == 9, nil // pid 9 stands for a system process: reveal refused
	}})
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"cmdline","id":1,"pid":7,"start":99}`)
	if _, r := c.reply(1); r.Err != "" || r.Cmdline != "line reveal=false" || !r.Masked {
		t.Fatal(r.raw)
	}
	c.send(`{"kind":"cmdline","id":2,"pid":7,"start":99,"reveal":true}`)
	if _, r := c.reply(2); r.Err != "" || r.Cmdline != "line reveal=true" || r.Masked || strings.Contains(r.raw, "masked") {
		t.Fatal(r.raw)
	}
	c.send(`{"kind":"cmdline","id":4,"pid":9,"start":99,"reveal":true}`)
	if _, r := c.reply(4); r.Err != "" || r.Cmdline != "line reveal=true" || !r.Masked { // Masked follows the hook, not the request
		t.Fatal(r.raw)
	}
	c.send(`{"kind":"cmdline","id":3,"pid":8,"start":99}`)
	if _, r := c.reply(3); r.Err != "cmdline: process 8 with start 99 is gone" || r.Cmdline != "" {
		t.Fatal(r.raw)
	}
}

// TestCmdlineRateLimit: ten requests per rolling 10 s, the eleventh is limited.
func TestCmdlineRateLimit(t *testing.T) {
	_, p := start(t, &fakeSrc{})
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	for i := uint32(1); i <= 10; i++ {
		c.send(fmt.Sprintf(cmdlineReq, i))
		if _, r := c.reply(i); strings.HasPrefix(r.Err, "rate limited") {
			t.Fatalf("request %d: %s", i, r.raw)
		}
	}
	c.send(fmt.Sprintf(cmdlineReq, 11))
	if _, r := c.reply(11); !strings.HasPrefix(r.Err, "rate limited: retry in ") {
		t.Fatal(r.raw)
	}
}

// TestProcsOpClientGone: a procsOp that stops on done reports it, so run sends no reply, where an empty
// error-free reply would look like a genuine empty list.
func TestProcsOpClientGone(t *testing.T) {
	srv, _ := start(t, &fakeSrc{})
	srv.SetFull(1, procsOf(3))
	done := make(chan struct{})
	close(done)
	if rep, ok := srv.run(nil, request{Kind: "procs", ID: 1}, done); ok {
		t.Fatalf("a reply is due to a gone client: %+v", rep)
	}
	if _, ok := srv.run(nil, request{Kind: "procs", ID: 1}, make(chan struct{})); !ok {
		t.Fatal("no reply for a live client")
	}
}

func TestMaskRulesReply(t *testing.T) {
	mask.SetExtra([]mask.Rule{{Name: "extra-one", Desc: "a test rule", Pattern: "zz[0-9]+"}})
	t.Cleanup(func() { mask.SetExtra(nil) })
	_, p := start(t, &fakeSrc{})
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"maskrules","id":1}`)
	_, r := c.reply(1)
	if r.Err != "" || r.Op != "maskrules" || !slices.Equal(r.Rules, mask.Rules()) {
		t.Fatalf("reply %s", r.raw)
	}
	builtin := 0
	for _, x := range r.Rules {
		if x.Name == "" || x.Desc == "" || (x.Pattern != "") != x.Builtin { // an extra rule's pattern may be a literal secret
			t.Fatalf("rule %+v", x)
		}
		if x.Builtin {
			builtin++
		}
	}
	if last := r.Rules[len(r.Rules)-1]; builtin == 0 || last.Name != "extra-one" || last.Builtin {
		t.Fatalf("%d built-ins, last rule %+v", builtin, last)
	}
	if strings.Contains(r.raw, "zz[0-9]+") {
		t.Fatalf("an extra pattern left the collector: %s", r.raw)
	}
	c.send(`{"kind":"maskrules","id":2}`)
	if _, r := c.reply(2); !strings.HasPrefix(r.Err, "rate limited: retry in ") {
		t.Fatalf("second maskrules: %s", r.raw)
	}
}

// TestMaskRulesReplyCapped: extra rules bound their count, not their descriptions.
func TestMaskRulesReplyCapped(t *testing.T) {
	mask.SetExtra([]mask.Rule{{Name: "big", Desc: strings.Repeat("d", 1<<20), Pattern: "zz[0-9]+"}})
	t.Cleanup(func() { mask.SetExtra(nil) })
	_, p := start(t, &fakeSrc{})
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"maskrules","id":1}`)
	if _, r := c.reply(1); !strings.HasPrefix(r.Err, "maskrules: ") || len(r.Rules) != 0 || len(r.raw) > 1024 {
		t.Fatalf("reply %.200s", r.raw)
	}
}

// TestWriteErrorClosesConn: a failed write may have left part of a line, so nothing else may follow it. The live
// writer and the request goroutine share conn, and only the one that failed knows.
func TestWriteErrorClosesConn(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	b.Close()
	c := &client{conn: a}
	if c.send(Msg{Kind: "lag"}) == nil {
		t.Fatal("write to a closed pipe worked")
	}
	if _, err := a.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("read after a failed write: %v, want the local end closed", err)
	}
}

func procsOf(n int) []sample.Proc {
	ps := make([]sample.Proc, n)
	for i := range ps {
		ps[i] = sample.Proc{PID: i + 1, Start: uint64(i + 100), Comm: fmt.Sprintf("p%d.exe", i), CPU: float64(i % 97), RSS: 1 << 20}
	}
	return ps
}

func TestProcsReply(t *testing.T) {
	srv, p := start(t, &fakeSrc{})
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"procs","id":1}`)
	if _, r := c.reply(1); r.Err != "no process scan yet" {
		t.Fatalf("before the first scan: %s", r.raw)
	}
	srv.SetFull(1234, []sample.Proc{
		{PID: 1, Start: 11, Comm: "low.exe", CPU: 1},
		{PID: 2, Start: 22, Comm: "high.exe", CPU: 50, User: "H1-u", Cmdline: "x --token y", IO: 5, IOWrite: 2},
		{PID: 3, Start: 33, Comm: "mid.exe", CPU: 10},
	})
	srv.SetFull(1235, nil) // nil keeps the previous list
	time.Sleep(rateEvery)
	c.send(`{"kind":"procs","id":2}`)
	_, r := c.reply(2)
	if r.Err != "" || r.Op != "procs" || r.T != 1234 || len(r.Procs) != 3 || r.Truncated {
		t.Fatalf("reply %s", r.raw)
	}
	if r.Procs[0].PID != 2 || r.Procs[1].PID != 3 || r.Procs[2].PID != 1 || r.Procs[0].IOWrite != 2 {
		t.Fatalf("rows %+v", r.Procs)
	}
	if strings.Contains(r.raw, "cmdline") || strings.Contains(r.raw, "token") {
		t.Fatalf("command line in %s", r.raw)
	}
}

func TestProcsTruncated(t *testing.T) {
	srv, p := start(t, &fakeSrc{})
	srv.SetFull(1, procsOf(5000))
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"procs","id":1}`)
	_, r := c.reply(1)
	if len(r.Procs) != maxProcRows || !r.Truncated || len(r.raw) > maxProcReplyBytes {
		t.Fatalf("%d rows, truncated %v, %d bytes", len(r.Procs), r.Truncated, len(r.raw))
	}
	if low := r.Procs[len(r.Procs)-1].CPU; low < 30 { // CPU is i%97: the kept 3000 are the highest
		t.Fatalf("lowest kept CPU %v", low)
	}
}

func TestProcsByteCap(t *testing.T) {
	srv, p := start(t, &fakeSrc{})
	ps := procsOf(3000)
	for i := range ps {
		ps[i].Comm = strings.Repeat("c", 1500)
	}
	srv.SetFull(1, ps)
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"procs","id":1}`)
	_, r := c.reply(1)
	if len(r.Procs) == 0 || len(r.Procs) >= 3000 || !r.Truncated || len(r.raw) > maxProcReplyBytes {
		t.Fatalf("%d rows, truncated %v, %d bytes", len(r.Procs), r.Truncated, len(r.raw))
	}
}

func TestProcsDetailsHook(t *testing.T) {
	srv, p := start(t, &fakeSrc{})
	var calls atomic.Int32
	srv.SetHooks(Hooks{Details: func(pid int, start uint64) sample.ProcDetail {
		calls.Add(1)
		return sample.ProcDetail{Exe: fmt.Sprintf(`C:\x\%d.exe`, pid), Desc: fmt.Sprint("d", start), Company: "Acme", Services: []string{"S"}}
	}})
	srv.SetFull(1, procsOf(3))
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"procs","id":1}`)
	_, r := c.reply(1)
	if calls.Load() != 3 || len(r.Procs) != 3 {
		t.Fatalf("%d calls, reply %s", calls.Load(), r.raw)
	}
	for _, row := range r.Procs {
		if row.Exe != fmt.Sprintf(`C:\x\%d.exe`, row.PID) || row.Desc != fmt.Sprint("d", row.Start) || row.Company != "Acme" || len(row.Services) != 1 {
			t.Fatalf("row %+v", row)
		}
	}
}

// TestProcsDetailsClientGone: closing the client ends procsOp at the next row, not after all of them.
func TestProcsDetailsClientGone(t *testing.T) {
	srv, p := start(t, &fakeSrc{})
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	srv.SetHooks(Hooks{Details: func(int, uint64) sample.ProcDetail {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return sample.ProcDetail{}
	}})
	srv.SetFull(1, procsOf(50))
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"procs","id":1}`)
	<-entered
	c.c.Close()
	time.Sleep(300 * time.Millisecond) // the read side notices and closes done
	close(release)
	srv.Close() // waits for the request goroutine
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d Details calls after the client left, want 1", n)
	}
}

func TestProcsDetailsBudget(t *testing.T) {
	old := maxProcDetails
	maxProcDetails = 50 * time.Millisecond
	t.Cleanup(func() { maxProcDetails = old })
	srv, p := start(t, &fakeSrc{})
	var calls atomic.Int32
	srv.SetHooks(Hooks{Details: func(pid int, _ uint64) sample.ProcDetail {
		calls.Add(1)
		time.Sleep(30 * time.Millisecond)
		return sample.ProcDetail{Exe: "x.exe"}
	}})
	srv.SetFull(1, procsOf(20))
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"procs","id":1}`)
	_, r := c.reply(1)
	if len(r.Procs) != 20 || !r.DetailsPartial || r.Truncated || calls.Load() >= 20 || r.Procs[19].Exe != "" || r.Procs[0].Exe == "" {
		t.Fatalf("%d rows, %d calls, reply %.300s", len(r.Procs), calls.Load(), r.raw)
	}
}

// TestParseRequestReveal: reveal is a JSON bool only.
func TestParseRequestReveal(t *testing.T) {
	for _, tc := range []struct {
		line   string
		reveal bool
		bad    bool
	}{
		{`{"kind":"cmdline","id":1}`, false, false},
		{`{"kind":"cmdline","id":1,"reveal":null}`, false, false},
		{`{"kind":"cmdline","id":1,"reveal":true}`, true, false},
		{`{"kind":"cmdline","id":1,"reveal":"true"}`, false, true},
		{`{"kind":"cmdline","id":1,"reveal":1}`, false, true},
		{`{"kind":"cmdline","id":1,"reveal":[true]}`, false, true},
	} {
		r, err := parseRequestLine([]byte(tc.line))
		if (err != nil) != tc.bad || r.Reveal != tc.reveal {
			t.Errorf("%s: reveal %v err %v", tc.line, r.Reveal, err)
		}
	}
}

// TestProcsConnsOncePerReply: the TCP table is read once for the whole reply, not once per row.
func TestProcsConnsOncePerReply(t *testing.T) {
	srv, p := start(t, &fakeSrc{})
	var reads atomic.Int32
	srv.SetHooks(Hooks{Conns: func() (map[int]int, error) {
		reads.Add(1)
		return map[int]int{1: 7, 2: 1}, nil
	}})
	srv.SetFull(1, procsOf(3))
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"procs","id":1}`)
	_, r := c.reply(1)
	if reads.Load() != 1 || len(r.Procs) != 3 {
		t.Fatalf("%d reads, reply %s", reads.Load(), r.raw)
	}
	got := map[int]int{}
	for _, row := range r.Procs {
		got[row.PID] = row.Conns
	}
	if got[1] != 7 || got[2] != 1 || got[3] != 0 || r.ConnsErr != "" || strings.Contains(r.raw, "connsErr") {
		t.Errorf("conns by pid %v, connsErr %q: a good read with a zero-connection process", got, r.ConnsErr)
	}
}

// TestProcsConnsFailed: a failed read leaves Conns off and the reply otherwise whole.
func TestProcsConnsFailed(t *testing.T) {
	srv, p := start(t, &fakeSrc{})
	srv.SetHooks(Hooks{Conns: func() (map[int]int, error) { return nil, fmt.Errorf("boom") }})
	srv.SetFull(1, procsOf(3))
	c := dial(t, p, `{"fromSeq":0}`)
	c.barrier()
	c.send(`{"kind":"procs","id":1}`)
	_, r := c.reply(1)
	if len(r.Procs) != 3 || r.Err != "" || r.ConnsErr != "boom" || strings.Contains(r.raw, `"conns":`) {
		t.Errorf("reply %s", r.raw)
	}
}
