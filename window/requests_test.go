package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// liveClient is a client whose session has published stdin: the clock line comes after the publish.
func liveClient(t *testing.T) (*ServerClient, fakeSrv) {
	t.Helper()
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	c.Start(0, 1)
	h := next(t, ch)
	readReq(t, h)
	if l := nextLine(t, h); !strings.Contains(l, `"clock"`) {
		t.Fatalf("second line %q", l)
	}
	return c, h
}

func nextLine(t *testing.T, h fakeSrv) string {
	t.Helper()
	select {
	case l := <-h.Lines:
		return l
	case <-time.After(3 * time.Second):
		t.Fatal("no line from the client")
	}
	return ""
}

// nextRaw is the next line that is not a clock line.
func nextRaw(t *testing.T, h fakeSrv) string {
	t.Helper()
	for {
		if l := nextLine(t, h); !strings.Contains(l, `"clock"`) {
			return l
		}
	}
}

func nextReq(t *testing.T, h fakeSrv) reqLine {
	t.Helper()
	l := nextRaw(t, h)
	var r reqLine
	if err := json.Unmarshal([]byte(l), &r); err != nil {
		t.Fatalf("request %q: %v", l, err)
	}
	return r
}

type result[T any] struct {
	v   T
	err error
}

func async[T any](f func() (T, error)) chan result[T] {
	ch := make(chan result[T], 1)
	go func() { v, err := f(); ch <- result[T]{v, err} }()
	return ch
}

func got[T any](t *testing.T, ch chan result[T], within time.Duration) result[T] {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(within):
		t.Fatalf("no result within %v", within)
	}
	return result[T]{}
}

func replyTo(h fakeSrv, id uint32, rest string) {
	fmt.Fprintf(h.Out, `{"kind":"reply","id":%d%s}`+"\n", id, rest)
}

func rframeLine(id uint32, seq uint64, t int64) string {
	return fmt.Sprintf(`{"kind":"rframe","id":%d,"frame":{"seq":%d,"t":%d}}`+"\n", id, seq, t)
}

// byteWriter writes one byte at a time, so two writers not sharing a lock tear each other's lines.
type byteWriter struct{ io.WriteCloser }

func (w byteWriter) Write(p []byte) (int, error) {
	for i := range p {
		if _, err := w.WriteCloser.Write(p[i : i+1]); err != nil {
			return i, err
		}
	}
	return len(p), nil
}

func withStdin(launch launchFunc, wrap func(io.WriteCloser) io.WriteCloser) launchFunc {
	return func(ctx context.Context) (io.WriteCloser, io.Reader, func() error, error) {
		in, out, wait, err := launch(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		return wrap(in), out, wait, nil
	}
}

func TestRequestsShareTheSessionPipe(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, withStdin(launch, func(in io.WriteCloser) io.WriteCloser { return byteWriter{in} }))
	c.clockEvery = time.Millisecond
	const calls = 20
	res := async(func() (int, error) {
		n := 0
		for n < calls {
			switch _, err := c.Procs(context.Background()); {
			case err == nil:
				n++
			case !errors.Is(err, errNoSession): // before the first line is out, every call is refused
				return n, err
			}
		}
		return n, nil
	})
	c.Start(3600, 1)
	h := next(t, ch)
	if r := readReq(t, h); r.Range != 3600 || r.Step != 1 {
		t.Fatalf("first line %+v", r)
	}
	for served := 0; served < calls; {
		var m struct {
			Kind string `json:"kind"`
			ID   uint32 `json:"id"`
		}
		l := nextLine(t, h)
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("torn line %q: %v", l, err)
		}
		switch m.Kind {
		case "clock":
		case "procs":
			replyTo(h, m.ID, `,"op":"procs"`)
			served++
		default:
			t.Fatalf("line %q", l)
		}
	}
	if r := got(t, res, 3*time.Second); r.err != nil {
		t.Fatal(r.err)
	}
}

// failOn fails every write holding what.
type failOn struct {
	io.WriteCloser
	what string
}

func (w failOn) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.what) {
		return 0, io.ErrClosedPipe
	}
	return w.WriteCloser.Write(p)
}

func TestWriteFailureIsNoSession(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, withStdin(launch, func(in io.WriteCloser) io.WriteCloser { return failOn{in, `"procs"`} }))
	c.Start(0, 1)
	h := next(t, ch)
	readReq(t, h)
	nextLine(t, h)
	if r := got(t, async(func() (procsReply, error) { return c.Procs(context.Background()) }), time.Second); !errors.Is(r.err, errNoSession) {
		t.Fatalf("err %v", r.err)
	}
}

