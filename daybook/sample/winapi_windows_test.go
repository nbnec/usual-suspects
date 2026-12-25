package sample

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWinAPIProcs(t *testing.T) {
	b0, u0, err := InterruptTimes()
	if err != nil || b0 <= 0 || u0 <= 0 || u0 > b0+10*time.Millisecond { // read one after the other
		t.Fatalf("interrupt times %v %v %v", b0, u0, err)
	}
	time.Sleep(20 * time.Millisecond)
	b1, u1, _ := InterruptTimes()
	if d := b1 - b0; d < 15*time.Millisecond || d > time.Second || u1-u0 > d+10*time.Millisecond {
		t.Fatalf("deltas biased %v unbiased %v", b1-b0, u1-u0)
	}
	if ws, commit, err := PrivateWorkingSet(windows.CurrentProcess()); err != nil || ws < 1<<20 || commit < ws {
		t.Fatalf("private working set %d commit %d %v", ws, commit, err)
	}
	if free, total, err := statFree(`C:\`); err != nil || free == 0 || total < free {
		t.Fatalf("statFree %d %d %v", free, total, err)
	}
}
