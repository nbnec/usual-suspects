package stream

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"daybook/sample"
	"daybook/store"
)

// sockPath is short enough for the ~108-byte unix socket path limit.
func sockPath(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "s.sock")
	if len(p) > 100 {
		p = filepath.Join(os.TempDir(), fmt.Sprintf("hm%08x.sock", rand.Uint32()))
		t.Cleanup(func() { os.Remove(p) })
	}
	return p
}

// fakeSrc holds every published frame; hook runs inside Since after the snapshot.
type fakeSrc struct {
	mu                sync.Mutex
	frames            []sample.Frame
	hook              func()
	delay             time.Duration // Since sleeps this long, to expose concurrent calls
	active, maxActive int
	buckets           []store.Bucket // QueryEachRaw's answer to any range
	gate              chan struct{}  // FramesEach waits for it to close, so a test holds a range open exactly as long as it needs
	framesErr         error          // FramesEach's result
	batch, handed     int            // FramesEach: the batch size asked for, and how many fn calls it made
	onFrames          func()         // FramesEach calls it before each batch it hands fn
}

func (s *fakeSrc) add(f sample.Frame) {
	s.mu.Lock()
	s.frames = append(s.frames, f)
	s.mu.Unlock()
}

func (s *fakeSrc) LastSeq() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.frames) == 0 {
		return 0
	}
	return s.frames[len(s.frames)-1].Seq
}

func (s *fakeSrc) Since(seq uint64, limit int) ([]sample.Frame, error) {
	s.mu.Lock()
	s.active++
	s.maxActive = max(s.maxActive, s.active)
	d := s.delay
	s.mu.Unlock()
	time.Sleep(d)
	s.mu.Lock()
	s.active--
	var out []sample.Frame
	for _, f := range s.frames {
		if f.Seq > seq {
			out = append(out, f)
		}
	}
	hook := s.hook
	s.hook = nil
	s.mu.Unlock()
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	if hook != nil {
		hook()
	}
	return out, nil
}

func (s *fakeSrc) SinceEach(seq uint64, limit, batch int, pause func(int) bool, fn func([]sample.Frame) bool) error {
	out, err := s.Since(seq, limit)
	feedBatches(out, batch, pause, fn)
	return err
}

// fakeRecord is the frames per tier-0 record, as the Windows store writes them (tier0FlushSec 10).
const fakeRecord = 10

// feedBatches hands out batch frames at a time and calls pause after every fakeRecord frames, as the store does once per
// decoded record; either returning false stops it.
func feedBatches(out []sample.Frame, batch int, pause func(int) bool, fn func([]sample.Frame) bool) {
	buf := make([]sample.Frame, 0, batch)
	for i := 0; i < len(out); i += fakeRecord {
		rec := out[i:min(i+fakeRecord, len(out))]
		for _, f := range rec {
			if buf = append(buf, f); len(buf) == batch {
				if !fn(buf) {
					return
				}
				buf = buf[:0]
			}
		}
		if pause != nil && !pause(len(rec)) {
			return
		}
	}
	if len(buf) > 0 {
		fn(buf)
	}
}

func (s *fakeSrc) FramesEach(from, to int64, batch int, pause func(int) bool, fn func([]sample.Frame) bool) error {
	s.mu.Lock()
	var out []sample.Frame
	for _, f := range s.frames {
		if f.T >= from && f.T <= to {
			out = append(out, f)
		}
	}
	s.batch = batch
	gate := s.gate
	s.mu.Unlock()
	if gate != nil {
		<-gate
	}
	feedBatches(out, batch, pause, func(fs []sample.Frame) bool {
		s.mu.Lock()
		s.handed++
		on := s.onFrames
		s.mu.Unlock()
		if on != nil {
			on()
		}
		return fn(fs)
	})
	return s.framesErr
}

func (s *fakeSrc) QueryEachRaw(from, to, step int64, fn func(json.RawMessage) bool) error {
	for _, b := range s.buckets {
		raw, _ := json.Marshal(b)
		if !fn(raw) {
			break
		}
	}
	return nil
}

