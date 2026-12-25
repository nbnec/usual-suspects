package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"daybook/sample"
	"daybook/store"
	"daybook/stream"
)

// sockPath is short enough for the ~108-byte unix socket path limit.
func sockPath(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "s.sock")
	if len(p) > 100 {
		p = filepath.Join(os.TempDir(), fmt.Sprintf("hq%08x.sock", rand.Uint32()))
		t.Cleanup(func() { os.Remove(p) })
	}
	return p
}

// realServer serves an empty-or-filled store on a temp socket.
func realServer(t *testing.T, frames []sample.Frame) (*stream.Server, string) {
	t.Helper()
	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for i, f := range frames {
		if err := st.Append(f); err != nil {
			t.Fatal(err)
		}
		if i%100 != 99 && i != len(frames)-1 {
			continue
		}
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) { // the queue is finite: pace it
			n := 0
			st.FramesEach(f.T, f.T, 1, nil, func(fs []sample.Frame) bool { n += len(fs); return false })
			if n > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("store never caught up")
			}
		}
	}
	if d := st.Dropped(); d != 0 {
		t.Fatalf("store dropped %d frames", d)
	}
	p := sockPath(t)
	srv, err := stream.Listen(p, st)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	return srv, p
}

// fakeServer records every line a client sends and answers each line from reply (nil: never answers).
type fakeServer struct {
	mu    sync.Mutex
	lines []string
}

func (f *fakeServer) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.lines...)
}

func startFake(t *testing.T, reply func(n int, line string) string) (*fakeServer, string) {
	t.Helper()
	p := sockPath(t)
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	fs := &fakeServer{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					fs.mu.Lock()
					fs.lines = append(fs.lines, sc.Text())
					n := len(fs.lines)
					fs.mu.Unlock()
					if reply != nil {
						if r := reply(n, sc.Text()); r != "" {
							fmt.Fprintln(c, r)
						}
					}
				}
			}()
		}
	}()
	return fs, p
}

func hq(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = run(args, &o, &e)
	return code, o.String(), e.String()
}

func TestWhodunitRange(t *testing.T) {
	t0 := time.Now().Unix() - 2000
	fs := make([]sample.Frame, 400)
	for i := range fs {
		fs[i] = sample.Frame{Seq: uint64(i + 1), T: t0 + int64(i), Self: sample.Self{MemCommit: uint64(1000 + i)}}
	}
	_, p := realServer(t, fs)
	code, out, errS := hq("-sock", p, "range", "-from", fmt.Sprint(t0+100), "-to", time.Unix(t0+199, 0).UTC().Format(time.RFC3339))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errS)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 100 {
		t.Fatalf("%d frames, want 100", len(lines))
	}
	var f sample.Frame
	if err := json.Unmarshal([]byte(lines[0]), &f); err != nil || f.T != t0+100 {
		t.Fatalf("first line %v T %d: %s", err, f.T, lines[0])
	}
	for _, want := range []string{"frames=100", "no frame with T >= request arrived"} {
		if !strings.Contains(errS, want) {
			t.Fatalf("summary lacks %q: %s", want, errS)
		}
	}
}

// TestWhodunitRetriesRateLimited: the stream's limits are server-wide, so a second procs right after the first is refused
// with "rate limited: retry in N s"; whodunit waits that long and asks again instead of failing.
func TestWhodunitRetriesRateLimited(t *testing.T) {
	srv, p := realServer(t, nil)
	srv.SetFull(1234, []sample.Proc{{PID: 2, Start: 22, Comm: "a.exe", CPU: 5}})
	if code, _, errS := hq("-sock", p, "procs"); code != 0 {
		t.Fatalf("first procs: exit %d: %s", code, errS)
	}
	t0 := time.Now()
	code, out, errS := hq("-sock", p, "procs")
	if code != 0 || !strings.Contains(out, "a.exe") {
		t.Fatalf("second procs: exit %d: %s %s", code, errS, out)
	}
	if d := time.Since(t0); d < time.Second {
		t.Fatalf("second procs answered in %v: it was not rate limited, so the test proves nothing", d)
	}
}

