package stream

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"daybook/mask"
	"daybook/sample"
)

const (
	maxReqLine        = 1024            // a request line longer than this is refused unread
	maxRulesReply     = 64 << 10        // extra rules bound their count, not their descriptions
	rateEvery         = 2 * time.Second // range, procs, maskrules: from the previous one's end
	cmdlineMax        = 10              // cmdline requests per cmdlineWindow, rolling
	cmdlineWindow     = 10 * time.Second
	rangeMaxAge       = 7 * 86400 // seconds, tier 0's retention
	maxProcRows       = 3000
	maxProcReplyBytes = 2 << 20
)

// limits holds the server's rate limits, shared by every connection, so a reconnect loop cannot bypass them.
type limits struct {
	mu      sync.Mutex
	next    map[string]time.Time // kind: when it may run again
	cmdline []time.Time          // when the cmdline requests of the last cmdlineWindow started
}

// wait says how long kind must still wait, and 0 when it may run now. An admitted kind is reserved for rateEvery
// (another connection may ask meanwhile) until finish; an admitted cmdline counts from here.
func (l *limits) wait(kind string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if kind != "cmdline" {
		if w := l.next[kind].Sub(now); w > 0 {
			return w
		}
		l.next[kind] = now.Add(rateEvery)
		return 0
	}
	l.cmdline = slices.DeleteFunc(l.cmdline, func(t time.Time) bool { return now.Sub(t) >= cmdlineWindow })
	if len(l.cmdline) >= cmdlineMax {
		return l.cmdline[0].Add(cmdlineWindow).Sub(now)
	}
	l.cmdline = append(l.cmdline, now)
	return 0
}

// finish starts kind's interval.
func (l *limits) finish(kind string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next[kind] = now.Add(rateEvery)
}

// admit waits until kind may run; false when the client went away meanwhile.
func (l *limits) admit(kind string, done <-chan struct{}) bool {
	for {
		w := l.wait(kind, time.Now())
		if w <= 0 {
			return true
		}
		select {
		case <-done:
			return false
		case <-time.After(w):
		}
	}
}

// readLine reads one line; it is valid until the next read. A line over the reader's buffer is discarded through its
// newline and reported as tooLong. A last line without a newline still counts, as it did with bufio.Scanner.
func readLine(br *bufio.Reader) (line []byte, tooLong bool, err error) {
	line, err = br.ReadSlice('\n')
	for errors.Is(err, bufio.ErrBufferFull) {
		line, tooLong = nil, true
		_, err = br.ReadSlice('\n')
	}
	if err == io.EOF && len(line) > 0 {
		err = nil
	}
	return line, tooLong, err
}

// readClock answers clock lines itself and passes everything else to request, until the connection ends. Nothing
// here waits for a request to run, so pings go on during one. A line over maxLine is dropped: its id is gone with it.
func (s *Server) readClock(c *client, br *bufio.Reader, done <-chan struct{}) {
	for {
		line, tooLong, err := readLine(br)
		if err != nil {
			return
		}
		if tooLong {
			continue
		}
		var m struct {
			Kind string `json:"kind"`
			C    int64  `json:"c"`
			ID   uint32 `json:"id"` // best effort: an id that could be read gets told what was wrong with the line
		}
		if json.Unmarshal(line, &m) == nil && m.Kind == "clock" {
			err = c.send(Msg{Kind: "ping", T: time.Now().UnixMilli(), Rx: m.C})
		} else {
			err = s.request(c, line, m.ID, done)
		}
		if err != nil {
			return
		}
	}
}