func start(t *testing.T, src Source) (*Server, string) {
	t.Helper()
	p := sockPath(t)
	srv, err := Listen(p, src)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	return srv, p
}

type conn struct {
	t  *testing.T
	c  net.Conn
	sc *bufio.Scanner
	q  []msgLine // messages read by sync that next must still return
}

// backfill is one backfill line as a client decodes it (window's serverMsg); More is false on the last.
type backfill struct {
	Kind    string         `json:"kind"`
	Buckets []store.Bucket `json:"buckets"`
	More    bool           `json:"more"`
}

// msgLine is any server line a test reads: Msg's fields plus a backfill's.
type msgLine struct {
	Kind    string         `json:"kind"`
	Frame   *sample.Frame  `json:"frame"`
	T       int64          `json:"t"`
	Rx      int64          `json:"rx"`
	Msg     string         `json:"msg"`
	Buckets []store.Bucket `json:"buckets"`
	More    bool           `json:"more"`
}

func dial(t *testing.T, p, req string) *conn {
	t.Helper()
	c, err := net.Dial("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	sc := bufio.NewScanner(c)
	sc.Buffer(nil, 1<<24)
	cn := &conn{t: t, c: c, sc: sc}
	cn.send(req)
	return cn
}

func (c *conn) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.c, line+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

func (c *conn) next() msgLine {
	c.t.Helper()
	if len(c.q) > 0 {
		m := c.q[0]
		c.q = c.q[1:]
		return m
	}
	return c.read()
}

func (c *conn) read() msgLine {
	c.t.Helper()
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if !c.sc.Scan() {
		c.t.Fatalf("no message: %v", c.sc.Err())
	}
	var m msgLine
	if err := json.Unmarshal(c.sc.Bytes(), &m); err != nil {
		c.t.Fatalf("%v: %s", err, c.sc.Bytes())
	}
	return m
}

// sync uses a clock echo as a barrier: once the ping arrives the server has the request.
func (c *conn) sync() {
	c.t.Helper()
	c.send(`{"kind":"clock","c":7}`)
	for {
		m := c.read()
		if m.Kind == "ping" {
			return
		}
		c.q = append(c.q, m)
	}
}

// frames reads frames until seq last, failing on duplicates or gaps.
func (c *conn) frames(first, last uint64) {
	c.t.Helper()
	want := first
	for want <= last {
		m := c.next()
		if m.Kind != "frame" {
			c.t.Fatalf("got %+v, want frame %d", m, want)
		}
		if m.Frame.Seq != want {
			c.t.Fatalf("got seq %d, want %d", m.Frame.Seq, want)
		}
		want++
	}
}

func fr(seq uint64) sample.Frame { return sample.Frame{Seq: seq, T: 1_800_000_000 + int64(seq)} }

func TestResumeBySeqNoDuplicates(t *testing.T) {
	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv, p := start(t, st)
	pub := func(seq uint64) { f := fr(seq); st.Append(f); srv.Publish(f) }

	c := dial(t, p, `{"fromSeq":0}`)
	c.sync()
	for i := uint64(1); i <= 50; i++ {
		pub(i)
	}
	c.frames(1, 50)
	c.c.Close()

	// 51..55 reach only the store, as if written before a restart; wait until the store has them.
	for i := uint64(51); i <= 55; i++ {
		st.Append(fr(i))
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if inStore(st, fr(55)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("store never caught up")
		}
	}
	c = dial(t, p, `{"fromSeq":50}`)
	c.sync()
	for i := uint64(56); i <= 60; i++ {
		pub(i)
	}
	c.frames(51, 60)
}

func TestNoGapBetweenSinceAndLive(t *testing.T) {
	src := &fakeSrc{}
	srv, p := start(t, src)
	pub := func(seq uint64) { src.add(fr(seq)); srv.Publish(fr(seq)) }
	for i := uint64(1); i <= 10; i++ {
		pub(i)
	}
	srv.Publish(fr(11)) // published but not yet in the store
	src.hook = func() { // live frames arriving while Since runs
		srv.Publish(fr(12))
		srv.Publish(fr(13))
	}
	c := dial(t, p, `{"fromSeq":5}`)
	c.frames(6, 13)
	c.sync()
	pub(14)
	c.frames(14, 14)
}

func TestBackfillAtRequestedStep(t *testing.T) {
	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().Unix()
	for i := int64(0); i <= 600; i++ {
		st.Append(sample.Frame{Seq: uint64(i + 1), T: now - 600 + i})
		for deadline := time.Now().Add(5 * time.Second); i%100 == 0 && st.LastSeq() < uint64(i+1); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) { // the store queue holds 300: let the writer drain
				t.Fatal("store never caught up")
			}
		}
	}
	for deadline := time.Now().Add(5 * time.Second); st.LastSeq() < 601; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("store never caught up")
		}
	}
	if st.Dropped() != 0 {
		t.Fatalf("store dropped %d frames", st.Dropped())
	}
	_, p := start(t, st)

	m := dial(t, p, `{"range":600,"step":60}`).next()
	if m.Kind != "backfill" || len(m.Buckets) < 10 || len(m.Buckets) > 11 || m.More {
		t.Fatalf("got kind %q with %d buckets more %v, want one last backfill chunk with 10-11", m.Kind, len(m.Buckets), m.More)
	}
	for _, b := range m.Buckets {
		if b.Step != 60 || b.T%60 != 0 {
			t.Fatalf("bucket T %d step %d, want 60-s buckets", b.T, b.Step)
		}
	}

	c := dial(t, p, `{"range":100000000,"step":60}`)
	if m := c.next(); m.Kind != "error" || !strings.Contains(m.Msg, "too many buckets") {
		t.Fatalf("got %+v, want too-many-buckets error", m)
	}
	c.sync() // the stream continues after the error
}

