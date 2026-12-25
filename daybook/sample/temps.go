package sample

import (
	"encoding/binary"
	"errors"
	"strings"
	"sync/atomic"
	"time"
)

const (
	tempEvery     = 10 * time.Second
	tempSlowEvery = 60 * time.Second // battery information and temperature
	tempStale     = 30 * time.Second // an older result is not live: a hung query must not show as a reading

	// STORAGE_TEMPERATURE_DATA_DESCRIPTOR: InfoCount at 12, then STORAGE_TEMPERATURE_INFO entries at 24, 16 bytes each.
	tempDescCount = 12
	tempDescFirst = 24
	tempInfoSize  = 16
	tempNoSensor  = -32768 // an entry with no sensor behind it

	batteryStatusSize       = 16         // BATTERY_STATUS
	batteryInfoSize         = 36         // BATTERY_INFORMATION
	batteryInfoFull         = 16         // FullChargedCapacity
	batteryUnknown          = 0xFFFFFFFF // BATTERY_UNKNOWN_CAPACITY
	batteryUnknownRate      = 0x80000000 // BATTERY_UNKNOWN_RATE
	batteryCapacityRelative = 0x40000000 // BATTERY_CAPACITY_RELATIVE: the numbers are not mWh
	kelvin0C                = 273.15
)

// errUnsupported: the device has no such feature. That is a fact, not a failure, so it reports nothing.
var errUnsupported = errors.New("not supported")

// parseTemperatureDescriptor reads the first entry of a STORAGE_TEMPERATURE_DATA_DESCRIPTOR: the disk's composite
// temperature and its warning threshold, in °C.
func parseTemperatureDescriptor(b []byte) (tempC, warnC float64, err error) {
	if len(b) < tempDescFirst+tempInfoSize {
		return 0, 0, errors.New("temperature descriptor: truncated")
	}
	if binary.LittleEndian.Uint16(b[tempDescCount:]) == 0 {
		return 0, 0, errors.New("temperature descriptor: no entries")
	}
	e := b[tempDescFirst:]
	t := int16(binary.LittleEndian.Uint16(e[2:]))
	if t == tempNoSensor {
		return 0, 0, errors.New("temperature descriptor: no sensor")
	}
	return float64(t), float64(int16(binary.LittleEndian.Uint16(e[4:]))), nil
}

// batteryTenthsKelvin reads IOCTL_BATTERY_QUERY_INFORMATION's BatteryTemperature in °C.
func batteryTenthsKelvin(b []byte) (float64, error) {
	if len(b) < 4 {
		return 0, errors.New("battery temperature: truncated")
	}
	v := binary.LittleEndian.Uint32(b)
	if v == 0 {
		return 0, errors.New("battery temperature: no reading")
	}
	return float64(v)/10 - kelvin0C, nil
}

// parseBatteryStatus reads BATTERY_STATUS. An unknown value is nil; a rate is negative while discharging.
func parseBatteryStatus(b []byte) (capacityMWh, rateMW *float64, err error) {
	if len(b) < batteryStatusSize {
		return nil, nil, errors.New("battery status: truncated")
	}
	if c := binary.LittleEndian.Uint32(b[4:]); c != batteryUnknown {
		v := float64(c)
		capacityMWh = &v
	}
	if r := binary.LittleEndian.Uint32(b[12:]); r != batteryUnknownRate {
		v := float64(int32(r))
		rateMW = &v
	}
	return capacityMWh, rateMW, nil
}

// parseBatteryInfo reads BATTERY_INFORMATION: the full charge, and whether the battery's numbers are relative.
func parseBatteryInfo(b []byte) (fullMWh *float64, relative bool, err error) {
	if len(b) < batteryInfoSize {
		return nil, false, errors.New("battery information: truncated")
	}
	relative = binary.LittleEndian.Uint32(b)&batteryCapacityRelative != 0
	if f := binary.LittleEndian.Uint32(b[batteryInfoFull:]); f != batteryUnknown {
		v := float64(f)
		fullMWh = &v
	}
	return fullMWh, relative, nil
}

// batteryDev is one open battery. The queries return the raw structures; temps_windows.go binds it. Temperature returns
// errUnsupported for a battery that has none.
type batteryDev interface {
	Tag() (uint32, error) // 0: no battery in the slot
	Status(tag uint32) ([]byte, error)
	Info(tag uint32) ([]byte, error)
	Temperature(tag uint32) ([]byte, error)
	Close()
}

type tempResult struct {
	disks    []DiskTemp
	batTempC *float64
	bat      *Battery
	err      string
}

