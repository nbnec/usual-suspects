//go:build windows

package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"daybook/capctl"
	"daybook/memlock"
	"daybook/sample"
)

// cpuSeconds returns a process's CPU time from its cycle count (sample.ProcessCycles / sample.CycleHz). Kernel+user
// times are charged per clock tick and, under the hard cap, miss most throttled bursts (3 s at cpu_rate 31 read as
// 0.016 core-s; the cycles say ~0.15).
func cpuSeconds(h windows.Handle) float64 {
	c, err := sample.ProcessCycles(h)
	if err != nil || sample.CycleHz() <= 0 {
		return -1
	}
	return float64(c) / sample.CycleHz()
}

// tickSeconds returns a process's kernel+user CPU time as GetProcessTimes reports it.
func tickSeconds(h windows.Handle) float64 {
	var c, e, k, u windows.Filetime
	if windows.GetProcessTimes(h, &c, &e, &k, &u) != nil {
		return -1
	}
	ft := func(f windows.Filetime) float64 {
		return float64(uint64(f.HighDateTime)<<32|uint64(f.LowDateTime)) / 1e7
	}
	return ft(k) + ft(u)
}

// spin keeps 8 goroutines busy for d.
func spin(d time.Duration) {
	end := time.Now().Add(d)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for time.Now().Before(end) {
			}
		})
	}
	wg.Wait()
}

// TestHelperSpin is the child of TestApplyLimitsCapsBusyLoop: capped at cpu_rate 31, it spins 8 goroutines for 3 s
// and prints that phase's CPU time. A 1-s spin comes first: the cap lets the first scheduling interval run a burst
// (~0.06-0.08 core-s measured), a start-up cost rather than the steady cap.
func TestHelperSpin(t *testing.T) {
	if os.Getenv("DAYBOOK_HELPER_SPIN") == "" {
		t.Skip("helper process only")
	}
	sample.CycleHz() // calibrated before the cap
	if st, _, err := applyLimits(Config{CPURate: 31, MemLimitMB: 200}); err != nil {
		fmt.Println("ERR", st)
		os.Exit(3)
	}
	me := windows.CurrentProcess()
	w0 := cpuSeconds(me)
	spin(time.Second)
	c0, t0 := cpuSeconds(me), tickSeconds(me)
	spin(3 * time.Second)
	fmt.Printf("CPU %.4f ticks %.4f warm-up %.4f\n", cpuSeconds(me)-c0, tickSeconds(me)-t0, c0-w0)
	os.Exit(0)
}

// CpuRate counts against all 16 CPUs: 31 is 5 % of one core, so 3 s of spinning gets ~0.15 core-s
// (a per-core reading would allow ~0.01, no cap ~24). The cap overshoots by a varying amount: 0.17-0.30 core-s
// measured on different runs of the same day, so the band's top is 0.40, not 0.20.
// Refused nesting is a failure, never a skip.
func TestApplyLimitsCapsBusyLoop(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperSpin$")
	cmd.Env = append(os.Environ(), "DAYBOOK_HELPER_SPIN=1")
	out, err := cmd.CombinedOutput()
	s := string(out)
	i := strings.Index(s, "CPU ")
	if err != nil || i < 0 {
		t.Fatalf("helper: %v\n%s", err, s)
	}
	cpu, err := strconv.ParseFloat(strings.Fields(s[i+4:])[0], 64)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("8 goroutines for 3 s at cpu_rate 31: %.3f core-s (%s)", cpu, strings.TrimSpace(strings.SplitN(s[i:], "\n", 2)[0]))
	if cpu < 0.10 || cpu > 0.40 {
		t.Fatalf("%.3f core-s, want 0.10-0.40", cpu)
	}
}

