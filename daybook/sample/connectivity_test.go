package sample

import (
	"strings"
	"testing"
	"time"
)

func TestConnectivityBits(t *testing.T) {
	for _, c := range []struct {
		flags           uint32
		internet, local bool
	}{{0x440, true, true}, {0x22, false, true}, {0x40, true, true}, {0, false, false}, {0x3, false, false}} {
		if i, l := ConnInternet(c.flags), ConnLocal(c.flags); i != c.internet || l != c.local {
			t.Errorf("%#x: internet %v local %v, want %v %v", c.flags, i, l, c.internet, c.local)
		}
	}
}

func cp(v uint32) *uint32 { return &v }

func eventTexts(f *Frame, kind string) []string {
	var out []string
	for _, e := range f.Events {
		if e.Kind == kind {
			out = append(out, e.Text)
		}
	}
	return out
}

func TestNetStateEvents(t *testing.T) {
	run := func(seq ...*uint32) []string {
		s := &ConnSampler{}
		var all []string
		for _, r := range seq {
			f := &Frame{T: 1, Win: &Win{}}
			s.observe(f, r)
			all = append(all, eventTexts(f, "net-state")...)
		}
		return all
	}
	if got := run(cp(0x440), cp(0x440)); len(got) != 0 {
		t.Errorf("first reading / unchanged: %q", got)
	}
	if got := run(cp(0x440), nil, cp(0x440)); len(got) != 0 {
		t.Errorf("a nil between equal readings: %q", got)
	}
	if got := run(cp(0x440), nil, cp(0)); len(got) != 2 || got[0] != "internet: yes -> no" || got[1] != "local: yes -> no" {
		t.Errorf("one event per changed bit across a nil: %q", got)
	}
	got := run(cp(0x440), cp(0x22), cp(0x440))
	if len(got) != 2 || got[0] != "internet: yes -> no" || got[1] != "internet: no -> yes" {
		t.Errorf("0x440, 0x22, 0x440: %q, want two internet events", got)
	}
	if got := run(cp(0), cp(0x20)); len(got) != 1 || got[0] != "local: no -> yes" {
		t.Errorf("%q", got)
	}
}

func TestPowerStateEvents(t *testing.T) {
	type fr struct {
		ok, ac bool
	}
	pending, ok := func(ac bool) fr { return fr{false, ac} }, func(ac bool) fr { return fr{true, ac} }
	for _, c := range []struct {
		name string
		seq  []fr
		want []string
	}{
		{"pending then ok", []fr{pending(false), pending(false), ok(true), ok(true)}, nil},
		{"ok to battery", []fr{ok(true), ok(false)}, []string{"on battery"}},
		{"resume", []fr{ok(true), pending(false), ok(true)}, nil},
		{"resume then unplug", []fr{ok(true), pending(false), ok(false)}, []string{"on battery"}},
		{"back on AC", []fr{ok(false), ok(true)}, []string{"on AC"}},
	} {
		s := &ConnSampler{}
		var got []string
		for _, x := range c.seq {
			w := &Win{OnAC: x.ac}
			if x.ok {
				w.SatState = "ok"
			} else {
				w.SatState = "pdh: stuck since 5"
			}
			f := &Frame{T: 1, Win: w}
			s.observe(f, nil)
			got = append(got, eventTexts(f, "power-state")...)
		}
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestConnectivityOffTick(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	s := &ConnSampler{Read: func() (uint32, error) { <-block; return 0x440, nil }}
	done := make(chan struct{})
	go func() { s.Extra(time.Now(), &Frame{Win: &Win{}}); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Extra waited for the blocked read")
	}
}

func TestConnectivityStaleAndError(t *testing.T) {
	s := &ConnSampler{}
	now := time.Now()
	set := func(r connResult, ended time.Time) {
		s.slot.mu.Lock()
		s.slot.v, s.slot.ended, s.slot.at = r, ended, now // at: not due
		s.slot.mu.Unlock()
	}
	f := &Frame{Win: &Win{}}
	set(connResult{flags: 0}, now)
	s.Extra(now, f)
	if f.Win.Connectivity == nil || *f.Win.Connectivity != 0 {
		t.Fatalf("a fresh 0 must be a pointer to 0: %v", f.Win.Connectivity)
	}
	f = &Frame{Win: &Win{}}
	set(connResult{flags: 0x440}, now.Add(-31*time.Second))
	s.Extra(now, f)
	if f.Win.Connectivity != nil {
		t.Errorf("a reading older than 30 s must read as nil")
	}
	for i := range 3 {
		f = &Frame{Win: &Win{}}
		set(connResult{err: "boom"}, now)
		s.Extra(now, f)
		if got := eventTexts(f, "probe-error"); (i == 0) != (len(got) == 1) || (i == 0 && !strings.Contains(got[0], "boom")) {
			t.Errorf("run %d: probe-errors %q, want one on the first only", i, got)
		}
	}
	(&ConnSampler{}).Extra(now, &Frame{}) // no Win: returns before touching the slot
}
