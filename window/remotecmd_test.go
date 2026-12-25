package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

const testCID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestValidateRejects(t *testing.T) {
	bad := []string{" ", "'", `"`, "$", ";", "`", `\`, "\n", "é"}
	cases := []struct {
		name  string
		t     remoteTarget
		field string
	}{
		{"pid 1", remoteTarget{Kind: tProc, PID: 1, Start: 99}, "PID"},
		{"pid 0", remoteTarget{Kind: tProc, PID: 0, Start: 99}, "PID"},
		{"pid negative", remoteTarget{Kind: tProc, PID: -5, Start: 99}, "PID"},
		{"start 0", remoteTarget{Kind: tProc, PID: 4242}, "Start"},
		{"unit leading dash", remoteTarget{Kind: tUnit, Unit: "-x.service"}, "Unit"},
		{"unit no suffix", remoteTarget{Kind: tUnit, Unit: "daybook"}, "Unit"},
		{"unit scope", remoteTarget{Kind: tUnit, Unit: "docker-1.scope"}, "Unit"},
		{"unit empty", remoteTarget{Kind: tUnit}, "Unit"},
		{"unit too long", remoteTarget{Kind: tUnit, Unit: "a" + strings.Repeat("b", 200) + ".service"}, "Unit"},
		{"cid short", remoteTarget{Kind: tContainer, CID: testCID[:12]}, "CID"},
		{"cid upper", remoteTarget{Kind: tContainer, CID: strings.ToUpper(testCID)}, "CID"},
		{"cid long", remoteTarget{Kind: tContainer, CID: testCID + "0"}, "CID"},
		{"none", remoteTarget{Kind: tNone}, "Kind"},
		{"unknown kind", remoteTarget{Kind: targetKind(9)}, "Kind"},
	}
	for _, b := range bad {
		cases = append(cases,
			struct {
				name  string
				t     remoteTarget
				field string
			}{"unit with " + strconv.Quote(b), remoteTarget{Kind: tUnit, Unit: "a" + b + "b.service"}, "Unit"},
			struct {
				name  string
				t     remoteTarget
				field string
			}{"cid with " + strconv.Quote(b), remoteTarget{Kind: tContainer, CID: testCID[:63] + b}, "CID"},
		)
	}
	for _, c := range cases {
		err := validTarget(c.t)
		if err == nil {
			t.Errorf("%s: accepted %+v", c.name, c.t)
			continue
		}
		if !strings.Contains(err.Error(), c.field) {
			t.Errorf("%s: error %q does not name the field %s", c.name, err, c.field)
		}
	}
	// Comm is never in a command, so validTarget does not check it: anything goes there.
	ok := []remoteTarget{
		{Kind: tProc, PID: 2, Start: 1, Comm: "it's $(rm -rf /); `x`\n"},
		{Kind: tUnit, Unit: "a.service", Comm: "'"},
		{Kind: tUnit, Unit: "getty@tty1.service"},
		{Kind: tUnit, Unit: "a" + strings.Repeat("b", 199) + ".service"},
		{Kind: tUnit, Unit: "job-x_1.2.service"},
		{Kind: tContainer, CID: testCID, Comm: "é ;"},
	}
	for _, o := range ok {
		if err := validTarget(o); err != nil {
			t.Errorf("rejected valid %+v: %v", o, err)
		}
	}
}

func TestPrefixProc(t *testing.T) {
	want := `s=$(sed -E "s/^.*\) //" /proc/4242/stat 2>/dev/null | cut -d" " -f20); [ "$s" = 99 ] || { echo "refused: process 4242 is gone or changed (start $s, expected 99)"; exit 1; }; `
	if got := identityPrefix(remoteTarget{Kind: tProc, PID: 4242, Start: 99}); got != want {
		t.Errorf("prefix\n got %s\nwant %s", got, want)
	}
}

func TestPrefixUnitContainer(t *testing.T) {
	u := "daybook.service"
	want := `systemctl cat -- daybook.service >/dev/null 2>&1 || { echo "refused: unit daybook.service does not exist"; exit 1; }; `
	if got := identityPrefix(remoteTarget{Kind: tUnit, Unit: u}); got != want {
		t.Errorf("unit prefix\n got %s\nwant %s", got, want)
	}
	want = `docker inspect --type container ` + testCID + ` >/dev/null 2>&1 || { echo "refused: container 0123456789ab is gone"; exit 1; }; `
	if got := identityPrefix(remoteTarget{Kind: tContainer, CID: testCID}); got != want {
		t.Errorf("container prefix\n got %s\nwant %s", got, want)
	}
}

// An invalid target never yields a prefix that lets the command through.
func TestPrefixInvalidRefuses(t *testing.T) {
	// tNone too: host commands take no prefix, so a target whose Kind was forgotten fails closed.
	for _, bad := range []remoteTarget{{Kind: tProc, PID: 1, Start: 9}, {Kind: tUnit, Unit: "a b.service"}, {Kind: tContainer, CID: "x"}, {Kind: tNone}} {
		p := identityPrefix(bad)
		if p != `{ echo "refused: invalid target"; exit 1; }; ` {
			t.Errorf("invalid %+v: prefix %q does not refuse", bad, p)
		}
	}
}

func TestNoSingleQuote(t *testing.T) {
	steps := []string{
		identityPrefix(remoteTarget{Kind: tProc, PID: 4242, Start: 99, Comm: "it's"}),
		identityPrefix(remoteTarget{Kind: tUnit, Unit: "a.service", Comm: "'"}),
		identityPrefix(remoteTarget{Kind: tContainer, CID: testCID, Comm: "'"}),
		identityPrefix(remoteTarget{Kind: tUnit, Unit: "a'b.service"}),
		reniceBody(4242, 10),
	}
	for _, s := range steps {
		if strings.Contains(s, "'") {
			t.Errorf("step contains a single quote: %s", s)
		}
	}
}

func TestPSLine(t *testing.T) {
	b := `echo "hi"; exit 1`
	if got, want := psLine(b), remoteSSH()+" '"+b+"'"; got != want {
		t.Errorf("psLine = %s, want %s", got, want)
	}
	if strings.ContainsAny(remoteSSH(), "'\r\n") {
		t.Errorf("remoteSSH must be one line without single quotes")
	}
	// The test server (settings_test.go TestMain): the admin user defaults to root.
	want := `C:\Windows\System32\OpenSSH\ssh.exe -i C:\ssh\admin -o UserKnownHostsFile=C:\ssh\kh -o HostKeyAlias=box1.example root@192.0.2.10`
	if remoteSSH() != want {
		t.Errorf("remoteSSH\n got %s\nwant %s", remoteSSH(), want)
	}
}

// The words table carries a meaning and an https doc page for every entry.
func TestWordsTable(t *testing.T) {
	if len(words) == 0 {
		t.Fatal("words is empty")
	}
	for k, w := range words {
		if strings.TrimSpace(w.Means) == "" || !strings.HasPrefix(w.Doc, "https://") {
			t.Errorf("word %q: Means %q, Doc %q", k, w.Means, w.Doc)
		}
	}
}

// reniceBody is the "CPU priority" body; the golden test pins its catalogue copy.
func reniceBody(pid, n int) string {
	return fmt.Sprintf(`ps -L -o tid,ni -p %d; for t in /proc/%d/task/*; do renice --priority %d -p ${t##*/}; done`, pid, pid, n)
}

// wslRoot runs a bash script in WSL Ubuntu-24.04 as root and returns its output and exit code.
func wslRoot(t *testing.T, script string) (string, int) {
	t.Helper()
	wsl := filepath.Join(os.Getenv("SystemRoot"), "System32", "wsl.exe")
	out, err := exec.Command(wsl, "-d", "Ubuntu-24.04", "-u", "root", "--exec", "bash", "-c", script).CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &ee):
		return string(out), ee.ExitCode()
	}
	t.Fatalf("wsl: %v", err)
	return "", -1
}

func TestReniceAllThreads(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("needs WSL")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("SystemRoot"), "System32", "wsl.exe")); err != nil {
		t.Skip("WSL is not installed")
	}
	if out, code := wslRoot(t, "command -v python3 renice ps"); code != 0 {
		t.Skipf("WSL Ubuntu-24.04 or its tools are absent (exit %d): %s", code, out)
	}
	// A two-thread process, detached so it outlives this wsl call; it ends by itself after 120 s.
	out, code := wslRoot(t, `nohup python3 -c "import threading,time; threading.Thread(target=time.sleep,args=(120,)).start(); time.sleep(120)" >/dev/null 2>&1 </dev/null & p=$!; sleep 0.5; echo $p $(sed -E "s/^.*\) //" /proc/$p/stat | cut -d" " -f20)`)
	f := strings.Fields(out)
	if code != 0 || len(f) != 2 {
		t.Fatalf("start: exit %d, %q", code, out)
	}
	pid, _ := strconv.Atoi(f[0])
	start, _ := strconv.ParseUint(f[1], 10, 64)
	t.Cleanup(func() { wslRoot(t, fmt.Sprintf("kill %d", pid)) })
	nis := func() []string {
		out, _ := wslRoot(t, fmt.Sprintf("ps -L -o ni= -p %d 2>/dev/null", pid))
		return strings.Fields(out)
	}
	if n := nis(); len(n) != 2 || n[0] != "0" || n[1] != "0" {
		t.Fatalf("want two threads at ni 0, got %v", n)
	}
	right := remoteTarget{Kind: tProc, PID: pid, Start: start}
	wrong := remoteTarget{Kind: tProc, PID: pid, Start: start + 1}

	out, code = wslRoot(t, identityPrefix(wrong)+reniceBody(pid, 10))
	if code != 1 || !strings.Contains(out, "refused: process "+f[0]+" is gone or changed") {
		t.Errorf("wrong start: exit %d, %q; want exit 1 and the refusal", code, out)
	}
	if n := nis(); strings.Join(n, " ") != "0 0" {
		t.Errorf("wrong start changed ni: %v", n)
	}

	// Run twice under POSIXLY_CORRECT, where "renice -n" is relative: --priority must stay absolute (10, not 20).
	for range 2 {
		if out, code = wslRoot(t, "export POSIXLY_CORRECT=1; "+identityPrefix(right)+reniceBody(pid, 10)); code != 0 {
			t.Fatalf("right start: exit %d, %q", code, out)
		}
	}
	if n := nis(); strings.Join(n, " ") != "10 10" {
		t.Errorf("after renice 10 (twice, POSIXLY_CORRECT): ni %v, want both threads 10", n)
	}
	if out, code = wslRoot(t, identityPrefix(right)+reniceBody(pid, 0)); code != 0 {
		t.Fatalf("undo: exit %d, %q", code, out)
	}
	if n := nis(); strings.Join(n, " ") != "0 0" {
		t.Errorf("after undo: ni %v, want both threads 0", n)
	}
}