// TestStartupCPUSeconds: process start to the first frame costs <= 0.15 CPU-s (the store opens an empty directory,
// so its Open cost is ~0). The first frame does not wait for the sat and NVML slots; the cost until they have
// answered too (PDH open with ~880 GPU-engine instances, NVML init; 0.33-0.39 CPU-s measured, almost all PDH open)
// must stay <= 0.5 CPU-s (mask regex compilation adds about 15 ms: ready median 0.388 before it, 0.403 with it).
func TestStartupCPUSeconds(t *testing.T) {
	sample.CycleHz()
	cmd, _, sc := startService(t, 10000)
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	f := nextFrame(t, sc)
	first := cpuSeconds(h)
	t.Logf("first frame: %.3f CPU-s (GetProcessTimes %.3f)", first, tickSeconds(h))
	for deadline := time.Now().Add(10 * time.Second); f.Win == nil || f.Win.SatState != "ok" || strings.Contains(f.Win.GPUState, "pending"); {
		if time.Now().After(deadline) {
			t.Fatalf("no complete frame in 10 s: %+v", f.Win)
		}
		f = nextFrame(t, sc)
	}
	ready := cpuSeconds(h)
	t.Logf("frame %d, all slots answered (gpu %q): %.3f CPU-s", f.Seq, f.Win.GPUState, ready)
	if first < 0 || first > 0.15 {
		t.Fatalf("%.3f CPU-s to the first frame, want <= 0.15", first)
	}
	if ready > 0.5 {
		t.Fatalf("%.3f CPU-s to full readiness, want <= 0.5", ready)
	}
}

// TestRaisePriorityAboveNormal: Task Scheduler starts the collector below normal, where a saturated machine kept it waiting
// seconds per tick. A child inherits a below-normal class, so the test drops itself first, then
// expects the collector to report and hold above-normal priority.
func TestRaisePriorityAboveNormal(t *testing.T) {
	self := windows.CurrentProcess()
	was, err := windows.GetPriorityClass(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetPriorityClass(self, windows.BELOW_NORMAL_PRIORITY_CLASS); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.SetPriorityClass(self, was) })
	cmd, _, sc := startService(t, 10000)
	if f := nextFrame(t, sc); !strings.HasSuffix(f.Self.Limits, ", priority above normal") {
		t.Fatalf("self.limits %q", f.Self.Limits)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if c, err := windows.GetPriorityClass(h); err != nil || c != windows.ABOVE_NORMAL_PRIORITY_CLASS {
		t.Fatalf("child class %#x (%v), want above normal %#x", c, err, windows.ABOVE_NORMAL_PRIORITY_CLASS)
	}
}

// TestHelperPin is the child of the working-set tests (a floor pinned in the test runner would stay there): it applies
// limits with DAYBOOK_HELPER_PIN's "mem_limit_mb ws_min_mb mem_lock_mb", then prints the limits string and the process's
// working-set minimum, maximum and flags.
func TestHelperPin(t *testing.T) {
	arg := os.Getenv("DAYBOOK_HELPER_PIN")
	if arg == "" {
		t.Skip("helper process only")
	}
	var mem, ws, lock int
	fmt.Sscan(arg, &mem, &ws, &lock)
	st, _, _ := applyLimits(Config{CPURate: 10000, MemLimitMB: mem, WSMinMB: ws, MemLockMB: lock}) // 10000: the whole machine, no throttling
	var lo, hi uintptr
	var flags uint32
	windows.GetProcessWorkingSetSizeEx(windows.CurrentProcess(), &lo, &hi, &flags)
	fmt.Printf("LIMITS %s\nWS %d %d %d\n", st, lo, hi, flags)
	os.Exit(0)
}

// runPin runs TestHelperPin and returns its limits string, working-set minimum, maximum and flags.
func runPin(t *testing.T, memMB, wsMB, lockMB int) (limits string, minWS, maxWS uintptr, flags uint32) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperPin$")
	cmd.Env = append(os.Environ(), fmt.Sprintf("DAYBOOK_HELPER_PIN=%d %d %d", memMB, wsMB, lockMB))
	out, err := cmd.CombinedOutput()
	s := string(out)
	i, j := strings.Index(s, "LIMITS "), strings.Index(s, "\nWS ")
	if err != nil || i < 0 || j < i {
		t.Fatalf("helper: %v\n%s", err, s)
	}
	if _, err := fmt.Sscan(s[j+4:], &minWS, &maxWS, &flags); err != nil {
		t.Fatalf("helper output %q: %v", s, err)
	}
	return s[i+7 : j], minWS, maxWS, flags
}

