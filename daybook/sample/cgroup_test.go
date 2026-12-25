package sample

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const dockerID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type cgFix struct {
	root, proc string
}

func newCgFix(t *testing.T) cgFix {
	d := t.TempDir()
	return cgFix{filepath.Join(d, "cg"), filepath.Join(d, "proc")}
}

func (f cgFix) write(t *testing.T, rel, s string) {
	t.Helper()
	p := filepath.Join(f.root, "system.slice", rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f cgFix) comm(t *testing.T, pid int, name string) {
	t.Helper()
	p := filepath.Join(f.proc, strconv.Itoa(pid), "comm")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// snapshot writes one cgroup dir with the given counters (the server file formats).
func (f cgFix) snapshot(t *testing.T, leaf string, usage, periods, throttled, rb, wb, psiTotal uint64) {
	u := func(v uint64) string { return strconv.FormatUint(v, 10) }
	f.write(t, leaf+"/cpu.stat", "usage_usec "+u(usage)+"\nuser_usec 1\nnr_periods "+u(periods)+"\nnr_throttled "+u(throttled)+"\nthrottled_usec 0\n")
	f.write(t, leaf+"/memory.stat", "anon 3833856\nfile 11169792\nkernel 1\n")
	f.write(t, leaf+"/io.stat", "8:0 rbytes="+u(rb)+" wbytes="+u(wb)+" rios=1 wios=1 dbytes=0 dios=0\n8:16 rbytes=100 wbytes=200 rios=1 wios=1\n")
	f.write(t, leaf+"/cpu.pressure", "some avg10=1.50 avg60=0.00 avg300=0.00 total="+u(psiTotal)+"\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
	f.write(t, leaf+"/cgroup.procs", "300\n200\n")
}

func (f cgFix) sampler() *CgroupSampler {
	return &CgroupSampler{Root: f.root, ProcRoot: f.proc}
}

func TestCgroupCPUAndIORates(t *testing.T) {
	f := newCgFix(t)
	scope := "docker-" + dockerID + ".scope"
	f.comm(t, 200, "jellyfin")
	f.snapshot(t, scope, 1_000_000, 100, 10, 1000, 2000, 1_000_000)
	s := f.sampler()
	t0 := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	if _, err := s.Sample(t0); err != nil {
		t.Fatal(err)
	}
	// io.stat sums two devices (+100/+200 constant), so deltas come from dev 8:0
	f.snapshot(t, scope, 1_500_000, 200, 60, 3000, 5000, 1_250_000)
	got, err := s.Sample(t0.Add(time.Second))
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v err %v", got, err)
	}
	g := got[0]
	if g.CPU != 50 || g.IORead != 2000 || g.IOWrite != 3000 || g.ThrottledPct != 50 {
		t.Errorf("rates wrong: %+v", g)
	}
	if g.MemAnon != 3833856 || g.MemFile != 11169792 {
		t.Errorf("mem wrong: %+v", g)
	}
	if g.PSI.CPUSome != 1.5 || g.PSI.CPUSomeUs != 250000 {
		t.Errorf("psi wrong: %+v", g.PSI)
	}
}

func TestCgroupNamedByLowestPIDComm(t *testing.T) {
	f := newCgFix(t)
	scope := "docker-" + dockerID + ".scope"
	f.comm(t, 200, "jellyfin")
	f.comm(t, 300, "other")
	f.snapshot(t, scope, 1, 1, 0, 1, 1, 1)
	s := f.sampler()
	got, err := s.Sample(time.Now())
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v err %v", got, err)
	}
	if got[0].ID != scope || got[0].Name != "jellyfin" || got[0].Kind != "container" {
		t.Fatalf("got %+v", got)
	}
	if n, k, ok := s.NameOf(scope); !ok || n != "jellyfin" || k != "container" {
		t.Errorf("NameOf = %q %q %v", n, k, ok)
	}
	// cached: a changed comm does not re-resolve
	f.comm(t, 200, "renamed")
	got, err = s.Sample(time.Now())
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v err %v", got, err)
	}
	if got[0].Name != "jellyfin" {
		t.Errorf("name not cached: %q", got[0].Name)
	}
}