func TestSlowClientDoesNotBlock(t *testing.T) {
	src := &fakeSrc{}
	srv, p := start(t, src)
	c := dial(t, p, `{"fromSeq":0}`)
	c.sync()
	big := strings.Repeat("x", 16<<10)
	const n = 2000
	t0 := time.Now()
	// Deliver frame 1 first: a lag before the client has been sent anything replays only the ring (no start in the store),
	// so the contiguous-from-1 check below would race the writer goroutine.
	f1 := fr(1)
	f1.Events = []sample.Event{{Kind: "test", Text: "x"}}
	src.add(f1)
	srv.Publish(f1)
	if m := c.next(); m.Kind != "frame" || m.Frame.Seq != 1 {
		t.Fatalf("got %+v, want frame 1", m)
	}
	var last uint64 = 1
	for i := uint64(2); i <= n; i++ { // ~32 MB that nobody reads yet
		f := fr(i)
		f.Events = []sample.Event{{Kind: "test", Text: big}}
		src.add(f)
		srv.Publish(f)
	}
	if d := time.Since(t0); d > time.Second {
		t.Fatalf("publishing took %v: a slow client blocked it", d)
	}
	lagged := false
	for last < n {
		switch m := c.next(); m.Kind {
		case "lag":
			lagged = true
		case "frame":
			if m.Frame.Seq != last+1 {
				t.Fatalf("got seq %d after %d", m.Frame.Seq, last)
			}
			last = m.Frame.Seq
		default:
			t.Fatalf("unexpected %+v", m)
		}
	}
	if !lagged {
		t.Fatal("no lag message")
	}
}

func TestClockEcho(t *testing.T) {
	_, p := start(t, &fakeSrc{})
	c := dial(t, p, `{}`)
	c.send(`{"kind":"clock","c":12345}`)
	m := c.next()
	if m.Kind != "ping" || m.Rx != 12345 {
		t.Fatalf("got %+v, want ping echoing 12345", m)
	}
	if d := time.Now().UnixMilli() - m.T; d < 0 || d > 5000 {
		t.Fatalf("ping t %d is %d ms from now", m.T, d)
	}
}