// skipIfNoPrivilege turns a privilege failure into a reported skip; a run on the live collector then decides.
func skipIfNoPrivilege(t *testing.T, limits string) {
	t.Helper()
	if (strings.Contains(limits, "ws min failed: ") || strings.Contains(limits, "mem lock failed: ")) && strings.Contains(strings.ToLower(limits), "privilege") {
		t.Skipf("token lacks SeIncreaseWorkingSetPrivilege (or the call needs another privilege): see Task 1c's assumption (%s)", limits)
	}
}

// TestPinWorkingSetReal: a 64 MiB floor is set as a hard minimum with a soft maximum. The test token holds the privilege
// Disabled, so this also proves the enable path.
func TestPinWorkingSetReal(t *testing.T) {
	limits, lo, _, flags := runPin(t, 200, 64, 0)
	skipIfNoPrivilege(t, limits)
	t.Logf("limits %q, min %d MiB, flags %#x", limits, lo>>20, flags)
	if !strings.Contains(limits, ", ws min 64 MiB, ") {
		t.Fatalf("limits %q, want , ws min 64 MiB, ", limits)
	}
	if lo != 64<<20 || flags&windows.QUOTA_LIMITS_HARDWS_MIN_ENABLE == 0 || flags&windows.QUOTA_LIMITS_HARDWS_MAX_ENABLE != 0 {
		t.Fatalf("min %d, flags %#x: want 64 MiB, hard minimum, soft maximum", lo, flags)
	}
}

// TestPinWorkingSetShrinks: a defaulted floor (200) above 3/4 of mem_limit_mb (160 -> 120) shrinks to that figure.
func TestPinWorkingSetShrinks(t *testing.T) {
	limits, lo, _, flags := runPin(t, 160, 200, 0)
	skipIfNoPrivilege(t, limits)
	if !strings.Contains(limits, ", ws min 120 MiB, ") || lo != 120<<20 || flags&windows.QUOTA_LIMITS_HARDWS_MIN_ENABLE == 0 {
		t.Fatalf("limits %q, min %d, flags %#x: want a hard 120 MiB floor", limits, lo, flags)
	}
}

// TestPinWorkingSetTooSmall: a shrunk floor under 16 MiB is off; it returns before any API call, so no child is needed.
func TestPinWorkingSetTooSmall(t *testing.T) {
	if got, ok := pinWorkingSet(200, 20, 0); got != "ws min off: mem_limit_mb too small" || ok { // 20*3/4 = 15 < 16
		t.Fatalf("pinWorkingSet(200, 20, 0) = %q, %v", got, ok)
	}
}

// TestPinWorkingSetOff: ws_min_mb 0 makes no call: no hard minimum.
func TestPinWorkingSetOff(t *testing.T) {
	limits, _, _, flags := runPin(t, 200, 0, 0)
	if !strings.Contains(limits, ", ws min off, ") || flags&windows.QUOTA_LIMITS_HARDWS_MIN_ENABLE != 0 {
		t.Fatalf("limits %q, flags %#x", limits, flags)
	}
}

// TestPinWorkingSetFailureNoted: a floor the machine cannot give (2 TiB, inside 3/4 of a 4 TiB limit, so not shrunk) fails
// without failing the limits. A min above the max cannot be used: the floor is shrunk to 3/4 of the max first.
func TestPinWorkingSetFailureNoted(t *testing.T) {
	limits, _, _, _ := runPin(t, 4<<20, 2<<20, 0)
	t.Logf("limits %q", limits)
	if !strings.HasPrefix(limits, "limits: ok") || !strings.Contains(limits, ", ws min failed: ") {
		t.Fatalf("limits %q, want limits: ok with ws min failed", limits)
	}
}

