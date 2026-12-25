package main

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"daybook/memlock"
	"daybook/sample"
)

// TestProcResetWiring: a rate reset asked for on the tick runs once, inside the next scan call, before its sample.
func TestProcResetWiring(t *testing.T) {
	var calls []string
	procs, resetRates := newProcsFunc(func() { calls = append(calls, "reset") },
		func(time.Time, uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
			calls = append(calls, "sample")
			return nil, sample.ProcOther{}, nil, nil, nil
		})
	procs(time.Now(), 0)
	resetRates()
	if len(calls) != 1 {
		t.Fatalf("calls %v: the reset ran outside a scan", calls)
	}
	procs(time.Now(), 0)
	procs(time.Now(), 0)
	if want := []string{"sample", "reset", "sample", "sample"}; !slices.Equal(calls, want) {
		t.Fatalf("calls %v, want %v", calls, want)
	}
}

// TestNoteBufConcurrent: notes added from two goroutines while a third drains all arrive, each once.
func TestNoteBufConcurrent(t *testing.T) {
	var b noteBuf
	var wg sync.WaitGroup
	for w := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 1000 {
				b.add(fmt.Sprint(w, "-", i))
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	seen := map[string]int{}
	for finished := false; !finished; {
		select {
		case <-done:
			finished = true
		default:
		}
		for _, n := range b.drain() {
			seen[n]++
		}
	}
	if len(seen) != 2000 {
		t.Fatalf("%d distinct notes, want 2000", len(seen))
	}
	for n, c := range seen {
		if c != 1 {
			t.Fatalf("note %q drained %d times", n, c)
		}
	}
}

// TestLockFieldsCopiesLastPass: a completed pass lands in the frame as pointers to copies; no pass leaves them nil.
func TestLockFieldsCopiesLastPass(t *testing.T) {
	p := memlock.Pass{LockedMB: 250, ImageMB: 30, Fail: 0, Refused: 1}
	var s sample.Self
	lockFields(&s, func() (memlock.Pass, bool) { return p, true })
	p = memlock.Pass{LockedMB: 9, ImageMB: 9, Fail: 9, Refused: 9}
	if s.LockedMB == nil || s.LockedImageMB == nil || s.LockFail == nil || s.LockRefused == nil {
		t.Fatalf("nil field: %+v", s)
	}
	if *s.LockedMB != 250 || *s.LockedImageMB != 30 || *s.LockFail != 0 || *s.LockRefused != 1 {
		t.Fatalf("got %d %d %d %d, want 250 30 0 1", *s.LockedMB, *s.LockedImageMB, *s.LockFail, *s.LockRefused)
	}
	var n sample.Self
	lockFields(&n, func() (memlock.Pass, bool) { return p, false })
	if n.LockedMB != nil || n.LockedImageMB != nil || n.LockFail != nil || n.LockRefused != nil {
		t.Fatalf("no pass yet, fields set: %+v", n)
	}
}

// TestLockFieldsNilSweeper: lock off (memLock nil) leaves the fields nil.
func TestLockFieldsNilSweeper(t *testing.T) {
	var s sample.Self
	lockFields(&s, (*memlock.Sweeper)(nil).Last)
	if s.LockedMB != nil || s.LockedImageMB != nil || s.LockFail != nil || s.LockRefused != nil {
		t.Fatalf("fields set: %+v", s)
	}
}

func TestProbeErrorMatchesMemLockFailed(t *testing.T) {
	for _, c := range []struct {
		limits string
		want   bool
	}{
		{"limits: failed: x", true},
		{"limits: ok …, ws min failed: y, …", true},
		{"limits: ok …, ws min 200 MiB, mem lock failed: z, …", true},
		{"limits: ok …, mem lock 256 MiB (quota 288 MiB), …", false},
		{"… mem lock off, …", false},
	} {
		if got := limitsIsProbeError(c.limits); got != c.want {
			t.Errorf("limitsIsProbeError(%q) = %v, want %v", c.limits, got, c.want)
		}
	}
}