// stall holds a procs write until Close.
type stall struct {
	io.WriteCloser
	closed chan struct{}
}

func (w stall) Write(p []byte) (int, error) {
	if strings.Contains(string(p), `"procs"`) {
		<-w.closed
		return 0, io.ErrClosedPipe
	}
	return w.WriteCloser.Write(p)
}

func (w stall) Close() error { close(w.closed); return w.WriteCloser.Close() }

// TestRequestsStalledPipe: a stalled write holds neither the caller past its ctx nor Stop.
func TestRequestsStalledPipe(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, withStdin(launch, func(in io.WriteCloser) io.WriteCloser { return stall{in, make(chan struct{})} }))
	c.Start(0, 1)
	h := next(t, ch)
	readReq(t, h)
	nextLine(t, h)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if r := got(t, async(func() (procsReply, error) { return c.Procs(ctx) }), time.Second); !errors.Is(r.err, context.DeadlineExceeded) {
		t.Fatalf("err %v", r.err)
	}
	got(t, async(func() (bool, error) { c.Stop(); return true, nil }), 3*time.Second)
}

func TestProcsDecode(t *testing.T) {
	c, h := liveClient(t)
	res := async(func() (procsReply, error) { return c.Procs(context.Background()) })
	r := nextReq(t, h)
	if r.Kind != "procs" || r.ID == 0 {
		t.Fatalf("request %+v", r)
	}
	replyTo(h, r.ID, `,"op":"procs","t":1700000000,"truncated":true,"detailsPartial":true,"connsErr":"table",`+
		`"procs":[{"pid":7,"start":133000000000000123,"comm":"a.exe","user":"u","group":"g","cpu":1.5,"rss":2,"io":3,"ioWrite":4,"gpu":5,`+
		`"exe":"C:\\a.exe","desc":"A","company":"C","services":["s1"],"conns":6},{"pid":8}]`)
	p := got(t, res, time.Second)
	if p.err != nil {
		t.Fatal(p.err)
	}
	v := p.v
	if v.T != 1700000000 || !v.Truncated || !v.DetailsPartial || v.ConnsErr != "table" || len(v.Rows) != 2 {
		t.Fatalf("%+v", v)
	}
	if a := v.Rows[0]; a.Start != 133000000000000123 || a.PID != 7 || a.Comm != "a.exe" || a.User != "u" || a.Group != "g" || a.CPU != 1.5 || a.RSS != 2 ||
		a.IO != 3 || a.IOWrite != 4 || a.GPU != 5 || a.Exe != `C:\a.exe` || a.Desc != "A" || a.Company != "C" || a.Services[0] != "s1" || a.Conns != 6 {
		t.Fatalf("%+v", a)
	}
}

// TestRequestsCmdlineWire: the line the collector's strict parser reads, and the reply back.
func TestRequestsCmdlineWire(t *testing.T) {
	c, h := liveClient(t)
	type cl struct {
		line   string
		masked bool
	}
	res := async(func() (cl, error) {
		l, m, err := c.Cmdline(context.Background(), 7, 133000000000000123, true)
		return cl{l, m}, err
	})
	l := nextRaw(t, h)
	var r reqLine
	json.Unmarshal([]byte(l), &r)
	if want := fmt.Sprintf(`{"kind":"cmdline","id":%d,"pid":7,"start":133000000000000123,"reveal":true}`, r.ID); r.ID == 0 || l != want {
		t.Fatalf("line %q, want %q", l, want)
	}
	replyTo(h, r.ID, `,"op":"cmdline","cmdline":"a.exe --flag","masked":true`)
	if x := got(t, res, time.Second); x.err != nil || x.v != (cl{"a.exe --flag", true}) {
		t.Fatalf("%+v", x)
	}
}

