package store

import (
	"testing"

	"daybook/sample"
)

// TestSelfTickSeries: the tick CPU and scan wall are series when measured (0 included) and absent when not.
func TestSelfTickSeries(t *testing.T) {
	v := func(x float64) *float64 { return &x }
	for _, c := range []struct {
		self      sample.Self
		cpu, scan bool
	}{
		{sample.Self{TickCPUMs: v(2), ScanMs: v(0)}, true, true},
		{sample.Self{TickCPUMs: v(0)}, true, false},
		{sample.Self{}, false, false},
	} {
		a := newAcc(base, 1)
		a.add(&sample.Frame{T: base, Self: c.self})
		_, cpu := a.b.Series["self.tick_cpu_ms"]
		_, scan := a.b.Series["self.scan_ms"]
		if cpu != c.cpu || scan != c.scan {
			t.Errorf("%+v: tick_cpu_ms %v scan_ms %v, want %v %v", c.self, cpu, scan, c.cpu, c.scan)
		}
	}
}

// TestScanCPURounded: a stored frame's scan CPU is rounded like its scan wall.
func TestScanCPURounded(t *testing.T) {
	v := func(x float64) *float64 { return &x }
	f := quantize(sample.Frame{T: base, Self: sample.Self{ScanMs: v(12.345), ScanCPUMs: v(6.789)}})
	if f.Self.ScanCPUMs == nil || *f.Self.ScanCPUMs != 6.8 || *f.Self.ScanMs != 12.3 {
		t.Fatalf("scanMs %v scanCpuMs %+v", *f.Self.ScanMs, f.Self)
	}
}

// TestShedSurvivesRollup: self.shed is 0 or 1 per frame, so a minute bucket's mean is the share of its seconds shed.
func TestShedSurvivesRollup(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	fs := run1Hz(1, base, 61) // the 61st frame closes the minute
	for i := range 30 {
		fs[2*i].Self.Shed = true
	}
	feed(t, s, fs...)
	bs, err := s.Query(base, base+59, 60)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if len(bs) != 1 {
		t.Fatalf("buckets %+v", bs)
	}
	if g := bs[0].Series["self.shed"]; g.Count != 60 || g.Sum/float64(g.Count) != 0.5 || g.Min != 0 || g.Max != 1 {
		t.Fatalf("self.shed %+v", g)
	}
}

// TestNoIOCgroupHasNoIOSeries: a cgroup without io.stat keeps its CPU series but gets no io_* series.
func TestNoIOCgroupHasNoIOSeries(t *testing.T) {
	a := newAcc(base, 1)
	a.add(&sample.Frame{T: base, Cgroups: []sample.Cgroup{
		{Kind: "user", Name: "first.last (user)", CPU: 5, NoIO: true},
		{Kind: "service", Name: "web", CPU: 1},
	}})
	for k, want := range map[string]bool{
		"cg.user/first.last (user).cpu":      true,
		"cg.user/first.last (user).io_read":  false,
		"cg.user/first.last (user).io_write": false,
		"cg.service/web.io_read":             true,
	} {
		if _, ok := a.b.Series[k]; ok != want {
			t.Errorf("series %q present %v, want %v", k, ok, want)
		}
	}
}

// TestQuantizeStagesCopies: the map is shared with the stream and the flight recorder, so quantize rounds into a new one.
func TestQuantizeStagesCopies(t *testing.T) {
	in := map[string]float64{"host": 1.26}
	v := 1.26
	s := quantize(sample.Frame{T: base, Self: sample.Self{Stages: in, WakeMs: &v, TailMs: &v}}).Self
	if s.Stages["host"] != 1.3 || in["host"] != 1.26 || *s.WakeMs != 1.3 || *s.TailMs != 1.3 || v != 1.26 {
		t.Fatalf("stages %v (input %v) wakeMs %v tailMs %v", s.Stages, in, *s.WakeMs, *s.TailMs)
	}
}

// TestRootFreeUnknownWritesNoPoint: free space that was not read is not "0 bytes free"; a full disk is.
func TestRootFreeUnknownWritesNoPoint(t *testing.T) {
	for _, c := range []struct {
		host sample.Host
		want bool
	}{{sample.Host{}, false}, {sample.Host{RootTotal: 100}, true}} {
		a := newAcc(base, 1)
		a.add(&sample.Frame{T: base, Host: c.host})
		if _, ok := a.b.Series["host.root.free"]; ok != c.want {
			t.Errorf("%+v: point %v, want %v", c.host, ok, c.want)
		}
	}
}