// TestLockBudget: the budget is mem_lock_mb shrunk to mem_limit_mb + 256, and off when 0 or under 32 MiB after the shrink.
func TestLockBudget(t *testing.T) {
	for _, c := range []struct {
		lock, limit, want int
		note              string
	}{
		{384, 300, 384, ""},
		{384, 100, 356, ""},
		{20, 300, 0, "mem lock off: mem_limit_mb too small"},
		{0, 300, 0, "mem lock off"},
	} {
		if mb, note := lockBudget(Config{MemLockMB: c.lock, MemLimitMB: c.limit}); mb != c.want || note != c.note {
			t.Errorf("lockBudget(%d, %d) = %d, %q; want %d, %q", c.lock, c.limit, mb, note, c.want, c.note)
		}
	}
}

// TestLimitsFailTextNoJob: without a job there is no quota call, so a set budget is reported off.
func TestLimitsFailTextNoJob(t *testing.T) {
	if got := failText("cpu rate", errors.New("x"), Config{MemLockMB: 256}); got != "limits: failed: cpu rate: x, mem lock off: no job" {
		t.Fatalf("with a budget: %q", got)
	}
	if got := failText("cpu rate", errors.New("x"), Config{}); got != "limits: failed: cpu rate: x" {
		t.Fatalf("without a budget: %q", got)
	}
}

// TestPinWorkingSetLock: a 256 MiB budget raises the hard minimum over the 200 MiB floor to 256+32, with a soft max of min+64.
func TestPinWorkingSetLock(t *testing.T) {
	limits, lo, hi, flags := runPin(t, 300, 200, 256)
	skipIfNoPrivilege(t, limits)
	t.Logf("limits %q, min %d MiB, max %d MiB, flags %#x", limits, lo>>20, hi>>20, flags)
	if !strings.Contains(limits, ", ws min 200 MiB, mem lock 256 MiB (quota 288 MiB), ") {
		t.Fatalf("limits %q", limits)
	}
	if lo != 288<<20 || hi != 352<<20 || flags&windows.QUOTA_LIMITS_HARDWS_MIN_ENABLE == 0 || flags&windows.QUOTA_LIMITS_HARDWS_MAX_ENABLE != 0 {
		t.Fatalf("min %d, max %d, flags %#x: want 288/352 MiB, hard minimum, soft maximum", lo, hi, flags)
	}
}

// TestPinWorkingSetLockDefaultBudget: the 384-MiB default's quota minimum (416 MiB) is above the job's 300-MiB process
// memory limit; Windows must still accept it.
func TestPinWorkingSetLockDefaultBudget(t *testing.T) {
	limits, lo, hi, flags := runPin(t, 300, 200, 384)
	skipIfNoPrivilege(t, limits)
	t.Logf("limits %q, min %d MiB, max %d MiB, flags %#x", limits, lo>>20, hi>>20, flags)
	if !strings.Contains(limits, ", ws min 200 MiB, mem lock 384 MiB (quota 416 MiB), ") || lo != 416<<20 {
		t.Fatalf("limits %q, min %d", limits, lo)
	}
}

// TestPinWorkingSetLockNoFloor: with ws_min_mb 0 the lock still sets its own hard minimum.
func TestPinWorkingSetLockNoFloor(t *testing.T) {
	limits, lo, _, _ := runPin(t, 300, 0, 64)
	skipIfNoPrivilege(t, limits)
	if !strings.Contains(limits, ", ws min off, mem lock 64 MiB (quota 96 MiB), ") || lo != 96<<20 {
		t.Fatalf("limits %q, min %d", limits, lo)
	}
}

