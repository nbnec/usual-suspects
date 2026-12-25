package sample

import (
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

var le = binary.LittleEndian

// tempDescriptor is a STORAGE_TEMPERATURE_DATA_DESCRIPTOR with one entry.
func tempDescriptor(c, over int16) []byte {
	b := make([]byte, 40)
	le.PutUint16(b[12:], 1)
	le.PutUint16(b[26:], uint16(c))
	le.PutUint16(b[28:], uint16(over))
	return b
}

func TestParseTemperatureDescriptor(t *testing.T) {
	c, warn, err := parseTemperatureDescriptor(tempDescriptor(52, 110))
	if err != nil || c != 52 || warn != 110 {
		t.Fatalf("%v %v %v", c, warn, err)
	}
	if c, _, err := parseTemperatureDescriptor(tempDescriptor(-5, 110)); err != nil || c != -5 {
		t.Fatalf("a negative SHORT: %v %v", c, err)
	}
	empty := tempDescriptor(52, 110)
	le.PutUint16(empty[12:], 0)
	for name, b := range map[string][]byte{
		"short":     tempDescriptor(52, 110)[:39],
		"no entry":  empty,
		"no sensor": tempDescriptor(-32768, 110), // what an NVMe with no second sensor reads
	} {
		if _, _, err := parseTemperatureDescriptor(b); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func u32(v uint32) []byte { return le.AppendUint32(nil, v) }

func TestBatteryTenthsKelvin(t *testing.T) {
	c, err := batteryTenthsKelvin(u32(3031))
	if err != nil || c < 29.94 || c > 29.96 {
		t.Fatalf("%v %v", c, err)
	}
	for _, b := range [][]byte{u32(3031)[:3], u32(0)} {
		if _, err := batteryTenthsKelvin(b); err == nil {
			t.Errorf("% x: no error", b)
		}
	}
}

func batStatus(capacity, rate uint32) []byte {
	b := make([]byte, 16)
	le.PutUint32(b, 4) // discharging
	le.PutUint32(b[4:], capacity)
	le.PutUint32(b[8:], 16000)
	le.PutUint32(b[12:], rate)
	return b
}

func batInfo(caps, full uint32) []byte {
	b := make([]byte, 36)
	le.PutUint32(b, caps)
	le.PutUint32(b[12:], 99999) // designed capacity, not read
	le.PutUint32(b[16:], full)
	return b
}

func neg(v int32) uint32 { return uint32(v) }

func TestParseBatteryStatus(t *testing.T) {
	c, r, err := parseBatteryStatus(batStatus(50000, neg(-12345)))
	if err != nil || c == nil || r == nil || *c != 50000 || *r != -12345 {
		t.Fatalf("%v %v %v", c, r, err)
	}
	if c, r, err := parseBatteryStatus(batStatus(0, 0)); err != nil || c == nil || r == nil || *c != 0 || *r != 0 {
		t.Fatalf("zero is a reading: %v %v %v", c, r, err)
	}
	if c, r, err := parseBatteryStatus(batStatus(0xFFFFFFFF, 7)); err != nil || c != nil || r == nil {
		t.Fatalf("unknown capacity: %v %v %v", c, r, err)
	}
	if c, r, err := parseBatteryStatus(batStatus(7, 0x80000000)); err != nil || c == nil || r != nil {
		t.Fatalf("unknown rate: %v %v %v", c, r, err)
	}
	if _, _, err := parseBatteryStatus(batStatus(7, 7)[:15]); err == nil {
		t.Fatal("short status: no error")
	}

	full, rel, err := parseBatteryInfo(batInfo(0x80000000, 90000))
	if err != nil || rel || full == nil || *full != 90000 {
		t.Fatalf("%v %v %v", full, rel, err)
	}
	if full, _, err := parseBatteryInfo(batInfo(0, 0xFFFFFFFF)); err != nil || full != nil {
		t.Fatalf("unknown full: %v %v", full, err)
	}
	if _, rel, err := parseBatteryInfo(batInfo(batteryCapacityRelative, 100)); err != nil || !rel {
		t.Fatalf("relative: %v %v", rel, err)
	}
	if _, _, err := parseBatteryInfo(batInfo(0, 1)[:35]); err == nil {
		t.Fatal("short information: no error")
	}
}

// fakeBattery answers from fields and counts the calls.
type fakeBattery struct {
	tag                uint32
	tagErr             error
	status, info, temp []byte
	statusErr, infoErr error
	tempErr            error
	nTemp, nInfo       int
	closed             int
}

func (b *fakeBattery) Tag() (uint32, error) { return b.tag, b.tagErr }
func (b *fakeBattery) Status(tag uint32) ([]byte, error) {
	if tag != b.tag {
		return nil, errors.New("stale tag")
	}
	return b.status, b.statusErr
}
func (b *fakeBattery) Info(uint32) ([]byte, error) {
	b.nInfo++
	return b.info, b.infoErr
}
func (b *fakeBattery) Temperature(uint32) ([]byte, error) {
	b.nTemp++
	return b.temp, b.tempErr
}
func (b *fakeBattery) Close() { b.closed++ }

func goodBattery() *fakeBattery {
	return &fakeBattery{tag: 9, status: batStatus(50000, neg(-1000)), info: batInfo(0x80000000, 90000), temp: u32(3031)}
}

// tempsOn is a sampler over no disks and battery b; nil: no battery.
func tempsOn(b *fakeBattery) *TempSampler {
	return &TempSampler{
		NVMe:      func(fn func([]NVMeDisk)) { fn(nil) },
		DiskQuery: func(uintptr) ([]byte, error) { return nil, errors.New("no disk") },
		Battery: func() (batteryDev, error) {
			if b == nil {
				return nil, nil
			}
			return b, nil
		},
	}
}

func TestBatteryStatusSurvivesTempFailure(t *testing.T) {
	for name, tempErr := range map[string]error{"failed": errors.New("bad read"), "unsupported": errUnsupported} {
		b := goodBattery()
		b.tempErr = tempErr
		r := tempsOn(b).run(t0)
		if r.bat == nil || r.bat.CapacityMWh == nil || *r.bat.CapacityMWh != 50000 || *r.bat.RateMW != -1000 || *r.bat.FullMWh != 90000 || r.batTempC != nil {
			t.Fatalf("%s: %+v", name, r)
		}
	}
	b := goodBattery()
	b.infoErr = errors.New("bad read")
	if r := tempsOn(b).run(t0); r.bat == nil || r.bat.CapacityMWh == nil || r.bat.FullMWh != nil || r.batTempC == nil {
		t.Fatalf("information failed: %+v", r)
	}
}

func TestBatteryAbsentOrFailed(t *testing.T) {
	tagErr, statusErr, relative, noTag := goodBattery(), goodBattery(), goodBattery(), goodBattery()
	tagErr.tagErr = errors.New("tag failed")
	statusErr.statusErr = errors.New("status failed")
	relative.info = batInfo(batteryCapacityRelative, 100)
	noTag.tag = 0
	for name, c := range map[string]struct {
		dev     *fakeBattery
		wantErr string
	}{
		"no battery": {nil, ""}, "tag zero": {noTag, ""}, "relative": {relative, ""},
		"tag failed": {tagErr, "tag failed"}, "status failed": {statusErr, "status failed"},
	} {
		r := tempsOn(c.dev).run(t0)
		if r.bat != nil {
			t.Errorf("%s: battery %+v", name, r.bat)
		}
		if (c.wantErr == "") != (r.err == "") || !strings.Contains(r.err, c.wantErr) {
			t.Errorf("%s: err %q", name, r.err)
		}
	}
	s := tempsOn(nil)
	s.Battery = func() (batteryDev, error) { return nil, errors.New("open failed") }
	if r := s.run(t0); r.bat != nil || !strings.Contains(r.err, "open failed") {
		t.Fatalf("%+v", r)
	}
	b := goodBattery()
	tempsOn(b).run(t0)
	if b.closed != 1 {
		t.Fatalf("closed %d times", b.closed)
	}
}

// All three values unknown is no reading, so the frame has no battery at all.
func TestBatteryAllUnknownIsNil(t *testing.T) {
	b := goodBattery()
	b.status, b.info = batStatus(0xFFFFFFFF, 0x80000000), batInfo(0, 0xFFFFFFFF)
	if r := tempsOn(b).run(t0); r.bat != nil {
		t.Fatalf("%+v", r.bat)
	}
}

func TestBatteryNewEachRun(t *testing.T) {
	b := goodBattery()
	s := tempsOn(b)
	first := s.run(t0)
	want := *first.bat.CapacityMWh
	b.status = batStatus(40000, 0)
	second := s.run(t0.Add(10 * time.Second))
	if first.bat == second.bat || *first.bat.CapacityMWh != want || *second.bat.CapacityMWh != 40000 {
		t.Fatalf("a published Battery changed: %+v %+v", first.bat, second.bat)
	}
	if second.bat.RateMW == nil || *second.bat.RateMW != 0 {
		t.Fatalf("rate 0 lost: %v", second.bat.RateMW)
	}
}

func TestBatterySlowQueriesEvery60s(t *testing.T) {
	b := goodBattery()
	s := tempsOn(b)
	for i := range 6 { // 0 to 50 s
		if r := s.run(t0.Add(time.Duration(i) * 10 * time.Second)); r.bat == nil || r.bat.FullMWh == nil || r.batTempC == nil {
			t.Fatalf("run %d: %+v", i, r)
		}
	}
	if b.nInfo != 1 || b.nTemp != 1 {
		t.Fatalf("information %d, temperature %d, in 50 s", b.nInfo, b.nTemp)
	}
	s.run(t0.Add(60 * time.Second))
	if b.nInfo != 2 || b.nTemp != 2 {
		t.Fatalf("information %d, temperature %d, at 60 s", b.nInfo, b.nTemp)
	}
}

// A new tag is another battery, or the same one re-inserted: nothing cached may carry over.
func TestBatteryNewTagRereads(t *testing.T) {
	b := goodBattery()
	s := tempsOn(b)
	s.run(t0)
	b.tag, b.info = 10, batInfo(0, 70000)
	if r := s.run(t0.Add(10 * time.Second)); r.bat == nil || *r.bat.FullMWh != 70000 {
		t.Fatalf("%+v", r.bat)
	}
}

func TestBatteryTempUnsupportedUntilResume(t *testing.T) {
	b := goodBattery()
	b.tempErr = errUnsupported
	s := tempsOn(b)
	for i := range 4 {
		if r := s.run(t0.Add(time.Duration(i) * time.Minute)); r.err != "" {
			t.Fatalf("unsupported is not a failure: %q", r.err)
		}
	}
	if b.nTemp != 1 {
		t.Fatalf("asked %d times", b.nTemp)
	}
	s.ResetRates()
	b.tempErr = nil
	if r := s.run(t0.Add(5 * time.Minute)); r.batTempC == nil || b.nTemp != 2 {
		t.Fatalf("after a resume: %+v, asked %d times", r, b.nTemp)
	}
}

// settle waits for the slot's run to finish.
func settle(t *testing.T, s *TempSampler) {
	t.Helper()
	for range 2000 {
		s.slot.mu.Lock()
		running := s.slot.running
		s.slot.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("slot still running")
}

func TestTempsExtra(t *testing.T) {
	s := tempsOn(goodBattery())
	s.NVMe = func(fn func([]NVMeDisk)) { fn([]NVMeDisk{{Index: 3, Model: "m", h: 7}}) }
	s.DiskQuery = func(uintptr) ([]byte, error) { return tempDescriptor(52, 110), nil }

	s.Extra(time.Now(), &Frame{}) // no Win: the server
	if !s.slot.at.IsZero() {
		t.Fatal("a frame without Win kicked the slot")
	}
	s.Extra(time.Now(), &Frame{Win: &Win{}})
	settle(t, s)
	now := time.Now()
	f := &Frame{Win: &Win{}}
	s.Extra(now, f)
	w := f.Win
	if w.Battery == nil || w.BatteryTempC == nil || !slices.Equal(w.Disks, []DiskTemp{{Index: 3, Model: "m", TempC: 52, WarnC: 110}}) {
		t.Fatalf("%+v", w)
	}

	for name, at := range map[string]time.Duration{"inside 30 s": tempStale - time.Second, "over 30 s": tempStale + time.Second} {
		f = &Frame{Win: &Win{}}
		s.Extra(now.Add(at), f)
		if live := at < tempStale; (f.Win.Battery != nil) != live || (f.Win.BatteryTempC != nil) != live || (len(f.Win.Disks) > 0) != live {
			t.Errorf("%s: %+v", name, f.Win)
		}
	}
}

func TestTempsProbeErrorOncePerDistinct(t *testing.T) {
	s := tempsOn(goodBattery())
	for i, c := range []struct {
		msg  string
		want int
	}{{"first", 1}, {"first", 0}, {"second", 1}, {"", 0}, {"second", 1}} {
		s.slot.mu.Lock()
		s.slot.v.err, s.slot.at, s.slot.ended = c.msg, time.Now(), time.Now() // nothing is due
		s.slot.mu.Unlock()
		f := &Frame{Win: &Win{}}
		s.Extra(time.Now(), f)
		if len(f.Events) != c.want {
			t.Fatalf("step %d %q: %+v", i, c.msg, f.Events)
		}
		if c.want == 1 && (f.Events[0].Kind != "probe-error" || !strings.Contains(f.Events[0].Text, c.msg)) {
			t.Fatalf("step %d: %+v", i, f.Events)
		}
	}
}

func TestTempsOffTick(t *testing.T) {
	hold := make(chan struct{})
	s := tempsOn(nil)
	s.NVMe = func(fn func([]NVMeDisk)) { fn([]NVMeDisk{{h: 1}}) }
	s.DiskQuery = func(uintptr) ([]byte, error) {
		<-hold
		return tempDescriptor(40, 100), nil
	}
	done := make(chan struct{})
	go func() {
		for range 3 {
			s.Extra(time.Now(), &Frame{Win: &Win{}})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Error("Extra waits for the query")
	}
	close(hold)
	settle(t, s)
}

// A disk that does not report a temperature is absent, not failed.
func TestDiskTempAbsentAndFailed(t *testing.T) {
	s := tempsOn(nil)
	s.NVMe = func(fn func([]NVMeDisk)) { fn([]NVMeDisk{{Index: 0, Model: "a", h: 1}, {Index: 1, Model: "b", h: 2}}) }
	s.DiskQuery = func(h uintptr) ([]byte, error) {
		if h == 1 {
			return nil, errUnsupported
		}
		return nil, errors.New("bad read")
	}
	r := s.run(t0)
	if len(r.disks) != 0 || strings.Contains(r.err, "a:") || !strings.Contains(r.err, "b: bad read") {
		t.Fatalf("%+v", r)
	}
}

func TestNVMeOnlyQueried(t *testing.T) {
	disk := func(id string) diskDev {
		return diskDev{ID: id, Model: id, Enum: "SCSI", Policy: removalExpectNoRemoval, Local: true, Ancestors: []string{"PCI", "HTREE"}}
	}
	o := &fakeOS{
		disks: []diskDev{disk("nvme"), disk("sata")},
		nums:  map[string]int{"if:nvme": 0, "if:sata": 1},
		buses: map[string]uint32{"if:nvme": busNVMe, "if:sata": busSATA},
	}
	m := &DiskMap{OS: o}
	m.build()
	var asked []string
	s := tempsOn(nil)
	s.NVMe = m.WithNVMe
	s.DiskQuery = func(h uintptr) ([]byte, error) {
		asked = append(asked, o.byHandle[h])
		return tempDescriptor(40, 100), nil
	}
	if r := s.run(t0); len(r.disks) != 1 || r.disks[0].Index != 0 {
		t.Fatalf("%+v", r.disks)
	}
	if !slices.Equal(asked, []string{"if:nvme"}) {
		t.Fatalf("queried %v", asked)
	}
}

func TestThermalZones(t *testing.T) {
	d := pdhData{
		cThermalHP:      {`\_TZ.B`: 3115, `\_TZ.C`: 0},
		cThermalTemp:    {`\_TZ.A`: 300, `\_TZ.B`: 311, `\_TZ.C`: 320},
		cThermalPassive: {`\_TZ.A`: 100, `\_TZ.B`: 80},
		cThermalReasons: {`\_TZ.B`: 5},
	}
	got := thermalZones(d)
	if len(got) != 3 || got[0].Name != `\_TZ.A` || got[1].Name != `\_TZ.B` || got[2].Name != `\_TZ.C` {
		t.Fatalf("%+v", got)
	}
	near := func(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }
	if !near(got[0].TempC, 26.85) || got[0].PassivePct != 100 { // kelvin: no High Precision instance
		t.Errorf("%+v", got[0])
	}
	if !near(got[1].TempC, 38.35) || got[1].PassivePct != 80 || got[1].Reasons != 5 { // tenths of a kelvin preferred
		t.Errorf("%+v", got[1])
	}
	if !near(got[2].TempC, 46.85) { // High Precision reads 0: firmware without it
		t.Errorf("%+v", got[2])
	}
	if z := thermalZones(pdhData{cThermalPassive: {`\_TZ.A`: 100}}); len(z) != 0 {
		t.Errorf("a zone without a temperature: %+v", z)
	}
	if w, _ := winFromCounters(d, nil); len(w.Zones) != 3 {
		t.Errorf("winFromCounters: %+v", w.Zones)
	}
}
