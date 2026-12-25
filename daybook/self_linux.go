//go:build linux

package main

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func readSelfStat() ([]byte, error) { return os.ReadFile("/proc/self/stat") }

// procCPU is this process's CPU time (CLOCK_PROCESS_CPUTIME_ID: ns, where /proc/self/stat counts 10 ms ticks),
// negative when that fails.
func procCPU() time.Duration {
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_PROCESS_CPUTIME_ID, &ts) != nil {
		return -1
	}
	return time.Duration(ts.Nano())
}
