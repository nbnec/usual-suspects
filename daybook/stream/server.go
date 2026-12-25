package stream

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"daybook/sample"
	"daybook/store"
)

const (
	chanLen      = 120 // frames buffered per client before it is lagged
	ringLen      = 300 // recent frames kept so a frame not yet in the store is never missed (store queue is 300)
	sinceMax     = 3600
	sinceBatch   = 300 // frames decoded at a time: a Windows hour at once took the collector past its 200 MiB commit cap
	maxClients   = 4
	writeTimeout = 30 * time.Second // a client that reads nothing this long is dropped
	maxLine      = 64 << 10
)

var requestTimeout = 10 * time.Second // a var so tests can shorten it

// Source is the history the server reads; *store.Store implements it. pause runs once per decoded record (nil: none).
type Source interface {
	SinceEach(seq uint64, limit, batch int, pause func(int) bool, fn func([]sample.Frame) bool) error
	FramesEach(from, to int64, batch int, pause func(int) bool, fn func([]sample.Frame) bool) error
	QueryEachRaw(from, to, step int64, fn func(json.RawMessage) bool) error
	LastSeq() uint64
}

type Server struct {
	src     Source
	ln      net.Listener
	hist    chan struct{} // one catch-up, backfill or range batch at a time, so concurrent reads never stack up in memory
	mu      sync.Mutex    // guards clients, ring, head, n, closed and every client's lagged
	clients map[*client]bool
	ring    [ringLen]sample.Frame // circular: n frames from head, oldest first
	head, n int
	closed  bool
	full    []sample.Proc // the latest full process list; published whole, never mutated (guarded by mu)
	fullT   int64
	hooks   Hooks                // guarded by mu
	note    func(text string)    // history-read notes (SetReadNote); guarded by mu
	cpu     func() time.Duration // process CPU for those notes (SetCPU); guarded by mu
	pacer   *Pacer               // paces history reads (SetPacer; nil: unpaced); guarded by mu
	limits  limits
	wg      sync.WaitGroup
}

type client struct {
	conn   net.Conn
	ch     chan sample.Frame
	lagged bool
	slim   bool        // Request.Slim
	first  uint64      // the first line's FromSeq, which names the client in history-read notes
	wmu    sync.Mutex  // the frame writer, the ping replier and the request goroutine share conn
	busy   atomic.Bool // a mid-stream request is running (requests.go)
}

// Listen replaces a stale socket at path (never a non-socket file) and listens with mode 0600.
func Listen(path string, src Source) (*Server, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&fs.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// Windows has no unix permission bits; the tests run there.
	if err := os.Chmod(path, 0o600); err != nil && runtime.GOOS != "windows" {
		ln.Close()
		return nil, err
	}
	return &Server{src: src, ln: ln, hist: make(chan struct{}, 1), clients: map[*client]bool{}, limits: limits{next: map[string]time.Time{}}}, nil
}

// Serve accepts clients until Close.
func (s *Server) Serve() error {
	for {
		conn, err := s.ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil { // e.g. out of file descriptors: back off, keep serving
			fmt.Fprintln(os.Stderr, "stream: accept:", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		c := &client{conn: conn, ch: make(chan sample.Frame, chanLen)}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			conn.Close()
			return nil
		}
		full := len(s.clients) >= maxClients
		var ring []sample.Frame
		if !full { // subscribe before anything is read from the store, so no frame falls between
			s.clients[c] = true
			ring = s.snapshot()
		}
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			if full {
				c.send(Msg{Kind: "error", Msg: "too many clients"})
				// Windows resets a socket closed with bytes unread, and the message is lost: read what the client sent until it
				// closes, for a second at most.
				conn.SetReadDeadline(time.Now().Add(time.Second))
				io.Copy(io.Discard, conn)
				conn.Close()
				return
			}
			s.serve(c, ring)
		}()
	}
}

