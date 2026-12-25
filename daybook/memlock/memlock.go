// Package memlock locks the process's committed image and private memory into its working set, a few MiB at a time in
// short slices, so severe memory pressure cannot page the collector out.
package memlock

import (
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"
)

var firstDelay = 10 * time.Second // test seam: the first slot is at least this long after Start

// SetFirstDelayForTest sets the minimum wait from Start to the first slot; call it before Start. Here, not in the
// Windows file, because the cross-platform service helper calls it.
func SetFirstDelayForTest(d time.Duration) { firstDelay = d }

var sliceLen = 20 * time.Millisecond // test seam: the length of each locking slice

// SetSliceForTest sets the slice length; call it before Start. Test seam, no production caller.
func SetSliceForTest(d time.Duration) { sliceLen = d }

type Kind int

const (
	KindOther Kind = iota
	KindImage
	KindPrivate
)

type Region struct {
	Base, Size uintptr
	Committed  bool
	Kind       Kind
	Protect    uint32
}

// OS is the seam. Query behaves like VirtualQuery: Base is addr rounded down to a page (NOT the region's start) and
// Size runs from there to the end of the region with the same attributes; free and reserved ranges are returned too;
// false past the top of the address space.
type OS interface {
	Query(addr uintptr) (Region, bool)
	Lock(addr, n uintptr) error
}

// Pass: byte totals are summed, then rounded down to MiB once per field; Fail = regions skipped for budget or refused;
// Refused = still-committed regions VirtualLock refused with ERROR_INVALID_PARAMETER (87), which Windows cannot lock.
type Pass struct{ LockedMB, ImageMB, Fail, Refused int }

const Chunk = 4 << 20

const (
	errQuota   = syscall.Errno(1453) // ERROR_WORKING_SET_QUOTA: the quota is full, never a benign refusal
	errInvalid = syscall.Errno(87)   // ERROR_INVALID_PARAMETER: a page Windows cannot lock (NVML leaves one), counted apart
)

func eligible(r Region, phase Kind) bool {
	return r.Committed && r.Kind == phase && r.Protect&(0x100|0x1) == 0 // no PAGE_GUARD, no PAGE_NOACCESS
}

// Sweeper walks the address space one slice at a time. Slice is for one goroutine only; Last is safe from any.
type Sweeper struct {
	sys    OS
	budget uintptr
	now    func() time.Time

	phase         Kind
	addr          uintptr
	locked, image uintptr
	fail          int
	refused       int
	slowest       time.Duration
	err           error
	doneSlow      time.Duration // the last completed pass's slowest Lock and last error, for Start's log
	doneErr       error

	mu   sync.Mutex
	last Pass
	have bool
}

func New(sys OS, budgetMB int, now func() time.Time) *Sweeper {
	return &Sweeper{sys: sys, budget: uintptr(budgetMB) << 20, now: now, phase: KindImage}
}

// Last returns the last completed pass; false before the first.
func (s *Sweeper) Last() (Pass, bool) {
	if s == nil {
		return Pass{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last, s.have
}

// Slice runs one slice; it returns at the first clock check past max, and true when a pass completed in it.
func (s *Sweeper) Slice(max time.Duration) (passDone bool) {
	t0 := s.now()
	for {
		r, ok := s.sys.Query(s.addr)
		if !ok || r.Base+r.Size <= s.addr { // the top of the address space, or a wrap
			if s.phase == KindImage {
				s.phase, s.addr = KindPrivate, 0
				continue
			}
			s.publish()
			return true
		}
		end := r.Base + r.Size
		if !eligible(r, s.phase) {
			s.addr = end
			continue
		}
		n := min(Chunk, end-s.addr)
		if s.locked+n > s.budget {
			s.fail, s.err, s.addr = s.fail+1, fmt.Errorf("budget of %d MiB reached", s.budget>>20), end
			continue
		}
		l0 := s.now()
		err := s.sys.Lock(s.addr, n)
		if d := s.now().Sub(l0); d > s.slowest { // the max builtin is shadowed by the parameter
			s.slowest = d
		}
		switch {
		case err == nil:
			s.locked += n
			if s.phase == KindImage {
				s.image += n
			}
			s.addr += n
		case !errors.Is(err, errQuota) && s.vanished(n):
			s.addr += n
		case errors.Is(err, errInvalid):
			s.refused, s.addr = s.refused+1, end
		default:
			s.fail, s.err, s.addr = s.fail+1, err, end
		}
		if s.now().Sub(t0) > max {
			return false
		}
	}
}

// vanished reports whether [addr, addr+n) is no longer wholly committed with the phase's kind (freed during the Lock).
func (s *Sweeper) vanished(n uintptr) bool {
	r, ok := s.sys.Query(s.addr)
	return !ok || !r.Committed || r.Kind != s.phase || r.Base+r.Size < s.addr+n
}

// publish makes the finished pass Last's and resets the totals for the next pass.
func (s *Sweeper) publish() {
	s.mu.Lock()
	s.last, s.have = Pass{LockedMB: int(s.locked >> 20), ImageMB: int(s.image >> 20), Fail: s.fail, Refused: s.refused}, true
	s.mu.Unlock()
	s.doneSlow, s.doneErr = s.slowest, s.err
	s.phase, s.addr, s.locked, s.image, s.fail, s.refused, s.slowest, s.err = KindImage, 0, 0, 0, 0, 0, 0, nil
}

// passLogs is what Start logs after a completed pass p (prev: the pass before, zero for the first): the first Fail, the
// first Refused, and a slowest Lock over 20 ms (a chunk that pages things in cannot be interrupted).
func passLogs(prev, p Pass, slow time.Duration, err error) []string {
	var out []string
	if prev.Fail == 0 && p.Fail > 0 {
		out = append(out, fmt.Sprintf("mem lock: %d regions skipped or refused; last error: %v", p.Fail, err))
	}
	if prev.Refused == 0 && p.Refused > 0 {
		out = append(out, fmt.Sprintf("mem lock: %d regions Windows cannot lock (error 87)", p.Refused))
	}
	if slow > 20*time.Millisecond {
		out = append(out, fmt.Sprintf("mem lock: slowest chunk %.0f ms", float64(slow)/float64(time.Millisecond)))
	}
	return out
}
