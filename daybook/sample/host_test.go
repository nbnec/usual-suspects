package sample

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// fixtureRoot copies testdata into a temp dir so a test can swap in a second snapshot.
func fixtureRoot(t testing.TB) string {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join("testdata", "proc")
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel("testdata", p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return writeFixture(root, rel, string(b))
	})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func writeFixture(root, rel, content string) error {
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(content), 0o644)
}

func near(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.01 {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

var t0 = time.Unix(1_000_000, 0)

// First stat line: cpu 1000000 100000 500000 8000000 100000 0 200000 0 0 0
// Deltas below: user+30 nice+10 system+8 idle+40 iowait+4 irq+1 softirq+1 steal+6 guest+5.
const stat2 = "cpu  1000030 100010 500008 8000040 100004 1 200001 6 5 0\n"

func TestCPUPercentFromDeltas(t *testing.T) {
	root := fixtureRoot(t)
	h := &HostSampler{Root: root}
	first, err := h.Sample(t0)
	if err != nil {
		t.Fatal(err)
	}
	if first.CPU != (CPUPct{}) {
		t.Fatalf("first call CPU = %+v, want zeros", first.CPU)
	}
	if err := writeFixture(root, "proc/stat", stat2); err != nil {
		t.Fatal(err)
	}
	got, err := h.Sample(t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	c := got.CPU
	near(t, "user", c.User, 40) // user+nice; guest not double counted
	near(t, "system", c.System, 10)
	near(t, "iowait", c.IOWait, 4)
	near(t, "steal", c.Steal, 6)
	near(t, "idle", c.Idle, 40)
	near(t, "sum", c.User+c.System+c.IOWait+c.Steal+c.Idle, 100)
	if want := uint64(1000030 + 100010 + 500008 + 1 + 200001); h.BusyTicks() != want {
		t.Errorf("BusyTicks = %d, want %d", h.BusyTicks(), want)
	}
}

func TestMemFromMeminfo(t *testing.T) {
	h := &HostSampler{Root: "testdata"}
	got, err := h.Sample(t0)
	if err != nil {
		t.Fatal(err)
	}
	const kb = 1024
	want := Mem{
		Used:      (8000000 - 6000000) * kb,
		Cache:     (100000 + 4000000 + 600000) * kb, // Buffers + Cached + SReclaimable
		Available: 6000000 * kb,
		SwapUsed:  (4000000 - 2500000) * kb,
	}
	if got.Mem != want {
		t.Errorf("Mem = %+v, want %+v", got.Mem, want)
	}
}

func TestPSIAvg10AndTotals(t *testing.T) {
	root := fixtureRoot(t)
	// Fixture totals: cpu some 1000000000; mem some 100000000 full 50000000; io some 2000000000 full 1000000000.
	must := func(rel, s string) {
		if err := writeFixture(root, rel, s); err != nil {
			t.Fatal(err)
		}
	}
	must("proc/pressure/cpu", "some avg10=1.50 avg60=0.19 avg300=0.17 total=1000000000\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
	must("proc/pressure/memory", "some avg10=0.00 avg60=0.00 avg300=0.00 total=100000000\nfull avg10=0.25 avg60=0.00 avg300=0.00 total=50000000\n")
	h := &HostSampler{Root: root}
	first, err := h.Sample(t0)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "cpuSome", first.PSI.CPUSome, 1.5)
	near(t, "memFull", first.PSI.MemFull, 0.25)
	if first.PSI.CPUSomeUs != 0 {
		t.Errorf("first call CPUSomeUs = %v, want 0", first.PSI.CPUSomeUs)
	}
	must("proc/pressure/cpu", "some avg10=1.50 avg60=0.19 avg300=0.17 total=1000001000\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
	must("proc/pressure/memory", "some avg10=0.00 avg60=0.00 avg300=0.00 total=100000500\nfull avg10=0.25 avg60=0.00 avg300=0.00 total=50000500\n")
	got, err := h.Sample(t0.Add(2 * time.Second)) // 2 s apart
	if err != nil {
		t.Fatal(err)
	}
	near(t, "cpuSomeUs", got.PSI.CPUSomeUs, 500) // 1000 us / 2 s
	near(t, "memSomeUs", got.PSI.MemSomeUs, 250)
	near(t, "memFullUs", got.PSI.MemFullUs, 250)
	near(t, "ioSomeUs", got.PSI.IOSomeUs, 0)
}

func TestCounterWrapIsGap(t *testing.T) {
	root := fixtureRoot(t)
	h := &HostSampler{Root: root}
	if _, err := h.Sample(t0); err != nil {
		t.Fatal(err)
	}
	if err := writeFixture(root, "proc/stat", "cpu  1 1 1 1 1 0 1 0 0 0\n"); err != nil {
		t.Fatal(err)
	}
	got, err := h.Sample(t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if got.CPU != (CPUPct{}) {
		t.Errorf("CPU after wrap = %+v, want zeros", got.CPU)
	}
}

func TestMissingPSIFileIsBestEffort(t *testing.T) {
	root := fixtureRoot(t)
	if err := os.Remove(filepath.Join(root, "proc/pressure/memory")); err != nil {
		t.Fatal(err)
	}
	h := &HostSampler{Root: root}
	if _, err := h.Sample(t0); err != nil {
		t.Fatal(err)
	}
	if err := writeFixture(root, "proc/stat", stat2); err != nil {
		t.Fatal(err)
	}
	got, err := h.Sample(t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	near(t, "user", got.CPU.User, 40)
	if got.Mem.Available == 0 {
		t.Error("Mem not populated")
	}
	if got.PSI.MemSome != 0 || got.PSI.MemFull != 0 || got.PSI.MemSomeUs != 0 || got.PSI.MemFullUs != 0 {
		t.Errorf("memory PSI = %+v, want zeros", got.PSI)
	}
}

func TestPSIResetIsGap(t *testing.T) {
	root := fixtureRoot(t)
	h := &HostSampler{Root: root}
	if _, err := h.Sample(t0); err != nil {
		t.Fatal(err)
	}
	if err := writeFixture(root, "proc/pressure/cpu", "some avg10=1.00 avg60=0 avg300=0 total=5\nfull avg10=0.00 avg60=0 avg300=0 total=0\n"); err != nil {
		t.Fatal(err)
	}
	got, err := h.Sample(t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if got.PSI.CPUSomeUs != 0 {
		t.Errorf("CPUSomeUs after reset = %v, want 0", got.PSI.CPUSomeUs)
	}
	near(t, "cpuSome", got.PSI.CPUSome, 1)
}

func TestNCPUFromStat(t *testing.T) {
	root := fixtureRoot(t)
	h := &HostSampler{Root: root}
	got, err := h.Sample(t0)
	if err != nil || got.NCPU != 1 {
		t.Fatalf("NCPU = %d, %v; want 1", got.NCPU, err)
	}
	stat := "cpu  1 1 1 1 1 0 1 0 0 0\ncpu0 1 0 0 0 0 0 0 0 0 0\ncpu1 0 1 0 0 0 0 0 0 0 0\ncpu2 0 0 1 0 0 0 0 0 0 0\ncpu3 0 0 0 1 0 0 0 0 0 0\nintr 5\nctxt 7\ncpus 9\n"
	if err := writeFixture(root, "proc/stat", stat); err != nil {
		t.Fatal(err)
	}
	if got, _ = h.Sample(t0.Add(time.Second)); got.NCPU != 4 {
		t.Fatalf("NCPU = %d, want 4", got.NCPU)
	}
}

func statCores(rows ...string) string {
	s := "cpu  1 1 1 1 1 0 1 0 0 0\n"
	for i, r := range rows {
		s += "cpu" + strconv.Itoa(i) + " " + r + "\n"
	}
	return s + "intr 5\n"
}

func TestHostPerCore(t *testing.T) {
	root := fixtureRoot(t)
	h := &HostSampler{Root: root}
	step := func(stat string) Host {
		t.Helper()
		if err := writeFixture(root, "proc/stat", stat); err != nil {
			t.Fatal(err)
		}
		got, err := h.Sample(t0)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// user nice system idle iowait irq softirq steal
	base4 := statCores("0 0 0 0 0 0 0 0", "0 0 0 0 0 0 0 0", "0 0 0 0 0 0 0 0", "0 0 0 0 0 0 0 0")
	if got := step(base4); got.Cores != nil {
		t.Fatalf("first read Cores = %v, want nil", got.Cores)
	}
	got := step(statCores(
		"30 10 8 40 4 1 1 6", // total 100
		"0 0 0 100 0 0 0 0",  // idle
		"20 0 0 0 0 0 0 0",   // all user
		"0 0 5 0 10 0 5 80")) // steal heavy
	if len(got.Cores) != 4 {
		t.Fatalf("Cores = %v", got.Cores)
	}
	c0 := got.Cores[0]
	near(t, "c0 user", c0.User, 40) // user+nice
	near(t, "c0 system", c0.System, 10)
	near(t, "c0 iowait", c0.IOWait, 4)
	near(t, "c0 steal", c0.Steal, 6)
	if got.Cores[1] != (CoreCPU{}) {
		t.Errorf("idle core = %+v", got.Cores[1])
	}
	near(t, "c2 user", got.Cores[2].User, 100)
	c3 := got.Cores[3]
	near(t, "c3 system", c3.System, 10) // system+irq+softirq
	near(t, "c3 iowait", c3.IOWait, 10)
	near(t, "c3 steal", c3.Steal, 80)

	// a counter going backwards on one core: nil, and the next read starts over
	back := statCores("30 10 8 40 4 1 1 6", "0 0 0 100 0 0 0 0", "19 0 0 0 0 0 0 0", "0 0 5 0 10 0 5 80")
	if got := step(back); got.Cores != nil {
		t.Errorf("backwards counter: Cores = %v, want nil", got.Cores)
	}
	if got := step(statCores("31 10 8 40 4 1 1 6", "0 0 0 100 0 0 0 0", "19 0 0 1 0 0 0 0", "0 0 5 0 10 0 5 80")); len(got.Cores) != 4 {
		t.Errorf("after reset: Cores = %v", got.Cores)
	}
	// a changed core count: nil
	if got := step(statCores("31 10 8 40 4 1 1 6", "0 0 0 100 0 0 0 0")); got.Cores != nil {
		t.Errorf("core count change: Cores = %v, want nil", got.Cores)
	}
}

// BenchmarkHostSample: one Sample over a 16-core /proc/stat. 64 fixture roots with rising counters are cycled, so
// nearly every call does the full delta maths (one in 64 hits the wrap back to the first root: a gap).
func BenchmarkHostSample(b *testing.B) {
	const nroots = 64
	roots := make([]string, nroots)
	for r := range roots {
		roots[r] = fixtureRoot(b)
		stat := "cpu  1 1 1 1 1 0 1 0 0 0\n"
		for c := range 16 {
			k := (r + 1) * (c + 3) * 7
			stat += fmt.Sprintf("cpu%d %d %d %d %d %d %d %d %d 0 0\n", c, 10*k, k, 3*k, 50*k, k, k, k, k/2)
		}
		if err := writeFixture(roots[r], "proc/stat", stat+"intr 5\n"); err != nil {
			b.Fatal(err)
		}
	}
	h := &HostSampler{Root: roots[0]}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		h.Root = roots[i%nroots]
		if _, err := h.Sample(t0); err != nil {
			b.Fatal(err)
		}
		i++
	}
}