// TestPinWorkingSetLockOff: mem_lock_mb 0 is today's call, and the note takes the lock text's place.
func TestPinWorkingSetLockOff(t *testing.T) {
	limits, lo, _, _ := runPin(t, 300, 200, 0)
	skipIfNoPrivilege(t, limits)
	if !strings.Contains(limits, ", ws min 200 MiB, mem lock off, ") || lo != 200<<20 {
		t.Fatalf("limits %q, min %d", limits, lo)
	}
}

// errno is err's Windows error number: 0 for nil.
func errno(err error) uint64 {
	var e windows.Errno
	if errors.As(err, &e) {
		return uint64(e)
	}
	if err != nil {
		return math.MaxUint64
	}
	return 0
}

// TestHelperLock is the child of the lock probes: in a real job with a 64 MiB budget (quota 96 MiB, no ws_min) it runs
// DAYBOOK_HELPER_LOCK's mode and prints each step's result on its own line.
func TestHelperLock(t *testing.T) {
	mode := os.Getenv("DAYBOOK_HELPER_LOCK")
	if mode == "" {
		t.Skip("helper process only")
	}
	st, _, _ := applyLimits(Config{CPURate: 10000, MemLimitMB: 300, MemLockMB: 64})
	if !strings.Contains(st, "mem lock 64 MiB") {
		fmt.Println("ERR", st)
		os.Exit(3)
	}
	const mib = 1 << 20
	commit := func(addr, n uintptr, typ uint32) (uintptr, error) {
		return windows.VirtualAlloc(addr, n, typ, windows.PAGE_READWRITE)
	}
	switch mode {
	case "decommit":
		const n = 60 * mib // close to the 64 MiB budget, inside the 96 MiB quota
		base, err := commit(0, n, windows.MEM_COMMIT|windows.MEM_RESERVE)
		if err != nil {
			fmt.Println("ALLOC", err)
			os.Exit(3)
		}
		fmt.Println("LOCK", windows.VirtualLock(base, n))
		fmt.Println("DECOMMIT1", windows.VirtualFree(base+28*mib, 4*mib, windows.MEM_DECOMMIT))
		fmt.Println("DECOMMIT2", windows.VirtualFree(base, n, windows.MEM_DECOMMIT)) // the whole range: decommitting the hole again is legal
		if _, err := commit(base, n, windows.MEM_COMMIT); err != nil {
			fmt.Println("RECOMMIT", err)
			os.Exit(3)
		}
		// touch every page, so UNLOCK 158 means "not locked", not "not resident"; WriteProcessMemory takes the address
		// as a uintptr, which keeps vet's unsafeptr check (a release gate) clean
		one := []byte{1}
		for i := uintptr(0); i < n; i += 4096 {
			if err := windows.WriteProcessMemory(windows.CurrentProcess(), base+i, &one[0], 1, nil); err != nil {
				fmt.Println("TOUCH", err)
				os.Exit(3)
			}
		}
		fmt.Println("UNLOCK", errno(windows.VirtualUnlock(base, 4*mib)))
		fmt.Println("RELOCK", windows.VirtualLock(base, n))
		fmt.Println("RELEASE", windows.VirtualFree(base, 0, windows.MEM_RELEASE)) // MEM_RELEASE takes size 0
	case "exhaust":
		locked := 0
		for ; locked < 512; locked++ {
			p, err := commit(0, mib, windows.MEM_COMMIT|windows.MEM_RESERVE)
			if err != nil {
				fmt.Println("ALLOC", err)
				os.Exit(0)
			}
			if err := windows.VirtualLock(p, mib); err != nil {
				fmt.Println("LOCKED", locked, "ERR", errno(err))
				os.Exit(0)
			}
		}
		fmt.Println("LOCKED", locked, "ERR", 0)
	}
	os.Exit(0)
}

