package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeSrv is one launched "ssh": the test reads the client's lines from Lines and writes server lines to Out.
type fakeSrv struct {
	Lines     chan string
	Out       *io.PipeWriter
	Waited    chan struct{} // closed when the client calls wait()
	Cancelled chan struct{} // closed when the launch context ends (ssh killed)
}

// fakeLauncher hands each launch to the test on a channel; waitErr is what wait() returns, stderr what ssh printed.
func fakeLauncher(t *testing.T, waitErr error, stderr ...string) (launchFunc, chan fakeSrv) {
	ch := make(chan fakeSrv, 10)
	return func(ctx context.Context) (io.WriteCloser, io.Reader, func() error, error) {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		h := fakeSrv{make(chan string, 100), outW, make(chan struct{}), make(chan struct{})}
		go func() {
			sc := bufio.NewScanner(inR)
			for sc.Scan() {
				h.Lines <- sc.Text()
			}
		}()
		go func() { <-ctx.Done(); close(h.Cancelled); outW.Close(); inR.Close() }() // what killing ssh does
		tail := &tailLine{}
		for _, s := range stderr {
			io.WriteString(tail, s)
		}
		var once sync.Once
		wait := withTail(func() error { once.Do(func() { close(h.Waited) }); return waitErr }, tail)
		ch <- h
		return inW, outR, wait, nil
	}, ch
}

func closed(t *testing.T, c chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s not called", what)
	}
}

func testClient(t *testing.T, launch launchFunc) *ServerClient {
	key := filepath.Join(t.TempDir(), "daybook_stream")
	os.WriteFile(key, []byte("k"), 0o600)
	c := newServerClientWith(launch, key)
	c.backoff = []time.Duration{time.Millisecond}
	t.Cleanup(c.Stop)
	return c
}

func next(t *testing.T, ch chan fakeSrv) fakeSrv {
	t.Helper()
	select {
	case h := <-ch:
		return h
	case <-time.After(3 * time.Second):
		t.Fatal("no launch")
	}
	return fakeSrv{}
}

func readReq(t *testing.T, h fakeSrv) serverRequest {
	t.Helper()
	select {
	case l := <-h.Lines:
		var r serverRequest
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("request %q: %v", l, err)
		}
		return r
	case <-time.After(3 * time.Second):
		t.Fatal("no request line")
	}
	return serverRequest{}
}

