//go:build linux || windows

package sample

import (
	"runtime"
	"testing"
	"time"
)

// TestThreadCPURealMonotonic: the real thread clock reads, moves forward while this thread burns CPU, and never moves
// faster than the wall clock around it.
func TestThreadCPURealMonotonic(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	w0 := time.Now()
	c0 := ThreadCPU()
	if c0 < 0 {
		t.Fatal("ThreadCPU failed")
	}
	var c1 time.Duration
	for c1 = c0; c1-c0 < 15*time.Millisecond && time.Since(w0) < 2*time.Second; c1 = ThreadCPU() {
		if c1 < c0 {
			t.Fatalf("thread CPU went back: %v after %v", c1, c0)
		}
	}
	wall := time.Since(w0)
	limit := wall
	if runtime.GOOS == "linux" { // it corrects the time by running this clock up to 10 % slow, never the thread's
		limit += wall / 8
	}
	if d := c1 - c0; d <= 0 || d > limit {
		t.Fatalf("thread CPU advanced %v in %v of wall time", d, wall)
	}
}
