//go:build windows

package sample

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestSnapshotLayoutMatchesXSys(t *testing.T) {
	var s windows.SYSTEM_PROCESS_INFORMATION
	for name, got := range map[string][2]uintptr{
		"size":       {unsafe.Sizeof(s), spiSize},
		"threads":    {unsafe.Offsetof(s.NumberOfThreads), offThreads},
		"privWS":     {unsafe.Offsetof(s.WorkingSetPrivateSize), offPrivWS},
		"hardFaults": {unsafe.Offsetof(s.HardFaultCount), offHardFaults},
		"create":     {unsafe.Offsetof(s.CreateTime), offCreate},
		"user":       {unsafe.Offsetof(s.UserTime), offUser},
		"kernel":     {unsafe.Offsetof(s.KernelTime), offKernel},
		"image":      {unsafe.Offsetof(s.ImageName), offImageLen},
		"pid":        {unsafe.Offsetof(s.UniqueProcessID), offPID},
		"ppid":       {unsafe.Offsetof(s.InheritedFromUniqueProcessID), offPPID},
		"read":       {unsafe.Offsetof(s.ReadTransferCount), offReadXfer},
		"write":      {unsafe.Offsetof(s.WriteTransferCount), offWriteXfer},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: x/sys %d, ours %d", name, got[0], got[1])
		}
	}
	if unsafe.Sizeof(systemProcessorPerformanceInformation{}) != 48 {
		t.Error("SYSTEM_PROCESSOR_PERFORMANCE_INFORMATION is not 48 bytes")
	}
}

