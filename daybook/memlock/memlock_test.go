package memlock

import (
	"errors"
	"slices"
	"syscall"
	"testing"
	"time"
)

const (
	mib      = 1 << 20
	pRW      = 0x04  // PAGE_READWRITE
	pRX      = 0x20  // PAGE_EXECUTE_READ
	pGuard   = 0x100 // PAGE_GUARD
	pNoAcc   = 0x01  // PAGE_NOACCESS
	fakeBase = 0x10000
)

type call struct{ addr, n uintptr }

// fake is an address space of contiguous regions (free gaps included) answering like VirtualQuery, with a clock that
// moves only on Lock.
type fake struct {
	regs   []Region // sorted and contiguous from 0; Base/Size are the region's own
	calls  []call
	errAt  map[uintptr]error
	vanish bool // a failed Lock decommits its region
	t      time.Time
	step   time.Duration
}

// spec is one region of a layout: sizes in MiB.
type spec struct {
	kind    Kind
	mb      uintptr
	protect uint32
}

func priv(mb uintptr) spec { return spec{KindPrivate, mb, pRW} }
func img(mb uintptr) spec  { return spec{KindImage, mb, pRX} }

// newFake lays the specs out from fakeBase with a 1-MiB free gap after each; it returns each spec's base.
func newFake(specs ...spec) (*fake, []uintptr) {
	f := &fake{errAt: map[uintptr]error{}, t: time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)}
	f.regs = append(f.regs, Region{Base: 0, Size: fakeBase})
	var bases []uintptr
	at := uintptr(fakeBase)
	for _, s := range specs {
		bases = append(bases, at)
		f.regs = append(f.regs, Region{Base: at, Size: s.mb * mib, Committed: true, Kind: s.kind, Protect: s.protect},
			Region{Base: at + s.mb*mib, Size: mib})
		at += s.mb*mib + mib
	}
	return f, bases
}

func (f *fake) now() time.Time { return f.t }

func (f *fake) find(addr uintptr) int {
	for i, r := range f.regs {
		if addr >= r.Base && addr-r.Base < r.Size {
			return i
		}
	}
	return -1
}

func (f *fake) Query(addr uintptr) (Region, bool) {
	i := f.find(addr)
	if i < 0 {
		return Region{}, false
	}
	r := f.regs[i]
	end := r.Base + r.Size
	r.Base = addr &^ 0xFFF
	r.Size = end - r.Base
	return r, true
}

func (f *fake) Lock(addr, n uintptr) error {
	f.calls = append(f.calls, call{addr, n})
	f.t = f.t.Add(f.step)
	err := f.errAt[addr]
	if err != nil && f.vanish {
		f.regs[f.find(addr)].Committed = false
	}
	return err
}

// split makes addr the start of a region.
func (f *fake) split(addr uintptr) int {
	i := f.find(addr)
	r := f.regs[i]
	if r.Base == addr {
		return i
	}
	left, right := r, r
	left.Size = addr - r.Base
	right.Base, right.Size = addr, r.Base+r.Size-addr
	f.regs = slices.Insert(slices.Delete(f.regs, i, i+1), i, left, right)
	return i + 1
}

// sweep runs slices of max until a pass completes and returns the slices' results.
func sweep(t *testing.T, s *Sweeper, max time.Duration) []bool {
	t.Helper()
	var done []bool
	for range 1000 {
		d := s.Slice(max)
		done = append(done, d)
		if d {
			return done
		}
	}
	t.Fatal("no pass completed in 1000 slices")
	return nil
}

func TestEligible(t *testing.T) {
	for _, c := range []struct {
		name       string
		r          Region
		img, privv bool
	}{
		{"private RW", Region{Committed: true, Kind: KindPrivate, Protect: pRW}, false, true},
		{"image RX", Region{Committed: true, Kind: KindImage, Protect: pRX}, true, false},
		{"guard", Region{Committed: true, Kind: KindPrivate, Protect: pGuard | pRW}, false, false},
		{"noaccess", Region{Committed: true, Kind: KindPrivate, Protect: pNoAcc}, false, false},
		{"reserved", Region{Committed: false, Kind: KindPrivate, Protect: pRW}, false, false},
		{"mapped", Region{Committed: true, Kind: KindOther, Protect: pRW}, false, false},
	} {
		if got := eligible(c.r, KindImage); got != c.img {
			t.Errorf("%s in the image phase: %v", c.name, got)
		}
		if got := eligible(c.r, KindPrivate); got != c.privv {
			t.Errorf("%s in the private phase: %v", c.name, got)
		}
	}
}

