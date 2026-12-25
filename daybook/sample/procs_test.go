package sample

import (
	"daybook/mask"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Fixture deltas t0 -> t1 (ticks): pid 1 +10; pid 100 +20 own, cutime+cstime +60 of
// which 30 is child 101's already-seen total (101 exits) -> +50; 200 reused (new identity,
// its own 5); 300 +5; 400 +1; 500 +4; 600 new (its own 10). Raw sum 85 ticks over 1 s = 85 %.
func procNames(leaf string) (string, string, bool) {
	switch leaf {
	case "docker-abc.scope":
		return "botapi", "container", true
	case "jellyfin.service":
		return "jellyfin", "service", true
	}
	return "", "", false
}

func sampleT0T1(t *testing.T, n int, busyDelta uint64) ([]Proc, ProcOther, Reconcile, *ProcSampler) {
	t.Helper()
	p := &ProcSampler{Root: filepath.Join("testdata", "procs", "t0"), N: n, NameOf: procNames}
	if _, _, _, err := p.Sample(t0, 1000); err != nil {
		t.Fatal(err)
	}
	p.Root = filepath.Join("testdata", "procs", "t1")
	procs, other, rec, err := p.Sample(t0.Add(time.Second), 1000+busyDelta)
	if err != nil {
		t.Fatal(err)
	}
	return procs, other, rec, p
}

func byPID(procs []Proc) map[int]Proc {
	m := map[int]Proc{}
	for _, pr := range procs {
		m[pr.PID] = pr
	}
	return m
}

func TestTopNPlusOtherEqualsHost(t *testing.T) {
	procs, other, rec, _ := sampleT0T1(t, 2, 100)
	near(t, "HostPct", rec.HostPct, 100)
	near(t, "RawSumPct", rec.RawSumPct, 85)
	near(t, "Scale", rec.Scale, 100.0/85)
	sum := other.CPU
	for _, pr := range procs {
		sum += pr.CPU
	}
	near(t, "sum top + other", sum, 100)
	near(t, "pid 100", byPID(procs)[100].CPU, 50*100.0/85)
}

func TestExitedChildCreditedToParent(t *testing.T) {
	procs, _, rec, _ := sampleT0T1(t, 10, 85)
	if math.Abs(rec.RawSumPct-rec.HostPct) > rec.HostPct/100 {
		t.Errorf("RawSumPct %v not within 1%% of HostPct %v", rec.RawSumPct, rec.HostPct)
	}
	m := byPID(procs)
	near(t, "parent cpu", m[100].CPU, 50) // 20 own + 30 child time not seen before
	if _, ok := m[101]; ok {
		t.Error("exited child 101 still reported")
	}
}

func TestPIDReuseIsNewProcess(t *testing.T) {
	procs, _, _, _ := sampleT0T1(t, 10, 85)
	pr := byPID(procs)[200]
	if pr.Start != 9000 || pr.Comm != "new" || pr.Cmdline != "new" {
		t.Errorf("pid 200 = %+v, want the new identity", pr)
	}
	// A new identity started after the previous scan, so all its ticks are in this interval (as on Windows).
	near(t, "reused pid 200 (its own ticks, not the old identity's)", pr.CPU, 5)
	near(t, "new pid 600", byPID(procs)[600].CPU, 10)
}

// t1/100/cmdline differs from t0's: a re-read would show "CHANGED".
func TestCmdlineReadOnce(t *testing.T) {
	procs, _, _, _ := sampleT0T1(t, 10, 85)
	if got := byPID(procs)[100].Cmdline; got != "bash -c run.sh" {
		t.Errorf("cmdline = %q, want the cached t0 value", got)
	}
}

func TestUnionOfCPUAndRSSTop(t *testing.T) {
	procs, other, _, p := sampleT0T1(t, 2, 85)
	// CPU top 2: 100, 1 (ties 600 at 10, lower PID). RSS top 2: 400, 200. Sorted by CPU desc, then PID.
	want := []int{100, 1, 200, 400}
	if len(procs) != len(want) {
		t.Fatalf("got %d procs %+v, want pids %v", len(procs), procs, want)
	}
	for i, pid := range want {
		if procs[i].PID != pid {
			t.Errorf("procs[%d].PID = %d, want %d", i, procs[i].PID, pid)
		}
	}
	if other.Count != 3 || other.RSS != 110*4096 {
		t.Errorf("other = %+v, want 3 procs, %d bytes", other, 110*4096)
	}
	near(t, "other cpu", other.CPU, 19)
	if len(p.procs) != 7 {
		t.Errorf("state holds %d identities, want 7 (t1 only)", len(p.procs))
	}
}

func TestGroupCommAndKernelThreads(t *testing.T) {
	procs, _, _, _ := sampleT0T1(t, 10, 85)
	m := byPID(procs)
	cases := []struct {
		pid              int
		comm, cmd, group string
	}{
		{1, "systemd", "/sbin/init splash", "init.scope"},
		{100, "bash", "bash -c run.sh", "botapi"},
		{300, "kworker/0:1", "[kworker/0:1]", "kernel"},
		{400, "java", "java -jar x.jar", "jellyfin"},
		{500, "a (b) c", "a", "user-1000.slice"},
	}
	for _, c := range cases {
		pr := m[c.pid]
		if pr.Comm != c.comm || pr.Cmdline != c.cmd || pr.Group != c.group {
			t.Errorf("pid %d = {%q %q %q}, want {%q %q %q}", c.pid, pr.Comm, pr.Cmdline, pr.Group, c.comm, c.cmd, c.group)
		}
	}
	if m[400].RSS != 100000*4096 {
		t.Errorf("rss = %d", m[400].RSS)
	}
}

func BenchmarkSample(b *testing.B) {
	root := b.TempDir()
	for pid := 1; pid <= 300; pid++ {
		stat := fmt.Sprintf("%d (proc%d) S 1 %d %d 0 -1 4194560 100 0 0 0 %d 50 10 5 20 0 1 0 %d 55214080 %d 18446744073709551615 0 0 0 0 0 0 0 0 0 0 0 0 17 1 0 0 0 0 0\n", pid, pid, pid, pid, pid*3, pid*100, pid*10)
		files := map[string]string{
			"stat":    stat,
			"cgroup":  "0::/system.slice/docker-abc.scope\n",
			"status":  fmt.Sprintf("Name:\tproc%d\nUid:\t0\t%d\t%d\t%d\n", pid, 1000+pid%5, 1000+pid%5, 1000+pid%5),
			"cmdline": fmt.Sprintf("/usr/bin/proc%d\x00--flag\x00", pid),
		}
		for name, c := range files {
			if err := writeFixture(root, filepath.Join(fmt.Sprint(pid), name), c); err != nil {
				b.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(root, "self"), nil, 0o644); err != nil { // non-numeric entry
		b.Fatal(err)
	}
	p := &ProcSampler{Root: root, N: 20, NameOf: procNames, Users: &UserNames{Lookup: func(uid string) (string, bool) { return "u" + uid, true }}}
	now := t0
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		now = now.Add(time.Second)
		if _, _, _, err := p.Sample(now, uint64(i)*50); err != nil {
			b.Fatal(err)
		}
	}
}

// writeProc writes one <pid>/{stat,cgroup,cmdline} entry under root.
func writeProc(t testing.TB, root string, pid int, comm string, ppid int, self, kids, start uint64, cgroup, cmdline string) {
	t.Helper()
	stat := fmt.Sprintf("%d (%s) S %d %d %d 0 -1 4194560 100 0 0 0 %d 0 %d 0 20 0 1 0 %d 55214080 10 18446744073709551615 0 0 0 0 0 0 0 0 0 0 0 0 17 1 0 0 0 0 0\n", pid, comm, ppid, pid, pid, self, kids, start)
	for name, c := range map[string]string{"stat": stat, "cgroup": "0::" + cgroup + "\n", "cmdline": cmdline} {
		if err := writeFixture(root, filepath.Join(fmt.Sprint(pid), name), c); err != nil {
			t.Fatal(err)
		}
	}
}

// sampleTwice samples root0 then root1 one second later.
func sampleTwice(t *testing.T, p *ProcSampler, root0, root1 string, busy0, busy1 uint64) ([]Proc, ProcOther, Reconcile) {
	t.Helper()
	p.Root = root0
	if _, _, _, err := p.Sample(t0, busy0); err != nil {
		t.Fatal(err)
	}
	p.Root = root1
	procs, other, rec, err := p.Sample(t0.Add(time.Second), busy1)
	if err != nil {
		t.Fatal(err)
	}
	return procs, other, rec
}

// G -> P -> C all reaped within one tick: G's cutime grows by P's and C's
// final totals, but only P +5 and C +3 are new.
func TestNestedExitChainCreditedOnce(t *testing.T) {
	r0, r1 := t.TempDir(), t.TempDir()
	writeProc(t, r0, 10, "g", 1, 100, 0, 1, "/init.scope", "g\x00")
	writeProc(t, r0, 11, "p", 10, 50, 0, 2, "/init.scope", "p\x00")
	writeProc(t, r0, 12, "c", 11, 20, 0, 3, "/init.scope", "c\x00")
	writeProc(t, r1, 10, "g", 1, 100, 55+23, 1, "/init.scope", "g\x00")
	procs, _, rec := sampleTwice(t, &ProcSampler{N: 10}, r0, r1, 1000, 1008)
	near(t, "RawSumPct", rec.RawSumPct, 8)
	near(t, "g cpu", byPID(procs)[10].CPU, 8)
}

// An old process that misses one scan (a failed read) is not "new" when it comes back: its lifetime CPU must not land
// in one interval. Start times are jiffies since boot, like the previous scan's.
func TestMissedScanIsNoLifetimeSpike(t *testing.T) {
	r0, r1, r2 := t.TempDir(), t.TempDir(), t.TempDir()
	writeProc(t, r0, 10, "db", 1, 3_600_000, 0, 1, "/init.scope", "db\x00") // 10 h of CPU
	writeProc(t, r0, 11, "web", 1, 100, 0, 2, "/init.scope", "web\x00")
	writeProc(t, r1, 11, "web", 1, 200, 0, 2, "/init.scope", "web\x00") // db's read failed
	writeProc(t, r2, 10, "db", 1, 3_600_010, 0, 1, "/init.scope", "db\x00")
	writeProc(t, r2, 11, "web", 1, 300, 0, 2, "/init.scope", "web\x00")
	p := &ProcSampler{N: 10}
	sampleTwice(t, p, r0, r1, 0, 0)
	p.Root = r2
	procs, _, _, err := p.Sample(t0.Add(2*time.Second), 0) // no host delta: Scale 1
	if err != nil {
		t.Fatal(err)
	}
	m := byPID(procs)
	near(t, "db after a missed scan", m[10].CPU, 0)
	near(t, "web", m[11].CPU, 100)
	procs, _, _, err = p.Sample(t0.Add(3*time.Second), 0) // db is tracked again: a normal delta next tick
	if err != nil {
		t.Fatal(err)
	}
	near(t, "db the tick after", byPID(procs)[10].CPU, 0)
}

// The start-time guard keeps a running max across scans, and a start equal to it is new (the same jiffy).
func TestNewProcessGuardEdges(t *testing.T) {
	r0, r1, r2 := t.TempDir(), t.TempDir(), t.TempDir()
	writeProc(t, r0, 10, "a", 1, 100, 0, 1, "/init.scope", "a\x00")
	writeProc(t, r0, 20, "n", 1, 100, 0, 9, "/init.scope", "n\x00") // the newest so far; it misses the next scan
	writeProc(t, r1, 10, "a", 1, 200, 0, 1, "/init.scope", "a\x00")
	writeProc(t, r2, 10, "a", 1, 300, 0, 1, "/init.scope", "a\x00")
	writeProc(t, r2, 30, "m", 1, 3_600_000, 0, 5, "/init.scope", "m\x00") // started before n: missed two scans, no spike
	writeProc(t, r2, 40, "k", 1, 50, 0, 9, "/init.scope", "k\x00")        // same jiffy as the max: genuinely new
	p := &ProcSampler{N: 10}
	sampleTwice(t, p, r0, r1, 0, 0)
	p.Root = r2
	procs, _, _, err := p.Sample(t0.Add(2*time.Second), 0) // no host delta: Scale 1
	if err != nil {
		t.Fatal(err)
	}
	m := byPID(procs)
	near(t, "old process after two missed scans", m[30].CPU, 0)
	near(t, "new process in the max's jiffy", m[40].CPU, 50)
	near(t, "a", m[10].CPU, 100)
}

func TestGroupFollowsNameOf(t *testing.T) {
	r := t.TempDir()
	writeProc(t, r, 5, "gonic", 1, 0, 0, 1, "/system.slice/docker-x.scope/sub", "gonic\x00")
	name := "abc123def456"
	p := &ProcSampler{N: 10, NameOf: func(leaf string) (string, string, bool) {
		if leaf != "docker-x.scope" {
			return "", "", false
		}
		return name, "container", true
	}}
	procs, _, _ := sampleTwice(t, p, r, r, 0, 0)
	if g := procs[0].Group; g != name {
		t.Fatalf("group = %q, want %q", g, name)
	}
	name = "gonic"
	procs, _, _, _ = p.Sample(t0.Add(2*time.Second), 0)
	if g := procs[0].Group; g != "gonic" {
		t.Errorf("group = %q after rename, want gonic", g)
	}
	p.NameOf = func(string) (string, string, bool) { return "", "", false }
	procs, _, _, _ = p.Sample(t0.Add(3*time.Second), 0)
	if g := procs[0].Group; g != "sub" {
		t.Errorf("unnamed group = %q, want last element sub", g)
	}
}

func TestProcGroupUserSlice(t *testing.T) {
	r := t.TempDir()
	for pid, path := range map[int]string{
		5: "/user.slice/user-1000.slice/session-c3.scope",
		6: "/user.slice/user-1000.slice/user@1000.service/app.slice/x.scope",
		7: "/user.slice",
		8: "/user.slice/other.slice/y.scope",
	} {
		writeProc(t, r, pid, "p", 1, 0, 0, 1, path, "p\x00")
	}
	p := &ProcSampler{N: 10, NameOf: func(leaf string) (string, string, bool) {
		return "alice (user)", "user", leaf == "user-1000.slice"
	}}
	procs, _, _ := sampleTwice(t, p, r, r, 0, 0)
	groups := func() map[int]string {
		m := map[int]string{}
		for _, x := range procs {
			m[x.PID] = x.Group
		}
		return m
	}
	want := map[int]string{5: "alice (user)", 6: "alice (user)", 7: "user.slice", 8: "y.scope"}
	if g := groups(); !maps.Equal(g, want) {
		t.Fatalf("groups %v, want %v", g, want)
	}
	p.NameOf = func(string) (string, string, bool) { return "", "", false }
	procs, _, _, _ = p.Sample(t0.Add(3*time.Second), 0)
	want[5], want[6] = "user-1000.slice", "user-1000.slice"
	if g := groups(); !maps.Equal(g, want) {
		t.Fatalf("unnamed groups %v, want %v", g, want)
	}
}

func TestExecRereadsCmdline(t *testing.T) {
	r0, r1 := t.TempDir(), t.TempDir()
	writeProc(t, r0, 7, "sh", 1, 0, 0, 1, "/init.scope", "sh\x00-c\x00x\x00")
	writeProc(t, r1, 7, "python3", 1, 0, 0, 1, "/init.scope", "python3\x00app.py\x00")
	procs, _, _ := sampleTwice(t, &ProcSampler{N: 10}, r0, r1, 0, 0)
	if pr := procs[0]; pr.Comm != "python3" || pr.Cmdline != "python3 app.py" {
		t.Errorf("after exec = {%q %q}, want {python3, python3 app.py}", pr.Comm, pr.Cmdline)
	}
}

func TestScaleOneWithoutHostDelta(t *testing.T) {
	for _, c := range []struct {
		name         string
		busy0, busy1 uint64
	}{{"zero", 1000, 1000}, {"backwards", 1000, 900}} {
		t.Run(c.name, func(t *testing.T) {
			r0, r1 := t.TempDir(), t.TempDir()
			writeProc(t, r0, 1, "a", 0, 0, 0, 1, "/init.scope", "a\x00")
			writeProc(t, r1, 1, "a", 0, 10, 0, 1, "/init.scope", "a\x00")
			procs, _, rec := sampleTwice(t, &ProcSampler{N: 10}, r0, r1, c.busy0, c.busy1)
			if rec.Scale != 1 || rec.HostPct != 0 {
				t.Errorf("rec = %+v, want Scale 1, HostPct 0", rec)
			}
			near(t, "cpu", procs[0].CPU, 10)
		})
	}
}

func TestNZeroPutsAllInOther(t *testing.T) {
	procs, other, _, _ := sampleT0T1(t, 0, 85)
	if len(procs) != 0 || other.Count != 7 {
		t.Errorf("got %d procs, other %+v; want 0 and 7", len(procs), other)
	}
	near(t, "other cpu", other.CPU, 85)
	procs, _, _, _ = sampleT0T1(t, -3, 85)
	if len(procs) != 0 {
		t.Errorf("negative N returned %d procs", len(procs))
	}
}

func TestLastIsFullScaledCopy(t *testing.T) {
	top, other, _, p := sampleT0T1(t, 1, 85)
	full := p.Last()
	if len(full) != len(top)+other.Count {
		t.Fatalf("full=%d top=%d other=%d", len(full), len(top), other.Count)
	}
	var sum float64
	for _, pr := range full {
		sum += pr.CPU
	}
	if math.Abs(sum-85) > 1e-6 {
		t.Fatalf("full CPU sum %v, want 85", sum)
	}
	full[0].Comm = "mutated"
	if p.Last()[0].Comm == "mutated" {
		t.Fatal("Last must return a copy")
	}
}

// CPU % divides by the elapsed time between scans, so a 2-s gap with the same tick deltas reads half.
func TestCPUUsesElapsedBetweenScans(t *testing.T) {
	p := &ProcSampler{Root: filepath.Join("testdata", "procs", "t0"), N: 2, NameOf: procNames}
	if _, _, _, err := p.Sample(t0, 1000); err != nil {
		t.Fatal(err)
	}
	p.Root = filepath.Join("testdata", "procs", "t1")
	_, _, rec, err := p.Sample(t0.Add(2*time.Second), 1000+80)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "RawSumPct over 2 s", rec.RawSumPct, 42.5)
	near(t, "HostPct over 2 s", rec.HostPct, 40)
}

// padCmd is filler of exactly n bytes in the shape mask's own cut tests use.
func padCmd(n int) string { return strings.Repeat(" ", n%2) + strings.Repeat("a ", n/2) }

func TestProcSamplerMasksCmdline(t *testing.T) {
	root := t.TempDir()
	writeProc(t, root, 42, "app", 1, 5, 0, 100, "/user.slice/a.scope", "app\x00--password=hunter2\x00")
	// Four secrets that straddle the 512-byte cut; the same placement as
	// mask.TestIngestMasksBeforeCut. Cutting first would leave a fragment.
	cases := []struct{ secret, beforeCut, fragment string }{
		{"AKIA" + "ABCDEFGHIJKLMNOP", "AKIAABCDEFGHIJ", "AKIAABCDEF"},
		{"ghp_" + strings.Repeat("b", 36), "ghp_" + strings.Repeat("b", 20), "ghp_bbbb"},
		{"https://user:pa55wordxyz@host.example", "https://user:pa55wordxyz", "pa55word"},
		{`{"password":"s3cretvalue"}`, `{"password":"s3cretvalue`, "s3cret"},
	}
	for i, c := range cases {
		raw := padCmd(maxCmdline-len(c.beforeCut)) + c.secret + " tail"
		writeProc(t, root, 50+i, "app", 1, 5, 0, 100, "/user.slice/a.scope", strings.ReplaceAll(raw, " ", "\x00"))
	}
	p := &ProcSampler{N: 100, NameOf: procNames}
	procs, _, _ := sampleTwice(t, p, root, root, 1000, 1000)
	m := byPID(procs)
	if c := m[42].Cmdline; !strings.Contains(c, "[masked]") || strings.Contains(c, "hunter") {
		t.Errorf("pid 42: %q", c)
	}
	for i, c := range cases {
		got, ok := m[50+i]
		if !ok {
			t.Fatalf("pid %d missing", 50+i)
		}
		if strings.Contains(got.Cmdline, c.fragment) || len(got.Cmdline) > maxCmdline {
			t.Errorf("%q: fragment %q leaked or too long (%d)", c.secret, c.fragment, len(got.Cmdline))
		}
	}
}

func TestCmdlineReadIsBounded(t *testing.T) {
	root := t.TempDir()
	big := "app\x00--password=hunter2\x00" + strings.Repeat("x\x00", 100<<10) // ~200 KiB
	writeProc(t, root, 42, "app", 1, 5, 0, 100, "/user.slice/a.scope", big)
	p := &ProcSampler{N: 100, NameOf: procNames}
	procs, _, _ := sampleTwice(t, p, root, root, 1000, 1000)
	if c := byPID(procs)[42].Cmdline; !strings.Contains(c, "[masked]") || strings.Contains(c, "hunter") || len(c) > maxCmdline {
		t.Errorf("cmdline %q", c[:40])
	}
	h := &HostSampler{Root: root}
	b, err := h.readMax(filepath.Join("42", "cmdline"), mask.Window)
	if err != nil || len(b) != mask.Window {
		t.Errorf("readMax: %d bytes, err %v; want exactly %d", len(b), err, mask.Window)
	}
}

func TestProcSamplerUser(t *testing.T) {
	root := t.TempDir()
	for _, pid := range []int{10, 11, 12} {
		writeProc(t, root, pid, "p", 1, 1, 0, 1, "/init.scope", "p")
	}
	status := map[int]string{
		10: "Name:\tp\nUid:\t0\t1000\t1000\t1000\n",
		11: "Uid:\t1000\t1000\t1000\t1000\n",
		12: "Name:\tp\n",
	}
	for pid, c := range status {
		if err := writeFixture(root, filepath.Join(fmt.Sprint(pid), "status"), c); err != nil {
			t.Fatal(err)
		}
	}
	var calls []string
	p := &ProcSampler{Root: root, N: 10, Users: &UserNames{Lookup: func(uid string) (string, bool) { calls = append(calls, uid); return "svc-a", true }}}
	if _, _, _, err := p.Sample(t0, 0); err != nil {
		t.Fatal(err)
	}
	m := byPID(p.Last())
	if m[10].User != "svc-a" || m[11].User != "svc-a" || m[12].User != "" || len(m) != 3 {
		t.Errorf("users = %q %q %q (len %d), want svc-a svc-a and empty", m[10].User, m[11].User, m[12].User, len(m))
	}
	if len(calls) != 1 || calls[0] != "1000" {
		t.Errorf("Lookup calls = %v, want one call for 1000", calls)
	}
}

// A failed lookup (the lookup fails) is cached and shown as the uid.
func TestProcSamplerUserFailureCached(t *testing.T) {
	root := t.TempDir()
	for _, pid := range []int{20, 21} {
		writeProc(t, root, pid, "p", 1, 1, 0, 1, "/init.scope", "p\x00")
		if err := writeFixture(root, filepath.Join(fmt.Sprint(pid), "status"), "Uid:\t4242\t4242\t4242\t4242\n"); err != nil {
			t.Fatal(err)
		}
	}
	var calls []string
	p := &ProcSampler{Root: root, N: 10, Users: &UserNames{Lookup: func(uid string) (string, bool) { calls = append(calls, uid); return "", false }}}
	if _, _, _, err := p.Sample(t0, 0); err != nil {
		t.Fatal(err)
	}
	m := byPID(p.Last())
	if m[20].User != "4242" || m[21].User != "4242" || len(calls) != 1 {
		t.Errorf("users = %q %q, calls = %v; want the uid twice and one call", m[20].User, m[21].User, calls)
	}
}

// The user is re-read on exec (comm change) only: same pid and start, status changes.
func TestProcSamplerUserRereadOnExecOnly(t *testing.T) {
	mk := func(comm, uid string) string {
		root := t.TempDir()
		writeProc(t, root, 7, comm, 1, 0, 0, 1, "/init.scope", comm+"\x00")
		if err := writeFixture(root, filepath.Join("7", "status"), "Uid:\t"+uid+"\t"+uid+"\t"+uid+"\t"+uid+"\n"); err != nil {
			t.Fatal(err)
		}
		return root
	}
	userOf := &UserNames{Lookup: func(uid string) (string, bool) { return "u" + uid, true }}
	// exec: comm sh -> python3, uid 1000 -> 2000
	procs, _, _ := sampleTwice(t, &ProcSampler{N: 10, Users: userOf}, mk("sh", "1000"), mk("python3", "2000"), 0, 0)
	if procs[0].User != "u2000" {
		t.Errorf("after exec User = %q, want u2000", procs[0].User)
	}
	// no exec: same comm, status changed -> first user kept, status not re-read
	var calls []string
	p := &ProcSampler{N: 10, Users: &UserNames{Lookup: func(uid string) (string, bool) { calls = append(calls, uid); return "u" + uid, true }}}
	procs, _, _ = sampleTwice(t, p, mk("sh", "1000"), mk("sh", "2000"), 0, 0)
	if procs[0].User != "u1000" || len(calls) != 1 {
		t.Errorf("without exec User = %q, calls = %v; want u1000 and one call", procs[0].User, calls)
	}
}

// The default lookup (Users nil) falls back to the numeric uid when nothing resolves it.
func TestProcSamplerUserDefaultFallback(t *testing.T) {
	root := t.TempDir()
	writeProc(t, root, 30, "p", 1, 1, 0, 1, "/init.scope", "p\x00")
	if err := writeFixture(root, filepath.Join("30", "status"), "Uid:\t4294967000\t4294967000\t4294967000\t4294967000\n"); err != nil {
		t.Fatal(err)
	}
	p := &ProcSampler{Root: root, N: 10}
	if _, _, _, err := p.Sample(t0, 0); err != nil {
		t.Fatal(err)
	}
	if got := byPID(p.Last())[30].User; got != "4294967000" {
		t.Errorf("User = %q, want the numeric uid", got)
	}
}