func waitFor(t *testing.T, c *ServerClient, what string, ok func(v ServerView) bool) ServerView {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if v := c.Snapshot(); ok(v) {
			return v
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; last view state %q", what, c.Snapshot().State)
	return ServerView{}
}

func frameLine(seq uint64, t int64) string {
	return fmt.Sprintf(`{"kind":"frame","frame":{"seq":%d,"t":%d,"host":{"cpu":{"user":12.5}},"cgroups":[{"id":"docker-a.scope","name":"jellyfin","kind":"container","cpu":40}],"probes":{"internetMs":3.2}}}`+"\n", seq, t)
}

func TestParsesFramesAndBackfill(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.Start(3600, 60)
	h := next(t, ch)
	if r := readReq(t, h); r.FromSeq != 0 || r.Range != 3600 || r.Step != 60 || r.Series != nil {
		t.Fatalf("request %+v", r)
	}
	stream := `{"kind":"backfill","buckets":[{"t":1000,"step":60,"series":{"host.cpu":{"min":1,"max":9,"sum":300,"count":60}},"top":{"cpu":[{"name":"media/ffmpeg","group":"media","sum":120}]}},{"t":1060,"step":60,"series":{}}]}` + "\n" +
		frameLine(41, 1100) + frameLine(42, 1101)
	io.WriteString(h.Out, stream)
	v := waitFor(t, c, "two frames", func(v ServerView) bool { return len(v.Frames) == 2 })
	if len(v.Buckets) != 2 || v.Buckets[0].Series["host.cpu"].Max != 9 || v.Buckets[0].Top["cpu"][0].Name != "media/ffmpeg" {
		t.Fatalf("buckets %+v", v.Buckets)
	}
	f := v.Frames[1]
	if f.Seq != 42 || f.T != 1101 || f.Host.CPU.User != 12.5 || f.Cgroups[0].Name != "jellyfin" || *f.Probes.InternetMs != 3.2 {
		t.Fatalf("frame %+v", f)
	}
	if v.State != "live" || v.LastSeq != 42 || v.FrameCount != 2 {
		t.Fatalf("view state %q seq %d count %d", v.State, v.LastSeq, v.FrameCount)
	}
}

func TestLargeFrameLine(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.Start(0, 1)
	h := next(t, ch)
	readReq(t, h)
	io.WriteString(h.Out, `{"kind":"frame","frame":{"seq":1,"t":5,"procs":[{"comm":"`+strings.Repeat("x", 200<<10)+`"}]}}`+"\n")
	waitFor(t, c, "a 200 KB frame", func(v ServerView) bool { return len(v.Frames) == 1 })
}

func TestStateUnreachableAfterExit(t *testing.T) {
	launch, ch := fakeLauncher(t, errors.New("exit status 255"))
	c := testClient(t, launch)
	c.backoff = []time.Duration{time.Hour}
	c.Start(0, 1)
	h := next(t, ch)
	h.Out.Close() // ssh exits without a line
	v := waitFor(t, c, "unreachable", func(v ServerView) bool { return strings.HasPrefix(v.State, "unreachable since ") })
	if !strings.Contains(v.State, "exit status 255") {
		t.Fatalf("state %q lacks the exit reason", v.State)
	}
}

func TestErrorShownInState(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.backoff = []time.Duration{time.Hour}
	c.Start(0, 1)
	h := next(t, ch)
	readReq(t, h)
	io.WriteString(h.Out, `{"kind":"error","msg":"store: too many buckets"}`+"\n")
	h.Out.Close()
	waitFor(t, c, "error in state", func(v ServerView) bool {
		return strings.HasPrefix(v.State, "unreachable since ") && strings.Contains(v.State, "store: too many buckets")
	})
}

func TestOffsetEstimate(t *testing.T) {
	c := newServerClientWith(nil, "")
	const skew, rtt = 1200, 80
	for i := int64(0); i < 12; i++ {
		send := 1_700_000_000_000 + i*5000
		recv := send + rtt
		jitter := (i%3 - 1) * 10 // asymmetric paths shift single samples by a few ms
		c.handle([]byte(fmt.Sprintf(`{"kind":"ping","t":%d,"rx":%d}`, send+rtt/2+skew+jitter, send)), recv)
	}
	c.handle([]byte(fmt.Sprintf(`{"kind":"ping","t":%d,"rx":%d}`, int64(1_700_000_100_000+5000), int64(1_700_000_100_000))), 1_700_000_100_000+2000) // one stalled echo
	v := c.Snapshot()
	if math.Abs(v.OffsetMs-skew) > 50 {
		t.Fatalf("offset %.1f, want %d±50", v.OffsetMs, skew)
	}
	if math.Abs(v.RttMs-rtt) > 50 {
		t.Fatalf("rtt %.1f, want %d±50", v.RttMs, rtt)
	}
}

func TestAgeUsesOffset(t *testing.T) {
	c := newServerClientWith(nil, "")
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	c.handle([]byte(`{"kind":"ping","t":1700000001000,"rx":1699999999960}`), 1_700_000_000_040) // The server runs 1 s ahead
	c.handle([]byte(frameLine(1, 1_700_000_001)), now.UnixMilli())                              // stamped "now" on the server's clock
	if v := c.Snapshot(); math.Abs(v.AgeSec) > 0.05 {
		t.Fatalf("age %.3f s, want 0 (offset %.0f ms)", v.AgeSec, v.OffsetMs)
	}
}

func TestResumeSendsLastSeq(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.Start(900, 1)
	h := next(t, ch)
	readReq(t, h)
	io.WriteString(h.Out, frameLine(5, 100)+frameLine(6, 101)+frameLine(7, 102))
	waitFor(t, c, "three frames", func(v ServerView) bool { return v.LastSeq == 7 })
	h.Out.Close()
	h2 := next(t, ch)
	if r := readReq(t, h2); r.FromSeq != 7 || r.Range != 900 {
		t.Fatalf("resume request %+v, want fromSeq 7", r)
	}
}

// Widening a 1-s range past the ring's oldest frame must ask with fromSeq 0: from a seq, the collector sends only newer
// frames (protocol.go), so 5 min -> 60 min never filled the older 55 min. Once the ring covers the range, a reconnect
// resumes from the last seq again.
func TestWideningRangeBackfills(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	c.Start(300, 1)
	h := next(t, ch)
	readReq(t, h)
	io.WriteString(h.Out, frameLine(10, now.Unix()-2)+frameLine(11, now.Unix()-1)+frameLine(12, now.Unix()))
	v1 := waitFor(t, c, "three frames", func(v ServerView) bool { return v.LastSeq == 12 })
	b := (*dataBuilder)(nil).update(v1, false) // the charts' builder, as prepare keeps it
	c.Start(3600, 1)
	h2 := next(t, ch)
	if r := readReq(t, h2); r.FromSeq != 0 || r.Range != 3600 || r.Step != 1 {
		t.Fatalf("widened request %+v, want fromSeq 0 range 3600", r)
	}
	io.WriteString(h2.Out, frameLine(1, now.Unix()-3600)+frameLine(12, now.Unix()))
	v2 := waitFor(t, c, "the older hour", func(v ServerView) bool { return len(v.Frames) == 4 && v.LastSeq == 12 })
	if d := b.update(v2, false).finish(); len(d.Ts) == 0 || d.Ts[0] != now.Unix()-3600 {
		t.Fatalf("the built data starts at %v, want the older hour's %d", d.Ts, now.Unix()-3600)
	}
	h2.Out.Close()
	if r := readReq(t, next(t, ch)); r.FromSeq != 12 {
		t.Fatalf("reconnect with the hour held %+v, want fromSeq 12", r)
	}
}

// A new history (fromSeq 0) starts its held lists over: a widening's oldest frames must not inherit the adapters and
// zones the previous history ended with.
func TestNewHistoryResetsHistHeld(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	c.Start(300, 1)
	h := next(t, ch)
	readReq(t, h)
	io.WriteString(h.Out, frameLine(10, now.Unix()-1)+frameLine(11, now.Unix()))
	waitFor(t, c, "two frames", func(v ServerView) bool { return v.LastSeq == 11 })
	c.mu.Lock()
	c.histHeld = heldWin{zones: []serverZone{{}}} // what the previous history ended with
	c.mu.Unlock()
	c.Start(3600, 1)
	if r := readReq(t, next(t, ch)); r.FromSeq != 0 {
		t.Fatalf("widened request %+v, want fromSeq 0", r)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.histHeld.adapters != nil || c.histHeld.known != nil || c.histHeld.zones != nil {
		t.Fatalf("histHeld kept %+v across a new history", c.histHeld)
	}
}

// A collector with less history than the range (just started): its backfill was all there is, so a reconnect at the same
// range resumes from the last seq instead of asking for the whole range again (about 57 MB on the server).
func TestShortHistoryNoRefetch(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	c.Start(3600, 1)
	h := next(t, ch)
	if r := readReq(t, h); r.FromSeq != 0 {
		t.Fatalf("first request %+v", r)
	}
	io.WriteString(h.Out, frameLine(1, now.Unix()-1)+frameLine(2, now.Unix()))
	waitFor(t, c, "two frames", func(v ServerView) bool { return v.LastSeq == 2 })
	h.Out.Close()
	if r := readReq(t, next(t, ch)); r.FromSeq != 2 {
		t.Fatalf("reconnect %+v, want fromSeq 2", r)
	}
}

func TestResetForgetsSeq(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.Start(0, 1)
	h := next(t, ch)
	readReq(t, h)
	io.WriteString(h.Out, frameLine(10, 100)+`{"kind":"reset","msg":"fromSeq ahead of server (restart?)"}`+"\n"+frameLine(1, 100)+frameLine(2, 101))
	v := waitFor(t, c, "seq 2", func(v ServerView) bool { return v.LastSeq == 2 })
	if len(v.Frames) != 2 || v.Frames[0].Seq != 1 || v.Frames[1].T != 101 {
		t.Fatalf("frames after reset: %+v", v.Frames)
	}
	h.Out.Close()
	if r := readReq(t, next(t, ch)); r.FromSeq != 2 {
		t.Fatalf("request after reset %+v, want fromSeq 2", r)
	}
}

func TestClockLinesSent(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.Start(0, 1)
	h := next(t, ch)
	readReq(t, h)
	select {
	case l := <-h.Lines:
		var m struct {
			Kind string `json:"kind"`
			C    int64  `json:"c"`
		}
		if json.Unmarshal([]byte(l), &m) != nil || m.Kind != "clock" || m.C == 0 {
			t.Fatalf("clock line %q", l)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no clock line")
	}
}

func TestStopEndsSession(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.Start(0, 1)
	readReq(t, next(t, ch))
	done := make(chan struct{})
	go func() { c.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop hung")
	}
	if v := c.Snapshot(); v.State != "stopped" {
		t.Fatalf("state %q after Stop", v.State)
	}
}

func TestStepChoice(t *testing.T) {
	for _, tc := range []struct {
		rangeSec int64
		px       int
		want     int64
	}{
		{300, 1800, 1},
		{3600, 1800, 1},
		{3600, 30, 60},
		{6 * 3600, 1800, 60},          // tier 0 never over 1 h
		{24 * 3600, 1800, 60},         // 1440 buckets
		{7 * 24 * 3600, 1800, 3600},   // 10080 one-minute buckets > MaxBuckets
		{30 * 24 * 3600, 1800, 3600},  //
		{730 * 24 * 3600, 1800, 3600}, // nothing fits; the coarsest tier
	} {
		if got := chooseStep(tc.rangeSec, tc.px); got != tc.want {
			t.Errorf("chooseStep(%d, %d) = %d, want %d", tc.rangeSec, tc.px, got, tc.want)
		}
	}
}

func TestNoKeyState(t *testing.T) {
	var mu sync.Mutex
	launched := false
	launch := func(ctx context.Context) (io.WriteCloser, io.Reader, func() error, error) {
		mu.Lock()
		launched = true
		mu.Unlock()
		return nil, nil, nil, errors.New("must not launch")
	}
	key := filepath.Join(t.TempDir(), "daybook_stream")
	c := newServerClientWith(launch, key)
	t.Cleanup(c.Stop)
	c.Start(3600, 1)
	want := "no key: " + key + " missing"
	waitFor(t, c, "no key state", func(v ServerView) bool { return v.State == want })
	mu.Lock()
	defer mu.Unlock()
	if launched {
		t.Fatal("ssh launched without a key")
	}
}

func TestStderrTailInState(t *testing.T) {
	launch, ch := fakeLauncher(t, errors.New("exit status 255"), "Warning: Permanently added '192.0.2.10'\r\n", "daybook@100.64.0.2: Permission denied (publickey).\r\n")
	c := testClient(t, launch)
	c.backoff = []time.Duration{time.Hour}
	c.Start(0, 1)
	next(t, ch).Out.Close()
	waitFor(t, c, "stderr tail", func(v ServerView) bool {
		return strings.HasPrefix(v.State, "unreachable since ") && strings.HasSuffix(v.State, "(exit status 255: daybook@100.64.0.2: Permission denied (publickey).)")
	})
}

func TestTailLineCap(t *testing.T) {
	tl := &tailLine{}
	io.WriteString(tl, "first\n"+strings.Repeat("y", 500)+"\n\n  \n")
	if s := tl.String(); s != strings.Repeat("y", 200) {
		t.Fatalf("tail %q (len %d), want 200 bytes of the last non-empty line", s, len(s))
	}
}

func TestWaitAndCancelCalled(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.backoff = []time.Duration{time.Hour}
	c.Start(0, 1)
	h := next(t, ch)
	readReq(t, h)
	h.Out.Close() // ssh exits on its own
	closed(t, h.Cancelled, "cancel after exit")
	closed(t, h.Waited, "wait after exit")

	c.backoff = []time.Duration{time.Millisecond}
	c.Stop()
	c.Start(0, 2)
	h = next(t, ch)
	readReq(t, h)
	c.Stop() // the tab is hidden mid-session
	closed(t, h.Cancelled, "cancel on Stop")
	closed(t, h.Waited, "wait on Stop")
}

func TestStopDuringBackoff(t *testing.T) {
	launch, ch := fakeLauncher(t, errors.New("exit status 255"))
	c := testClient(t, launch)
	c.backoff = []time.Duration{time.Hour}
	c.Start(0, 1)
	next(t, ch).Out.Close()
	waitFor(t, c, "unreachable", func(v ServerView) bool { return strings.HasPrefix(v.State, "unreachable since ") })
	done := make(chan struct{})
	go func() { c.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop hung in backoff")
	}
	if v := c.Snapshot(); v.State != "stopped" {
		t.Fatalf("state %q after Stop", v.State)
	}
	c.Start(0, 1)
	if v := c.Snapshot(); strings.HasPrefix(v.State, "unreachable") || v.State == "stopped" {
		t.Fatalf("state %q right after Start, want a fresh state", v.State)
	}
}

func TestLastErrSurvivesLiveUntilBackfill(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.Start(3600, 1)
	h := next(t, ch)
	readReq(t, h)
	io.WriteString(h.Out, `{"kind":"error","msg":"store: too many buckets for this range and step"}`+"\n"+frameLine(1, 100))
	v := waitFor(t, c, "live", func(v ServerView) bool { return v.State == "live" })
	if v.LastErr != "store: too many buckets for this range and step" {
		t.Fatalf("LastErr %q while live", v.LastErr)
	}
	io.WriteString(h.Out, `{"kind":"backfill","buckets":[]}`+"\n")
	waitFor(t, c, "error cleared by a good backfill", func(v ServerView) bool { return v.LastErr == "" })
}

func TestBackfillChunksSwapAtTheEnd(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.Start(86400, 60)
	h := next(t, ch)
	readReq(t, h)
	chunk := func(t0 int64, more bool) string {
		return fmt.Sprintf(`{"kind":"backfill","buckets":[{"t":%d,"step":60,"series":{}},{"t":%d,"step":60,"series":{}}],"more":%v}`+"\n", t0, t0+60, more)
	}
	io.WriteString(h.Out, chunk(0, true)+chunk(120, true)+frameLine(1, 100))
	v := waitFor(t, c, "a frame", func(v ServerView) bool { return len(v.Frames) == 1 })
	if v.Buckets != nil || v.BucketVer != 0 {
		t.Fatalf("partial backfill visible: %d buckets, ver %d", len(v.Buckets), v.BucketVer)
	}
	io.WriteString(h.Out, chunk(240, false))
	v = waitFor(t, c, "the backfill", func(v ServerView) bool { return v.BucketVer == 1 })
	if len(v.Buckets) != 6 || v.Buckets[5].T != 300 {
		t.Fatalf("%d buckets", len(v.Buckets))
	}
	// An error voids the chunks before it; the old buckets stay.
	io.WriteString(h.Out, chunk(0, true)+`{"kind":"error","msg":"boom"}`+"\n"+`{"kind":"backfill","buckets":[],"more":false}`+"\n")
	v = waitFor(t, c, "the second backfill", func(v ServerView) bool { return v.BucketVer == 2 })
	if len(v.Buckets) != 0 {
		t.Fatalf("voided chunk kept: %d buckets", len(v.Buckets))
	}

	c.Start(3600, 1) // frames-as-history range: the day's buckets go
	if v := c.Snapshot(); v.Buckets != nil || v.BucketVer != 3 {
		t.Fatalf("buckets %d ver %d after switching to a step-1 range", len(v.Buckets), v.BucketVer)
	}
}

// The local transport: the collector's AF_UNIX socket, one conn as stdin and stdout.
func TestUnixLauncherStreams(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got, eof := make(chan string, 1), make(chan struct{})
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		r := bufio.NewReader(conn)
		line, _ := r.ReadString('\n')
		got <- line
		io.WriteString(conn, frameLine(7, 70))
		io.Copy(io.Discard, r) // until the client closes
		close(eof)
	}()
	ctx, cancel := context.WithCancel(context.Background())
	in, out, wait, err := unixLauncher(path)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(in, "{\"fromSeq\":0}\n")
	if l := <-got; l != "{\"fromSeq\":0}\n" {
		t.Fatalf("server read %q", l)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != frameLine(7, 70) {
		t.Fatalf("client read %q, %v", line, err)
	}
	cancel()
	done := make(chan error, 1)
	go func() { done <- wait() }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("wait did not return after cancel")
	}
	select {
	case <-eof:
	case <-time.After(3 * time.Second):
		t.Fatal("conn not closed after cancel")
	}
}

// No socket, or a stale socket file nobody listens on: "collector down since 15:04" plus the exact elevated command; never
// the remote tab's "no key".
func TestLocalCollectorDownState(t *testing.T) {
	stale := filepath.Join(t.TempDir(), "stale.sock")
	l, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("stale socket file: %v", err)
	}
	for _, path := range []string{filepath.Join(t.TempDir(), "missing.sock"), stale} {
		c := newLocalClientAt(path)
		c.backoff = []time.Duration{time.Hour}
		c.Start(3600, 1)
		v := waitFor(t, c, "collector down", func(v ServerView) bool { return strings.HasPrefix(v.State, "collector down since ") })
		c.Stop()
		if len(v.State) != len("collector down since 15:04") || strings.Contains(v.State, "no key") {
			t.Fatalf("%s: state %q", path, v.State)
		}
		var all []string
		for _, it := range headerItems(tabLocal, v, "–", false) {
			all = append(all, it.text)
		}
		joined := strings.Join(all, "")
		if !strings.Contains(joined, localStartCmd) || strings.Contains(joined, "no key") {
			t.Fatalf("%s: header %q", path, joined)
		}
	}
	if localStartCmd != `Start-ScheduledTask -TaskPath '\usualsuspects\' -TaskName 'daybook'   (PowerShell 7, run as administrator)` {
		t.Fatalf("command %q", localStartCmd)
	}
}

// The remote tab keeps its "no key" state and its header text, piece for piece.
func TestServerNoKeyStateUnchanged(t *testing.T) {
	key := filepath.Join(t.TempDir(), "daybook_stream")
	c := newServerClientWith(func(context.Context) (io.WriteCloser, io.Reader, func() error, error) {
		return nil, nil, nil, errors.New("must not launch")
	}, key)
	t.Cleanup(c.Stop)
	c.Start(3600, 1)
	want := "no key: " + key + " missing"
	v := waitFor(t, c, "no key state", func(v ServerView) bool { return v.State == want })
	v.OffsetMs, v.LastErr = 12, "boom"
	v.Frames = []serverFrame{{T: 5, Self: serverSelf{Paused: true, ProcScanSec: 2}}}
	v.Frames[0].Probes.MountState = "stuck since 10:00"
	var got []string
	for _, it := range headerItems(tabRemote, v, "1.5 %", false) {
		got = append(got, fmt.Sprintf("%s|%v", it.text, it.col == darkTok.Warn || it.col == darkTok.Crit))
	}
	exp := []string{remoteCfg.label() + " data –   ·   |false", "clock offset +12 ms   ·   |false", "▲ " + want + "|true", "   ·   daybook CPU 1.5 %|false",
		"   ·   ▲ mount probe stuck since 10:00|true", "   ·   ▲ recording paused (disk low)|true", "   ·   ◆ boom|true"}
	if strings.Join(got, "\n") != strings.Join(exp, "\n") {
		t.Fatalf("server header\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(exp, "\n"))
	}
	if s := unreachableState(time.Date(2026, 1, 1, 9, 5, 0, 0, time.Local), errors.New("exit status 255"), "15:04"); s != "unreachable since 09:05 (exit status 255)" {
		t.Fatalf("unreachable %q", s)
	}
}

// Only "nobody listens" (missing file, stale socket, refused) is "collector down" with the start command; any other
// failure, a server error line among them, is "collector unreachable" with its reason and no command.
func TestLocalDownStateClasses(t *testing.T) {
	since := time.Date(2026, 1, 1, 9, 5, 0, 0, time.Local)
	down := "collector down since 09:05"
	for _, c := range []struct {
		err  error
		want string
	}{
		{&net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.Errno(10061))}, down}, // WSAECONNREFUSED: missing or stale
		{&net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, down},
		{&net.OpError{Op: "dial", Net: "unix", Err: &os.PathError{Op: "open", Path: "x", Err: os.ErrNotExist}}, down},
		{nil, down}, // the collector ended the stream; the next dial tells why
		{&net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.Errno(10013))},
			"collector unreachable since 09:05 (dial unix: connect: " + syscall.Errno(10013).Error() + ")"}, // WSAEACCES
		{errors.New("error: bad request"), "collector unreachable since 09:05 (error: bad request)"},
	} {
		if got := localDownState(since, c.err, "15:04"); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}

