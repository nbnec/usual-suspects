package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
)

// captureStderr sends os.Stderr to a file for the test and returns a reader of everything written so far.
func captureStderr(t *testing.T) func() string {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = f
	t.Cleanup(func() { os.Stderr = old; f.Close() })
	return func() string { b, _ := os.ReadFile(f.Name()); return string(b) }
}

// waitRules waits for h's maskrules answer.
func waitRules(t *testing.T, h *hostTab) *maskRead {
	t.Helper()
	for i := 0; i < 300; i++ {
		if m := h.rules.Load(); m != nil {
			return m
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no maskrules answer")
	return nil
}

func drawnHas(u *ui, sub string) bool {
	return slices.ContainsFunc(u.stg.drawn, func(s string) bool { return strings.Contains(s, sub) })
}

// The rules reply as daybook's mask.Rule encodes it (no json tags): the pattern must not get past the decode.
const canary = `(?i)CANARY-PATTERN-7f3a`

func rulesReply(id uint32) string {
	return fmt.Sprintf(`,"op":"maskrules","rules":[{"Name":"flag-eq","Desc":"--password=VALUE and similar","Pattern":%q,"Builtin":true},`+
		`{"Name":"extra-one","Desc":"the owner's own rule","Builtin":false}]`, canary)
}

// settingsLocal is the window on Settings with a local client that is not started yet.
func settingsLocal(t *testing.T) (*ui, *ServerClient, chan fakeSrv) {
	t.Helper()
	launch, ch := fakeLauncher(t, nil)
	lc := testClient(t, launch)
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), lc)
	u.tab = tabSettings
	return u, lc, ch
}

// Settings opened before the local stream is live asks for its rules once it is, exactly once; both names show, the
// pattern shows nowhere: not in a label, not on stderr, not in the window's state.
func TestPrivacyMaskRules(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	logged := captureStderr(t)
	u, lc, ch := settingsLocal(t)
	drawFrames(u, 2) // no session yet: nothing is asked
	lc.Start(0, 1)
	h := goLive(t, lc, ch)
	drawFrames(u, 1)
	r := nextReq(t, h)
	if r.Kind != "maskrules" {
		t.Fatalf("request %+v, want maskrules", r)
	}
	replyTo(h, r.ID, rulesReply(r.ID))
	m := waitRules(t, u.hosts[1])
	drawFrames(u, 1)
	if m.err != "" || !drawnHas(u, "flag-eq") || !drawnHas(u, "extra-one") || !drawnHas(u, "the owner's own rule") {
		t.Fatalf("err %q; drawn %q", m.err, u.stg.drawn)
	}
	for _, s := range u.stg.drawn {
		if strings.Contains(s, "CANARY") {
			t.Fatalf("the pattern is drawn: %q", s)
		}
	}
	if s := fmt.Sprintf("%+v", *m); strings.Contains(s, "CANARY") {
		t.Fatalf("the pattern is kept: %s", s)
	}
	if s := logged(); strings.Contains(s, "CANARY") {
		t.Fatalf("the pattern is logged: %q", s)
	}
	drawFrames(u, 2)
	noRequest(t, h, 100*time.Millisecond) // one request per visit
	u.leaveSettings()
	drawFrames(u, 2)
	noRequest(t, h, 100*time.Millisecond) // and none on a later visit while the rules are held
}

