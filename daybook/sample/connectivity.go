package sample

import (
	"fmt"
	"time"
)

const (
	connEvery = 10 * time.Second
	connStale = 30 * time.Second // an older reading is not live: a hung COM call must not show as a reading
)

// NLM_CONNECTIVITY bits (netlistmgr.h). The manager reports only the highest level, so online reads 0x440 with no
// local bits, and internet implies local. The NOTRAFFIC bits 0x1 and 0x2 count for neither.
// ConnInternet and ConnLocal read the flags; the rollup uses them too.
func ConnInternet(f uint32) bool { return f&(0x40|0x400) != 0 }
func ConnLocal(f uint32) bool    { return f&(0x10|0x20|0x40|0x100|0x200|0x400) != 0 }

type connResult struct {
	flags uint32
	err   string
}

// ConnSampler fills Win.Connectivity from Windows' own verdict (no packets sent) and emits net-state and power-state
// events. Extra only kicks and copies; Read runs single-flight in slot. It stores no network name or address.
type ConnSampler struct {
	Read func() (uint32, error)
	slot bgSlot[connResult]
	msg  string // tick goroutine from here down

	last    *uint32
	acKnown bool
	ac      bool
}

func (s *ConnSampler) Extra(now time.Time, f *Frame) {
	if f.Win == nil {
		return
	}
	s.slot.kick(connEvery, func() connResult {
		v, err := s.Read()
		if err != nil {
			return connResult{err: err.Error()}
		}
		return connResult{flags: v}
	})
	r, ended := s.slot.latestAt()
	var cur *uint32
	if !ended.IsZero() && now.Sub(ended) <= connStale && r.err == "" {
		v := r.flags
		cur = &v
	}
	if r.err != "" && r.err != s.msg { // once per distinct error
		f.Events = append(f.Events, Event{T: f.T, Kind: "probe-error", Text: "connectivity: " + r.err})
	}
	s.msg = r.err
	s.observe(f, cur)
}

// observe sets Win.Connectivity and emits the change events. A nil reading is not a change and keeps the baseline.
func (s *ConnSampler) observe(f *Frame, cur *uint32) {
	f.Win.Connectivity = cur
	if cur != nil {
		if s.last != nil {
			for _, b := range []struct {
				name string
				is   func(uint32) bool
			}{{"internet", ConnInternet}, {"local", ConnLocal}} {
				if was, now := b.is(*s.last), b.is(*cur); was != now {
					f.Events = append(f.Events, Event{T: f.T, Kind: "net-state", Text: fmt.Sprintf("%s: %s -> %s", b.name, yn(was), yn(now))})
				}
			}
		}
		s.last = cur
	}
	// OnAC is false in every frame whose PDH state is not ok (start, sleep resume), so only ok frames count.
	if f.Win.SatState != "ok" {
		return
	}
	if s.acKnown && s.ac != f.Win.OnAC {
		text := "on battery"
		if f.Win.OnAC {
			text = "on AC"
		}
		f.Events = append(f.Events, Event{T: f.T, Kind: "power-state", Text: text})
	}
	s.acKnown, s.ac = true, f.Win.OnAC
}

func yn(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
