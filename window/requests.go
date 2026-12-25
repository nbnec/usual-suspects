// Mid-stream requests on the live session (daybook\stream\protocol.go): one line out on the session's stdin, one reply
// back on its stdout. All three calls block, so they run off the UI goroutine.
//
// wmu is held alone; a sink runs under no lock of ours.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	errNoSession = errors.New("no live connection to the collector")
	errNoReply   = errors.New("no reply from the collector (overloaded, or an older build)")
	errBusy      = errors.New("collector busy")
)

const (
	maxRetries  = 5
	procsWait   = 10 * time.Second
	cmdlineWait = 5 * time.Second
)

// procRow mirrors daybook's stream.ProcRow.
type procRow struct {
	PID      int      `json:"pid"`
	Start    uint64   `json:"start"`
	Comm     string   `json:"comm"`
	User     string   `json:"user"`
	Group    string   `json:"group"`
	CPU      float64  `json:"cpu"`
	RSS      uint64   `json:"rss"`
	IO       float64  `json:"io"`
	IOWrite  float64  `json:"ioWrite"`
	GPU      float64  `json:"gpu"`
	Exe      string   `json:"exe"`
	Desc     string   `json:"desc"`
	Company  string   `json:"company"`
	Services []string `json:"services"`
	Conns    int      `json:"conns"`
}

type procsReply struct {
	T              int64     `json:"t"`
	Rows           []procRow `json:"procs"`
	Truncated      bool      `json:"truncated"`
	DetailsPartial bool      `json:"detailsPartial"`
	ConnsErr       string    `json:"connsErr"`
}

// reqLine is a request line; daybook's parser refuses any other key.
type reqLine struct {
	Kind   string `json:"kind"`
	ID     uint32 `json:"id"`
	From   int64  `json:"from,omitzero"`
	To     int64  `json:"to,omitzero"`
	PID    int    `json:"pid,omitzero"`
	Start  uint64 `json:"start,omitzero"`
	Reveal bool   `json:"reveal,omitzero"`
}

// replyLine is a "reply" line, every op's fields together.
type replyLine struct {
	procsReply
	Err     string     `json:"err"`
	N       int        `json:"n"`
	Cmdline string     `json:"cmdline"` // leaves here only through Cmdline's result
	Masked  bool       `json:"masked"`
	Rules   []maskRule `json:"rules"`
}

// maskRule is a masking rule as the window keeps it: daybook's mask.Rule without its Pattern, which this type drops at
// decode, so a built-in rule's pattern never reaches the window's state, a label or a log line.
type maskRule struct {
	Name, Desc string
	Builtin    bool
}

// maskRead is one maskrules answer and when it came.
type maskRead struct {
	rules []maskRule
	err   string
	at    time.Time
}

// reqDone ends a pending request: the reply's raw line, or err.
type reqDone struct {
	line []byte
	err  error
}

// pendingReq is one line in flight. silence is its timeout; each rframe resets it to wait.
type pendingReq struct {
	done    chan reqDone // buffered: finish delivers once and never blocks
	sink    func(*serverFrame)
	silence *time.Timer
	wait    time.Duration
}

// Procs asks for the latest full process list. An errNoSession straight after Start is retryable: the session takes
// requests only once its first line is out.
func (c *ServerClient) Procs(ctx context.Context) (procsReply, error) {
	r, err := c.call(ctx, reqLine{Kind: "procs"}, procsWait, nil)
	return r.procsReply, err
}

// Cmdline asks for one process's command line; the text goes to the caller and nowhere else.
func (c *ServerClient) Cmdline(ctx context.Context, pid int, start uint64, reveal bool) (line string, masked bool, err error) {
	r, err := c.call(ctx, reqLine{Kind: "cmdline", PID: pid, Start: start, Reveal: reveal}, cmdlineWait, nil)
	return r.Cmdline, r.Masked, err
}

// MaskRules asks for the collector's masking rules: name and description, never a pattern (maskRule drops it).
func (c *ServerClient) MaskRules(ctx context.Context) ([]maskRule, error) {
	r, err := c.call(ctx, reqLine{Kind: "maskrules"}, procsWait, nil)
	return r.Rules, err
}