func TestTooManyClients(t *testing.T) {
	_, p := start(t, &fakeSrc{})
	for range 4 {
		dial(t, p, `{}`).sync()
	}
	c := dial(t, p, `{}`)
	if m := c.next(); m.Kind != "error" || m.Msg != "too many clients" {
		t.Fatalf("got %+v", m)
	}
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if c.sc.Scan() {
		t.Fatalf("connection still open: %s", c.sc.Bytes())
	}
}

// A client over the limit gets the message even when it reads late, and one that sends nothing and never closes does not
// hold up Close.
func TestTooManyClientsLateOrSilent(t *testing.T) {
	srv, p := start(t, &fakeSrc{})
	for range 4 {
		dial(t, p, `{}`).sync()
	}
	late := dial(t, p, `{}`)
	time.Sleep(200 * time.Millisecond) // the server is done with it by now
	if m := late.next(); m.Msg != "too many clients" {
		t.Fatalf("got %+v", m)
	}
	silent, err := net.Dial("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	silent.SetReadDeadline(time.Now().Add(5 * time.Second))
	if b, err := bufio.NewReader(silent).ReadString('\n'); err != nil || !strings.Contains(b, "too many clients") {
		t.Fatalf("silent client: %q, %v", b, err)
	}
	t0 := time.Now()
	srv.Close()
	if d := time.Since(t0); d > 3*time.Second {
		t.Fatalf("Close took %v", d)
	}
}

func TestGarbageRequestClosed(t *testing.T) {
	_, p := start(t, &fakeSrc{})
	long := `"` + strings.Repeat("p", 65) + `"`
	many := strings.TrimSuffix(strings.Repeat(`"a",`, 17), ",")
	for _, req := range []string{`hello`, `null`, `{"fromSeq":-1}`, `{"range":-5}`, `{"bogus":1}`, `{} {}`,
		`{"series":[` + long + `]}`, `{"series":[` + many + `]}`, `{"series":[""]}`, `{"series":"host."}`} {
		c := dial(t, p, req)
		if m := c.next(); m.Kind != "error" {
			t.Fatalf("%s: got %+v, want error", req, m)
		}
	}
}

func TestStaleSocketRemoved(t *testing.T) {
	p := sockPath(t)
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	if _, err := os.Lstat(p); err != nil {
		t.Fatalf("setup: %v", err)
	}
	srv, err := Listen(p, &fakeSrc{})
	if err != nil {
		t.Fatal(err)
	}
	srv.Close()

	if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(p, &fakeSrc{}); err == nil {
		t.Fatal("a regular file at the socket path was replaced")
	}
}

func relay(stdin io.Reader, stdout io.Writer, p string) chan error {
	done := make(chan error, 1)
	go func() { done <- Relay(stdin, stdout, p) }()
	return done
}

func wait(t *testing.T, done chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not exit")
		return nil
	}
}

