package sample

import (
	"math"
	"sync/atomic"
	"time"
)

const (
	adapterEvery   = 5 * time.Second  // GetIfTable2 costs about 0.9 ms CPU, three times the 0.3 ms tick gate: read it in a slot
	adapterStale   = 30 * time.Second // an older result is not live: a hung read must not show as a reading
	ifTypeLoopback = 24               // IF_TYPE_SOFTWARE_LOOPBACK
	ifFilterFlag   = 0x2              // InterfaceAndOperStatusFlags.FilterInterface
	ifOperUp       = 1                // IfOperStatusUp
)

// ifRow is the part of a MIB_IF_ROW2 this sampler reads. Addresses are not in it: nothing here may read or store one.
type ifRow struct {
	Luid       uint64
	Name, Desc string
	Type       uint32
	Flags      uint8
	Oper       uint32
	In, Out    uint64
}

type ifCounters struct{ in, out uint64 }

type adapterResult struct {
	list []NetAdapter
	err  string
}

// AdapterSampler fills Win.Adapters from the OS interface counters. Extra only kicks and copies; run is single-flight
// in slot, so prev and prevAt belong to it. An adapter with no rate yet (first sight, a counter that went backwards,
// the first read after a sleep) is left out for that round: a fabricated 0 B/s is not a reading.
type AdapterSampler struct {
	Read   func() ([]ifRow, error)
	slot   bgSlot[adapterResult]
	msg    string // tick goroutine
	resume atomic.Bool

	prev   map[uint64]ifCounters
	prevAt time.Time
}

// ResetRates, after a sleep, drops the baseline: the counters kept counting while the clock did not describe it.
func (s *AdapterSampler) ResetRates() { s.resume.Store(true) }

func (s *AdapterSampler) Extra(now time.Time, f *Frame) {
	if f.Win == nil {
		return
	}
	s.slot.kick(adapterEvery, func() adapterResult { return s.run(now) })
	r, ended := s.slot.latestAt()
	if !ended.IsZero() && now.Sub(ended) <= adapterStale {
		f.Win.Adapters = r.list
	}
	if r.err != "" && r.err != s.msg { // once per distinct error
		f.Events = append(f.Events, Event{T: f.T, Kind: "probe-error", Text: "adapters: " + r.err})
	}
	s.msg = r.err
}

func (s *AdapterSampler) run(now time.Time) adapterResult {
	rows, err := s.Read()
	if err != nil {
		return adapterResult{err: err.Error()}
	}
	if s.resume.Swap(false) {
		s.prev = nil
	}
	dt := now.Sub(s.prevAt).Seconds()
	cur := make(map[uint64]ifCounters, len(rows))
	var list []NetAdapter
	for _, r := range rows {
		if r.Type == ifTypeLoopback || r.Flags&ifFilterFlag != 0 {
			continue
		}
		cur[r.Luid] = ifCounters{r.In, r.Out}
		if r.Oper != ifOperUp && r.In == 0 && r.Out == 0 { // a down adapter that never carried a byte is not worth a frame slot
			continue
		}
		p, ok := s.prev[r.Luid]
		if !ok || dt <= 0 || r.In < p.in || r.Out < p.out {
			continue
		}
		list = append(list, NetAdapter{Name: r.Name, Desc: r.Desc, Up: r.Oper == ifOperUp,
			Rx: math.Round(float64(r.In-p.in) / dt), Tx: math.Round(float64(r.Out-p.out) / dt)})
	}
	s.prev, s.prevAt = cur, now
	return adapterResult{list: list}
}