func TestWhodunitProcs(t *testing.T) {
	srv, p := realServer(t, nil)
	srv.SetFull(1234, []sample.Proc{
		{PID: 2, Start: 22, Comm: "high.exe", CPU: 50, User: "U-one", Cmdline: "high.exe --token s3cret", IO: 5, IOWrite: 2},
		{PID: 3, Start: 33, Comm: "mid.exe", CPU: 10},
	})
	for _, args := range [][]string{{"procs"}, {"procs", "-json"}} {
		code, out, errS := hq(append([]string{"-sock", p}, args...)...)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errS)
		}
		if !strings.Contains(out, "high.exe") || !strings.Contains(out, "mid.exe") || !strings.Contains(out, "U-one") {
			t.Fatalf("rows missing: %s", out)
		}
		if strings.Contains(strings.ToLower(out), "cmdline") || strings.Contains(out, "s3cret") {
			t.Fatalf("command line in %s", out)
		}
	}
}

func TestWhodunitCmdlineNeedsReveal(t *testing.T) {
	fs, p := startFake(t, nil)
	for _, args := range [][]string{
		{"-sock", p, "cmdline", "-pid", "5", "-start", "9"},
		{"-sock", p, "cmdline", "-pid", "5", "-start", "9", "-reveal", "full"},
	} {
		code, out, errS := hq(args...)
		if code != 2 || out != "" || !strings.Contains(errS, "whodunit: cmdline prints a command line; add -reveal masked") {
			t.Fatalf("%v: exit %d, out %q, err %q", args, code, out, errS)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(fs.got()); n != 0 {
		t.Fatalf("server saw %d lines, want 0", n)
	}
}

func TestWhodunitNeverReveals(t *testing.T) {
	fs, p := startFake(t, func(n int, line string) string {
		if n == 2 {
			return `{"kind":"reply","id":1,"op":"cmdline","cmdline":"x -p ***","masked":true}`
		}
		return ""
	})
	code, out, errS := hq("-sock", p, "cmdline", "-pid", "5", "-start", "9", "-reveal", "masked")
	if code != 0 || strings.TrimSpace(out) != "x -p ***" {
		t.Fatalf("exit %d, out %q, err %q", code, out, errS)
	}
	lines := fs.got()
	if len(lines) != 2 {
		t.Fatalf("server saw %v", lines)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &m); err != nil {
		t.Fatal(err)
	}
	if rv, ok := m["reveal"]; !ok || rv != false || m["kind"] != "cmdline" || m["pid"] != 5.0 {
		t.Fatalf("request %s", lines[1])
	}
}

func TestWhodunitNeverSlimToRemote(t *testing.T) {
	for _, op := range []string{"range", "history"} {
		if l := firstLine("remote", op, 60, true); strings.Contains(l, "slim") {
			t.Fatalf("%s to the remote: %s", op, l)
		}
		if l := firstLine("local", op, 60, true); !strings.Contains(l, `"slim":true`) {
			t.Fatalf("%s to local lost slim: %s", op, l)
		}
	}
	if l := firstLine("remote", "range", 0, false); l != `{"fromSeq":0,"range":0,"step":0}` {
		t.Fatalf("range first line %s", l)
	}
	if l := firstLine("local", "history", 90, false); l != `{"fromSeq":0,"range":90,"step":1}` {
		t.Fatalf("history first line %s", l)
	}
}

// TestWhodunitMaskRules: one JSON line per rule; an extra rule arrives with no pattern and prints with none.
func TestWhodunitMaskRules(t *testing.T) {
	_, p := startFake(t, func(n int, line string) string {
		if n == 2 {
			return `{"kind":"reply","id":1,"op":"maskrules","rules":[{"Name":"b","Desc":"d","Pattern":"x","Builtin":true},{"Name":"e","Desc":"mine","Builtin":false}]}`
		}
		return ""
	})
	code, out, errS := hq("-sock", p, "-timeout", "5s", "maskrules")
	if code != 0 || errS != "" {
		t.Fatalf("exit %d: %s", code, errS)
	}
	want := `{"Name":"b","Desc":"d","Pattern":"x","Builtin":true}` + "\n" + `{"Name":"e","Desc":"mine","Builtin":false}` + "\n"
	if out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

func TestWhodunitTimeout(t *testing.T) {
	_, p := startFake(t, nil)
	start := time.Now()
	code, _, errS := hq("-sock", p, "-timeout", "300ms", "maskrules")
	if code != 1 || time.Since(start) > 3*time.Second || !strings.Contains(errS, "whodunit: no reply in 300ms (an older collector ignores this request; install the new build)") {
		t.Fatalf("exit %d after %v: %s", code, time.Since(start), errS)
	}
}

func TestWhodunitHistory(t *testing.T) {
	now := time.Now().Unix()
	fs := make([]sample.Frame, 30)
	for i := range fs {
		fs[i] = sample.Frame{Seq: uint64(i + 1), T: now - 40 + int64(i)}
	}
	srv, p := realServer(t, fs)
	go func() { // the live frame that ends the catch-up
		time.Sleep(500 * time.Millisecond)
		srv.Publish(sample.Frame{Seq: 31, T: time.Now().Unix()})
	}()
	code, out, errS := hq("-sock", p, "history", "-range", "60")
	if code != 0 || len(strings.Split(strings.TrimSpace(out), "\n")) != 31 {
		t.Fatalf("exit %d, %d lines: %s", code, strings.Count(out, "\n"), errS)
	}
}

func TestWhodunitPeakOnlyFromNewFrames(t *testing.T) {
	now := time.Now().Unix()
	_, p := startFake(t, func(n int, line string) string {
		if n != 2 {
			return ""
		}
		return fmt.Sprintf(`{"kind":"rframe","id":1,"frame":{"t":%d,"self":{"mem_commit":99999999}}}`, now-100) + "\n" +
			fmt.Sprintf(`{"kind":"frame","frame":{"t":%d,"self":{"mem_commit":5242880}}}`, now+5) + "\n" +
			`{"kind":"reply","id":1,"op":"range","n":1}`
	})
	code, out, errS := hq("-sock", p, "range", "-from", fmt.Sprint(now-200), "-to", fmt.Sprint(now-50))
	if code != 0 || len(strings.Split(strings.TrimSpace(out), "\n")) != 1 {
		t.Fatalf("exit %d, out %q, err %q", code, out, errS)
	}
	if !strings.Contains(errS, "frames=1 ") || !strings.Contains(errS, "frames with T >= request: 5242880 bytes (5.0 MiB)") {
		t.Fatalf("summary %s", errS)
	}
}

func TestWhodunitRangeCountMismatch(t *testing.T) {
	_, p := startFake(t, func(n int, line string) string {
		if n != 2 {
			return ""
		}
		return `{"kind":"rframe","id":1,"frame":{"t":1}}` + "\n" + `{"kind":"reply","id":1,"op":"range","n":2}`
	})
	code, _, errS := hq("-sock", p, "range", "-from", "1", "-to", "5")
	if code != 1 || !strings.Contains(errS, "partial") {
		t.Fatalf("exit %d: %s", code, errS)
	}
}

func TestWhodunitDroppedLink(t *testing.T) {
	p := sockPath(t)
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		bufio.NewReader(c).ReadString('\n')
		fmt.Fprint(c, `{"kind":"reply","id":1,"op":"pro`) // half a line, then the link drops
		c.Close()
	}()
	start := time.Now()
	code, _, errS := hq("-sock", p, "-timeout", "20s", "maskrules")
	if code != 1 || time.Since(start) > 5*time.Second || !strings.Contains(errS, "connection closed") || strings.Contains(errS, "older collector") {
		t.Fatalf("exit %d after %v: %s", code, time.Since(start), errS)
	}
}

// There is no compiled server: -host remote needs -remote, and no source names a particular machine.
func TestWhodunitNoDefaultRemote(t *testing.T) {
	code, _, stderr := hq("-timeout", "1s", "-host", "remote", "maskrules")
	if code != 2 || !strings.Contains(stderr, "whodunit: -host remote needs -remote user@host") {
		t.Fatalf("-host remote: code %d, stderr %q", code, stderr)
	}
	if code, _, stderr := hq("-timeout", "1s", "-host", "box9", "maskrules"); code != 2 || !strings.Contains(stderr, "-host must be local or remote") {
		t.Fatalf("-host box9: code %d, stderr %q", code, stderr)
	}
	key, kh := filepath.Join(t.TempDir(), "k"), filepath.Join(t.TempDir(), "kh") // absolute on the OS the test runs on
	if code, _, _ := hq("-host", "remote", "-remote", "-oProxyCommand=x@h", "-key", key, "maskrules"); code != 2 {
		t.Fatalf("a user that starts with - was accepted: %d", code)
	}
	argv, err := sshArgs("ops@192.0.2.10", key, kh, "a")
	if err != nil || strings.Join(argv[len(argv)-2:], " ") != "-- ops@192.0.2.10" || !strings.Contains(strings.Join(argv, " "), "HostKeyAlias=a") {
		t.Fatalf("argv %v, err %v", argv, err)
	}
	for _, bad := range []string{"ops@-oProxyCommand=x", "root;x@h", "nohost", "ops@a b"} {
		if _, err := sshArgs(bad, key, "", ""); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