// End to end: a path that is not a socket (a folder: WSAEINVAL) and a server error line both give
// "collector unreachable (...)", and the header then carries no start command.
func TestLocalUnreachableNoCommand(t *testing.T) {
	c := newLocalClientAt(t.TempDir()) // a folder
	c.backoff = []time.Duration{time.Hour}
	c.Start(3600, 1)
	v := waitFor(t, c, "collector unreachable", func(v ServerView) bool { return strings.HasPrefix(v.State, "collector unreachable since ") })
	c.Stop()
	if !strings.HasSuffix(v.State, ")") {
		t.Fatalf("state %q lacks the reason", v.State)
	}
	var all []string
	for _, it := range headerItems(tabLocal, v, "–", false) {
		all = append(all, it.text)
	}
	if j := strings.Join(all, ""); strings.Contains(j, localStartCmd) {
		t.Fatalf("header %q carries the start command", j)
	}

	launch, ch := fakeLauncher(t, nil)
	lc := newLocalClientAt("unused")
	lc.launch, lc.backoff = launch, []time.Duration{time.Hour}
	t.Cleanup(lc.Stop)
	lc.Start(3600, 1)
	h := next(t, ch)
	readReq(t, h)
	io.WriteString(h.Out, `{"kind":"error","msg":"bad request"}`+"\n")
	h.Out.Close()
	waitFor(t, lc, "unreachable with the error", func(v ServerView) bool {
		return strings.HasPrefix(v.State, "collector unreachable since ") && strings.HasSuffix(v.State, "(error: bad request)")
	})
}