func TestServiceNamedByUnit(t *testing.T) {
	f := newCgFix(t)
	f.snapshot(t, "server-backup.service", 1, 1, 0, 1, 1, 1)
	f.snapshot(t, "cron.service", 1, 1, 0, 1, 1, 1)
	f.write(t, "foo.mount/cpu.stat", "usage_usec 1\n")
	f.write(t, "cgroup.procs", "")
	s := f.sampler()
	got, err := s.Sample(time.Now())
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v err %v", got, err)
	}
	if got[0].Name != "cron" || got[1].Name != "server-backup" || got[0].Kind != "service" {
		t.Errorf("got %+v", got)
	}
	if n, k, ok := s.NameOf("cron.service"); !ok || n != "cron" || k != "service" {
		t.Errorf("NameOf = %q %q %v", n, k, ok)
	}
	if _, _, ok := s.NameOf("nope.service"); ok {
		t.Error("unknown leaf resolved")
	}
}

func TestCgroupRestartIsGap(t *testing.T) {
	f := newCgFix(t)
	f.snapshot(t, "a.service", 5_000_000, 100, 50, 9000, 9000, 5_000_000)
	s := f.sampler()
	t0 := time.Now()
	if _, err := s.Sample(t0); err != nil {
		t.Fatal(err)
	}
	f.snapshot(t, "a.service", 1000, 10, 5, 100, 100, 10)
	got, err := s.Sample(t0.Add(time.Second))
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v err %v", got, err)
	}
	g := got[0]
	if g.CPU != 0 || g.IORead != 0 || g.IOWrite != 0 || g.ThrottledPct != 0 || g.PSI.CPUSomeUs != 0 {
		t.Errorf("expected gap, got %+v", g)
	}
}