// request validates one line and starts it, or refuses it at once; the error is a failed write. Refusals reply on the
// read goroutine; only a request that passes every check gets a goroutine, and a client has at most one.
func (s *Server) request(c *client, line []byte, id uint32, done <-chan struct{}) error {
	refuse := func(op, msg string) error {
		if id == 0 { // nothing to answer to; ids start at 1
			return nil
		}
		return c.send(Reply{Kind: "reply", ID: id, Op: op, Err: msg})
	}
	if len(bytes.TrimSpace(line)) > maxReqLine {
		return refuse("?", fmt.Sprintf("bad request: line over %d bytes", maxReqLine))
	}
	r, err := parseRequestLine(line)
	if err != nil {
		return refuse("?", "bad request: "+err.Error())
	}
	if r.ID == 0 {
		return nil
	}
	switch r.Kind {
	case "range":
		if msg := r.rangeErr(time.Now().Unix()); msg != "" {
			return refuse(r.Kind, msg)
		}
	case "procs", "cmdline", "maskrules":
	default:
		return refuse("?", fmt.Sprintf("unknown request kind %q", r.Kind))
	}
	if !c.busy.CompareAndSwap(false, true) {
		return refuse(r.Kind, "busy: one request at a time")
	}
	if w := s.limits.wait(r.Kind, time.Now()); w > 0 {
		c.busy.Store(false)
		return refuse(r.Kind, fmt.Sprintf("rate limited: retry in %d s", (w+time.Second-1)/time.Second))
	}
	s.wg.Add(1) // readClock is counted, so this cannot race Close's Wait
	go func() {
		defer s.wg.Done()
		rep, ok := s.run(c, r, done)
		s.limits.finish(r.Kind, time.Now())
		c.busy.Store(false) // before the reply: a client that answers it at once must not be told busy
		if ok {
			c.send(rep)
		}
	}()
	return nil
}

// rangeErr says what is wrong with a range request, or "".
func (r request) rangeErr(now int64) string {
	if d := r.To - r.From; d <= 0 || d > sinceMax { // an overflow wraps negative: the span of two int64 is below 2^64
		return fmt.Sprintf("range: to-from must be 1..%d s", sinceMax)
	}
	if r.From < now-rangeMaxAge {
		return "range: outside the 7-day per-second history"
	}
	return ""
}

// run does the request's work; false when the client went away and no reply is due.
func (s *Server) run(c *client, r request, done <-chan struct{}) (Reply, bool) {
	rep := Reply{Kind: "reply", ID: r.ID, Op: r.Kind}
	switch r.Kind {
	case "range":
		return rep, s.rangeOp(c, r, &rep, done)
	case "maskrules":
		rep.Rules = mask.Rules()
		if b, _ := json.Marshal(rep.Rules); len(b) > maxRulesReply {
			rep.Rules, rep.Err = nil, fmt.Sprintf("maskrules: %d bytes of rules, the reply limit is %d", len(b), maxRulesReply)
		}
	case "procs":
		return rep, s.procsOp(&rep, done)
	case "cmdline":
		s.cmdlineOp(r, &rep)
	}
	return rep, true
}

// rangeOp sends the frames with T in [r.From, r.To] as rframes: the store's, sinceBatch at a time, then the ring's newer
// than the last of those (the store is seconds behind, and its queue can drop). It runs beside the live writer: both go
// through c.write line by line, and it never touches the live writer's last seq.
//
// It holds the history slot only one batch at a time. A range is written at the client's pace and serve's catch-up
// sends nothing, live frames included, until it has the slot, so a slow range must not make a reconnecting client wait
// for all of it. A blocked channel sender gets the slot on release, in order, so a waiter waits one batch at most. It
// stays one FramesEach call: that is one view of the store, where chunks read separately could lose a frame still in
// the queue at a boundary. fn gives the slot up and returns with it held, or false with it gone.
func (s *Server) rangeOp(c *client, r request, rep *Reply, done <-chan struct{}) bool {
	gone := false
	var last uint64
	send := func(f *sample.Frame) bool {
		select {
		case <-done:
			gone = true
			return false
		default:
		}
		if c.send(frameMsg{Kind: "rframe", ID: r.ID, Frame: c.frameLine(f)}) != nil {
			gone = true
			return false
		}
		last = f.Seq
		rep.N++
		return true
	}
	if !s.takeHistory(done) {
		return false
	}
	defer s.readMeter(c, "range")("frames", &rep.N) // frames sent, the ring's included; wall includes slot waits between batches
	held := true
	defer func() {
		if held {
			<-s.hist
		}
	}()
	err := s.src.FramesEach(r.From, r.To, sinceBatch, s.paceHook(done, &gone), func(fs []sample.Frame) bool {
		for i := range fs {
			if !send(&fs[i]) {
				return false
			}
		}
		clear(fs) // this batch must not sit in memory beside the next client's
		held = s.yieldHistory(done)
		gone = !held
		return held
	})
	if gone {
		return false
	}
	if err != nil {
		rep.Err = "range: " + err.Error()
		return true
	}
	s.mu.Lock()
	ring := s.snapshot()
	s.mu.Unlock()
	for i := range ring {
		if f := &ring[i]; f.T >= r.From && f.T <= r.To && f.Seq > last && !send(f) {
			return false
		}
	}
	return true
}