func TestSlimFallbackOnOldCollector(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := newLocalClientAt("")
	c.launch, c.backoff = launch, []time.Duration{time.Millisecond}
	t.Cleanup(c.Stop)
	c.Start(0, 1)
	h := next(t, ch)
	if !readReq(t, h).Slim {
		t.Fatal("local client must ask for slim")
	}
	io.WriteString(h.Out, `{"kind":"error","msg":"bad request: json: unknown field \"slim\""}`+"\n")
	h.Out.Close()
	h2 := next(t, ch)
	if readReq(t, h2).Slim {
		t.Fatal("retry must drop slim")
	}
	c.mu.Lock()
	ns, se, le := c.noSlim, c.srvErr, c.lastErr
	c.mu.Unlock()
	if !ns || se != "" || le != "" {
		t.Fatalf("noSlim=%v srvErr=%q lastErr=%q", ns, se, le)
	}
	if v := c.Snapshot(); v.LastErr != "" || strings.Contains(v.State, "slim") {
		t.Fatalf("error leaked: %q %q", v.LastErr, v.State)
	}
}

func TestServerClientNeverRequestsSlim(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.Start(0, 1)
	h := next(t, ch)
	l := <-h.Lines
	if strings.Contains(l, "slim") {
		t.Fatalf("server request has slim: %s", l)
	}
}

