// Command whodunit is the read-only query client for a daybook collector: the end-to-end test client for the stream
// protocol (stream/protocol.go) and the tool the gates measure with.
//
//	whodunit [-host local|remote] [-sock path] [-remote user@host -key path [-known-hosts path] [-host-key-alias name]]
//	      [-timeout 10s] [-out file] <op> [flags]
//	  history -range N [-slim]        first-line catch-up (works on older collectors): N s of frames, then exit
//	  range   -from T -to T [-slim]   per-second frames for [from,to] (unix s or RFC3339), one request
//	  top     [-n 10] (-last D | -from T -to T) [-by cpu|mem|io] [-per program|group]
//	      [-json] [-slim]             programs or groups ranked over a range (cores, private working set, io); -n 0 all;
//	                                  -last as 10m, 36h. Program memory and io are lower bounds (each second's top N
//	                                  processes); -per group reads the per-group totals over all processes, where each
//	                                  second folds groups outside its top 25 (tasks excepted) into "other"
//	  procs   [-json]                 the full process list
//	  cmdline -pid P -start S -reveal masked
//	  maskrules                       built-in masking rules, then extra rules (name and description, no pattern)
//
// Frames go to stdout (or -out) as NDJSON and a summary to stderr. whodunit never asks for an unmasked command line and
// never sends slim to a remote, whose relay rejects unknown first-line fields. It sends one request per run, except top,
// which reads a range over 3600 s in consecutive requests (and always asks the local collector for slim). No clock lines.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"daybook/stream"
)

const localSocket = `C:\ProgramData\usualsuspects\daybook-stream\stream.sock` // window/remoteclient.go localSocket

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// line is any server line; Frame is the raw frame of a frame or rframe line.
type line struct {
	stream.Reply
	Frame json.RawMessage `json:"frame"`
}

type usageErr string

func (e usageErr) Error() string { return string(e) }

var errTimeout = errors.New("timeout")

// run returns the exit code: 0 ok, 1 failure or timeout, 2 usage.
func run(args []string, stdout, stderr io.Writer) int {
	err := runOp(args, stdout, stderr)
	var ue usageErr
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 2
	case errors.As(err, &ue):
		fmt.Fprintln(stderr, "whodunit:", err)
		return 2
	default:
		fmt.Fprintln(stderr, "whodunit:", err)
		return 1
	}
}