// TempSampler fills Win.Disks, Win.BatteryTempC and Win.Battery. Extra only kicks and copies; run is single-flight in
// slot, off the tick, so the fields below slot belong to it.
type TempSampler struct {
	NVMe      func(fn func([]NVMeDisk))       // the disk map's WithNVMe: this sampler never opens a disk itself
	DiskQuery func(h uintptr) ([]byte, error) // the temperature descriptor; errUnsupported: none
	Battery   func() (batteryDev, error)      // nil, nil: no battery
	slot      bgSlot[tempResult]
	msg       string // tick goroutine
	resumed   atomic.Bool

	tag            uint32
	relative       bool
	full, tempC    *float64
	infoAt, tempAt time.Time
	noTemp         bool // the battery reports no temperature: not asked again until a resume
}

// ResetRates, after a sleep, asks everything again: the battery may have been changed while the laptop was asleep.
func (s *TempSampler) ResetRates() { s.resumed.Store(true) }

func (s *TempSampler) Extra(now time.Time, f *Frame) {
	if f.Win == nil {
		return
	}
	s.slot.kick(tempEvery, func() tempResult { return s.run(now) })
	r, ended := s.slot.latestAt()
	if !ended.IsZero() && now.Sub(ended) <= tempStale {
		f.Win.Disks, f.Win.BatteryTempC, f.Win.Battery = r.disks, r.batTempC, r.bat
	}
	if r.err != "" && r.err != s.msg { // once per distinct error
		f.Events = append(f.Events, Event{T: f.T, Kind: "probe-error", Text: "temperatures: " + r.err})
	}
	s.msg = r.err
}

func (s *TempSampler) run(now time.Time) tempResult {
	var r tempResult
	var errs []string
	fail := func(what string, err error) { errs = append(errs, what+": "+err.Error()) }
	s.NVMe(func(disks []NVMeDisk) {
		for _, d := range disks {
			b, err := s.DiskQuery(d.h)
			if errors.Is(err, errUnsupported) {
				continue
			}
			var c, warn float64
			if err == nil {
				c, warn, err = parseTemperatureDescriptor(b)
			}
			if err != nil {
				fail(d.Model, err)
				continue
			}
			r.disks = append(r.disks, DiskTemp{Index: d.Index, Model: d.Model, TempC: c, WarnC: warn})
		}
	})
	s.readBattery(now, &r, fail)
	r.err = strings.Join(errs, "; ")
	return r
}

// readBattery opens the battery for this run alone. The temperature, the information and the status fail independently.
// shortcut: the first battery only, a machine with two would need the values summed.
func (s *TempSampler) readBattery(now time.Time, r *tempResult, fail func(string, error)) {
	if s.resumed.Swap(false) {
		s.noTemp = false
		s.forget()
	}
	dev, err := s.Battery()
	if err != nil {
		fail("battery", err)
	}
	if dev == nil {
		s.forget()
		return
	}
	defer dev.Close()
	tag, err := dev.Tag()
	if err != nil {
		fail("battery tag", err)
	}
	if err != nil || tag == 0 {
		s.forget()
		return
	}
	if tag != s.tag {
		s.forget()
		s.tag = tag
	}
	if !s.noTemp && now.Sub(s.tempAt) >= tempSlowEvery {
		s.tempAt = now
		s.tempC = s.readBatteryTemp(dev, tag, fail)
	}
	r.batTempC = s.tempC
	if now.Sub(s.infoAt) >= tempSlowEvery {
		s.infoAt = now
		b, err := dev.Info(tag)
		s.full = nil
		if err == nil {
			s.full, s.relative, err = parseBatteryInfo(b)
		}
		if err != nil {
			fail("battery information", err)
		}
	}
	b, err := dev.Status(tag)
	var capacity, rate *float64
	if err == nil {
		capacity, rate, err = parseBatteryStatus(b)
	}
	if err != nil {
		fail("battery status", err)
		return
	}
	if !s.relative && (capacity != nil || rate != nil || s.full != nil) {
		r.bat = &Battery{CapacityMWh: capacity, FullMWh: s.full, RateMW: rate} // new each run: frames hold the last one
	}
}

func (s *TempSampler) readBatteryTemp(dev batteryDev, tag uint32, fail func(string, error)) *float64 {
	b, err := dev.Temperature(tag)
	if errors.Is(err, errUnsupported) {
		s.noTemp = true
		return nil
	}
	var c float64
	if err == nil {
		c, err = batteryTenthsKelvin(b)
	}
	if err != nil {
		fail("battery temperature", err)
		return nil
	}
	return &c
}

// forget drops what was read from a battery that may no longer be the one in the slot.
func (s *TempSampler) forget() {
	s.tag, s.relative, s.full, s.tempC, s.infoAt, s.tempAt = 0, false, nil, nil, time.Time{}, time.Time{}
}