func TestStartExactOverFloat(t *testing.T) { // 133000000000000123 is not a float64
	var f serverFrame
	if err := json.Unmarshal([]byte(`{"procs":[{"pid":4,"start":133000000000000123}]}`), &f); err != nil {
		t.Fatal(err)
	}
	if got := f.Procs[0].Start; got != 133000000000000123 {
		t.Fatalf("start %d", got)
	}
}

func TestSlimUsersResolved(t *testing.T) {
	var f serverFrame
	if err := json.Unmarshal([]byte(`{"users":["a","b"],"procs":[{"ui":1},{"ui":2},{},{"ui":3}]}`), &f); err != nil {
		t.Fatal(err)
	}
	resolveUsers(&f) // ui 3 is out of range: a bad index must not panic or invent a user
	for i, want := range []string{"a", "b", "", ""} {
		if got := f.Procs[i].User; got != want {
			t.Errorf("proc %d: user %q, want %q", i, got, want)
		}
	}
}

func TestHeldWin(t *testing.T) {
	var h heldWin
	x := serverAdapter{Name: "x", Up: true}
	k := serverKnown{Name: "k", Bytes: 7}
	z := serverZone{Name: "z", TempC: 50}
	h.apply(101, &serverWin{Adapters: []serverAdapter{x}, Known: []serverKnown{k}, Zones: []serverZone{z}})
	w := &serverWin{}
	h.apply(102, w) // keys absent off a send second: held
	if len(w.Adapters) != 1 || len(w.Known) != 1 || len(w.Zones) != 1 {
		t.Fatalf("not held: %+v", w)
	}
	w = &serverWin{}
	h.apply(105, w) // t%5==0: the collector sent no adapters, so there are none; known and zones are still held
	if len(w.Adapters) != 0 || len(w.Known) != 1 || len(w.Zones) != 1 {
		t.Fatalf("t%%5: %+v", w)
	}
	w = &serverWin{}
	h.apply(106, w)
	if len(w.Adapters) != 0 {
		t.Fatal("cleared adapters came back")
	}
	w = &serverWin{}
	h.apply(120, w)
	if len(w.Known) != 0 || len(w.Zones) != 0 {
		t.Fatalf("t%%60: %+v", w)
	}
	h.apply(121, nil) // The server frames have no Win
}

