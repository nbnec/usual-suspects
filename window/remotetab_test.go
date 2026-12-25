package main

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"testing"
	"time"
)

var testBandNames = []string{"host.psi.cpu.some"}

// hoursEnding is n hourly buckets ending at T=last, with value v.
func hoursEnding(last int64, n int, v float64) []serverBucket {
	var bs []serverBucket
	for i := n - 1; i >= 0; i-- {
		bs = append(bs, serverBucket{T: last - int64(i)*3600, Step: 3600,
			Series: map[string]serverAgg{"host.psi.cpu.some": {Min: v, Max: v, Sum: v * 3600, Count: 3600}}})
	}
	return bs
}

// bandRig is a tab whose fetches are recorded and answered by reply.
type bandRig struct {
	s      *srvTab
	ranges []int64
	reply  func(rangeSec int64) ([]serverBucket, error)
}

func newBandRig() *bandRig {
	r := &bandRig{s: newSrvTab(3600)}
	r.s.fetch = func(_ context.Context, rangeSec, _ int64, _ []string) ([]serverBucket, error) {
		r.ranges = append(r.ranges, rangeSec)
		return r.reply(rangeSec)
	}
	return r
}

// tick runs one bandTick as if the last try was an hour ago, and waits for its fetch.
func (r *bandRig) tick(t *testing.T, names []string) {
	t.Helper()
	r.s.bandMu.Lock()
	r.s.bandTry = time.Now().Add(-time.Hour)
	r.s.bandMu.Unlock()
	r.s.bandTick(nil, names, false)
	for i := 0; ; i++ {
		r.s.bandMu.Lock()
		busy := r.s.bandBusy
		r.s.bandMu.Unlock()
		if !busy {
			return
		}
		if i > 2000 {
			t.Fatal("fetch never finished")
		}
		time.Sleep(time.Millisecond)
	}
}

func hourNow() int64 { return time.Now().Unix() / 3600 * 3600 }

func dupFree(bs []serverBucket) bool {
	return slices.IsSortedFunc(bs, func(a, b serverBucket) int { return int(a.T - b.T) }) &&
		len(slices.CompactFunc(slices.Clone(bs), func(a, b serverBucket) bool { return a.T == b.T })) == len(bs)
}

func TestBandTickIncremental(t *testing.T) {
	r := newBandRig()
	h := hourNow() - 3600
	r.reply = func(int64) ([]serverBucket, error) { return hoursEnding(h, 720, 1), nil }
	r.tick(t, testBandNames)
	if r.ranges[0] != 30*86400 {
		t.Fatalf("first range = %d, want 30 d", r.ranges[0])
	}
	r.reply = func(int64) ([]serverBucket, error) { return hoursEnding(h+3600, 2, 2), nil } // the held open hour and the new one
	r.tick(t, testBandNames)
	if len(r.ranges) != 2 || r.ranges[1] > 2*3600 {
		t.Fatalf("ranges = %v, want a second request of at most 2 h", r.ranges)
	}
	if n := len(r.s.bandRaw); n != 720 || !dupFree(r.s.bandRaw) || r.s.bandRaw[719].T != h+3600 {
		t.Fatalf("held = %d buckets, dupFree %v", n, dupFree(r.s.bandRaw))
	}
	if r.s.bandHours != 720 || r.s.bands == nil {
		t.Fatalf("bandHours %d, bands %v", r.s.bandHours, r.s.bands)
	}
}