func TestPassOrder(t *testing.T) {
	f, b := newFake(priv(1), img(1), priv(1), img(1))
	sweep(t, New(f, 512, f.now), time.Hour)
	var got []uintptr
	for _, c := range f.calls {
		got = append(got, c.addr)
	}
	if want := []uintptr{b[1], b[3], b[0], b[2]}; !slices.Equal(got, want) {
		t.Fatalf("lock order %#x, want %#x", got, want)
	}
}

func TestChunks(t *testing.T) {
	f, b := newFake(priv(10))
	sweep(t, New(f, 512, f.now), time.Hour)
	if want := []call{{b[0], 4 * mib}, {b[0] + 4*mib, 4 * mib}, {b[0] + 8*mib, 2 * mib}}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls %v, want %v", f.calls, want)
	}
}

func TestSliceStopsAndResumes(t *testing.T) {
	f, b := newFake(priv(40))
	f.step = 8 * time.Millisecond
	s := New(f, 512, f.now)
	if s.Slice(20*time.Millisecond) || len(f.calls) != 3 {
		t.Fatalf("first slice: %d calls, want 3", len(f.calls))
	}
	s.Slice(20 * time.Millisecond)
	if f.calls[3].addr != b[0]+12*mib {
		t.Fatalf("second slice starts at %#x, want base+12 MiB", f.calls[3].addr)
	}
	sweep(t, s, 20*time.Millisecond)
	g, _ := newFake(priv(40))
	sweep(t, New(g, 512, g.now), time.Hour)
	if !slices.Equal(f.calls, g.calls) {
		t.Fatalf("sliced %v\nwhole  %v", f.calls, g.calls)
	}
}

func TestBudgetStopsLocking(t *testing.T) {
	f, _ := newFake(img(4), priv(4), priv(4))
	s := New(f, 8, f.now)
	sweep(t, s, time.Hour)
	if p, ok := s.Last(); !ok || p != (Pass{LockedMB: 8, ImageMB: 4, Fail: 1}) {
		t.Fatalf("Last() = %+v, %v", p, ok)
	}
}

// refused runs one pass over an 8-MiB-or-larger first region (fail set up by the caller) and a 1-MiB second one.
func refused(t *testing.T, f *fake, b []uintptr) Pass {
	t.Helper()
	s := New(f, 512, f.now)
	sweep(t, s, time.Hour)
	p, _ := s.Last()
	if f.calls[len(f.calls)-1].addr != b[1] {
		t.Fatalf("the next region was not locked: %v", f.calls)
	}
	return p
}

func TestRefusalCounts(t *testing.T) {
	f, b := newFake(priv(8), priv(1))
	f.errAt[b[0]] = errors.New("refused")
	if p := refused(t, f, b); p.Fail != 1 || len(f.calls) != 2 {
		t.Fatalf("%+v, calls %v: want Fail 1 and no further lock in the region", p, f.calls)
	}
}

func TestRefusalOnVanishedRangeIsNotAFailure(t *testing.T) {
	f, b := newFake(priv(8), priv(1))
	f.errAt[b[0]], f.vanish = errors.New("gone"), true
	if p := refused(t, f, b); p.Fail != 0 {
		t.Fatalf("%+v, want Fail 0", p)
	}
}

func TestRefusalOnLaterChunkCounts(t *testing.T) {
	f, b := newFake(priv(12), priv(1))
	f.errAt[b[0]+4*mib] = errors.New("refused")
	if p := refused(t, f, b); p.Fail != 1 || p.LockedMB != 5 {
		t.Fatalf("%+v, want Fail 1, LockedMB 5", p)
	}
}

func TestQuotaRefusalAlwaysCounts(t *testing.T) {
	f, b := newFake(priv(8), priv(1))
	f.errAt[b[0]], f.vanish = syscall.Errno(1453), true
	if p := refused(t, f, b); p.Fail != 1 {
		t.Fatalf("%+v, want Fail 1", p)
	}
}