func TestLatestIsNewestWin(t *testing.T) {
	c := newServerClientWith(nil, "")
	for _, l := range []string{
		`{"kind":"frame","frame":{"seq":1,"t":101,"win":{"adapters":[{"name":"x","up":true}]}}}`,
		`{"kind":"frame","frame":{"seq":2,"t":102,"win":{"satState":"ok"}}}`,
	} {
		c.handle([]byte(l), 0)
	}
	if w := c.Snapshot().Latest; w == nil || w.SatState != "ok" || len(w.Adapters) != 1 {
		t.Fatalf("latest %+v", w)
	}
}

// Widening the local range: the history frames (0..120) arrive after the live ones (115..120). Slim frames carry their
// lists only on some seconds, so the history must be filled from its own held lists, in stream order, and must not
// replace the live frames already filled.
func TestWideningKeepsHeldLists(t *testing.T) {
	c := newLocalClientAt("unused")
	line := func(t int64) []byte {
		w := `{"satState":"ok"}` // zones are series only in an ok frame
		if t%5 == 0 {
			w = `{"satState":"ok","adapters":[{"name":"a","up":true,"rx":1}],"zones":[{"name":"z","tempC":50}]}`
		}
		return []byte(fmt.Sprintf(`{"kind":"frame","frame":{"seq":%d,"t":%d,"win":%s}}`, t+1, t, w))
	}
	for ts := int64(115); ts <= 120; ts++ {
		c.handle(line(ts), 0)
	}
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	ver := c.Snapshot().BucketVer
	for ts := int64(0); ts <= 120; ts++ {
		c.handle(line(ts), 0)
	}
	if got := c.Snapshot().BucketVer - ver; got != 2 { // C-1: one rebuild as history starts (clock frozen), one at the newest again
		t.Fatalf("history bumped bucketVer %d times, want 2", got)
	}
	c.histHeld = heldWin{} // a new history (fromSeq 0) from 117: its held lists are empty until 120
	for ts := int64(117); ts <= 119; ts++ {
		c.handle(line(ts), 0) // must not replace the filled ring frames
	}
	v := c.Snapshot()
	d := buildData(v, false)
	count := func(name string) (pts int, bare []int64) {
		for i, x := range d.Series[name].Mean {
			if math.IsNaN(x) {
				bare = append(bare, d.Ts[i])
			} else {
				pts++
			}
		}
		return
	}
	rx, _ := count("net.if.a.rx")
	_, bare := count("thermal.z.temp")
	if len(d.Ts) != 121 || rx != 121 || len(bare) != 0 {
		t.Fatalf("%d points: net.if.a.rx %d, frames without zones %d %v", len(d.Ts), rx, len(bare), bare)
	}
	if w := v.Latest; w == nil || len(w.Adapters) != 1 || len(w.Zones) != 1 {
		t.Fatalf("latest %+v", w)
	}
}