func TestLiveSnapshotSmoke(t *testing.T) {
	buf, err := WinSnap(make([]byte, 4096)) // too small on purpose: must grow
	if err != nil {
		t.Fatal(err)
	}
	raws, ready, err := ParseProcSnapshot(buf)
	if err != nil {
		t.Fatal(err)
	}
	var self *RawProc
	for i := range raws {
		if raws[i].PID == os.Getpid() {
			self = &raws[i]
		}
	}
	if len(raws) < 50 || ready < 0 || self == nil || !strings.HasSuffix(strings.ToLower(self.Image), ".exe") ||
		self.CPU100ns == 0 || self.PrivateWS < 1<<20 || self.Create == 0 {
		t.Fatalf("%d procs, ready %d, self %+v", len(raws), ready, self)
	}

	open := NewWinOpen()
	exe, cmdline, user, err := open(os.Getpid())
	if err != nil || !strings.HasSuffix(strings.ToLower(exe), ".test.exe") || !strings.Contains(cmdline, ".test") ||
		!strings.Contains(user, `\`) {
		t.Fatalf("open self: %q %q %q %v", exe, cmdline, user, err)
	}

	p := &WinProcSampler{N: 20, Snap: WinSnap, Open: open, Shared: &WinShared{}}
	h := &WinHostSampler{Shared: p.Shared}
	now := time.Now()
	_, busy, err := h.Sample(now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := p.Sample(now, busy); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	now = now.Add(200 * time.Millisecond)
	host, busy, err := h.Sample(now)
	if err != nil {
		t.Fatal(err)
	}
	top, other, full, rec, err := p.Sample(now, busy)
	if err != nil || rec == nil || len(top) == 0 || len(full) < 50 || other.Count == 0 {
		t.Fatalf("sample: top %d full %d other %+v rec %+v err %v", len(top), len(full), other, rec, err)
	}
	if host.NCPU < 1 || len(p.Shared.Cores()) != host.NCPU || host.Mem.Used == 0 || host.Mem.Available == 0 ||
		host.RootTotal == 0 {
		t.Fatalf("host %+v cores %v", host, p.Shared.Cores())
	}
	if s := host.CPU.User + host.CPU.System + host.CPU.Idle; s < 99.9 || s > 100.1 {
		t.Fatalf("cpu %+v", host.CPU)
	}
}

// BenchmarkWinProcSample is a steady-state 2-s scan: live snapshot, parse, rates, top N; every identity already opened.
func BenchmarkWinProcSample(b *testing.B) {
	p := &WinProcSampler{N: 20, Snap: WinSnap, Open: NewWinOpen(), Shared: &WinShared{}}
	now := time.Now()
	for range 20 { // open every identity first
		now = now.Add(2 * time.Second)
		if _, _, _, _, err := p.Sample(now, 0); err != nil {
			b.Fatal(err)
		}
	}
	cpu0 := ownCPU(b)
	b.ResetTimer()
	for range b.N {
		now = now.Add(2 * time.Second)
		if _, _, _, _, err := p.Sample(now, 0); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(ownCPU(b)-cpu0)/float64(b.N)/1e6, "cpu-ms/scan")
	b.ReportMetric(float64(len(p.prev)), "procs")
}

func BenchmarkWinHostSample(b *testing.B) {
	h := &WinHostSampler{Shared: &WinShared{}}
	now := time.Now()
	for range b.N {
		now = now.Add(time.Second)
		if _, _, err := h.Sample(now); err != nil {
			b.Fatal(err)
		}
	}
}

func ownCPU(b *testing.B) time.Duration {
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &c, &e, &k, &u); err != nil {
		b.Fatal(err)
	}
	return time.Duration(k.Nanoseconds() + u.Nanoseconds())
}

// TestHelperSleep is the long-lived child of TestWinCmdlineIdentity: it returns at once unless DAYBOOK_HELPER is set.
func TestHelperSleep(t *testing.T) {
	if os.Getenv("DAYBOOK_HELPER") != "" {
		time.Sleep(60 * time.Second)
	}
}

// TestWinCmdlineIdentity (live): the snapshot's Create is the start WinCmdline accepts, the line is masked unless
// reveal, another start or a dead process is refused. The token is synthetic.
func TestWinCmdlineIdentity(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperSleep", "--", "--token", "abc123")
	cmd.Env = append(os.Environ(), "DAYBOOK_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	pid := cmd.Process.Pid

	buf, err := WinSnap(nil)
	if err != nil {
		t.Fatal(err)
	}
	raws, _, err := ParseProcSnapshot(buf)
	if err != nil {
		t.Fatal(err)
	}
	var start uint64
	for _, r := range raws {
		if r.PID == pid {
			start = uint64(r.Create)
		}
	}
	if start == 0 {
		t.Fatalf("child %d not in the snapshot", pid)
	}
	line, masked, err := WinCmdline(pid, start, false)
	if err != nil || !masked || !strings.Contains(line, "[masked]") || strings.Contains(line, "abc123") {
		t.Fatalf("masked: %q %v", line, err)
	}
	line, masked, err = WinCmdline(pid, start, true)
	if err != nil || masked || !strings.Contains(line, "abc123") {
		t.Fatalf("reveal: %q %v", line, err)
	}
	_, _, err = WinCmdline(pid, start+1, true)
	var id errIdentity
	if !errors.As(err, &id) || strings.Contains(err.Error(), "abc123") {
		t.Fatalf("start+1: %v", err)
	}
	cmd.Process.Kill()
	cmd.Wait()
	if line, _, err := WinCmdline(pid, start, true); err == nil || line != "" {
		t.Fatalf("after exit: %q %v", line, err)
	}
}

func TestRevealAllowed(t *testing.T) {
	for sid, want := range map[string]bool{"S-1-5-18": false, "S-1-5-19": false, "S-1-5-20": false,
		"S-1-5-80-1-2-3-4-5":  false, // NT SERVICE
		"S-1-5-82-1-2-3-4-5":  false, // IIS app pool
		"S-1-5-90-0-1":        false, // DWM
		"S-1-5-96-0-1":        false, // UMFD
		"S-1-5-32-544":        false,
		"S-1-5-211-1":         false,
		"S-1-11-96-1-2":       false, // Microsoft account
		"S-1-12-1-1-2-3-4":    false, // Entra
		"":                    false,
		"S-1-5-21-1-2-3-1001": true} {
		if got := revealAllowed(sid); got != want {
			t.Errorf("%s: %v, want %v", sid, got, want)
		}
	}
}

// TestWinCmdlineRevealFailsClosed: a token lookup that fails, or names a system account, gives the masked line.
func TestWinCmdlineRevealFailsClosed(t *testing.T) {
	old := tokenSID
	t.Cleanup(func() { tokenSID = old })
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperSleep", "--", "--token", "abc123")
	cmd.Env = append(os.Environ(), "DAYBOOK_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	buf, _ := WinSnap(nil)
	raws, _, _ := ParseProcSnapshot(buf)
	var start uint64
	for _, r := range raws {
		if r.PID == cmd.Process.Pid {
			start = uint64(r.Create)
		}
	}
	for name, f := range map[string]func(windows.Handle) (string, error){
		"lookup fails": func(windows.Handle) (string, error) { return "", errors.New("denied") },
		"system":       func(windows.Handle) (string, error) { return "S-1-5-18", nil },
	} {
		tokenSID = f
		line, masked, err := WinCmdline(cmd.Process.Pid, start, true)
		if err != nil || !masked || !strings.Contains(line, "[masked]") || strings.Contains(line, "abc123") {
			t.Errorf("%s: %q masked %v err %v", name, line, masked, err)
		}
	}
}

// TestWinCmdlineMultiByteCap: a line over the cap stays valid UTF-8 within the limit, masked or revealed.
func TestWinCmdlineMultiByteCap(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperSleep", "--", strings.Repeat("é世", 6000)) // 4 bytes per pair
	cmd.Env = append(os.Environ(), "DAYBOOK_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	buf, _ := WinSnap(nil)
	raws, _, _ := ParseProcSnapshot(buf)
	var start uint64
	for _, r := range raws {
		if r.PID == cmd.Process.Pid {
			start = uint64(r.Create)
		}
	}
	for _, reveal := range []bool{false, true} {
		line, _, err := WinCmdline(cmd.Process.Pid, start, reveal)
		if err != nil || len(line) > maxCmdlineReply || len(line) < maxCmdlineReply-4 || !utf8.ValidString(line) {
			t.Errorf("reveal %v: %d bytes valid %v err %v", reveal, len(line), utf8.ValidString(line), err)
		}
	}
}