// runLock runs TestHelperLock in mode and returns its output lines; a privilege failure in its quota call is a skip.
func runLock(t *testing.T, mode string) []string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperLock$")
	cmd.Env = append(os.Environ(), "DAYBOOK_HELPER_LOCK="+mode)
	out, err := cmd.CombinedOutput()
	s := string(out)
	t.Logf("child (%s):\n%s", mode, s)
	skipIfNoPrivilege(t, s)
	if err != nil {
		t.Fatalf("helper: %v\n%s", err, s)
	}
	return strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
}

// TestDecommitReleasesLock (kill test): the Go runtime decommits heap pages that the sweep locked, so
// VirtualFree(MEM_DECOMMIT) must succeed on a locked range (the runtime throws on a failed decommit), release the lock
// (an unlock then says ERROR_NOT_LOCKED) and give the quota back (the whole range locks again).
func TestDecommitReleasesLock(t *testing.T) {
	lines := runLock(t, "decommit")
	for _, want := range []string{"LOCK <nil>", "DECOMMIT1 <nil>", "DECOMMIT2 <nil>", "UNLOCK 158", "RELOCK <nil>", "RELEASE <nil>"} {
		if !slices.Contains(lines, want) {
			t.Errorf("KILL RULE: the child did not print %q", want)
		}
	}
}

// TestLockQuotaExhaustion (kill test): a full quota fails with ERROR_WORKING_SET_QUOTA (1453), and the whole 64 MiB
// budget is lockable within the quota's 32 MiB headroom.
func TestLockQuotaExhaustion(t *testing.T) {
	var locked int
	var code uint64
	for _, l := range runLock(t, "exhaust") {
		if strings.HasPrefix(l, "ALLOC ") {
			t.Fatalf("VirtualAlloc failed before the quota (the job's commit limit?): %s", l)
		}
		if strings.HasPrefix(l, "LOCKED ") {
			if _, err := fmt.Sscanf(l, "LOCKED %d ERR %d", &locked, &code); err != nil {
				t.Fatalf("%q: %v", l, err)
			}
			t.Logf("locked %d MiB, errno %d, measured overhead %d MiB of the 96 MiB quota", locked, code, 96-locked)
			if code != 1453 {
				t.Errorf("KILL RULE: errno %d, want 1453 (ERROR_WORKING_SET_QUOTA)", code)
			}
			if locked < 64 {
				t.Errorf("KILL RULE: locked %d MiB, want >= 64 (the budget within the 32 MiB headroom)", locked)
			}
			return
		}
	}
	t.Fatal("no LOCKED line")
}