// Publish hands f to every client without blocking; a client whose buffer is full is lagged.
func (s *Server) Publish(f sample.Frame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ring[(s.head+s.n)%ringLen] = f
	if s.n < ringLen {
		s.n++
	} else {
		s.head = (s.head + 1) % ringLen
	}
	for c := range s.clients {
		select {
		case c.ch <- f:
		default:
			c.lagged = true
		}
	}
}

// snapshot copies the ring, oldest first. Caller holds mu.
func (s *Server) snapshot() []sample.Frame {
	out := make([]sample.Frame, s.n)
	for i := range out {
		out[i] = s.ring[(s.head+i)%ringLen]
	}
	return out
}

// takeHistory waits for the server-wide history slot; false when the client went away meanwhile.
func (s *Server) takeHistory(done <-chan struct{}) bool {
	select {
	case s.hist <- struct{}{}:
		return true
	case <-done:
		return false
	}
}

// yieldHistory gives the history slot up between batches, so a read queued behind this one waits one batch at most,
// and takes it back; false (slot gone) when the client went away meanwhile.
func (s *Server) yieldHistory(done <-chan struct{}) bool {
	<-s.hist
	return s.takeHistory(done)
}

// paceHook is the store's per-record pause for one read (nil when unpaced); a pause that ends because the client went
// away sets *gone, so the read stops there and sends nothing more.
func (s *Server) paceHook(done <-chan struct{}, gone *bool) func(int) bool {
	s.mu.Lock()
	p := s.pacer
	s.mu.Unlock()
	if p == nil {
		return nil
	}
	return func(n int) bool {
		if !p.PauseFrames(n, done) {
			*gone = true
		}
		return !*gone
	}
}

// Close stops accepting, closes every client and waits for their goroutines.
func (s *Server) Close() error {
	s.mu.Lock()
	s.closed = true
	for c := range s.clients {
		c.conn.Close()
	}
	s.mu.Unlock()
	err := s.ln.Close()
	s.wg.Wait()
	return err
}

func (s *Server) serve(c *client, ring []sample.Frame) {
	defer func() {
		s.mu.Lock()
		delete(s.clients, c)
		s.mu.Unlock()
		c.conn.Close()
	}()
	br := bufio.NewReaderSize(c.conn, maxLine)
	c.conn.SetReadDeadline(time.Now().Add(requestTimeout))
	line, tooLong, err := readLine(br)
	if err != nil || tooLong {
		c.send(Msg{Kind: "error", Msg: "no request"})
		return
	}
	req, err := ParseRequest(line)
	if err != nil {
		c.send(Msg{Kind: "error", Msg: err.Error()})
		return
	}
	c.conn.SetReadDeadline(time.Time{})
	c.slim, c.first = req.Slim, req.FromSeq
	done := make(chan struct{})
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(done)
		s.readClock(c, br, done)
	}()

	last := req.FromSeq
	newest := s.src.LastSeq()
	if n := len(ring); n > 0 {
		newest = max(newest, ring[n-1].Seq)
	}
	if last > newest { // The server restarted and reuses seqs: the client must forget its own
		if c.send(Msg{Kind: "reset", Msg: "fromSeq ahead of server (restart?)"}) != nil {
			return
		}
		last = 0
	}
	if req.Range > 0 && req.Step >= 60 && !s.backfill(c, done, req) {
		return
	}
	// A first line's frames (up to sinceMax) are charged as a range: it waits for the range limit instead of failing.
	hist := last > 0 || req.Range > 0 && req.Step < 60
	if hist && !s.limits.admit("range", done) {
		return
	}
	switch {
	case last > 0:
		if !s.catchUp(c, done, &last, ring, last, 0) {
			return
		}
	case req.Range > 0 && req.Step < 60: // the history is frames (sinceMax at most), not one bucket per second
		if !s.catchUp(c, done, &last, ring, 0, time.Now().Unix()-min(req.Range, sinceMax)) {
			return
		}
	}
	if hist {
		s.limits.finish("range", time.Now())
	}
	for {
		select {
		case <-done:
			return
		case f := <-c.ch:
			s.mu.Lock()
			lag := c.lagged
			if lag { // everything still buffered is in the ring snapshot
				c.lagged = false
				for len(c.ch) > 0 {
					<-c.ch
				}
				ring = s.snapshot()
			}
			s.mu.Unlock()
			if !lag {
				if c.sendFrame(f, &last) != nil {
					return
				}
				continue
			}
			if c.send(Msg{Kind: "lag"}) != nil {
				return
			}
			if !s.catchUp(c, done, &last, ring, last, 0) {
				return
			}
		}
	}
}