// cmdlineOp answers one cmdline request. The text goes into rep and nowhere else: no log, no cache, and the hook's
// error is the only other text, which carries no line.
func (s *Server) cmdlineOp(r request, rep *Reply) {
	s.mu.Lock()
	cmdline := s.hooks.Cmdline
	s.mu.Unlock()
	if cmdline == nil {
		rep.Err = "command lines are not served by this collector (only the Windows collector serves them)"
		return
	}
	line, masked, err := cmdline(r.PID, r.Start, r.Reveal)
	if err != nil {
		rep.Err = "cmdline: " + err.Error()
		return
	}
	rep.Cmdline, rep.Masked = line, masked
}

// procsOp fills rep with the latest full list, CPU descending. The rows past maxProcRows, or past the byte cap, are the
// lowest-CPU ones and are dropped with Truncated set. Details runs once per kept row until maxProcDetails has passed;
// the rest go out bare with DetailsPartial set. shortcut: a Details call already blocked in a syscall (a network or locked
// path) cannot be interrupted, so shutdown can still wait for it; upgrade by moving lookups to a worker with a timeout.
// It returns false when the client went away: no reply is due, as with rangeOp.
func (s *Server) procsOp(rep *Reply, done <-chan struct{}) bool {
	s.mu.Lock()
	full, t, details, connsOf := s.full, s.fullT, s.hooks.Details, s.hooks.Conns
	s.mu.Unlock()
	if full == nil {
		rep.Err = "no process scan yet"
		return true
	}
	order := make([]int, len(full)) // full is shared and read-only: sort indexes
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(full[b].CPU, full[a].CPU) })
	if len(order) > maxProcRows {
		order, rep.Truncated = order[:maxProcRows], true
	}
	var conns map[int]int
	if connsOf != nil {
		var err error
		if conns, err = connsOf(); err != nil { // never fails the reply: the rows go out without Conns
			rep.ConnsErr = err.Error()
		}
	}
	rows := make([]ProcRow, 0, len(order))
	size := 512 // the reply's other fields
	stop := time.Now().Add(maxProcDetails)
	for _, i := range order {
		p := &full[i]
		row := ProcRow{PID: p.PID, Start: p.Start, Comm: p.Comm, User: p.User, Group: p.Group, CPU: p.CPU, RSS: p.RSS,
			IO: p.IO, IOWrite: p.IOWrite, GPU: p.GPU, Conns: conns[p.PID]}
		select {
		case <-done: // the client is gone: no reply is due
			return false
		default:
		}
		if details != nil && time.Now().After(stop) {
			rep.DetailsPartial = true
		} else if details != nil {
			d := details(p.PID, p.Start)
			row.Exe, row.Desc, row.Company, row.Services = d.Exe, d.Desc, d.Company, d.Services
		}
		b, _ := json.Marshal(row)
		if size += len(b) + 1; size > maxProcReplyBytes {
			rep.Truncated = true
			break
		}
		rows = append(rows, row)
	}
	rep.T, rep.Procs = t, rows
	return true
}

// maxProcDetails is the wall-clock budget for Details lookups in one procs reply (a var so tests can shorten it).
var maxProcDetails = 2 * time.Second
