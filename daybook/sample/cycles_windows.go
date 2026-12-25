package sample

import (
	"errors"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procQueryProcessCycleTime     = kernel32.NewProc("QueryProcessCycleTime")
	procQueryPerformanceCounter   = kernel32.NewProc("QueryPerformanceCounter")
	procQueryPerformanceFrequency = kernel32.NewProc("QueryPerformanceFrequency")
)

func rdtsc() uint64 // cycles_windows_amd64.s

// ProcessCycles returns the CPU cycles a process has used (QueryProcessCycleTime: invariant-TSC counts, exact,
// unlike GetProcessTimes, which charges whole clock ticks and misses short or throttled bursts).
func ProcessCycles(h windows.Handle) (uint64, error) {
	if err := procQueryProcessCycleTime.Find(); err != nil {
		return 0, err
	}
	var c uint64
	if r, _, e := procQueryProcessCycleTime.Call(uintptr(h), uintptr(unsafe.Pointer(&c))); r == 0 {
		return 0, e
	}
	return c, nil
}

// tscAt pairs a TSC reading with a QueryPerformanceCounter reading taken between two TSC reads; a pair whose
// bracket was stretched by preemption is retried.
func tscAt() (tsc uint64, qpc int64, err error) {
	if err := procQueryPerformanceCounter.Find(); err != nil {
		return 0, 0, err
	}
	for range 10 {
		a := rdtsc()
		procQueryPerformanceCounter.Call(uintptr(unsafe.Pointer(&qpc)))
		b := rdtsc()
		if b-a < 100_000 { // ~40 µs at 2.5 GHz
			return a + (b-a)/2, qpc, nil
		}
	}
	return 0, 0, errors.New("tsc calibration: always preempted")
}

// CycleHz is the invariant TSC rate (cycles per second), calibrated once against QueryPerformanceCounter over
// 250 ms of sleep, so it costs no CPU and the Job Object cap cannot bias it. 0 when calibration failed.
var CycleHz = sync.OnceValue(func() float64 {
	var f int64
	if procQueryPerformanceFrequency.Find() != nil {
		return 0
	}
	if r, _, _ := procQueryPerformanceFrequency.Call(uintptr(unsafe.Pointer(&f))); r == 0 || f <= 0 {
		return 0
	}
	t0, q0, err := tscAt()
	if err != nil {
		return 0
	}
	time.Sleep(250 * time.Millisecond)
	t1, q1, err := tscAt()
	if err != nil || q1 <= q0 {
		return 0
	}
	return float64(t1-t0) / (float64(q1-q0) / float64(f))
})
