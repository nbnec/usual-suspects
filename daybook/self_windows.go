package main

import (
	"time"

	"golang.org/x/sys/windows"

	"daybook/sample"
)

var cycleHz = sample.CycleHz // test seam

// selfRead returns own CPU in 1/100 s ticks from the cycle count (GetProcessTimes reads 10-40 % low under the hard
// cap), the private working set as RSS, and the commit; low is set when the cycle calibration failed and the ticks come
// from GetProcessTimes.
func selfRead() (ticks, rss, commit uint64, ok, low bool) {
	h := windows.CurrentProcess()
	if hz := cycleHz(); hz > 0 {
		c, err := sample.ProcessCycles(h)
		if err != nil {
			return 0, 0, 0, false, false
		}
		ticks = uint64(float64(c) / hz * 100)
	} else {
		var cr, ex, k, u windows.Filetime
		if windows.GetProcessTimes(h, &cr, &ex, &k, &u) != nil {
			return 0, 0, 0, false, false
		}
		ft := func(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }
		ticks, low = (ft(k)+ft(u))/100_000, true // 100 ns units to 1/100 s
	}
	rss, commit, err := sample.PrivateWorkingSet(h)
	if err != nil {
		return 0, 0, 0, false, false
	}
	return ticks, rss, commit, true, low
}

// selfUsageNoting is selfRead that notes the GetProcessTimes fallback once, so self.cpu reading low is never silent.
func selfUsageNoting(note func(string)) func() (ticks, rss, commit uint64, ok bool) {
	warned := false
	return func() (uint64, uint64, uint64, bool) {
		ticks, rss, commit, ok, low := selfRead()
		if low && !warned {
			warned = true
			note("self cpu: cycle calibration failed, using GetProcessTimes (reads low)")
		}
		return ticks, rss, commit, ok
	}
}

// procCPU is this process's CPU time from its cycle count, negative when the calibration or the read fails.
func procCPU() time.Duration {
	hz := cycleHz()
	if hz <= 0 {
		return -1
	}
	c, err := sample.ProcessCycles(windows.CurrentProcess())
	if err != nil {
		return -1
	}
	return time.Duration(float64(c) / hz * float64(time.Second))
}
