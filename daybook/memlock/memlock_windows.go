package memlock

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	memImage   = 0x1000000 // MEM_IMAGE (not in x/sys)
	memPrivate = 0x20000   // MEM_PRIVATE (not in x/sys)
)

// winOS is the real OS: VirtualQuery and VirtualLock on this process.
type winOS struct{}

// Query fails above the top of user space (ERROR_INVALID_PARAMETER), which ends the phase.
func (winOS) Query(addr uintptr) (Region, bool) {
	var m windows.MemoryBasicInformation
	if windows.VirtualQuery(addr, &m, unsafe.Sizeof(m)) != nil {
		return Region{}, false
	}
	k := KindOther
	switch m.Type {
	case memImage:
		k = KindImage
	case memPrivate:
		k = KindPrivate
	}
	return Region{Base: m.BaseAddress, Size: m.RegionSize, Committed: m.State == windows.MEM_COMMIT, Kind: k, Protect: m.Protect}, true
}

func (winOS) Lock(addr, n uintptr) error { return windows.VirtualLock(addr, n) }

// NewWin is a Sweeper on the real OS and wall clock, without a goroutine.
func NewWin(budgetMB int) *Sweeper { return New(winOS{}, budgetMB, time.Now) }

// Start sweeps on its own goroutine: one 20-ms slice at each slot, logging passLogs after each completed pass. A nil log
// is a no-op.
func Start(budgetMB int, log func(string)) *Sweeper {
	if log == nil {
		log = func(string) {}
	}
	s := NewWin(budgetMB)
	start := time.Now()
	go func() {
		var prev Pass
		for {
			time.Sleep(time.Until(nextSlot(time.Now(), start)))
			if !s.Slice(sliceLen) {
				continue
			}
			p, _ := s.Last()
			for _, l := range passLogs(prev, p, s.doneSlow, s.doneErr) {
				log(l)
			}
			prev = p
		}
	}()
	return s
}

// nextSlot is the first instant strictly after now, and not before start+firstDelay, at +500 ms into a wall second
// with unix%10 == 5: slices never share a second with the default 2-s process scan.
func nextSlot(now, start time.Time) time.Time {
	from := now.Add(time.Nanosecond)
	if lo := start.Add(firstDelay); lo.After(from) {
		from = lo
	}
	t := from.Truncate(10 * time.Second).Add(5500 * time.Millisecond) // Truncate counts from year 1, which is unix%10 == 0
	if t.Before(from) {
		t = t.Add(10 * time.Second)
	}
	return t
}