// Range calls sink on the reader goroutine for each rframe, oldest first; n is the reply's count. The frame is sink's. Sink
// must not block: it holds up the live stream. A sink can still be finishing as a cancelled Range returns: guard your own state.
func (c *ServerClient) Range(ctx context.Context, from, to int64, sink func(*serverFrame)) (n int, err error) {
	r, err := c.call(ctx, reqLine{Kind: "range", From: from, To: to}, c.rangeWait, sink)
	return r.N, err
}

// call runs one request to its end: one call at a time per client, and a refusal that names a wait is retried.
func (c *ServerClient) call(ctx context.Context, r reqLine, wait time.Duration, sink func(*serverFrame)) (replyLine, error) {
	select {
	case c.reqSem <- struct{}{}:
		defer func() { <-c.reqSem }()
	case <-ctx.Done():
		return replyLine{}, ctx.Err()
	}
	for retry := 0; ; retry++ {
		if err := ctx.Err(); err != nil { // a call already cancelled does not start
			return replyLine{}, err
		}
		rep, err := c.send(ctx, r, wait, sink)
		if err != nil {
			return replyLine{}, err
		}
		d, again := retryAfter(rep.Err)
		switch {
		case !again && rep.Err != "":
			return rep, errors.New(rep.Err)
		case !again:
			return rep, nil
		case retry == maxRetries:
			return replyLine{}, errBusy
		}
		sleepCtx(ctx, d)
	}
}

// retryAfter says how long to wait before retrying a refusal, false when it is not one to retry.
func retryAfter(err string) (time.Duration, bool) {
	if strings.HasPrefix(err, "busy") {
		return 500 * time.Millisecond, true
	}
	var n int
	if _, e := fmt.Sscanf(err, "rate limited: retry in %d s", &n); e == nil {
		return time.Duration(n) * time.Second, true
	}
	return 0, false
}

// send is one attempt, with an id of its own, so a reply to an abandoned attempt finds no entry. The id is in the table
// before the write, or a fast reply is lost. The write has its own goroutine: a stalled pipe holds it, not the caller.
func (c *ServerClient) send(ctx context.Context, r reqLine, wait time.Duration, sink func(*serverFrame)) (replyLine, error) {
	p := &pendingReq{done: make(chan reqDone, 1), sink: sink, silence: time.NewTimer(wait), wait: wait}
	defer p.silence.Stop()
	c.mu.Lock()
	in := c.stdin
	if in == nil {
		c.mu.Unlock()
		return replyLine{}, errNoSession
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = p
	c.mu.Unlock()
	defer c.forget(id)
	r.ID = id
	line, _ := json.Marshal(r)
	go func() {
		c.wmu.Lock()
		_, err := in.Write(append(line, '\n'))
		c.wmu.Unlock()
		if err != nil {
			c.finish(id, reqDone{err: errNoSession})
		}
	}()
	select {
	case d := <-p.done:
		if d.err != nil {
			return replyLine{}, d.err
		}
		var rep replyLine
		err := json.Unmarshal(d.line, &rep) // decoded twice: this keeps the command line out of serverMsg and a 2 MiB procs reply off the reader
		return rep, err
	case <-p.silence.C:
		return replyLine{}, errNoReply
	case <-ctx.Done():
		return replyLine{}, ctx.Err()
	}
}

// forget drops an attempt's entry.
func (c *ServerClient) forget(id uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pending, id)
}

// finish ends the attempt id, if it is still waiting. An unknown id is a late reply: ignored.
func (c *ServerClient) finish(id uint32, d reqDone) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.pending[id]; p != nil {
		p.done <- d
		delete(c.pending, id)
	}
}

// rframe hands one range frame to its request's sink, on the reader goroutine. It never touches the ring or lastSeq.
// Held values stay with the sink: only it knows the order of the frames it keeps.
func (c *ServerClient) rframe(id uint32, f *serverFrame) {
	c.mu.Lock()
	p := c.pending[id]
	c.mu.Unlock()
	if p == nil || p.sink == nil {
		return
	}
	resolveUsers(f)
	p.sink(f)
	p.silence.Reset(p.wait)
}

// endRequests closes the session to requests and fails what is in flight. Under mu, so an attempt either registered
// first and is failed here, or finds stdin nil.
func (c *ServerClient) endRequests() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stdin = nil
	for id, p := range c.pending {
		p.done <- reqDone{err: errNoSession}
		delete(c.pending, id)
	}
}