// TestHelperImageShare is the child of TestImageShare, so the figures are a real process's DLL set: it loads NVML, takes
// one WinSat and one WinProcSampler sample as prodDeps does, raises its own quota and runs one memlock pass with a
// 1024-MiB budget. prodDeps loads more samplers, so ImageMB is a lower bound.
func TestHelperImageShare(t *testing.T) {
	if os.Getenv("DAYBOOK_HELPER_IMAGESHARE") == "" {
		t.Skip("helper process only")
	}
	nv := "no nvml.dll"
	if p := defaultConfig().NVMLPath; fileExists(p) {
		_, nv = (&sample.NVML{Path: p}).Sample(time.Now(), sample.NVMLGate{Known: true, Load: 1}) // Known forces the load
	}
	sh := &sample.WinShared{}
	_, satErr := (&sample.WinSat{Shared: sh}).Sample(time.Now())
	ps := &sample.WinProcSampler{N: 20, Snap: sample.WinSnap, Open: sample.NewWinOpen(), Shared: sh}
	_, _, _, _, procErr := ps.Sample(time.Now(), 0)
	enableWorkingSetPrivilege()
	if err := windows.SetProcessWorkingSetSizeEx(windows.CurrentProcess(), 1056<<20, 1120<<20,
		windows.QUOTA_LIMITS_HARDWS_MIN_ENABLE|windows.QUOTA_LIMITS_HARDWS_MAX_DISABLE); err != nil {
		fmt.Println("QUOTA", err)
		os.Exit(0)
	}
	s := memlock.NewWin(1024)
	for !s.Slice(time.Second) {
	}
	p, _ := s.Last()
	fmt.Printf("IMAGE %d LOCKED %d FAIL %d REFUSED %d\nNVML %s\nSAT %v PROC %v\n", p.ImageMB, p.LockedMB, p.Fail, p.Refused, nv, satErr, procErr)
	os.Exit(0)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// TestImageShare (probe): logs the collector's locked image and total; it asserts nothing. Image pages are locked first,
// so ImageMB shows how much of the 384-MiB default the image takes.
func TestImageShare(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperImageShare$")
	cmd.Env = append(os.Environ(), "DAYBOOK_HELPER_IMAGESHARE=1")
	out, err := cmd.CombinedOutput()
	s := string(out)
	if i := strings.Index(s, "QUOTA "); i >= 0 { // any quota failure (privilege, memory shortage): a probe must not fail the release
		t.Skipf("cannot raise the quota: %s", s[i:])
	}
	var img, locked, fail, refused int
	i := strings.Index(s, "IMAGE ")
	if err != nil || i < 0 {
		t.Fatalf("helper: %v\n%s", err, s)
	}
	if _, err := fmt.Sscanf(s[i:], "IMAGE %d LOCKED %d FAIL %d REFUSED %d", &img, &locked, &fail, &refused); err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	t.Logf("ImageMB %d, LockedMB %d, Fail %d, Refused %d; ImageMB + 184 = %d MiB\n%s", img, locked, fail, refused, img+184, s)
}

// jobRate reads the CPU rate control of the job this process is in (a nil handle means the caller's own job).
func jobRate() (jobCPURate, error) {
	var r jobCPURate
	err := windows.QueryInformationJobObject(0, windows.JobObjectCpuRateControlInformation, uintptr(unsafe.Pointer(&r)), uint32(unsafe.Sizeof(r)), nil)
	return r, err
}

// TestHelperRate is the child of TestJobRateChangesLive: adaptive limits (15..50 % of one core) start at the floor, then
// setRate moves the hard cap to 313. It prints the limits string and the job's flags and rate after each step.
func TestHelperRate(t *testing.T) {
	if os.Getenv("DAYBOOK_HELPER_RATE") == "" {
		t.Skip("helper process only")
	}
	st, setRate, err := applyLimits(Config{CPUFloorPct: 15, CPUCeilingPct: 50, MemLimitMB: 200})
	if err != nil || setRate == nil {
		fmt.Println("ERR", st, setRate == nil)
		os.Exit(3)
	}
	r0, err0 := jobRate()
	err1 := setRate(313)
	r1, err2 := jobRate()
	fmt.Printf("LIMITS %s\nRATE %#x %d %#x %d %v %v %v\n", st, r0.ControlFlags, r0.CpuRate, r1.ControlFlags, r1.CpuRate, err0, err1, err2)
	os.Exit(0)
}

// TestJobRateChangesLive: the adaptive job starts at the floor rate, and setRate changes the live job's hard cap
// (flags 0x5 = ENABLE | HARD_CAP). Only the child's job changes.
func TestJobRateChangesLive(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperRate$")
	cmd.Env = append(os.Environ(), "DAYBOOK_HELPER_RATE=1")
	out, err := cmd.CombinedOutput()
	s := string(out)
	i, j := strings.Index(s, "LIMITS "), strings.Index(s, "\nRATE ")
	if err != nil || i < 0 || j < i {
		t.Fatalf("helper: %v\n%s", err, s)
	}
	floor := capctl.Rate(15, capctl.CPUCount())
	wantLimits := fmt.Sprintf("limits: ok cpu_rate adaptive %d..%d mem 200 MiB, ", floor, capctl.Rate(50, capctl.CPUCount()))
	if limits := s[i+7 : j]; !strings.HasPrefix(limits, wantLimits) {
		t.Fatalf("limits %q, want prefix %q", limits, wantLimits)
	}
	if want := fmt.Sprintf("RATE 0x5 %d 0x5 313 <nil> <nil> <nil>", floor); !strings.HasPrefix(s[j+1:], want) {
		t.Fatalf("got %q, want %q", strings.SplitN(s[j+1:], "\n", 2)[0], want)
	}
}

// TestLimitsPrefixKept: the window and prodDeps match "limits: ok"; the adaptive string keeps it (checked live in
// TestJobRateChangesLive) and a failure keeps "limits: failed".
func TestLimitsPrefixKept(t *testing.T) {
	if got := limitsText(Config{CPUFloorPct: 15, CPUCeilingPct: 50, MemLimitMB: 300}, 94, 313); got != "limits: ok cpu_rate adaptive 94..313 mem 300 MiB" {
		t.Fatalf("adaptive: %q", got)
	}
	if got := limitsText(Config{CPURate: 62, MemLimitMB: 300}, 62, 62); got != "limits: ok cpu_rate 62 mem 300 MiB" {
		t.Fatalf("fixed: %q", got)
	}
}

// TestShedBudgetPinnedToFloor: the shed rule's budget is the controller's floor, never its current or pace rate, so a
// controller stepped up to its ceiling leaves it where it was.
func TestShedBudgetPinnedToFloor(t *testing.T) {
	want := func(floor uint32) float64 { return float64(floor) * float64(capctl.CPUCount()) / 10000 }
	same := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	fixed, adaptive := capctl.New(62, 62), capctl.New(94, 313)
	if got := shedBudget(Config{Cap: fixed}); !same(got, want(62)) {
		t.Fatalf("fixed cap: %v, want %v", got, want(62))
	}
	before := shedBudget(Config{Cap: adaptive})
	adaptive.Accepted(313)
	if !adaptive.AtCeiling() || adaptive.Current() != 313 {
		t.Fatalf("adaptive not at its ceiling: current %d", adaptive.Current())
	}
	if got := shedBudget(Config{Cap: adaptive}); !same(got, want(94)) || got != before {
		t.Fatalf("adaptive at ceiling: %v (before %v), want %v", got, before, want(94))
	}
}

// TestServiceWithMemLock: the whole collector with the default 384-MiB budget reports the quota in self.limits and,
// after the first completed pass, locks image and private memory with no region skipped; no probe-error mentions the lock.
func TestServiceWithMemLock(t *testing.T) {
	_, _, sc := startServiceLock(t, 10000, 384)
	start := time.Now()
	for deadline := start.Add(60 * time.Second); ; { // the first slot is 0-10 s away and a pass can take two slices
		f := nextFrame(t, sc)
		skipIfNoPrivilege(t, f.Self.Limits)
		if !strings.Contains(f.Self.Limits, "mem lock 384 MiB (quota 416 MiB)") { // ws_min_mb is 0 in the helper: 384+32
			t.Fatalf("self.limits %q", f.Self.Limits)
		}
		for _, e := range f.Events {
			if e.Kind == "probe-error" && strings.Contains(e.Text, "mem lock") {
				t.Fatalf("probe-error %q", e.Text)
			}
		}
		if s := f.Self; s.LockedMB != nil {
			if s.LockedImageMB == nil || s.LockFail == nil || s.LockRefused == nil {
				t.Fatalf("partial lock fields: %+v", s)
			}
			t.Logf("%.1f s after start: limits %q, lockedMB %d, lockedImageMB %d, lockFail %d, lockRefused %d",
				time.Since(start).Seconds(), s.Limits, *s.LockedMB, *s.LockedImageMB, *s.LockFail, *s.LockRefused)
			if *s.LockedMB <= *s.LockedImageMB || *s.LockFail != 0 {
				t.Fatalf("lockedMB %d, lockedImageMB %d, lockFail %d: want private memory locked too and no region skipped",
					*s.LockedMB, *s.LockedImageMB, *s.LockFail)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no frame with lock fields in 60 s")
		}
	}
}