func runOp(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("whodunit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "local", "local or remote")
	sock := fs.String("sock", localSocket, "local stream socket")
	remote := fs.String("remote", "", "-host remote: the stream user and address, user@host")
	key := fs.String("key", filepath.Join(os.Getenv("USERPROFILE"), `.ssh\daybook_stream`), "remote stream key (a private key file)")
	knownHosts := fs.String("known-hosts", "", "remote: ssh known-hosts file (default: ssh's own)")
	hostKeyAlias := fs.String("host-key-alias", "", "remote: HostKeyAlias for the known-hosts lookup")
	timeout := fs.Duration("timeout", 10*time.Second, "how long to wait for a reply")
	outPath := fs.String("out", "", "write frames here instead of stdout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *host != "local" && *host != "remote" {
		return usageErr("-host must be local or remote")
	}
	var sshArgv []string
	if *host == "remote" {
		if *remote == "" {
			return usageErr("-host remote needs -remote user@host")
		}
		var err error
		if sshArgv, err = sshArgs(*remote, *key, *knownHosts, *hostKeyAlias); err != nil {
			return usageErr(err.Error())
		}
	}
	if fs.NArg() == 0 {
		return usageErr("want an op: history, range, top, procs, cmdline or maskrules")
	}
	op, opArgs := fs.Arg(0), fs.Args()[1:]
	switch op {
	case "history", "range", "top", "procs", "cmdline", "maskrules":
	default:
		return usageErr(fmt.Sprintf("unknown op %q", op))
	}
	of := flag.NewFlagSet(op, flag.ContinueOnError)
	of.SetOutput(stderr)
	slim := of.Bool("slim", false, "ask for slim frames (local only)")
	rangeSec := of.Int64("range", 0, "history: seconds of frames")
	fromS := of.String("from", "", "range start, unix s or RFC3339")
	toS := of.String("to", "", "range end, unix s or RFC3339")
	asJSON := of.Bool("json", false, "procs, top: one JSON row per line")
	n := of.Int("n", 10, "top: rows (0: all)")
	last := of.String("last", "", "top: a duration ending now, such as 10m or 36h")
	by := of.String("by", "cpu", "top: rank by cpu, mem or io")
	per := of.String("per", "program", "top: sum per program or group")
	pid := of.Int("pid", 0, "cmdline: process id")
	start := of.Uint64("start", 0, "cmdline: process start, as procs prints it")
	reveal := of.String("reveal", "", "cmdline: must be masked")
	if err := of.Parse(opArgs); err != nil {
		return err
	}

	var reqLine string // the request after the first line; history has none
	var rest []string  // top: the requests that follow it, one per further hour
	var top topOpts
	agg := &topAgg{progs: map[string]*program{}, groups: map[string]*group{}}
	switch op {
	case "history":
		if *rangeSec <= 0 {
			return usageErr("history needs -range N (seconds)")
		}
	case "range":
		from, err := parseTime(*fromS)
		if err != nil {
			return usageErr("-from: " + err.Error())
		}
		to, err := parseTime(*toS)
		if err != nil {
			return usageErr("-to: " + err.Error())
		}
		reqLine = rangeReq(from, to)
	case "top":
		var err error
		if top, err = topArgs(*last, *fromS, *toS, *by, *per, *n, time.Now().Unix()); err != nil {
			return err
		}
		top.json, *slim = *asJSON, true
		agg.lastT = top.from - 1
		reqs := rangeReqs(top.from, top.to)
		reqLine, rest = reqs[0], reqs[1:]
	case "procs", "maskrules":
		reqLine = fmt.Sprintf(`{"kind":%q,"id":1}`, op)
	case "cmdline":
		if *reveal != "masked" {
			return usageErr("cmdline prints a command line; add -reveal masked")
		}
		if *pid <= 0 {
			return usageErr("cmdline needs -pid and -start")
		}
		// reveal is always false: an unmasked line is the window's per-process Reveal button only.
		reqLine = fmt.Sprintf(`{"kind":"cmdline","id":1,"pid":%d,"start":%d,"reveal":false}`, *pid, *start)
	}

	out := stdout
	if *outPath != "" {
		f, err := os.Create(*outPath)
		if err != nil {
			return err
		}
		defer f.Close()
		out = f
	}
	w, r, closeConn, err := dial(*host, *sock, sshArgv)
	if err != nil {
		return err
	}
	defer closeConn()

	var sum summary
	sum.reqT = time.Now().Unix()
	var reply *stream.Reply
	// The write side stays open until the reply: EOF would cancel a running range with no reply.
	if _, err := fmt.Fprintln(w, firstLine(*host, op, *rangeSec, *slim)); err != nil {
		return err
	}
	if reqLine != "" {
		if _, err := fmt.Fprintln(w, reqLine); err != nil {
			return err
		}
	}
	retries, before := 0, 0 // before: frames counted ahead of the current request
	var fail error
	err = exchange(r, *timeout, func(l line, el time.Duration) (done, progress bool) {
		var wait int
		_, serr := fmt.Sscanf(l.Reply.Err, "rate limited: retry in %d s", &wait)
		switch {
		case l.Kind == "reply" && l.ID == 1 && serr == nil && retries < 3 && sum.n == before:
			retries++ // the limits are server-wide: another client (the window) may just have run one
			time.Sleep(time.Duration(wait) * time.Second)
			if _, err := fmt.Fprintln(w, reqLine); err != nil {
				reply = &l.Reply
				return true, true
			}
			return false, true
		case op == "history" && l.Kind == "frame":
			sum.add(l.Frame, el, true)
			out.Write(append(append([]byte(nil), l.Frame...), '\n'))
			return time.Now().Unix()-sum.lastT <= 2, true // caught up to live
		case op == "range" && l.Kind == "rframe" && l.ID == 1:
			sum.add(l.Frame, el, true)
			out.Write(append(append([]byte(nil), l.Frame...), '\n'))
			return false, true
		case op == "top" && l.Kind == "rframe" && l.ID == 1:
			sum.add(l.Frame, el, true)
			fail = agg.add(l.Frame)
			return fail != nil, true
		case l.Kind == "reply" && l.ID == 1:
			if len(rest) > 0 && l.Reply.Err == "" && l.Reply.N == sum.n-before {
				time.Sleep(chunkGap)
				reqLine, rest, retries, before = rest[0], rest[1:], 0, sum.n
				_, fail = fmt.Fprintln(w, reqLine)
				return fail != nil, true
			}
			reply = &l.Reply
			return true, true
		}
		if len(l.Frame) > 0 {
			sum.add(l.Frame, el, false) // a live frame during the request: peak only
		}
		return false, false // live frames, pings, other ids: skipped, not counted
	})
	if errors.Is(err, errTimeout) {
		return fmt.Errorf("no reply in %s (an older collector ignores this request; install the new build)", *timeout)
	}
	if err != nil {
		return err
	}
	if fail != nil {
		return fail
	}
	if op == "range" || op == "history" || op == "top" {
		sum.print(stderr)
	}
	if op == "history" {
		return nil
	}
	if reply.Err != "" {
		if (op == "range" || op == "top") && sum.n > 0 {
			return fmt.Errorf("%s: partial, %d frames before the failure: %s", op, sum.n, reply.Err)
		}
		return fmt.Errorf("%s: %s", op, reply.Err)
	}
	if (op == "range" || op == "top") && reply.N != sum.n-before {
		return fmt.Errorf("%s: partial, reply counts %d frames but %d arrived", op, reply.N, sum.n-before)
	}
	switch op {
	case "top":
		if sum.n == 0 {
			return errors.New("top: no frames in that range")
		}
		if top.per == "group" && agg.groupFrames == 0 {
			return errors.New("top: no group totals in that range (an older collector, or none on this system); use -per program")
		}
		h, rows := agg.result(top)
		printTop(out, top, h, rows)
	case "procs":
		printProcs(stdout, reply, *asJSON)
		if reply.Truncated || reply.DetailsPartial {
			fmt.Fprintf(stderr, "whodunit: procs: truncated=%v detailsPartial=%v\n", reply.Truncated, reply.DetailsPartial)
		}
	case "cmdline":
		fmt.Fprintln(stdout, reply.Cmdline)
	case "maskrules":
		enc := json.NewEncoder(stdout)
		for _, rl := range reply.Rules {
			enc.Encode(rl)
		}
	}
	return nil
}

// firstLine is the request every collector accepts. slim goes to the local collector only: a remote's relay rejects unknown fields.
func firstLine(host, op string, rangeSec int64, slim bool) string {
	b := `{"fromSeq":0,"range":0,"step":0`
	if op == "history" {
		b = fmt.Sprintf(`{"fromSeq":0,"range":%d,"step":1`, rangeSec)
	}
	if slim && host == "local" {
		b += `,"slim":true`
	}
	return b + "}"
}

func parseTime(s string) (int64, error) {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0, errors.New("want unix seconds or RFC3339")
	}
	return t.Unix(), nil
}