// With Settings shown, the remote rows are the last-known values with the stream-off note, and nothing goes to the server.
func TestServerInfoWhenStreamOff(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	launch, ch := fakeLauncher(t, nil)
	sc := testClient(t, launch)
	u := testUI(t, sc, newServerClientWith(noLaunch, ""))
	u.hosts[0].tab.bandOK, u.hosts[0].tab.bandTry = time.Now(), time.Now() // no band fetch: its launch would race the stream's
	u.tab = tabRemote
	drawFrames(u, 1)
	h := next(t, ch)
	readReq(t, h)
	ft := time.Now().Unix() - 30
	fmt.Fprintf(h.Out, `{"kind":"frame","frame":{"seq":1,"t":%d,"self":{"cpu":1.5,"procScanSec":30}}}`+"\n", ft)
	for i := 0; i < 300 && sc.Status().State != "live"; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	drawFrames(u, 1) // live: the remote tab asks for its rules
	r := nextReq(t, h)
	if r.Kind != "maskrules" {
		t.Fatalf("request %+v, want maskrules", r)
	}
	replyTo(h, r.ID, rulesReply(r.ID))
	m := waitRules(t, u.hosts[0])

	u.tab = tabSettings
	drawFrames(u, 3)
	if st := sc.Status().State; st != "stopped" {
		t.Fatalf("remote stream %q while Settings shows", st)
	}
	note := ", the stream is off while this tab is open"
	for _, want := range []string{"last read " + m.at.Format(u.clock(false)) + note, "flag-eq", "extra-one",
		"last read " + time.Unix(ft, 0).Format(u.clock(false)) + note, "collector CPU 1.5 %", "process scan every 30 s",
		"commands: box1 › Commands"} {
		if !drawnHas(u, want) {
			t.Errorf("no %q in %q", want, u.stg.drawn)
		}
	}
	if drawnHas(u, "s old   ·   collector CPU 1.5") {
		t.Errorf("the stopped remote shows a data age: %q", u.stg.drawn)
	}
	select {
	case <-ch:
		t.Fatal("the remote stream relaunched while Settings shows")
	case <-time.After(200 * time.Millisecond):
	}
	for len(h.Lines) > 0 { // nothing was sent to the server while Settings showed
		if l := <-h.Lines; !strings.Contains(l, `"clock"`) {
			t.Fatalf("sent to the server while Settings shows: %s", l)
		}
	}

	u.tab = tabRemote // a new showing, with the rules held: not asked again
	drawFrames(u, 1)
	h = goLive(t, sc, ch)
	drawFrames(u, 2)
	noRequest(t, h, 200*time.Millisecond)
}

// Privacy and Collectors have no control to edit; Processes, the positive control, has some.
func TestCollectorsReadOnly(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u, _ := settingsUI(t)
	s := &u.stg
	controls := func(i int) int {
		n := 0
		for _, sp := range s.spans {
			if !sp.Empty() && sp.Min.Y >= s.secY[i] && sp.Min.Y < s.secY[i+1] {
				n++
			}
		}
		return n
	}
	if controls(2) == 0 {
		t.Fatal("no control found in Processes: the check is blind")
	}
	if n, m := controls(5), controls(6); n != len(s.maskBtn) || m != 0 { // Privacy: only the four Copy buttons
		t.Fatalf("%d controls in Privacy, %d in Collectors; want the 4 Copy buttons and none", n, m)
	}
}

// A failed read shows "not read" and why, and is asked again on the next visit (not on this one); once rules are held
// a visit asks nothing. With no read at all the remote's rows say so.
func TestPrivacyRulesFailure(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u, lc, ch := settingsLocal(t)
	lc.Start(0, 1)
	h := goLive(t, lc, ch)
	drawFrames(u, 1)
	r := nextReq(t, h)
	replyTo(h, r.ID, `,"op":"maskrules","err":"maskrules: boom"`)
	waitRules(t, u.hosts[1])
	drawFrames(u, 2)
	noRequest(t, h, 100*time.Millisecond)
	for _, want := range []string{"This computer: not read", "maskrules: boom",
		"box1: not read yet; they are read while its tab shows", "box1: not read yet"} {
		if !drawnHas(u, want) {
			t.Errorf("no %q in %q", want, u.stg.drawn)
		}
	}

	u.leaveSettings() // the next visit asks again
	drawFrames(u, 1)
	r = nextReq(t, h)
	replyTo(h, r.ID, rulesReply(r.ID))
	for i := 0; i < 300 && u.hosts[1].rules.Load().err != ""; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	drawFrames(u, 1)
	if !drawnHas(u, "This computer: 2 rules") || drawnHas(u, "This computer: not read") {
		t.Fatalf("after a good read: %q", u.stg.drawn)
	}
}

