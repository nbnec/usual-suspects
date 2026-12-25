package main

import "golang.org/x/sys/unix"

func checkClock() error { return nil }

// procCPU is this process's CPU seconds (CLOCK_PROCESS_CPUTIME_ID).
func procCPU() float64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_PROCESS_CPUTIME_ID, &ts); err != nil {
		panic(err)
	}
	return float64(ts.Sec) + float64(ts.Nsec)/1e9
}