var (
	reHost = regexp.MustCompile(`^[A-Za-z0-9.:-]+$`)
	reUser = regexp.MustCompile(`^[a-z_][a-z0-9_.-]*$`)
)

// sshArgs is the ssh argv for the stream, after validating every part (the window's remoteclient.go checks the same
// way): a host or IP with no leading "-", a user name, absolute key and known-hosts paths; "--" ends the options.
func sshArgs(remote, key, knownHosts, alias string) ([]string, error) {
	user, addr, ok := strings.Cut(remote, "@")
	switch {
	case !ok || !reUser.MatchString(user):
		return nil, errors.New("-remote wants user@host with a lower-case user name")
	case !reHost.MatchString(addr) || strings.HasPrefix(addr, "-"):
		return nil, errors.New("-remote host must be a host name or IP")
	case !filepath.IsAbs(key):
		return nil, errors.New("-key must be an absolute path")
	case knownHosts != "" && !filepath.IsAbs(knownHosts):
		return nil, errors.New("-known-hosts must be an absolute path")
	case alias != "" && (!reHost.MatchString(alias) || strings.HasPrefix(alias, "-")):
		return nil, errors.New("-host-key-alias must be a host name or IP")
	}
	a := []string{"-i", key}
	if knownHosts != "" {
		a = append(a, "-o", "UserKnownHostsFile="+knownHosts)
	}
	if alias != "" {
		a = append(a, "-o", "HostKeyAlias="+alias)
	}
	return append(a, "-o", "BatchMode=yes", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "--", remote), nil
}