func TestRangeFramesSkipTheRing(t *testing.T) {
	c, h := liveClient(t)
	io.WriteString(h.Out, frameLine(5, 2000))
	before := waitFor(t, c, "a live frame", func(v ServerView) bool { return len(v.Frames) == 1 })
	var seen []int64
	res := async(func() (int, error) {
		return c.Range(context.Background(), 1000, 1060, func(f *serverFrame) { seen = append(seen, f.T) })
	})
	r := nextReq(t, h)
	if r.Kind != "range" || r.From != 1000 || r.To != 1060 {
		t.Fatalf("request %+v", r)
	}
	for i := range 3 {
		io.WriteString(h.Out, rframeLine(r.ID, uint64(90-i), 1000+int64(i)))
	}
	replyTo(h, r.ID, `,"op":"range","n":3`)
	n := got(t, res, time.Second)
	if n.err != nil || n.v != 3 || len(seen) != 3 || seen[0] != 1000 || seen[2] != 1002 {
		t.Fatalf("n %d err %v seen %v", n.v, n.err, seen)
	}
	if v := c.Snapshot(); len(v.Frames) != 1 || v.LastSeq != before.LastSeq || v.FrameCount != before.FrameCount {
		t.Fatalf("frames %d seq %d count %d", len(v.Frames), v.LastSeq, v.FrameCount)
	}
}

func TestRangeSlimResolved(t *testing.T) {
	c, h := liveClient(t)
	var seen *serverFrame
	res := async(func() (int, error) {
		return c.Range(context.Background(), 1, 2, func(f *serverFrame) { seen = f })
	})
	r := nextReq(t, h)
	fmt.Fprintf(h.Out, `{"kind":"rframe","id":%d,"frame":{"seq":1,"t":1,"users":["svc"],"procs":[{"pid":1,"ui":1}],"win":{"onAC":true}}}`+"\n", r.ID)
	replyTo(h, r.ID, `,"op":"range","n":1`)
	if got(t, res, time.Second).err != nil || seen == nil || seen.Procs[0].User != "svc" {
		t.Fatalf("seen %+v", seen)
	}
	if seen.Win == nil || seen.Win.Adapters != nil {
		t.Fatalf("heldWin belongs to the sink: win %+v", seen.Win)
	}
}

// TestRangeSilenceResets: Range's timeout is silence, so frames extend it, and silence after them ends it.
func TestRangeSilenceResets(t *testing.T) {
	c, h := liveClient(t)
	c.rangeWait = time.Second
	res := async(func() (int, error) { return c.Range(context.Background(), 1, 2, func(*serverFrame) {}) })
	r := nextReq(t, h)
	for i := range 5 {
		io.WriteString(h.Out, rframeLine(r.ID, 1, int64(i)))
		time.Sleep(300 * time.Millisecond)
	}
	select { // 1.5 s in: only the resets keep it alive
	case x := <-res:
		t.Fatalf("gave up early: rframes did not reset the timeout: %v", x.err)
	default:
	}
	if x := got(t, res, 3*time.Second); !errors.Is(x.err, errNoReply) {
		t.Fatalf("err %v", x.err)
	}
}

func TestRetryBusyAndRate(t *testing.T) {
	c, h := liveClient(t)
	res := async(func() (procsReply, error) { return c.Procs(context.Background()) })
	r := nextReq(t, h)
	replyTo(h, r.ID, `,"op":"procs","err":"busy: one request at a time"`)
	r2 := nextReq(t, h)
	start := time.Now() // before the reply: a clock read after it can start late and shorten the measured wait
	replyTo(h, r2.ID, `,"op":"procs","err":"rate limited: retry in 1 s"`)
	r3 := nextReq(t, h)
	if d := time.Since(start); d < 900*time.Millisecond {
		t.Fatalf("retried after %v", d)
	}
	if r2.ID <= r.ID || r3.ID <= r2.ID {
		t.Fatalf("ids %d %d %d", r.ID, r2.ID, r3.ID)
	}
	replyTo(h, r3.ID, `,"op":"procs","t":9`)
	if x := got(t, res, time.Second); x.err != nil || x.v.T != 9 {
		t.Fatalf("%+v", x)
	}
}

func TestRetryGivesUpAfterFive(t *testing.T) {
	c, h := liveClient(t)
	res := async(func() (procsReply, error) { return c.Procs(context.Background()) })
	for range 6 {
		replyTo(h, nextReq(t, h).ID, `,"op":"procs","err":"busy: one request at a time"`)
	}
	if x := got(t, res, time.Second); !errors.Is(x.err, errBusy) {
		t.Fatalf("err %v", x.err)
	}
}