func TestVanishedCgroupDropped(t *testing.T) {
	f := newCgFix(t)
	f.snapshot(t, "a.service", 1, 1, 0, 1, 1, 1)
	f.snapshot(t, "b.service", 1, 1, 0, 1, 1, 1)
	// b vanished mid-read: directory exists but its stat files are gone
	if err := os.Remove(filepath.Join(f.root, "system.slice", "b.service", "cpu.stat")); err != nil {
		t.Fatal(err)
	}
	got, err := f.sampler().Sample(time.Now())
	if err != nil || len(got) != 1 || got[0].Name != "a" {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func id64(c string) string { return strings.Repeat(c, 64) }

func (f cgFix) container(t *testing.T, c string, pids map[int]string) string {
	leaf := "docker-" + id64(c) + ".scope"
	f.snapshot(t, leaf, 1, 1, 0, 1, 1, 1)
	procs := ""
	for p, name := range pids {
		procs += strconv.Itoa(p) + "\n"
		f.comm(t, p, name)
	}
	f.write(t, leaf+"/cgroup.procs", procs)
	return leaf
}

func sample1(t *testing.T, s *CgroupSampler, at time.Time, n int) []Cgroup {
	t.Helper()
	got, err := s.Sample(at)
	if err != nil || len(got) != n {
		t.Fatalf("got %+v err %v", got, err)
	}
	return got
}

func TestInitShimSkippedInHeuristic(t *testing.T) {
	f := newCgFix(t)
	f.container(t, "a", map[int]string{10: "tini", 11: "gonic"})
	f.container(t, "b", map[int]string{20: "tini", 21: "node"})
	got := sample1(t, f.sampler(), time.Now(), 2)
	if got[0].Name != "gonic" || got[1].Name != "node" {
		t.Errorf("got %q %q", got[0].Name, got[1].Name)
	}
}

func TestAllInitUsesLowestPID(t *testing.T) {
	f := newCgFix(t)
	f.container(t, "a", map[int]string{10: "tini", 11: "sh"})
	if got := sample1(t, f.sampler(), time.Now(), 1); got[0].Name != "tini" {
		t.Errorf("got %q", got[0].Name)
	}
}

func TestNamesFileOverridesAndMtimeInvalidates(t *testing.T) {
	f := newCgFix(t)
	leaf := f.container(t, "a", map[int]string{10: "tini", 11: "gonic"})
	nf := filepath.Join(t.TempDir(), "containers.json")
	s := f.sampler()
	s.NamesFile = nf // missing file is not an error
	t0 := time.Now()
	if got := sample1(t, s, t0, 1); got[0].Name != "gonic" {
		t.Fatalf("got %q", got[0].Name)
	}
	write := func(body string, mod time.Time) {
		if err := os.WriteFile(nf, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(nf, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"`+id64("a")+`":"music"}`, t0.Add(time.Hour))
	if got := sample1(t, s, t0, 1); got[0].Name != "music" {
		t.Fatalf("file ignored: %q", got[0].Name)
	}
	write(`{"`+id64("a")+`":"music2"}`, t0.Add(3*time.Hour))
	if got := sample1(t, s, t0, 1); got[0].Name != "music2" {
		t.Fatalf("mtime change not picked up: %q", got[0].Name)
	}
	// invalid file: no names, no error
	write(`not json`, t0.Add(4*time.Hour))
	if got := sample1(t, s, t0, 1); got[0].Name != "gonic" {
		t.Fatalf("invalid file: %q", got[0].Name)
	}
	if n, _, ok := s.NameOf(leaf); !ok || n != "gonic" {
		t.Errorf("NameOf = %q %v", n, ok)
	}
}

func TestDuplicateNameGetsStableSuffix(t *testing.T) {
	f := newCgFix(t)
	f.container(t, "a", map[int]string{10: "node"})
	lb := f.container(t, "b", map[int]string{20: "node"})
	s := f.sampler()
	for i := 0; i < 2; i++ {
		got := sample1(t, s, time.Now(), 2)
		if got[0].Name != "node" || got[1].Name != "node-bbbbbb" || got[1].ID != lb {
			t.Fatalf("tick %d: %+v", i, got)
		}
	}
	// a third, smaller leaf must not flip the already-suffixed one
	f.container(t, "0", map[int]string{30: "node"})
	got := sample1(t, s, time.Now(), 3)
	for _, g := range got {
		if g.ID == lb && g.Name != "node-bbbbbb" {
			t.Errorf("suffix flipped: %+v", got)
		}
	}
}

func TestFallbackNameRetried(t *testing.T) {
	f := newCgFix(t)
	leaf := f.container(t, "a", map[int]string{10: "gonic"})
	f.write(t, leaf+"/cgroup.procs", "") // no process yet
	s := f.sampler()
	if got := sample1(t, s, time.Now(), 1); got[0].Name != id64("a")[:12] {
		t.Fatalf("fallback: %q", got[0].Name)
	}
	f.write(t, leaf+"/cgroup.procs", "10\n")
	if got := sample1(t, s, time.Now(), 1); got[0].Name != "gonic" {
		t.Errorf("not retried: %q", got[0].Name)
	}
}

func TestPSIFailedReadIsNotASpike(t *testing.T) {
	f := newCgFix(t)
	f.snapshot(t, "a.service", 1, 1, 0, 1, 1, 5_000_000)
	s := f.sampler()
	t0 := time.Now()
	sample1(t, s, t0, 1)
	pf := filepath.Join(f.root, "system.slice", "a.service", "cpu.pressure")
	if err := os.Remove(pf); err != nil {
		t.Fatal(err)
	}
	sample1(t, s, t0.Add(time.Second), 1)
	f.snapshot(t, "a.service", 1, 1, 0, 1, 1, 5_100_000)
	got := sample1(t, s, t0.Add(2*time.Second), 1)
	if got[0].PSI.CPUSomeUs != 50000 {
		t.Errorf("CPUSomeUs = %v, want 50000", got[0].PSI.CPUSomeUs)
	}
}

// writeUser writes a user.slice file; a user slice has no io.stat.
func (f cgFix) writeUser(t *testing.T, rel, s string) {
	t.Helper()
	p := filepath.Join(f.root, "user.slice", rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f cgFix) userSlice(t *testing.T, uid string, usage uint64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(f.root, "system.slice"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.writeUser(t, "user-"+uid+".slice/cpu.stat", "usage_usec "+strconv.FormatUint(usage, 10)+"\nnr_periods 0\nnr_throttled 0\n")
	f.writeUser(t, "user-"+uid+".slice/memory.stat", "anon 100\nfile 200\n")
}

func userSampler(f cgFix, names map[string]string) *CgroupSampler {
	s := f.sampler()
	s.Users = &UserNames{Passwd: filepath.Join(f.root, "passwd"), Lookup: func(uid string) (string, bool) {
		n, ok := names[uid]
		return n, ok
	}}
	return s
}

func cgByName(gs []Cgroup) map[string]Cgroup {
	m := map[string]Cgroup{}
	for _, g := range gs {
		m[g.Name] = g
	}
	return m
}

func TestCgroupUserSlices(t *testing.T) {
	f := newCgFix(t)
	f.snapshot(t, "a.service", 1, 1, 0, 1, 1, 1)
	f.userSlice(t, "1000", 1_000_000)
	f.userSlice(t, "1001", 1_000_000)
	f.writeUser(t, "user-1000.slice/session-c1.scope/cpu.stat", "usage_usec 1\n")
	s := userSampler(f, map[string]string{"1000": "alice", "1001": "bob"})
	t0 := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	sample1(t, s, t0, 3)
	f.userSlice(t, "1000", 1_500_000)
	m := cgByName(sample1(t, s, t0.Add(time.Second), 3))
	a, b := m["alice (user)"], m["bob (user)"]
	if a.CPU != 50 || a.Kind != "user" || !a.NoIO || a.ID != "user-1000.slice" {
		t.Errorf("alice: %+v", a)
	}
	if b.Kind != "user" || !b.NoIO {
		t.Errorf("bob: %+v", b)
	}
	if svc := m["a"]; svc.NoIO || svc.Kind != "service" {
		t.Errorf("service: %+v", svc)
	}
	if n, k, ok := s.NameOf("user-1000.slice"); n != "alice (user)" || k != "user" || !ok {
		t.Errorf("NameOf = %q %q %v", n, k, ok)
	}
}

func TestCgroupIOStatLateAppear(t *testing.T) {
	f := newCgFix(t)
	f.snapshot(t, "a.service", 1, 1, 0, 0, 0, 1)
	rm := func() {
		if err := os.Remove(filepath.Join(f.root, "system.slice", "a.service", "io.stat")); err != nil {
			t.Fatal(err)
		}
	}
	rm()
	s := f.sampler()
	t0 := time.Now()
	for i := 0; i < 2; i++ {
		if g := sample1(t, s, t0.Add(time.Duration(i)*time.Second), 1)[0]; !g.NoIO {
			t.Errorf("tick %d: NoIO = false", i+1)
		}
	}
	f.snapshot(t, "a.service", 1, 1, 0, 1_000_000_000, 0, 1)
	if g := sample1(t, s, t0.Add(2*time.Second), 1)[0]; g.NoIO || g.IORead != 0 {
		t.Errorf("tick 3: %+v", g)
	}
	f.snapshot(t, "a.service", 1, 1, 0, 1_000_001_000, 0, 1)
	if g := sample1(t, s, t0.Add(3*time.Second), 1)[0]; g.NoIO || g.IORead != 1000 {
		t.Errorf("tick 4: %+v", g)
	}
}

func TestCgroupUserLookupFailure(t *testing.T) {
	f := newCgFix(t)
	f.userSlice(t, "1003", 1)
	f.userSlice(t, "1004", 1)
	got := sample1(t, userSampler(f, map[string]string{"1004": "first.last"}), time.Now(), 2)
	if got[0].Name != "1003 (user)" || got[1].Name != "first.last (user)" {
		t.Errorf("names: %+v", got)
	}
}

func TestCgroupUserSliceVanishes(t *testing.T) {
	f := newCgFix(t)
	f.userSlice(t, "1000", 1)
	f.userSlice(t, "1001", 1)
	if err := os.Remove(filepath.Join(f.root, "user.slice", "user-1000.slice", "cpu.stat")); err != nil {
		t.Fatal(err)
	}
	got := sample1(t, userSampler(f, map[string]string{"1000": "alice", "1001": "bob"}), time.Now(), 1)
	if got[0].Name != "bob (user)" {
		t.Errorf("got %+v", got)
	}
}

func TestCgroupUserSliceUnreadable(t *testing.T) {
	f := newCgFix(t)
	f.snapshot(t, "a.service", 1, 1, 0, 1, 1, 1)
	got, err := f.sampler().Sample(time.Now()) // no user.slice: nothing added, no error
	if err != nil || len(got) != 1 {
		t.Fatalf("missing user.slice: %+v %v", got, err)
	}
	if runtime.GOOS == "windows" { // ReadDir on a file reports not-exist there; the Linux gate covers this half
		t.Log("regular-file half runs on Linux only")
		return
	}
	if err := os.WriteFile(filepath.Join(f.root, "user.slice"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = f.sampler().Sample(time.Now())
	if err == nil || len(got) != 1 {
		t.Fatalf("unreadable user.slice: %+v %v", got, err)
	}
}

func TestCgroupUserClashSuffix(t *testing.T) {
	f := newCgFix(t)
	f.userSlice(t, "1000", 1)
	f.userSlice(t, "1001", 1)
	got := sample1(t, userSampler(f, map[string]string{"1000": "x", "1001": "x"}), time.Now(), 2)
	if got[0].Name != "x (user)" || got[1].Name != "x (user)-1001" {
		t.Errorf("names: %+v", got)
	}
}

// A user's name follows a passwd change: the cached name is resolved again when the file's mtime moves.
func TestCgroupUserNameFollowsPasswd(t *testing.T) {
	f := newCgFix(t)
	f.userSlice(t, "1000", 1)
	pw := filepath.Join(f.root, "passwd")
	if err := os.WriteFile(pw, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	name := "alice"
	s := f.sampler()
	s.Users = &UserNames{Passwd: pw, Lookup: func(string) (string, bool) { return name, true }}
	t0 := time.Now()
	if g := sample1(t, s, t0, 1)[0]; g.Name != "alice (user)" {
		t.Fatalf("first: %+v", g)
	}
	name = "alice2"
	later := t0.Add(time.Hour)
	if err := os.Chtimes(pw, later, later); err != nil {
		t.Fatal(err)
	}
	if g := sample1(t, s, t0.Add(time.Second), 1)[0]; g.Name != "alice2 (user)" {
		t.Errorf("after passwd change: %+v", g)
	}
}

func TestCgroupPasswdChangeSurvivesFailedSystemSliceRead(t *testing.T) {
	f := newCgFix(t)
	f.userSlice(t, "1000", 1)
	pw := filepath.Join(f.root, "passwd")
	if err := os.WriteFile(pw, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	name := "alice"
	s := f.sampler()
	s.Users = &UserNames{Passwd: pw, Lookup: func(string) (string, bool) { return name, true }}
	t0 := time.Now()
	if g := sample1(t, s, t0, 1)[0]; g.Name != "alice (user)" {
		t.Fatalf("first: %+v", g)
	}
	name = "alice2"
	later := t0.Add(time.Hour)
	if err := os.Chtimes(pw, later, later); err != nil {
		t.Fatal(err)
	}
	sys := filepath.Join(f.root, "system.slice")
	moved := sys + ".gone"
	if err := os.Rename(sys, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sample(t0.Add(time.Second)); err == nil {
		t.Fatal("want an error while system.slice is missing")
	}
	if err := os.Rename(moved, sys); err != nil {
		t.Fatal(err)
	}
	if g := sample1(t, s, t0.Add(2*time.Second), 1)[0]; g.Name != "alice2 (user)" {
		t.Errorf("passwd change lost across a failed read: %+v", g)
	}
}