// dial opens the window's connection: this computer's unix socket, or ssh (argv from sshArgs) whose stream key's forced
// command is "daybook stream" (window/remoteclient.go sshLauncher). It runs no other ssh command.
func dial(host, sock string, sshArgv []string) (io.Writer, io.Reader, func(), error) {
	if host == "local" {
		c, err := net.Dial("unix", sock)
		if err != nil {
			return nil, nil, nil, err
		}
		return c, c, func() { c.Close() }, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, `C:\Windows\System32\OpenSSH\ssh.exe`, sshArgv...)
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = 2 * time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, nil, nil, err
	}
	o, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, nil, nil, err
	}
	return in, o, func() { in.Close(); cancel(); cmd.Wait() }, nil
}

// exchange feeds each server line to fn until it says done. The timeout runs from the start and again after each line
// fn calls progress, so a long range is not cut off while it delivers, and live frames alone never extend it.
func exchange(r io.Reader, timeout time.Duration, fn func(l line, el time.Duration) (done, progress bool)) error {
	type item struct {
		l   line
		err error
	}
	ch := make(chan item)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		br := bufio.NewReaderSize(r, 1<<20)
		for {
			b, err := br.ReadBytes('\n')
			var it item
			if len(b) > 0 {
				if json.Unmarshal(b, &it.l) != nil {
					if err == nil {
						continue // not ours (an ssh banner, say)
					}
					it.err = err // a partial last line: the link dropped
				}
			} else {
				it.err = err
			}
			select {
			case ch <- it:
			case <-stop:
				return
			}
			if err != nil {
				if it.err == nil { // a complete last line without newline: the end follows it
					select {
					case ch <- item{err: err}:
					case <-stop:
					}
				}
				return
			}
		}
	}()
	t0 := time.Now()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return errTimeout
		case it := <-ch:
			if it.err != nil {
				return fmt.Errorf("connection closed before the reply: %w", it.err)
			}
			done, progress := fn(it.l, time.Since(t0))
			if done {
				return nil
			}
			if progress {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(timeout)
			}
		}
	}
}

// summary is what the frames of one run looked like. Counted frames (the request's own) feed n, gaps and the T
// range; every frame-carrying line, live ones included, feeds the memory peak when its T is at or after reqT, so an
// earlier catch-up's peak in old frames is not reported.
type summary struct {
	n             int
	firstT, lastT int64
	gaps          int
	reqT          int64
	maxCommit     uint64
	peakSeen      bool
	first, last   time.Duration
}

func (s *summary) add(frame json.RawMessage, el time.Duration, count bool) {
	var f struct {
		T    int64 `json:"t"`
		Self struct {
			MemCommit uint64 `json:"mem_commit"`
		} `json:"self"`
	}
	json.Unmarshal(frame, &f)
	if f.T >= s.reqT {
		s.maxCommit, s.peakSeen = max(s.maxCommit, f.Self.MemCommit), true
	}
	if !count {
		return
	}
	if s.n == 0 {
		s.firstT, s.first = f.T, el
	} else if f.T-s.lastT > 1 {
		s.gaps++
	}
	s.n, s.lastT, s.last = s.n+1, f.T, el
}

func (s *summary) print(w io.Writer) {
	fmt.Fprintf(w, "frames=%d firstT=%d lastT=%d gaps=%d first_line=%.2fs last_line=%.2fs\n",
		s.n, s.firstT, s.lastT, s.gaps, s.first.Seconds(), s.last.Seconds())
	if !s.peakSeen {
		fmt.Fprintln(w, "max self.mem_commit: no frame with T >= request arrived")
		return
	}
	fmt.Fprintf(w, "max self.mem_commit over frames with T >= request: %d bytes (%.1f MiB)\n", s.maxCommit, float64(s.maxCommit)/(1<<20))
}

func printProcs(w io.Writer, r *stream.Reply, asJSON bool) {
	if asJSON {
		enc := json.NewEncoder(w)
		for _, p := range r.Procs {
			enc.Encode(p)
		}
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "pid\tstart\tuser\tgroup\tcomm\tcpu\trss\tio\tioWrite\tdesc")
	for _, p := range r.Procs {
		fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%s\t%.1f\t%d\t%.0f\t%.0f\t%s\n", p.PID, p.Start, p.User, p.Group, p.Comm, p.CPU, p.RSS, p.IO, p.IOWrite, p.Desc)
	}
	tw.Flush()
}