func TestBandTickFullAfterGap(t *testing.T) {
	r := newBandRig()
	r.reply = func(int64) ([]serverBucket, error) { return hoursEnding(hourNow()-3*3600, 100, 1), nil } // newest 3 h old
	r.tick(t, testBandNames)
	r.tick(t, testBandNames)
	if r.ranges[1] != 30*86400 {
		t.Fatalf("after a gap: range = %d, want 30 d", r.ranges[1])
	}
	r.reply = func(int64) ([]serverBucket, error) { return nil, errors.New("boom") }
	r.tick(t, testBandNames)
	r.reply = func(int64) ([]serverBucket, error) { return hoursEnding(hourNow(), 100, 1), nil }
	r.s.bandMu.Lock()
	r.s.bandTry = time.Now().Add(-time.Hour)
	r.s.bandMu.Unlock()
	r.tick(t, testBandNames)
	if got := r.ranges[len(r.ranges)-1]; got != 30*86400 {
		t.Fatalf("after an error: range = %d, want 30 d", got)
	}
	r.tick(t, []string{"probe.internet_ms"}) // fresh data, new names
	if got := r.ranges[len(r.ranges)-1]; got != 30*86400 {
		t.Fatalf("after a names change: range = %d, want 30 d", got)
	}
}

// A full fetch replaces the held buckets: hours the collector no longer returns (a wiped data dir) do not persist.
func TestBandTickFullFetchReplaces(t *testing.T) {
	r := newBandRig()
	h := hourNow()
	r.reply = func(int64) ([]serverBucket, error) { return hoursEnding(h-3*3600, 100, 1), nil } // newest 3 h old: next is a gap
	r.tick(t, testBandNames)
	r.reply = func(int64) ([]serverBucket, error) { return hoursEnding(h, 50, 2), nil }
	r.tick(t, testBandNames)
	if r.ranges[1] != 30*86400 {
		t.Fatalf("second range = %d, want 30 d", r.ranges[1])
	}
	if n := len(r.s.bandRaw); n != 50 || r.s.bandRaw[0].T != h-49*3600 || r.s.bandHours != 50 {
		t.Fatalf("held %d buckets (hours %d), want the 50 of the reply only", n, r.s.bandHours)
	}
}

func TestBandsTrimmed(t *testing.T) {
	s := newSrvTab(3600)
	last := hourNow()
	s.setBands(hoursEnding(last-40*86400, 24, 1), testBandNames, nil)
	s.setBands(hoursEnding(last, 720, 1), testBandNames, nil)
	if n := len(s.bandRaw); n != 720 || s.bandRaw[0].T != last-719*3600 {
		t.Fatalf("held %d buckets, oldest %d: older than 30 d kept", n, s.bandRaw[0].T)
	}
}

func TestOpenHourReplaced(t *testing.T) {
	s := newSrvTab(3600)
	last := hourNow()
	s.setBands(hoursEnding(last, 100, 1), testBandNames, nil)
	s.setBands(hoursEnding(last, 1, 7), testBandNames, nil) // the open hour, closed since
	if n := len(s.bandRaw); n != 100 || !dupFree(s.bandRaw) {
		t.Fatalf("held %d buckets, want 100 without duplicates", n)
	}
	if got := s.bandRaw[99].Series["host.psi.cpu.some"].Sum; got != 7*3600 {
		t.Fatalf("open hour not replaced: sum %v", got)
	}
}

// TestBandRawSize logs the heap a full 30 d hold takes, for the window's memory ledger.
func TestBandRawSize(t *testing.T) {
	names := []string{"host.psi.cpu.some", "probe.internet_ms", "probe.watcher_rx"}
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	s := newSrvTab(3600)
	var bs []serverBucket
	for _, b := range hoursEnding(hourNow(), 721, 1) {
		b.Series = map[string]serverAgg{}
		for _, n := range names {
			b.Series[n] = serverAgg{Min: 1, Max: 2, Sum: 3, Count: 4}
		}
		bs = append(bs, b)
	}
	s.setBands(bs, names, nil)
	bs = nil
	runtime.GC()
	runtime.ReadMemStats(&m1)
	t.Logf("bandRaw: %d buckets x %d series held: %d bytes", len(s.bandRaw), len(names), int64(m1.HeapAlloc)-int64(m0.HeapAlloc))
	runtime.KeepAlive(s)
}