// catchUp sends the store's frames after seq (SinceEach), or with minT set those with T >= minT (FramesEach: by T, so a
// Seq gap such as a restart's skip costs a first-line history no frames), merged with the recent ring. With seq and minT
// both 0 (nothing sent yet, no history asked) there is no start point in the store, so only the ring is replayed.
// The store is read sinceBatch frames at a time, paced per record (SetPacer), and the history slot is held one batch at
// a time as rangeOp does, so at most one batch of one client's history is in memory and a paced catch-up never keeps a
// range or another catch-up waiting for all of it. The order is a stable sort of store frames then ring by Seq.
func (s *Server) catchUp(c *client, done <-chan struct{}, last *uint64, ring []sample.Frame, seq uint64, minT int64) bool {
	ring = slices.Clone(ring)
	slices.SortStableFunc(ring, func(a, b sample.Frame) int { return cmp.Compare(a.Seq, b.Seq) })
	send := func(f sample.Frame) bool { return f.T < minT || c.sendFrame(f, last) == nil }
	merge := func(hist []sample.Frame) bool {
		for _, f := range hist {
			for ; len(ring) > 0 && ring[0].Seq < f.Seq; ring = ring[1:] {
				if !send(ring[0]) {
					return false
				}
			}
			if !send(f) {
				return false
			}
		}
		return true
	}
	ok := true
	if seq != 0 || minT != 0 {
		if !s.takeHistory(done) {
			return false
		}
		held := true
		n := 0 // store frames read, sent or not
		meter := s.readMeter(c, "catch-up")
		fn := func(hist []sample.Frame) bool {
			n += len(hist)
			if ok = merge(hist); !ok {
				return false
			}
			clear(hist) // this batch must not sit in memory beside the next client's
			held = s.yieldHistory(done)
			ok = held
			return ok
		}
		var err error
		gone := false
		if pause := s.paceHook(done, &gone); minT != 0 {
			err = s.src.FramesEach(minT, math.MaxInt64, sinceBatch, pause, fn)
		} else {
			err = s.src.SinceEach(seq, sinceMax, sinceBatch, pause, fn)
		}
		ok = ok && !gone // the client went away mid-pause: no error line, no ring
		if ok && err != nil && c.send(Msg{Kind: "error", Msg: "history: " + err.Error()}) != nil {
			ok = false
		}
		meter("frames", &n)
		if held {
			<-s.hist
		}
	}
	for _, f := range ring {
		if !ok || !send(f) {
			return false
		}
	}
	return ok
}

// backfill streams the buckets of the last req.Range seconds as chunks of chunkLen (fewer when a line would pass
// chunkBytes), one line at a time; false when the client is gone. Between chunks it gives the history slot up, paces
// (SetPacer) and takes the slot back. The buckets are the store's JSON passed through, so a line is byte for byte
// json.Marshal of {kind, buckets, more} without decoding the history.
func (s *Server) backfill(c *client, done <-chan struct{}, req Request) bool {
	if !s.takeHistory(done) {
		return false
	}
	held := true
	defer func() {
		if held {
			<-s.hist
		}
	}()
	s.mu.Lock()
	pacer := s.pacer
	s.mu.Unlock()
	var werr error
	total := 0 // buckets sent
	defer s.readMeter(c, "backfill")("buckets", &total)
	now := time.Now().Unix()
	const head, tail = `{"kind":"backfill","buckets":[`, `],"more":false}` + "\n"
	line, n := []byte(head), 0
	send := func(more bool) {
		line = append(append(line, `],"more":`...), strconv.AppendBool(nil, more)...)
		werr = c.write(append(line, "}\n"...))
		line, n = append(line[:0], head...), 0
	}
	chunk := func() bool { // a full chunk: send it, then let others read while this one paces
		if send(true); werr != nil {
			return false
		}
		<-s.hist
		held = pacer.Pause(done) && s.takeHistory(done)
		return held
	}
	err := s.src.QueryEachRaw(now-req.Range, now, req.Step, func(b json.RawMessage) bool {
		if len(req.Series) > 0 {
			f, err := filterRaw(b, req.Series) // checks what it reads, so no json.Valid over the whole record
			if err != nil {
				return true // a corrupt record loses only itself
			}
			b, _ = json.Marshal(f)
		} else if !json.Valid(b) {
			return true
		}
		if n > 0 && len(line)+1+len(b)+len(tail) > chunkBytes && !chunk() {
			return false
		}
		if n > 0 {
			line = append(line, ',')
		}
		total++
		if line, n = append(line, b...), n+1; n == chunkLen {
			return chunk()
		}
		return true
	})
	switch {
	case werr != nil || !held:
		return false
	case err != nil:
		werr = c.send(Msg{Kind: "error", Msg: err.Error()})
	default:
		send(false)
	}
	return werr == nil
}