// Privacy shows how to change the masking rules: this computer's two elevated steps and the server's, each with the format, the
// limits and "new data only". The task name comes from the one constant the start hint uses; Notepad is never waited on.
func TestMaskChangeCommandShown(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u, _ := settingsUI(t)
	for _, want := range []string{
		`Start-Process "$env:SystemRoot\System32\notepad.exe" 'C:\ProgramData\usualsuspects\daybook\mask-extra.conf'`,
		`Stop-ScheduledTask ` + collectorTask + `; Start-ScheduledTask ` + collectorTask,
		"Open the rules file (PowerShell 7, run as administrator)", "After you saved and closed Notepad",
		"name<TAB>description<TAB>regexp", "at most 32 rules", "256 bytes", "only add", "new data only", "default path",
		"run on box1 yourself, in bash", "sudoedit /etc/daybook/mask-extra.conf", "sudo systemctl restart daybook",
	} {
		if !drawnHas(u, want) {
			t.Errorf("not drawn: %q", want)
		}
	}
	if drawnHas(u, "-Wait") {
		t.Error("a command waits on Notepad")
	}
	if !strings.Contains(localStartCmd, collectorTask) {
		t.Fatalf("the start hint %q does not use collectorTask", localStartCmd)
	}
}

// Every command is copy-only: a Copy puts the exact command on the clipboard, not private, and nothing is sent to
// either host; the window starts no process for them.
func TestMaskChangeNotExecuted(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u, lc, ch := settingsLocal(t)
	lc.Start(0, 1)
	h := goLive(t, lc, ch)
	r := new(input.Router)
	drawRouted(u, r)
	if q := nextReq(t, h); q.Kind != "maskrules" {
		t.Fatalf("request %+v, want maskrules", q)
	}
	for i, want := range []string{maskOpenLocal, maskRestartWin, maskOpenRemote, maskRestartRemote} {
		u.stg.maskBtn[i].Click()
		drawRouted(u, r)
		if _, got, ok := r.WriteClipboard(); !ok || string(got) != want {
			t.Fatalf("button %d copied %q (%v), want %q", i, got, ok, want)
		}
		if u.cp.res != nil {
			t.Fatalf("button %d: a private copy is in flight", i)
		}
	}
	noRequest(t, h, 100*time.Millisecond)
	if src, _ := os.ReadFile("settingsinfo.go"); strings.Contains(string(src), `"os/exec"`) {
		t.Fatal("settingsinfo.go imports os/exec")
	}
}

// capLine turns the collector's CpuRate into % of one core (daybook capctl.Pct, repeated here: another module):
// 94..313 on 16 CPUs is 15-50 %.
func TestCapLine(t *testing.T) {
	ad := serverSelf{Limits: "limits: ok cpu_rate adaptive 94..313 mem 300 MiB, ws min 200 MiB, priority above normal", CapRate: 313}
	for _, tc := range []struct {
		s    serverSelf
		ncpu int
		want string
	}{
		{ad, 16, "CPU cap 15–50 % of one core, now 50 %"},
		{serverSelf{Limits: ad.Limits, CapRate: 94}, 16, "CPU cap 15–50 % of one core, now 15 %"},
		{serverSelf{Limits: "limits: ok cpu_rate 62 mem 300 MiB", CapRate: 62}, 16, "CPU cap 9.9 % of one core"},
		{serverSelf{Limits: "limits: ok cpu_rate 62 mem 300 MiB"}, 16, ""}, // a collector older than capRate
		{ad, 0, ""},
	} {
		if got := capLine(tc.s, tc.ncpu); got != tc.want {
			t.Errorf("capLine(%d, %d) = %q, want %q", tc.s.CapRate, tc.ncpu, got, tc.want)
		}
	}
}