func TestGuardAppearsBetweenSlices(t *testing.T) {
	f, b := newFake(priv(40))
	f.step = 8 * time.Millisecond
	s := New(f, 512, f.now)
	s.Slice(20 * time.Millisecond)
	f.regs[f.split(b[0]+12*mib)].Protect = pGuard | pRW
	sweep(t, s, 20*time.Millisecond)
	if len(f.calls) != 3 {
		t.Fatalf("calls %v: a guard page was locked", f.calls)
	}
}

func TestSliceReportsPassDone(t *testing.T) {
	f, _ := newFake(priv(40)) // 10 chunks, 3 per slice
	f.step = 8 * time.Millisecond
	s := New(f, 512, f.now)
	if got := sweep(t, s, 20*time.Millisecond); !slices.Equal(got, []bool{false, false, false, true}) {
		t.Fatalf("slices %v", got)
	}
	if s.Slice(20 * time.Millisecond) {
		t.Fatal("the first slice of pass 2 reported a pass")
	}
}

func TestLastOnlyAfterCompletePass(t *testing.T) {
	f, b := newFake(priv(16), priv(8))
	f.step = 8 * time.Millisecond
	s := New(f, 512, f.now)
	if _, ok := s.Last(); ok {
		t.Fatal("Last before the first pass")
	}
	sweep(t, s, 20*time.Millisecond)
	if p, ok := s.Last(); !ok || p.LockedMB != 24 {
		t.Fatalf("pass 1: %+v, %v", p, ok)
	}
	f.regs[f.find(b[1])].Committed = false
	if s.Slice(20 * time.Millisecond) {
		t.Fatal("pass 2 done in one slice")
	}
	if p, _ := s.Last(); p.LockedMB != 24 {
		t.Fatalf("midway through pass 2: %+v", p)
	}
	sweep(t, s, 20*time.Millisecond)
	if p, _ := s.Last(); p.LockedMB != 16 {
		t.Fatalf("pass 2: %+v, want LockedMB 16", p)
	}
}

func TestNilSweeperLast(t *testing.T) {
	if _, ok := (*Sweeper)(nil).Last(); ok {
		t.Fatal("nil Sweeper has a pass")
	}
}

func TestInvalidParameterCountsAsRefused(t *testing.T) {
	f, b := newFake(priv(8), priv(1))
	f.errAt[b[0]] = syscall.Errno(87) // ERROR_INVALID_PARAMETER on a still-committed page (NVML leaves one)
	if p := refused(t, f, b); p != (Pass{LockedMB: 1, Fail: 0, Refused: 1}) || len(f.calls) != 2 {
		t.Fatalf("%+v, calls %v: want Refused 1, Fail 0 and no further lock in the region", p, f.calls)
	}
}

func TestPassLogs(t *testing.T) {
	err := errors.New("x")
	for _, c := range []struct {
		name    string
		prev, p Pass
		slow    time.Duration
		want    []string
	}{
		{"quiet", Pass{}, Pass{LockedMB: 9}, 20 * time.Millisecond, nil},
		{"first fail", Pass{}, Pass{Fail: 2}, 0, []string{"mem lock: 2 regions skipped or refused; last error: x"}},
		{"fail again", Pass{Fail: 1}, Pass{Fail: 2}, 0, nil},
		{"first refused", Pass{Fail: 1}, Pass{Fail: 1, Refused: 1}, 0, []string{"mem lock: 1 regions Windows cannot lock (error 87)"}},
		{"refused again", Pass{Refused: 1}, Pass{Refused: 1}, 0, nil},
		{"slow", Pass{}, Pass{}, 21500 * time.Microsecond, []string{"mem lock: slowest chunk 22 ms"}},
		{"all", Pass{}, Pass{Fail: 1, Refused: 1}, 30 * time.Millisecond, []string{
			"mem lock: 1 regions skipped or refused; last error: x",
			"mem lock: 1 regions Windows cannot lock (error 87)",
			"mem lock: slowest chunk 30 ms"}},
	} {
		if got := passLogs(c.prev, c.p, c.slow, err); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