func TestRetryWaitHonoursCtx(t *testing.T) {
	c, h := liveClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	res := async(func() (procsReply, error) { return c.Procs(ctx) })
	replyTo(h, nextReq(t, h).ID, `,"op":"procs","err":"rate limited: retry in 9 s"`)
	time.Sleep(20 * time.Millisecond)
	cancel()
	if x := got(t, res, time.Second); !errors.Is(x.err, context.Canceled) {
		t.Fatalf("err %v", x.err)
	}
}

func TestOtherErrReturned(t *testing.T) {
	c, h := liveClient(t)
	const text = "range: outside the 7-day per-second history"
	res := async(func() (int, error) { return c.Range(context.Background(), 1, 2, func(*serverFrame) {}) })
	replyTo(h, nextReq(t, h).ID, `,"op":"range","err":"`+text+`"`)
	if x := got(t, res, time.Second); x.err == nil || x.err.Error() != text {
		t.Fatalf("err %v", x.err)
	}
	select {
	case l := <-h.Lines:
		t.Fatalf("retried: %q", l)
	case <-time.After(700 * time.Millisecond):
	}
}

func TestPendingFailOnSessionEnd(t *testing.T) {
	c, h := liveClient(t)
	res := async(func() (int, error) { return c.Range(context.Background(), 1, 2, func(*serverFrame) {}) })
	nextReq(t, h)
	h.Out.Close()
	if x := got(t, res, time.Second); !errors.Is(x.err, errNoSession) {
		t.Fatalf("err %v", x.err)
	}
}

func TestNoSessionFailsFast(t *testing.T) {
	launch, _ := fakeLauncher(t, nil)
	c := testClient(t, launch)
	if x := got(t, async(func() (procsReply, error) { return c.Procs(context.Background()) }), 100*time.Millisecond); !errors.Is(x.err, errNoSession) {
		t.Fatalf("err %v", x.err)
	}
}

func TestLateReplyIgnored(t *testing.T) {
	c, h := liveClient(t)
	c.rangeWait = 30 * time.Millisecond
	late := async(func() (int, error) { return c.Range(context.Background(), 1, 2, func(*serverFrame) {}) })
	old := nextReq(t, h)
	if x := got(t, late, time.Second); !errors.Is(x.err, errNoReply) {
		t.Fatalf("err %v", x.err)
	}
	res := async(func() (procsReply, error) { return c.Procs(context.Background()) })
	r := nextReq(t, h)
	replyTo(h, old.ID, `,"op":"range","t":1`)
	replyTo(h, r.ID, `,"op":"procs","t":2`)
	if x := got(t, res, time.Second); x.err != nil || x.v.T != 2 {
		t.Fatalf("%+v", x)
	}
}

// TestLateRframeIgnored: an rframe for a finished request is dropped.
func TestLateRframeIgnored(t *testing.T) {
	c, h := liveClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	res := async(func() (int, error) { return c.Range(ctx, 1, 2, func(*serverFrame) { calls.Add(1) }) })
	r := nextReq(t, h)
	cancel()
	if x := got(t, res, time.Second); !errors.Is(x.err, context.Canceled) {
		t.Fatalf("err %v", x.err)
	}
	io.WriteString(h.Out, rframeLine(r.ID, 1, 1))
	io.WriteString(h.Out, frameLine(1, 1)) // the reader has passed the rframe once this lands
	waitFor(t, c, "the live frame", func(v ServerView) bool { return len(v.Frames) == 1 })
	if calls.Load() != 0 {
		t.Fatal("sink called after Range returned")
	}
}

// TestStartKeepsStreamOnNarrowerRange: and the kept stream stays on its widest range.
func TestStartKeepsStreamOnNarrowerRange(t *testing.T) {
	launch, ch := fakeLauncher(t, nil)
	c := testClient(t, launch)
	noLaunch := func() {
		t.Helper()
		select {
		case <-ch:
			t.Fatal("relaunched")
		case <-time.After(30 * time.Millisecond):
		}
	}
	c.Start(3600, 1)
	next(t, ch)
	c.Start(300, 1)
	c.Start(1800, 1)
	noLaunch()
	c.Start(300, 60)
	next(t, ch)
	c.Start(300, 60)
	noLaunch()
	c.Start(3600, 1)
	next(t, ch)
	c.Start(7200, 1)
	next(t, ch)
	c.Start(3600, 60)
	next(t, ch)
	c.Start(1800, 60) // only step 1 keeps a wider stream: a backfill's buckets are the range's
	next(t, ch)
}
