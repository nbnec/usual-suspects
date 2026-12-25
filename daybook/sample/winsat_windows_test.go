package sample

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Without a device handle (before Init, after Shutdown or a lost code) a device call never reaches nvml.dll. The
// binding here has no DLL at all: a call that got past the guard would panic.
func TestNVMLDeviceCallNeedsHandle(t *testing.T) {
	d := &nvmlDLL{procs: map[string]*windows.LazyProc{}}
	if _, _, err := d.Util(); err == nil || !strings.HasSuffix(err.Error(), "no device handle") {
		t.Fatal(err)
	}
}

func TestNVMLMissingDegrades(t *testing.T) {
	const missing = `C:\nonexistent\nvml.dll`
	n := &NVML{Path: missing}
	if gs, st := n.Sample(time.Now(), NVMLGate{}); gs != nil || st != "nvidia: none" {
		t.Fatalf("no adapter: %q %+v", st, gs)
	}
	// an NVIDIA adapter is known: a missing DLL is a broken install, reported once per retry
	n = &NVML{Path: missing}
	gs, st := n.Sample(time.Now(), NVMLGate{Known: true, Load: 1})
	if gs != nil || !strings.HasPrefix(st, "nvml: unavailable: ") {
		t.Fatalf("adapter known: %q %+v", st, gs)
	}
	if _, st2 := n.Sample(time.Now(), NVMLGate{Known: true, Load: 1}); st2 != st {
		t.Fatalf("retried at once: %q", st2)
	}
	// a relative name is refused, never searched for
	n = &NVML{Path: `nvml.dll`}
	if _, st := n.Sample(time.Now(), NVMLGate{}); !strings.HasPrefix(st, "nvml: unavailable: ") {
		t.Fatalf("relative path: %q", st)
	}
}

func cpuMs() float64 {
	var c, e, k, u windows.Filetime
	windows.GetProcessTimes(windows.CurrentProcess(), &c, &e, &k, &u)
	return float64(k.Nanoseconds()+u.Nanoseconds()) / 1e6
}

func TestLiveWinSatSmoke(t *testing.T) {
	names, err := AdapterNames()
	if err != nil {
		t.Fatalf("adapter names: %v", err)
	}
	t.Logf("adapters %v", names)
	sh := &WinShared{}
	w := &WinSat{Shared: sh}
	if _, err := w.Sample(time.Now()); !errors.Is(err, ErrSkip) {
		t.Fatalf("first sample: %v", err)
	}
	time.Sleep(time.Second)
	got, err := w.Sample(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got.CommitLimit == 0 || got.CommitUsed == 0 || got.CPUMHz == 0 || got.CPUPerfPct == 0 || got.CtxSwitches == nil ||
		len(got.Cores) != runtime.NumCPU() || len(got.GPU) == 0 {
		t.Fatalf("win %+v", got)
	}
	keys := map[string]bool{}
	for _, g := range got.GPU {
		keys[g.Key] = true
		if names[g.LUID].Name != "" && g.Name != names[g.LUID].Name {
			t.Errorf("gpu %s named %q", g.Key, g.Name)
		}
	}
	if !keys["nvidia"] || !keys["intel"] {
		t.Fatalf("gpu keys %v: the PDH LUIDs do not match the adapter names", keys)
	}
	mem := false
	for _, list := range sh.GPUByPID() {
		for _, g := range list {
			mem = mem || g.Mem > 0
		}
	}
	if !mem {
		t.Fatal("no process holds GPU memory")
	}
	t.Logf("disk %.2f/%.2f ms q %.1f, faults %.0f/s, commit %d/%d MiB, perf %.0f%% %.0f MHz, dpc %.2f%% int %.2f%%, ctx %.0f/s, ac %v",
		got.DiskReadMs, got.DiskWriteMs, got.DiskQueue, got.HardFaults, got.CommitUsed>>20, got.CommitLimit>>20, got.CPUPerfPct,
		got.CPUMHz, got.DPCPct, got.InterruptPct, *got.CtxSwitches, got.OnAC)
	for _, g := range got.GPU {
		t.Logf("gpu %s %q util %.1f ded %d MiB shared %d MiB engines %v", g.Key, g.Name, g.Util, g.DedicatedUsed>>20, g.SharedUsed>>20, g.Engines)
	}

	const runs = 200
	c0 := cpuMs()
	for range runs {
		time.Sleep(5 * time.Millisecond)
		if _, err := w.Sample(time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	per := (cpuMs() - c0) / runs
	t.Logf("WinSat.Sample CPU: %.2f ms per call (%d runs)", per, runs)
	if per > 6 { // budget 3 ms; 2x slack for a loaded machine, the report carries the number
		t.Fatalf("WinSat.Sample costs %.2f ms CPU", per)
	}

	path := os.Getenv("SystemRoot") + `\System32\nvml.dll`
	if _, err := os.Stat(path); err != nil {
		t.Skip("no nvml.dll")
	}
	n := &NVML{Path: path}
	gs, st := n.Sample(time.Now(), GateOf(got))
	if len(gs) != 1 || gs[0].TempC == nil || gs[0].PowerLimitW == nil || gs[0].MaxClockMHz == nil || !strings.HasPrefix(st, "ok") {
		t.Fatalf("nvml %q %+v", st, gs)
	}
	g := gs[0]
	t.Logf("nvml %q %q: %.0f C, %.1f/%.0f W, %v/%v/%v of %v MHz, memctl %v enc %v dec %v, P%v, throttle %#x, mem %d MiB",
		st, g.Name, *g.TempC, *g.PowerW, *g.PowerLimitW, *g.ClockMHz, *g.MemClockMHz, *g.VideoClockMHz, *g.MaxClockMHz,
		*g.MemCtlPct, *g.EncPct, *g.DecPct, *g.PState, g.Throttle, g.MemTotal>>20)
	c0 = cpuMs()
	for range runs {
		n.Sample(time.Now(), GateOf(got))
	}
	t.Logf("NVML.Sample CPU: %.3f ms per call", (cpuMs()-c0)/runs)
	n.p.api.Shutdown()
}