// filterRaw is filterSeries on a bucket's JSON. scanSeries reads only its head and series; any shape it does not
// expect falls back to a full decode.
func filterRaw(raw []byte, prefixes []string) (store.Bucket, error) {
	if b, ok := scanSeries(raw, prefixes); ok {
		return b, nil
	}
	var b store.Bucket
	if err := json.Unmarshal(raw, &b); err != nil {
		return store.Bucket{}, err
	}
	return filterSeries(b, prefixes), nil
}

// scanSeries parses `{"t":N,"step":N,"series":{...}` as json.Marshal writes a store.Bucket and decodes only the
// series whose names match. A value is skipped to its first '}': an Agg holds only numbers. The rest (top, sessions,
// events) is never read, which is what makes a 30-day band fetch cheap.
func scanSeries(raw []byte, prefixes []string) (store.Bucket, bool) {
	num := func(key string) (int64, bool) {
		rest, ok := bytes.CutPrefix(raw, []byte(key))
		i := bytes.IndexByte(rest, ',')
		if !ok || i < 0 {
			return 0, false
		}
		v, err := strconv.ParseInt(string(rest[:i]), 10, 64)
		raw = rest[i:]
		return v, err == nil
	}
	t, ok1 := num(`{"t":`)
	step, ok2 := num(`,"step":`)
	rest, ok3 := bytes.CutPrefix(raw, []byte(`,"series":{`))
	if !ok1 || !ok2 || !ok3 {
		return store.Bucket{}, false
	}
	out := store.Bucket{T: t, Step: step, Series: map[string]store.Agg{}}
	for len(rest) > 0 && rest[0] != '}' {
		rest = bytes.TrimPrefix(rest, []byte(","))
		if len(rest) == 0 || rest[0] != '"' {
			return store.Bucket{}, false
		}
		end := 1 // the closing quote: escapes are a backslash and one byte (\uXXXX's hex digits hold no quote)
		for end < len(rest) && rest[end] != '"' {
			if rest[end] == '\\' {
				end++
			}
			end++
		}
		if end+1 >= len(rest) || rest[end+1] != ':' {
			return store.Bucket{}, false
		}
		key := rest[:end+1]
		rest = rest[end+2:]
		v := bytes.IndexByte(rest, '}')
		if v < 0 {
			return store.Bucket{}, false
		}
		val := rest[:v+1]
		rest = rest[v+1:]
		name := string(key[1 : len(key)-1])
		if bytes.IndexByte(key, '\\') >= 0 && json.Unmarshal(key, &name) != nil {
			return store.Bucket{}, false
		}
		if slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(name, p) }) {
			var a store.Agg
			if json.Unmarshal(val, &a) != nil {
				return store.Bucket{}, false
			}
			out.Series[name] = a
		}
	}
	return out, len(rest) > 0
}

