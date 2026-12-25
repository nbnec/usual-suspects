package sample

import (
	"time"

	"golang.org/x/sys/unix"
)

// ThreadCPU is this thread's CPU time (CLOCK_THREAD_CPUTIME_ID), negative when that fails. The caller holds LockOSThread.
func ThreadCPU() time.Duration {
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &ts) != nil {
		return -1
	}
	return time.Duration(ts.Nano())
}