func TestRelayExitsOnStdinEOF(t *testing.T) {
	_, p := start(t, &fakeSrc{})
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := relay(inR, outW, p)
	io.WriteString(inW, `{"fromSeq":0}`+"\n"+`{"kind":"clock","c":99}`+"\n")
	sc := bufio.NewScanner(outR)
	if !sc.Scan() || !strings.Contains(sc.Text(), `"rx":99`) {
		t.Fatalf("got %q, want the ping relayed back", sc.Text())
	}
	go io.Copy(io.Discard, outR)
	inW.Close()
	if err := wait(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestRelayRejectsGarbage(t *testing.T) {
	var out strings.Builder
	// No server: a garbage line must be refused before any connection.
	err := wait(t, relay(strings.NewReader("hello there\n"), &out, filepath.Join(t.TempDir(), "none.sock")))
	if !errors.Is(err, ErrBadRequest) {
		t.Fatalf("err %v, want ErrBadRequest", err)
	}
	var m Msg
	if json.Unmarshal([]byte(out.String()), &m) != nil || m.Kind != "error" {
		t.Fatalf("stdout %q, want an error line", out.String())
	}
}

func TestResetWhenFromSeqAhead(t *testing.T) {
	src := &fakeSrc{}
	srv, p := start(t, src)
	for i := uint64(1); i <= 5; i++ { // a restarted server reusing seqs 1..5
		src.add(fr(i))
		srv.Publish(fr(i))
	}
	c := dial(t, p, `{"fromSeq":900}`)
	if m := c.next(); m.Kind != "reset" {
		t.Fatalf("got %+v, want reset", m)
	}
	c.sync()
	src.add(fr(6))
	srv.Publish(fr(6))
	c.frames(6, 6) // live only, not frames 1..5
}

func TestHistoryReadsSerialized(t *testing.T) {
	src := &fakeSrc{delay: 100 * time.Millisecond}
	srv, p := start(t, src)
	for i := uint64(1); i <= 5; i++ {
		src.add(fr(i))
		srv.Publish(fr(i))
	}
	a := dial(t, p, `{"fromSeq":1}`)
	b := dial(t, p, `{"fromSeq":1}`)
	b.send(`{"kind":"clock","c":3}`) // echoed while b waits for a's history read
	if m := b.next(); m.Kind != "ping" {
		t.Fatalf("got %+v, want an immediate ping", m)
	}
	a.frames(2, 5)
	b.frames(2, 5)
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.maxActive != 1 {
		t.Fatalf("%d Since calls ran at once", src.maxActive)
	}
}

func shortRequestTimeout(t *testing.T) {
	old := requestTimeout
	requestTimeout = 200 * time.Millisecond
	t.Cleanup(func() { requestTimeout = old }) // runs after the server's Close
}

func TestFirstLineTimeout(t *testing.T) {
	shortRequestTimeout(t)
	_, p := start(t, &fakeSrc{})
	c, err := net.Dial("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	sc := bufio.NewScanner(c)
	if !sc.Scan() || !strings.Contains(sc.Text(), `"error"`) {
		t.Fatalf("got %q, want an error", sc.Text())
	}
	if sc.Scan() {
		t.Fatalf("still open: %q", sc.Text())
	}
}

func TestIdleValidClientSurvives(t *testing.T) {
	shortRequestTimeout(t)
	_, p := start(t, &fakeSrc{})
	c := dial(t, p, `{}`)
	time.Sleep(3 * requestTimeout)
	c.sync()
}

func TestCloseWithBlockedWriter(t *testing.T) {
	src := &fakeSrc{}
	srv, p := start(t, src)
	c := dial(t, p, `{}`)
	c.sync()
	big := strings.Repeat("x", 16<<10)
	for i := uint64(1); i <= 2000; i++ { // the writer is now stuck on a peer that reads nothing
		f := fr(i)
		f.Events = []sample.Event{{Kind: "test", Text: big}}
		srv.Publish(f)
	}
	done := make(chan struct{})
	go func() { srv.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung on a blocked writer")
	}
}

func TestBackfillChunksAndSeriesFilter(t *testing.T) {
	src := &fakeSrc{}
	for i := range 250 {
		src.buckets = append(src.buckets, store.Bucket{T: int64(i) * 60, Step: 60,
			Series: map[string]store.Agg{"host.psi.cpu.some": {Count: 1}, "probe.watcher_rx": {Count: 1}, "proc.x/y.cpu": {Count: 1}},
			Top:    map[string][]store.TopEntry{"cpu": {{Name: "x/y"}}}, Sessions: []sample.Session{{App: "jellyfin"}},
			SessionCounts: map[string]int{"jellyfin/user2": 1}, Events: []sample.Event{{Kind: "test"}}})
	}
	_, p := start(t, src)
	c := dial(t, p, `{"range":900000,"step":3600}`)
	var sizes []int
	var more []bool
	for {
		m := c.next()
		if m.Kind != "backfill" {
			t.Fatalf("got %+v", m)
		}
		sizes, more = append(sizes, len(m.Buckets)), append(more, m.More)
		if !m.More {
			break
		}
	}
	if !slices.Equal(sizes, []int{100, 100, 50}) || !slices.Equal(more, []bool{true, true, false}) {
		t.Fatalf("chunks %v more %v", sizes, more)
	}

	src.buckets = src.buckets[:100] // exactly one full chunk: an empty last chunk ends it
	c = dial(t, p, `{"range":900000,"step":3600,"series":["host.psi.","probe.watcher_rx"]}`)
	m := c.next()
	if len(m.Buckets) != 100 || !m.More {
		t.Fatalf("first chunk %d more %v", len(m.Buckets), m.More)
	}
	b := m.Buckets[0]
	if len(b.Series) != 2 || b.Top != nil || b.Sessions != nil || b.SessionCounts != nil || b.Events != nil {
		t.Fatalf("filtered bucket %+v", b)
	}
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if !c.sc.Scan() || string(c.sc.Bytes()) != `{"kind":"backfill","buckets":[],"more":false}` {
		t.Fatalf("last chunk %s", c.sc.Bytes())
	}
}

func TestHistoryAsFrames(t *testing.T) {
	src := &fakeSrc{buckets: []store.Bucket{{T: 1, Step: 1}}} // must not be sent
	now := time.Now().Unix()
	for i := uint64(1); i <= 600; i++ {
		src.add(sample.Frame{Seq: i, T: now - 600 + int64(i)})
	}
	_, p := start(t, src)
	c := dial(t, p, `{"range":300,"step":1}`)
	m := c.next()
	if m.Kind != "frame" || m.Frame.T < now-300 || m.Frame.Seq > 302 {
		t.Fatalf("first message %+v, want the frame at now-300", m)
	}
	c.frames(m.Frame.Seq+1, 600)
}

// TestHistoryAcrossRestartGap: the hour holds 3500 frames with a 400-Seq skip in the middle (a restart). A first-line
// 1-s history is chosen by T, so all 3500 arrive, not 3500 Seqs' worth.
func TestHistoryAcrossRestartGap(t *testing.T) {
	src := &fakeSrc{}
	now := time.Now().Unix()
	seq := uint64(0)
	for i := range int64(3500) {
		if seq++; i == 1700 {
			seq += 400
		}
		src.add(sample.Frame{Seq: seq, T: now - 3500 + i})
	}
	_, p := start(t, src)
	c := dial(t, p, `{"fromSeq":0,"range":3600,"step":1}`)
	n := 0
	for last := uint64(0); last < seq; n++ {
		m := c.next()
		if m.Kind != "frame" {
			t.Fatalf("got %+v after %d frames", m, n)
		}
		last = m.Frame.Seq
	}
	if n != 3500 {
		t.Fatalf("%d of the hour's 3500 frames arrived", n)
	}
}

func TestCmdlineNotStreamed(t *testing.T) {
	src := &fakeSrc{}
	srv, p := start(t, src)
	c := dial(t, p, `{"fromSeq":0}`)
	c.sync()
	f := fr(1)
	f.Procs = []sample.Proc{{PID: 1, Comm: "ffmpeg", Cmdline: "ffmpeg -i /secret/title.mkv"}}
	srv.Publish(f)
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if !c.sc.Scan() {
		t.Fatal(c.sc.Err())
	}
	if line := c.sc.Text(); strings.Contains(line, "secret") || !strings.Contains(line, `"comm":"ffmpeg"`) {
		t.Fatalf("frame line %s", line)
	}
	if f.Procs[0].Cmdline == "" {
		t.Fatal("the caller's frame was modified")
	}

	// Range replies carry none either, full or slim, from the source's frames and from the ring.
	src.add(f)
	g := fr(2)
	g.Procs = f.Procs
	srv.Publish(g)
	slim := dial(t, p, `{"fromSeq":0,"slim":true}`)
	slim.barrier()
	for _, cn := range []*conn{c, slim} {
		resetLimits(srv) // one range per connection, after c's first-line history
		cn.send(rangeLine(1, f.T, g.T))
		frames, r := cn.reply(1)
		if r.Err != "" || len(frames) != 2 {
			t.Fatalf("%d frames, reply %+v", len(frames), r)
		}
		for _, m := range append(frames, r) {
			if strings.Contains(m.raw, "secret") {
				t.Fatalf("range line %s", m.raw)
			}
		}
	}
	if f.Procs[0].Cmdline == "" {
		t.Fatal("the caller's frame was modified")
	}
}