// filterSeries keeps the series named by one of the prefixes and nothing else.
func filterSeries(b store.Bucket, prefixes []string) store.Bucket {
	out := store.Bucket{T: b.T, Step: b.Step, Series: map[string]store.Agg{}}
	for n, a := range b.Series {
		if slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(n, p) }) {
			out.Series[n] = a
		}
	}
	return out
}

// sendFrame skips frames at or before last, so overlaps between store, ring and live never repeat.
func (c *client) sendFrame(f sample.Frame, last *uint64) error {
	if f.Seq <= *last {
		return nil
	}
	*last = f.Seq
	return c.send(frameMsg{Kind: "frame", Frame: c.frameLine(&f)})
}

// frameLine is the value of a line's "frame" field: slimFrame for a slim client. Command lines never leave the server: they
// are cut from a copy (the store and the other clients share f's slices).
func (c *client) frameLine(f *sample.Frame) any {
	if c.slim { // a slim frame has no command lines
		return slimFrame(f)
	}
	if !slices.ContainsFunc(f.Procs, func(p sample.Proc) bool { return p.Cmdline != "" }) {
		return f
	}
	g := *f
	g.Procs = slices.Clone(f.Procs)
	for i := range g.Procs {
		g.Procs[i].Cmdline = ""
	}
	return &g
}

func (c *client) send(m any) error {
	b, err := json.Marshal(m)
	if err != nil { // one unencodable frame must not end the stream
		fmt.Fprintln(os.Stderr, "stream: encode:", err)
		return nil
	}
	return c.write(append(b, '\n'))
}

// write sends one whole line. A failed write may have left part of one, and the conn has other writers that would carry
// on after it, so it ends the session here.
func (c *client) write(line []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err := c.conn.Write(line)
	if err != nil {
		c.conn.Close()
	}
	return err
}

// SetFull publishes the latest full process list for the procs request. The server keeps the slice itself: the caller
// must not change it afterwards. A nil full keeps the previous list (a shed or failed scan).
func (s *Server) SetFull(t int64, full []sample.Proc) {
	if full == nil {
		return
	}
	s.mu.Lock()
	s.full, s.fullT = full, t
	s.mu.Unlock()
}

// readMeter starts timing one history read, once it holds the history slot. The func it returns sends the read's
// history-read note: kind, the count of what was read, wall and process CPU in ms, and the client's first-line seq.
// The process CPU is the whole collector's over the read, the read's own share included. Without SetReadNote it is a no-op.
func (s *Server) readMeter(c *client, kind string) func(unit string, n *int) {
	s.mu.Lock()
	note, cpu := s.note, s.cpu
	s.mu.Unlock()
	if note == nil {
		return func(string, *int) {}
	}
	read := func() time.Duration {
		if cpu == nil {
			return -1
		}
		return cpu()
	}
	t0, c0 := time.Now(), read()
	return func(unit string, n *int) {
		wall := time.Since(t0)
		pc := "n/a"
		if c1 := read(); c0 >= 0 && c1 >= 0 {
			pc = fmt.Sprintf("%.1f", float64((c1-c0).Microseconds())/1000)
		}
		note(fmt.Sprintf("%s %s=%d wall=%.1f proc_cpu=%s client=%d", kind, unit, *n, float64(wall.Microseconds())/1000, pc, c.first))
	}
}

// SetReadNote installs where history-read notes go; note must not block.
func (s *Server) SetReadNote(note func(text string)) {
	s.mu.Lock()
	s.note = note
	s.mu.Unlock()
}

// SetCPU installs the process CPU clock for history-read notes (negative: unavailable).
func (s *Server) SetCPU(cpu func() time.Duration) {
	s.mu.Lock()
	s.cpu = cpu
	s.mu.Unlock()
}

// SetPacer installs the history-read pacer (nil: reads run unpaced).
func (s *Server) SetPacer(p *Pacer) {
	s.mu.Lock()
	s.pacer = p
	s.mu.Unlock()
}

// SetHooks installs the request-path lookups.
func (s *Server) SetHooks(h Hooks) {
	s.mu.Lock()
	s.hooks = h
	s.mu.Unlock()
}
