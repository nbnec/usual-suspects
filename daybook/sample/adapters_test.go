package sample

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func ifr(luid uint64, name string, in, out uint64) ifRow {
	return ifRow{Luid: luid, Name: name, Desc: name + " desc", Type: 6, Oper: ifOperUp, In: in, Out: out}
}

func adaptersOn(reads ...[]ifRow) *AdapterSampler {
	i := 0
	return &AdapterSampler{Read: func() ([]ifRow, error) { i++; return reads[min(i, len(reads))-1], nil }}
}

func byName(l []NetAdapter) map[string]NetAdapter {
	m := map[string]NetAdapter{}
	for _, a := range l {
		m[a.Name] = a
	}
	return m
}

func TestAdapterRates(t *testing.T) {
	loop := ifRow{Luid: 9, Name: "Loopback", Type: ifTypeLoopback, Oper: ifOperUp, In: 5, Out: 5}
	filter := ifr(8, "Wi-Fi-QoS Packet Scheduler-0000", 1, 1)
	filter.Flags = ifFilterFlag | 1
	s := adaptersOn(
		[]ifRow{ifr(1, "Tailscale", 1000, 500), ifr(2, "Wi-Fi", 5000, 5000), loop, filter},
		[]ifRow{ifr(1, "Tailscale", 3000, 600), ifr(2, "Wi-Fi", 4000, 9000), ifr(3, "Late (new)", 7000, 7000), loop, filter},
		[]ifRow{ifr(1, "Tailscale", 3000, 600), ifr(2, "Wi-Fi", 4100, 9000), ifr(3, "Late (new)", 7500, 7000)},
	)
	if r := s.run(t0); len(r.list) != 0 || r.err != "" {
		t.Fatalf("first read has no baseline, so no rate: %+v", r)
	}
	r := s.run(t0.Add(2 * time.Second))
	got := byName(r.list)
	if len(got) != 1 {
		t.Fatalf("want Tailscale only (Wi-Fi counter went backwards, Late is new, loopback and filter skipped): %+v", r.list)
	}
	if a := got["Tailscale"]; a.Rx != 1000 || a.Tx != 50 || !a.Up || a.Desc != "Tailscale desc" {
		t.Errorf("Tailscale %+v", a)
	}
	got = byName(s.run(t0.Add(3 * time.Second)).list)
	if a := got["Wi-Fi"]; len(got) != 3 || a.Rx != 100 || a.Tx != 0 || got["Late (new)"].Rx != 500 || got["Tailscale"].Rx != 0 {
		t.Errorf("after the gap, a backwards counter rebaselined: %+v", got)
	}
}

func TestAdapterStateAndSleep(t *testing.T) {
	down := ifr(1, "Tailscale", 2000, 0)
	down.Oper = 2
	s := adaptersOn([]ifRow{ifr(1, "Tailscale", 1000, 0)}, []ifRow{down}, []ifRow{ifr(1, "Tailscale", 2500, 0)})
	s.run(t0)
	if a := byName(s.run(t0.Add(time.Second)).list)["Tailscale"]; a.Up || a.Rx != 1000 {
		t.Errorf("OperStatus 2 is not up: %+v", a)
	}
	s.ResetRates()
	if r := s.run(t0.Add(2 * time.Second)); len(r.list) != 0 {
		t.Errorf("first read after a sleep has no rate: %+v", r.list)
	}
}

func TestAdapterErrorOncePerDistinct(t *testing.T) {
	s := &AdapterSampler{Read: func() ([]ifRow, error) { return nil, errors.New("GetIfTable2: boom") }}
	var events []string
	for range 3 {
		f := &Frame{Win: &Win{}}
		s.slot.mu.Lock()
		s.slot.v, s.slot.ended, s.slot.at = s.run(t0), time.Now(), time.Now() // at: not due, so Extra only copies
		s.slot.mu.Unlock()
		s.Extra(time.Now(), f)
		for _, e := range f.Events {
			events = append(events, e.Kind+" "+e.Text)
		}
		if f.Win.Adapters != nil {
			t.Fatalf("adapters from a failed read: %+v", f.Win.Adapters)
		}
	}
	if len(events) != 1 || !strings.HasPrefix(events[0], "probe-error adapters: ") || !strings.Contains(events[0], "boom") {
		t.Errorf("events %q, want one", events)
	}
}

func TestAdapterKeepRule(t *testing.T) {
	mk := func(luid uint64, name string, oper uint32, in, out uint64) ifRow {
		r := ifr(luid, name, in, out)
		r.Oper = oper
		return r
	}
	s := adaptersOn(
		[]ifRow{mk(1, "down zero", 2, 0, 0), mk(2, "down used", 2, 100, 0), mk(3, "up zero", ifOperUp, 0, 0), mk(4, "gone", 6, 0, 0)},
		[]ifRow{mk(1, "down zero", 2, 0, 0), mk(2, "down used", 2, 300, 0), mk(3, "up zero", ifOperUp, 0, 0), mk(4, "gone", 6, 0, 0)},
	)
	s.run(t0)
	got := byName(s.run(t0.Add(time.Second)).list)
	if len(got) != 2 || got["down used"].Up || got["down used"].Rx != 200 || !got["up zero"].Up || got["up zero"].Rx != 0 {
		t.Errorf("%+v", got)
	}
}
