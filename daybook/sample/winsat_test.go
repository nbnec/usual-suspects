package sample

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	luidNV = "luid_0x00000000_0x0001875e"
	luidIN = "luid_0x00000000_0x0001831a"
)

var satNames = map[string]Adapter{
	luidNV: {Name: "NVIDIA Example GPU", NVIDIA: true},
	luidIN: {Name: "Intel(R) UHD Graphics"},
}

// engName builds a GPU Engine instance name as PDH spells it (upper-case hex and engine type).
func engName(pid int, luid string, eng int, typ string) string {
	return fmt.Sprintf("pid_%d_luid_0x00000000_0x%s_phys_0_eng_%d_engtype_%s", pid, luid[len(luid)-8:], eng, typ)
}

func TestParseEngineInstance(t *testing.T) {
	pid, luid, eng, typ, ok := ParseEngineInstance("pid_10764_luid_0x00000000_0x0001875E_phys_0_eng_3_engtype_VideoDecode")
	if !ok || pid != 10764 || luid != luidNV || eng != 3 || typ != "videodecode" {
		t.Fatalf("got %d %q %d %q %v", pid, luid, eng, typ, ok)
	}
	if _, _, _, typ, ok := ParseEngineInstance("pid_4_luid_0x00000000_0x0001875E_phys_0_eng_12_engtype_OFA_0"); !ok || typ != "ofa_0" {
		t.Fatalf("ofa: %q %v", typ, ok)
	}
	for _, bad := range []string{"", "_Total", "pid_x_luid_0x00000000_0x0001875E_phys_0_eng_0_engtype_3D",
		"pid_1_luid_0x0_phys_0_eng_0_engtype_3D", "pid_1_luid_0x00000000_0x0001875E_phys_0_eng_0",
		"pid_1_luid_0x00000000_0x0001875E_phys_0_eng_y_engtype_3D", "pid_1_luid_0x00000000_0x0001875E_phys_0_eng_0_engtype_"} {
		if _, _, _, _, ok := ParseEngineInstance(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestGPUAggregateMaxOverTypes(t *testing.T) {
	perPID, perAd := GPUAggregate(map[string]float64{
		engName(7, luidNV, 0, "3D"):          30,
		engName(7, luidNV, 4, "VideoDecode"): 50,
		engName(8, luidNV, 0, "3D"):          20,
		engName(9, luidNV, 0, "3D"):          0,
	})
	if g := perPID[7][luidNV]; g.Util != 50 || g.Kind != "videodecode" {
		t.Fatalf("pid 7 %+v", g)
	}
	if _, ok := perPID[9]; ok {
		t.Fatal("an idle pid has an entry")
	}
	if a := perAd[luidNV]; a["3d"] != 50 || a["videodecode"] != 50 {
		t.Fatalf("adapter %v", a)
	}
}

func TestEngineAggregationPerPhysicalEngine(t *testing.T) {
	perPID, perAd := GPUAggregate(map[string]float64{
		engName(1, luidNV, 1, "Copy"): 60,
		engName(2, luidNV, 2, "Copy"): 60, // another copy engine: not added to the first
		engName(1, luidNV, 0, "3D"):   70,
		engName(2, luidNV, 0, "3D"):   50, // same engine: summed, then clamped
		engName(3, luidIN, 0, "3D"):   130,
	})
	if a := perAd[luidNV]; a["copy"] != 60 || a["3d"] != 100 {
		t.Fatalf("nvidia %v", a)
	}
	if perAd[luidIN]["3d"] != 100 || perPID[3][luidIN].Util != 100 {
		t.Fatalf("not clamped: %v %+v", perAd[luidIN], perPID[3])
	}
}

func TestPIDGPUPerAdapter(t *testing.T) {
	d := pdhData{
		cEngine: {
			engName(7, luidNV, 5, "VideoEncode"): 40,
			engName(7, luidNV, 0, "3D"):          10,
			engName(7, luidIN, 0, "3D"):          5,
		},
		cProcDed:    {"pid_7_luid_0x00000000_0x0001875E_phys_0": 1 << 30},
		cProcShared: {"pid_7_luid_0x00000000_0x0001831A_phys_0": 200 << 20, "pid_8_luid_0x00000000_0x0001831A_phys_0": 0},
	}
	_, pids := winFromCounters(d, satNames)
	want := []ProcGPU{{Key: "intel", Util: 5, Kind: "3d", Mem: 200 << 20}, {Key: "nvidia", Util: 40, Kind: "videoencode", Mem: 1 << 30}}
	if got := pids[7]; fmt.Sprint(got) != fmt.Sprint(want) || len(pids) != 1 {
		t.Fatalf("pids %+v", pids)
	}
	f, p := newFakeWin(5, fakeProc{pid: 7, create: 1, image: "obs64.exe"})
	p.Shared.SetGPUByPID(pids)
	top, _, _, _ := f.scan(t, p, t0, 0)
	if pr := procOf(t, top, 7); fmt.Sprint(pr.GPUs) != fmt.Sprint(want) || pr.GPU != 40 {
		t.Fatalf("proc %+v", pr)
	}
}

func TestCoresFromHostAndPDH(t *testing.T) {
	perf := map[string]float64{"_Total": 90, "0,_Total": 90}
	for i := range 11 {
		perf[fmt.Sprintf("0,%d", i)] = float64(100 + i)
	}
	w, _ := winFromCounters(pdhData{cPerf: perf}, nil)
	if w.CPUPerfPct != 90 || len(w.Cores) != 11 {
		t.Fatalf("perf %v cores %+v", w.CPUPerfPct, w.Cores)
	}
	sh := &WinShared{}
	util := make([]float64, 11)
	for i := range util {
		util[i] = float64(i)
	}
	sh.SetCores(util)
	f := Frame{Win: &w}
	(&WinFiller{Shared: sh}).Extra(t0, &f)
	for i, c := range f.Win.Cores {
		if c.Util != float64(i) || c.PerfPct != float64(100+i) { // 0,10 sorts after 0,9
			t.Fatalf("core %d = %+v", i, c)
		}
	}
}

func TestWinFromCountersSaturation(t *testing.T) {
	w, _ := winFromCounters(pdhData{
		cDiskRead: {"_Total": 0.004}, cDiskWrite: {"_Total": 0.002}, cDiskQueue: {"_Total": 3},
		cPageReads: {"": 12}, cCommitted: {"": 5 << 30}, cCommitLim: {"": 40 << 30},
		cFreq: {"_Total": 2000}, cDPC: {"_Total": 1.5}, cIntr: {"_Total": 0.5},
		cEngine:   {engName(7, luidNV, 0, "3D"): 25, engName(7, luidIN, 1, "Copy"): 0},
		cAdDed:    {"luid_0x00000000_0x0001875E_phys_0": 900 << 20, "luid_0x00000000_0x000186CC_phys_0": 0},
		cAdShared: {"luid_0x00000000_0x0001831A_phys_0": 600 << 20},
	}, satNames)
	if w.DiskReadMs != 4 || w.DiskWriteMs != 2 || w.DiskQueue != 3 || w.HardFaults != 12 || w.CommitUsed != 5<<30 ||
		w.CommitLimit != 40<<30 || w.CPUMHz != 2000 || w.DPCPct != 1.5 || w.InterruptPct != 0.5 {
		t.Fatalf("win %+v", w)
	}
	if len(w.GPU) != 3 {
		t.Fatalf("gpus %+v", w.GPU)
	}
	g0, g1, g2 := w.GPU[0], w.GPU[1], w.GPU[2] // sorted by key
	if g0.Key != "gpu-86cc" || g1.Key != "intel" || g1.SharedUsed != 600<<20 || g1.Engines["copy"] != 0 ||
		g2.Key != "nvidia" || g2.Util != 25 || g2.DedicatedUsed != 900<<20 || g2.LUID != luidNV || g2.Name != satNames[luidNV].Name {
		t.Fatalf("gpus %+v", w.GPU)
	}
}

func TestAdapterFallbackNames(t *testing.T) {
	w, _ := winFromCounters(pdhData{cEngine: {engName(1, luidNV, 0, "3D"): 5}}, nil)
	if len(w.GPU) != 1 || w.GPU[0].Key != "gpu-875e" || w.GPU[0].Name != "" {
		t.Fatalf("%+v", w.GPU)
	}
	if g := GateOf(w); g.Known {
		t.Fatal("no NVIDIA adapter known: the gate must not close")
	}
}

func TestFirstPDHCollectDiscarded(t *testing.T) {
	collects, names := 0, 0
	sh := &WinShared{}
	s := &satCore{
		Shared:  sh,
		collect: func() (pdhData, error) { collects++; return pdhData{cDiskQueue: {"_Total": 2}}, nil },
		onAC:    func() bool { return true },
		names:   func() (map[string]Adapter, error) { names++; return satNames, nil },
	}
	if _, err := s.sample(t0); !errors.Is(err, ErrSkip) {
		t.Fatalf("first collect: %v", err)
	}
	w, err := s.sample(t0.Add(time.Second))
	if err != nil || w.DiskQueue != 2 || !w.OnAC {
		t.Fatalf("second: %+v %v", w, err)
	}
	sh.SetGPUByPID(map[int][]ProcGPU{1: {{Key: "x"}}})
	s.ResetRates()
	if _, err := s.sample(t0.Add(2 * time.Second)); !errors.Is(err, ErrSkip) {
		t.Fatalf("after reset: %v", err)
	}
	if sh.GPUByPID() != nil {
		t.Fatal("per-process GPU from before the reset kept")
	}
	if collects != 3 || names != 2 { // names: at open and after the reset
		t.Fatalf("collects %d names %d", collects, names)
	}
	s.sample(t0.Add(11 * time.Minute))
	if names != 3 {
		t.Fatalf("names not refreshed after 10 min: %d", names)
	}
}

func TestPDHErrorIsNoValues(t *testing.T) {
	s := &satCore{
		collect: func() (pdhData, error) { return nil, errors.New("PdhCollectQueryData: 0xc0000bc6") },
		onAC:    func() bool { return true },
		names:   func() (map[string]Adapter, error) { return nil, errors.New("no gdi32") },
	}
	if w, err := s.sample(t0); err == nil || w.OnAC {
		t.Fatalf("%+v %v", w, err)
	}
}

// waitIdle waits for the slot's run in progress.
func waitIdle[T any](s *bgSlot[T]) {
	for {
		if _, running := s.inFlight(); !running {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// heldNet is a WinFiller whose reads each wait for one release: the frame that starts a read always takes the one before.
// NetEvery -1: always due, also when two ticks fall into one step of the Windows clock.
func heldNet(read func(call int) ([]NetProg, int64, error)) (wf *WinFiller, tick func(at int64) Frame, release func()) {
	gate, calls := make(chan struct{}), 0
	wf = &WinFiller{Shared: &WinShared{}, NetEvery: -1, Net: func(time.Time) ([]NetProg, int64, error) {
		calls++
		n := calls
		<-gate
		return read(n)
	}}
	wf.Shared.SetScan(3, nil, nil, nil)
	tick = func(at int64) Frame {
		f := Frame{T: at, Win: &Win{}}
		wf.Extra(t0, &f)
		return f
	}
	return wf, tick, func() { gate <- struct{}{}; waitIdle(&wf.net) }
}

// Each frame carries the last finished read; a failed read leaves no rows and is reported once, and the next good one
// is back.
func TestWinFillerNet(t *testing.T) {
	at := time.Now().Unix()
	wf, tick, release := heldNet(func(call int) ([]NetProg, int64, error) {
		if call == 2 || call == 3 {
			return nil, 0, errors.New("constable.json: bad json")
		}
		return []NetProg{{Name: "firefox", Up: float64(call)}}, at, nil
	})
	var frames []Frame
	for range 5 {
		frames = append(frames, tick(at))
		release()
	}
	if w := frames[0].Win; w.Net != nil || w.NetAt != 0 || len(frames[0].Events) != 0 {
		t.Fatalf("before the first read ended: %+v %+v", w, frames[0].Events)
	}
	if n := frames[1].Win.Net; len(n) != 1 || n[0].Up != 1 || frames[1].Win.NetAt != at {
		t.Fatalf("net %+v", frames[1].Win)
	}
	if frames[2].Win.Net != nil || len(frames[2].Events) != 1 || frames[2].Events[0].Kind != "probe-error" || len(frames[3].Events) != 0 {
		t.Fatalf("error frames %+v %+v", frames[2], frames[3])
	}
	if n := frames[4].Win.Net; len(n) != 1 || n[0].Up != 4 {
		t.Fatal("net did not recover")
	}
	f := Frame{} // Linux: no Win, nothing filled
	wf.Extra(t0, &f)
	if f.Win != nil {
		t.Fatal("filler created a Win")
	}
}

// A file read that waits costs the network rows only: they go once their data is 10 s old, one event names the read, and
// the rest of the frame is filled.
func TestNetReadBlockedCostsOnlyNet(t *testing.T) {
	at := time.Now().Unix()
	wf, tick, release := heldNet(func(int) ([]NetProg, int64, error) { return []NetProg{{Name: "firefox"}}, at, nil })
	tick(at)
	release()
	if f := tick(at + 10); len(f.Win.Net) != 1 || f.Win.RunQueue != 3 { // starts the read that stays blocked
		t.Fatalf("10-s-old data: %+v", f.Win)
	}
	if f := tick(at + 11); f.Win.Net != nil || f.Win.NetAt != 0 || f.Win.RunQueue != 3 || len(f.Events) != 0 {
		t.Fatalf("11-s-old data: %+v %+v", f.Win, f.Events)
	}
	backdate(&wf.net, 11*time.Second)
	if f := tick(at + 12); len(f.Events) != 1 || !strings.HasPrefix(f.Events[0].Text, "constable: read stuck since ") || f.Win.RunQueue != 3 {
		t.Fatalf("stuck: %+v", f.Events)
	}
	if f := tick(at + 13); len(f.Events) != 0 {
		t.Fatalf("reported twice: %+v", f.Events)
	}
	at += 14
	release()
	tick(at)
	release()
	if f := tick(at); len(f.Win.Net) != 1 || len(f.Events) != 0 {
		t.Fatalf("after the read ended: %+v %+v", f.Win, f.Events)
	}
	release()
}

// The machine slept 60 s during a read: that is not a stuck read, and the result from before the sleep is not live.
func TestNoStuckEventAfterSleep(t *testing.T) {
	at := time.Now().Unix()
	wf, tick, release := heldNet(func(int) ([]NetProg, int64, error) { return []NetProg{{Name: "firefox"}}, at, nil })
	tick(at)
	backdate(&wf.net, time.Minute)
	wf.Resume()
	if f := tick(at); len(f.Events) != 0 {
		t.Fatalf("events %+v", f.Events)
	}
	release()
	if f := tick(at); f.Win.Net != nil {
		t.Fatal("a read that began before the sleep reads as live")
	}
	release()
	if f := tick(at); len(f.Win.Net) != 1 {
		t.Fatalf("the first read after the sleep: %+v", f.Win)
	}
	release()
}

func TestStaleGPUByPIDExpires(t *testing.T) {
	sh := &WinShared{}
	sh.SetGPUByPID(map[int][]ProcGPU{1: {{Key: "nvidia", Util: 5}}})
	if len(sh.GPUByPID()) != 1 {
		t.Fatal("fresh map not returned")
	}
	sh.gpuAt = sh.gpuAt.Add(-6 * time.Second)
	if sh.GPUByPID() != nil {
		t.Fatal("a per-process GPU map older than 5 s is presented as live")
	}
}

// fakeNVML is an nvmlAPI with call counts and per-call failures. It models NVML's reference-counted init:
// only an Init at count 0 builds fresh state and a valid handle; a device call without a valid handle panics.
type fakeNVML struct {
	calls   map[string]int
	initErr error
	fail    map[string]bool
	pstate  int
	limitMW uint32
	refs    int           // nvmlInit_v2 count not yet matched by nvmlShutdown
	valid   bool          // the device handle from the last fresh init is usable
	lost    nvmlCode      // non-zero: every device call returns this NVML error
	hold    chan struct{} // non-nil: the next util call signals held, then waits for hold to close
	held    chan struct{}
}

func newFakeNVML() *fakeNVML {
	return &fakeNVML{calls: map[string]int{}, fail: map[string]bool{}, limitMW: 128000}
}

// sleep is the machine sleeping: NVML state and the handle taken before it are no longer valid.
func (f *fakeNVML) sleep() { f.valid = false }

func (f *fakeNVML) did(name string) error {
	if !f.valid {
		panic("NVML device call " + name + " with a handle from before a sleep or shutdown")
	}
	f.calls[name]++
	if h := f.hold; h != nil && name == "util" {
		f.hold = nil
		f.held <- struct{}{}
		<-h
	}
	if f.lost != 0 {
		return f.lost
	}
	if f.fail[name] {
		return errors.New(name + " failed")
	}
	return nil
}

func (f *fakeNVML) total() int {
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

func (f *fakeNVML) Init() (string, error) {
	f.calls["init"]++
	if f.initErr != nil {
		return "", f.initErr
	}
	if f.refs++; f.refs == 1 {
		f.valid = true
	}
	return "NVIDIA Example GPU", nil
}
func (f *fakeNVML) Shutdown() {
	f.calls["shutdown"]++
	if f.refs > 0 {
		if f.refs--; f.refs == 0 {
			f.valid = false
		}
	}
}
func (f *fakeNVML) MaxClock() (uint32, error)   { return 2100, f.did("maxclock") }
func (f *fakeNVML) PowerLimit() (uint32, error) { return f.limitMW, f.did("powerlimit") }
func (f *fakeNVML) Util() (uint32, uint32, error) {
	return 99, 40, f.did("util")
}
func (f *fakeNVML) Memory() (uint64, uint64, error) { return 1 << 30, 8 << 30, f.did("memory") }
func (f *fakeNVML) Temp() (uint32, error)           { return 61, f.did("temp") }
func (f *fakeNVML) Power() (uint32, error)          { return 45500, f.did("power") }
func (f *fakeNVML) Clock(id int) (uint32, error) {
	return uint32(1000 + id), f.did(fmt.Sprint("clock", id))
}
func (f *fakeNVML) PState() (int, error)      { return f.pstate, f.did("pstate") }
func (f *fakeNVML) Throttle() (uint64, error) { return 0x4, f.did("throttle") }
func (f *fakeNVML) Encoder() (uint32, error)  { return 7, f.did("encoder") }
func (f *fakeNVML) Decoder() (uint32, error)  { return 8, f.did("decoder") }

var awake = NVMLGate{Known: true, Load: 10, Dedicated: 1 << 30, OnAC: true}

func TestNVMLSampleFields(t *testing.T) {
	p := &nvmlPoller{api: newFakeNVML()}
	gs, st := p.sample(t0, awake)
	if st != "ok" || len(gs) != 1 {
		t.Fatalf("%v %+v", st, gs)
	}
	g := gs[0]
	if g.Key != "nvidia" || *g.TempC != 61 || *g.PowerW != 45.5 || *g.PowerLimitW != 128 || *g.ClockMHz != 1000 || *g.MemClockMHz != 1002 ||
		*g.VideoClockMHz != 1003 || *g.MaxClockMHz != 2100 || *g.MemCtlPct != 40 || *g.EncPct != 7 || *g.DecPct != 8 || *g.PState != 0 ||
		g.Throttle != 4 || g.MemTotal != 8<<30 || g.Util != 99 {
		t.Fatalf("%+v", g)
	}
}

func TestNVMLFieldFailureIsPartial(t *testing.T) {
	f := newFakeNVML()
	f.fail["power"] = true
	gs, st := (&nvmlPoller{api: f}).sample(t0, awake)
	if st != "ok (1 field unavailable)" || gs[0].PowerW != nil || gs[0].TempC == nil || gs[0].PowerLimitW == nil || gs[0].EncPct == nil {
		t.Fatalf("%q %+v", st, gs)
	}
}

func TestNVMLAllCallsFailIsUnavailable(t *testing.T) {
	f := newFakeNVML()
	for _, n := range []string{"util", "memory", "temp", "power", "clock0", "clock2", "clock3", "pstate", "throttle", "encoder", "decoder"} {
		f.fail[n] = true
	}
	p := &nvmlPoller{api: f}
	if gs, st := p.sample(t0, awake); gs != nil || st != "nvml: unavailable: every call failed" || f.calls["shutdown"] != 1 {
		t.Fatalf("%q %+v %v", st, gs, f.calls)
	}
	n := f.total()
	p.sample(t0.Add(time.Minute), awake)
	if f.total() != n {
		t.Fatal("retried before 10 min")
	}
}

func TestPStateUnknownIsNil(t *testing.T) {
	f := newFakeNVML()
	f.pstate = 32
	gs, st := (&nvmlPoller{api: f}).sample(t0, awake)
	if gs[0].PState != nil || st != "ok" {
		t.Fatalf("%q %+v", st, gs[0])
	}
}

func TestPowerLimitRereadOnACChange(t *testing.T) {
	f := newFakeNVML()
	p := &nvmlPoller{api: f}
	at := t0
	step := func(onAC bool) []GPU {
		at = at.Add(time.Second)
		g := awake
		g.OnAC = onAC
		gs, _ := p.sample(at, g)
		return gs
	}
	step(true)
	step(true)
	if f.calls["powerlimit"] != 1 || f.calls["maxclock"] != 1 {
		t.Fatalf("cached values re-read: %v", f.calls)
	}
	f.limitMW = 80000
	if gs := step(false); *gs[0].PowerLimitW != 80 || f.calls["powerlimit"] != 2 {
		t.Fatalf("limit after unplug: %v %v", *gs[0].PowerLimitW, f.calls)
	}
	step(false)
	if f.calls["powerlimit"] != 2 {
		t.Fatal("re-read without a change")
	}
	at = at.Add(10 * time.Minute)
	step(false)
	if f.calls["powerlimit"] != 3 || f.calls["maxclock"] != 2 {
		t.Fatalf("no 10-min refresh: %v", f.calls)
	}
}

func TestNVMLGateIdleAndWake(t *testing.T) {
	f := newFakeNVML()
	p := &nvmlPoller{api: f}
	at := t0
	step := func(g NVMLGate) ([]GPU, string) { at = at.Add(time.Second); return p.sample(at, g) }
	idle := NVMLGate{Known: true, Dedicated: 100 << 20, OnAC: true}
	for i := range 60 {
		if gs, _ := step(idle); gs == nil {
			t.Fatalf("not polled during the first 60 s (call %d)", i)
		}
	}
	gs, st := step(idle) // 60 s after the first idle sample
	if gs != nil || st != "nvidia: idle, not polled" || f.calls["shutdown"] != 1 {
		t.Fatalf("%q %+v %v", st, gs, f.calls)
	}
	n := f.total()
	for range 100 {
		step(idle)
	}
	if f.total() != n {
		t.Fatalf("NVML called while idle: %v", f.calls)
	}
	mem := idle
	mem.Dedicated = 400 << 20
	if gs, st := step(mem); gs == nil || st != "ok" || f.calls["init"] != 2 {
		t.Fatalf("no re-init on memory: %q %v", st, f.calls)
	}
	for range 61 {
		step(idle)
	}
	f.initErr = errors.New("NVML_ERROR_UNKNOWN")
	for range 21 { // one failed re-init now, then every 10 s
		step(mem)
	}
	if f.calls["init"] != 2+3 {
		t.Fatalf("re-init after idle shutdown not retried every 10 s: %d", f.calls["init"])
	}
	f.initErr = nil
	for range 10 {
		step(mem)
	}
	load := idle
	load.Load = 3
	if gs, _ := step(load); gs == nil {
		t.Fatal("engine load with low memory not polled")
	}
}

func TestNVMLIdleNotPolled(t *testing.T) {
	f := newFakeNVML()
	p := &nvmlPoller{api: f}
	at := t0
	zero := NVMLGate{Known: true, OnAC: true}
	var gs []GPU
	var st string
	for range 61 {
		at = at.Add(time.Second)
		gs, st = p.sample(at, zero)
	}
	if gs != nil || st != "nvidia: idle, not polled" {
		t.Fatalf("%q %+v", st, gs)
	}
	at = at.Add(time.Second)
	if gs, st = p.sample(at, NVMLGate{Known: true, Load: 1}); gs == nil || gs[0].TempC == nil || st != "ok" {
		t.Fatalf("load did not wake NVML: %q", st)
	}
}

func TestNVMLUnknownAdapterAlwaysPolled(t *testing.T) {
	f := newFakeNVML()
	p := &nvmlPoller{api: f}
	at := t0
	for range 120 {
		at = at.Add(time.Second)
		if gs, _ := p.sample(at, NVMLGate{}); gs == nil {
			t.Fatal("fallback (no adapter identity) must poll every tick")
		}
	}
	if f.calls["shutdown"] != 0 {
		t.Fatal("shut down without an adapter identity")
	}
}

func TestNVMLInitFailureRetriedEvery10Min(t *testing.T) {
	f := newFakeNVML()
	f.initErr = errors.New("Failed to load nvml.dll")
	p := &nvmlPoller{api: f}
	if _, st := p.sample(t0, awake); st != "nvml: unavailable: Failed to load nvml.dll" {
		t.Fatal(st)
	}
	p.sample(t0.Add(9*time.Minute), awake)
	if f.calls["init"] != 1 {
		t.Fatal("retried before 10 min")
	}
	p.sample(t0.Add(10*time.Minute), awake)
	if f.calls["init"] != 2 {
		t.Fatal("not retried after 10 min")
	}
}

// The crash: an access violation in nvml.dll on the first poll after a 5.35 h sleep. After a sleep
// signal nothing calls NVML for the settle time, then the old session is shut down and a fresh one taken before any
// device call (the fake panics on a pre-sleep handle).
func TestNVMLSleepReinitsBeforeAnyDeviceCall(t *testing.T) {
	f := newFakeNVML()
	p := &nvmlPoller{api: f}
	if _, st := p.sample(t0, awake); st != "ok" {
		t.Fatal(st)
	}
	f.sleep()
	p.Resume()
	at := t0.Add(5 * time.Hour)
	n := f.total()
	for i := range 30 {
		if gs, st := p.sample(at.Add(time.Duration(i)*time.Second), awake); gs != nil || st != "nvidia: resuming, not polled" {
			t.Fatalf("%d s after resume: %q %+v", i, st, gs)
		}
	}
	if f.total() != n {
		t.Fatalf("NVML called during the settle time: %v", f.calls)
	}
	gs, st := p.sample(at.Add(30*time.Second), awake)
	if st != "ok" || gs == nil || f.calls["shutdown"] != 1 || f.calls["init"] != 2 || f.refs != 1 {
		t.Fatalf("%q %v refs %d", st, f.calls, f.refs)
	}
}

// A sleep while the idle gate has NVML shut down: no second shutdown, one fresh init after the settle time.
func TestNVMLSleepWhileIdleShutDown(t *testing.T) {
	f := newFakeNVML()
	p := &nvmlPoller{api: f}
	idle := NVMLGate{Known: true, OnAC: true}
	at := t0
	for range 62 {
		at = at.Add(time.Second)
		p.sample(at, idle)
	}
	if f.calls["shutdown"] != 1 || f.refs != 0 {
		t.Fatalf("idle shutdown: %v", f.calls)
	}
	f.sleep()
	p.Resume()
	at = at.Add(time.Hour)
	if _, st := p.sample(at, awake); st != "nvidia: resuming, not polled" || f.calls["init"] != 1 {
		t.Fatalf("init during the settle time: %q %v", st, f.calls)
	}
	if gs, st := p.sample(at.Add(30*time.Second), awake); st != "ok" || gs == nil || f.calls["shutdown"] != 1 || f.calls["init"] != 2 || f.refs != 1 {
		t.Fatalf("%q %v refs %d", st, f.calls, f.refs)
	}
}

// A failed init after a resume leaves the GPU fields nil with one unchanged state (reported once) and retries in 10 s.
func TestNVMLInitFailureAfterSleep(t *testing.T) {
	f := newFakeNVML()
	p := &nvmlPoller{api: f}
	p.sample(t0, awake)
	f.sleep()
	p.Resume()
	f.initErr = errors.New("nvmlInit_v2: NVML error 999")
	at := t0.Add(time.Hour)
	p.sample(at, awake)
	at = at.Add(30 * time.Second)
	for i := range 10 {
		if gs, st := p.sample(at.Add(time.Duration(i)*time.Second), awake); gs != nil || st != "nvml: unavailable: nvmlInit_v2: NVML error 999" {
			t.Fatalf("%q %+v", st, gs)
		}
	}
	if f.calls["init"] != 2 || f.calls["shutdown"] != 1 {
		t.Fatalf("%v", f.calls)
	}
	f.initErr = nil
	if gs, st := p.sample(at.Add(10*time.Second), awake); st != "ok" || gs == nil || f.calls["init"] != 3 || f.refs != 1 {
		t.Fatalf("not retried in 10 s: %q %v refs %d", st, f.calls, f.refs)
	}
}

// NVML_ERROR_UNINITIALIZED, _INVALID_ARGUMENT and _GPU_IS_LOST on a device call: shut down, no data, a fresh session
// in 10 s. NVML_ERROR_NOT_SUPPORTED stays a partial sample.
func TestNVMLLostDeviceResets(t *testing.T) {
	for _, code := range []nvmlCode{1, 2, 15} {
		f := newFakeNVML()
		p := &nvmlPoller{api: f}
		p.sample(t0, awake)
		f.lost = code
		gs, st := p.sample(t0.Add(time.Second), awake)
		if want := fmt.Sprintf("nvml: unavailable: device lost: NVML error %d", code); gs != nil || st != want || f.calls["shutdown"] != 1 || f.refs != 0 {
			t.Fatalf("code %d: %q %+v %v", code, st, gs, f.calls)
		}
		f.lost = 0
		n := f.total()
		p.sample(t0.Add(2*time.Second), awake)
		if f.total() != n {
			t.Fatalf("code %d: re-init at once: %v", code, f.calls)
		}
		if gs, st := p.sample(t0.Add(11*time.Second), awake); st != "ok" || gs == nil || f.calls["init"] != 2 || f.refs != 1 {
			t.Fatalf("code %d: %q %v refs %d", code, st, f.calls, f.refs)
		}
	}
	if nvmlLost(fmt.Errorf("nvmlDeviceGetPowerUsage: %w", nvmlCode(3))) || !nvmlLost(fmt.Errorf("nvmlDeviceGetPowerUsage: %w", nvmlCode(15))) {
		t.Fatal("lost-code classification")
	}
}

// A suspend notification ends the session before the sleep and no NVML call starts after it. After resume nothing
// shuts down pre-sleep state: the session taken after the settle time is fresh.
func TestNVMLSuspendShutsDownBeforeSleep(t *testing.T) {
	f := newFakeNVML()
	p := &nvmlPoller{api: f}
	p.sample(t0, awake)
	p.power(pbtSuspend)
	if f.calls["shutdown"] != 1 || f.refs != 0 {
		t.Fatalf("not shut down on suspend: %v refs %d", f.calls, f.refs)
	}
	n := f.total()
	if gs, st := p.sample(t0.Add(time.Second), awake); gs != nil || st != "nvidia: resuming, not polled" || f.total() != n {
		t.Fatalf("NVML called after suspend: %q %v", st, f.calls)
	}
	f.sleep()
	p.power(pbtResumeAutomatic)
	at := t0.Add(time.Hour)
	if _, st := p.sample(at, awake); st != "nvidia: resuming, not polled" || f.total() != n {
		t.Fatalf("NVML called during the settle time: %q %v", st, f.calls)
	}
	if gs, st := p.sample(at.Add(30*time.Second), awake); st != "ok" || gs == nil || f.calls["shutdown"] != 1 || f.calls["init"] != 2 || f.refs != 1 {
		t.Fatalf("%q %v refs %d", st, f.calls, f.refs)
	}
}

// startHeld runs a sample that stops inside its util call; release lets it finish, and done closes when it has.
func startHeld(f *fakeNVML, p *nvmlPoller) (release func(), done chan struct{}) {
	h := make(chan struct{})
	f.hold, f.held, done = h, make(chan struct{}), make(chan struct{})
	held := f.held
	go func() { p.sample(t0.Add(time.Second), awake); close(done) }()
	<-held
	return func() { close(h) }, done
}

// A suspend while a sample is in flight waits for it, then shuts down: no device call runs after the shutdown.
func TestNVMLSuspendWaitsForSampleInFlight(t *testing.T) {
	f := newFakeNVML()
	p := &nvmlPoller{api: f}
	p.sample(t0, awake)
	release, done := startHeld(f, p)
	sus := make(chan struct{})
	go func() { p.power(pbtSuspend); close(sus) }()
	select {
	case <-sus:
		t.Fatal("suspend did not wait for the sample in flight")
	case <-time.After(100 * time.Millisecond):
	}
	if f.calls["shutdown"] != 0 {
		t.Fatalf("shut down under a sample in flight: %v", f.calls)
	}
	release()
	<-done
	<-sus
	if f.calls["shutdown"] != 1 || f.refs != 0 {
		t.Fatalf("%v refs %d", f.calls, f.refs)
	}
}

// A sample stuck past the wait: the suspend returns in time without a shutdown, and the fallback (settle, then
// shutdown and a fresh init) still runs after resume.
func TestNVMLSuspendGivesUpOnStuckSample(t *testing.T) {
	defer func(w time.Duration) { nvmlSuspendWait = w }(nvmlSuspendWait)
	nvmlSuspendWait = 50 * time.Millisecond
	f := newFakeNVML()
	p := &nvmlPoller{api: f}
	p.sample(t0, awake)
	release, done := startHeld(f, p)
	start := time.Now()
	p.power(pbtSuspend)
	if d := time.Since(start); d > time.Second || f.calls["shutdown"] != 0 {
		t.Fatalf("suspend took %v, %v", d, f.calls)
	}
	release()
	<-done
	f.sleep()
	at := t0.Add(time.Hour)
	if _, st := p.sample(at, awake); st != "nvidia: resuming, not polled" {
		t.Fatal(st)
	}
	if gs, st := p.sample(at.Add(30*time.Second), awake); st != "ok" || gs == nil || f.calls["shutdown"] != 1 || f.refs != 1 {
		t.Fatalf("%q %v refs %d", st, f.calls, f.refs)
	}
}

// After a sleep a failing init retries once in 10 s, then every 10 min (not every 10 s forever).
func TestNVMLInitKeepsFailingAfterSleep(t *testing.T) {
	f := newFakeNVML()
	p := &nvmlPoller{api: f}
	p.sample(t0, awake)
	f.sleep()
	p.Resume()
	f.initErr = errors.New("nvmlInit_v2: NVML error 9")
	at := t0.Add(time.Hour)
	p.sample(at, awake)
	at = at.Add(30 * time.Second)
	p.sample(at, awake)
	p.sample(at.Add(10*time.Second), awake)
	p.sample(at.Add(20*time.Second), awake)
	p.sample(at.Add(10*time.Second+9*time.Minute), awake)
	if f.calls["init"] != 3 {
		t.Fatalf("want the first init, the settle re-init and one 10-s retry: %v", f.calls)
	}
	p.sample(at.Add(10*time.Second+10*time.Minute), awake)
	if f.calls["init"] != 4 {
		t.Fatalf("not retried after 10 min: %v", f.calls)
	}
}

func TestMergeNVML(t *testing.T) {
	temp := 60.0
	pdh := []GPU{{Key: "intel", Util: 3}, {Key: "nvidia", Name: "N", Util: 20, DedicatedUsed: 5}}
	got := MergeNVML(pdh, []GPU{{Key: "nvidia", Name: "X", Util: 99, TempC: &temp, Throttle: 4, MemTotal: 8, DedicatedUsed: 9}})
	if len(got) != 2 || got[1].Util != 20 || got[1].DedicatedUsed != 5 || got[1].Name != "N" || *got[1].TempC != 60 || got[1].Throttle != 4 || got[1].MemTotal != 8 {
		t.Fatalf("%+v", got)
	}
	if got := MergeNVML([]GPU{{Key: "gpu-875e"}}, []GPU{{Key: "nvidia", TempC: &temp}}); len(got) != 2 || got[1].Key != "nvidia" {
		t.Fatalf("fallback: %+v", got)
	}
}

func TestCtxSwitchesFromInterruptInfo(t *testing.T) {
	reads := [][]uint32{{10, 1<<32 - 100}, {110, 100}, {110, 100}, {110 + 30_000_000, 100}, {120}}
	s := &satCore{
		collect: func() (pdhData, error) { return pdhData{}, nil },
		onAC:    func() bool { return true },
		names:   func() (map[string]Adapter, error) { return nil, nil },
		ctxSw:   func() ([]uint32, error) { v := reads[0]; reads = reads[1:]; return v, nil },
	}
	s.sample(t0)                                                                                            // discarded, baseline
	if w, _ := s.sample(t0.Add(2 * time.Second)); w.CtxSwitches == nil || *w.CtxSwitches != (100+200)/2.0 { // CPU 1 wrapped
		t.Fatalf("rate %v", w.CtxSwitches)
	}
	for i, at := range []time.Duration{3, 4, 5} { // no change (0/s), 30M/s, CPU count changed
		if w, _ := s.sample(t0.Add(at * time.Second)); w.CtxSwitches != nil {
			t.Fatalf("case %d: implausible rate %v kept", i, *w.CtxSwitches)
		}
	}
}

// interruptBuf lays out SYSTEM_INTERRUPT_INFORMATION entries with the given ContextSwitches.
func interruptBuf(counts ...uint32) []byte {
	b := make([]byte, len(counts)*interruptInfoSize)
	for i, c := range counts {
		binary.LittleEndian.PutUint32(b[i*interruptInfoSize:], c)
		binary.LittleEndian.PutUint32(b[i*interruptInfoSize+4:], 0xdeadbeef) // DpcCount: must not be read
	}
	return b
}

func TestCtxCountsLayoutChecks(t *testing.T) {
	buf := interruptBuf(7, 8)
	if cs, ok := ctxCounts(buf, 48, 2); !ok || len(cs) != 2 || cs[0] != 7 || cs[1] != 8 {
		t.Fatalf("good case: %v %v", cs, ok)
	}
	for _, c := range []struct {
		name string
		n    uint32
		ncpu int
	}{
		{"length not whole entries", 47, 2},
		{"fewer entries than CPUs", 24, 2},
		{"more entries than CPUs", 48, 1},
		{"empty", 0, 0},
		{"length past the buffer", 96, 4}, // clamped to the 2 entries there, which is not 4 CPUs
	} {
		if cs, ok := ctxCounts(buf, c.n, c.ncpu); ok || cs != nil {
			t.Errorf("%s: accepted %v", c.name, cs)
		}
	}
	if cs, ok := ctxCounts(buf, 96, 2); !ok || len(cs) != 2 { // clamped, no read past the buffer
		t.Fatalf("clamp: %v %v", cs, ok)
	}
}

func TestCtxRatePlausibility(t *testing.T) {
	if r := ctxRate([]uint32{1, 1}, []uint32{5001, 5001}, 1); r == nil || *r != 10000 {
		t.Fatalf("good rate %v", r)
	}
	for name, c := range map[string]struct {
		prev, cur []uint32
		secs      float64
	}{
		"zero":       {[]uint32{5, 5}, []uint32{5, 5}, 1},
		"above 10M":  {[]uint32{0}, []uint32{10_000_001}, 1},
		"no reading": {[]uint32{0}, nil, 1},
		"no base":    {nil, []uint32{9}, 1},
		"no time":    {[]uint32{0}, []uint32{9}, 0},
	} {
		if r := ctxRate(c.prev, c.cur, c.secs); r != nil {
			t.Errorf("%s: rate %v", name, *r)
		}
	}
}

func TestWinMemComposition(t *testing.T) {
	w, _ := winFromCounters(pdhData{
		cModified: {"": 64 << 20}, cFreeZero: {"": 450 << 20},
		cStandbyCore: {"": 100 << 20}, cStandbyNormal: {"": 5000 << 20}, cStandbyReserve: {"": 330 << 20},
	}, satNames)
	if w.MemModified != 64<<20 || w.MemFree != 450<<20 || w.MemStandby != 5430<<20 {
		t.Fatalf("modified %d free %d standby %d", w.MemModified, w.MemFree, w.MemStandby)
	}
	w, _ = winFromCounters(pdhData{}, satNames)
	if w.MemModified != 0 || w.MemStandby != 0 || w.MemFree != 0 {
		t.Fatalf("absent counters: %+v", w)
	}
}

// buildPageFiles lays SYSTEM_PAGEFILE_INFORMATION entries out as the kernel does: entry, then its UTF-16 name.
func buildPageFiles(fs []PageFile, inUse, peak []uint32) []byte {
	var sizes []int
	total := 0
	for _, f := range fs {
		sizes = append(sizes, pfInfoSize+(len(utf16.Encode([]rune(f.Name)))*2+7)&^7)
		total += sizes[len(sizes)-1]
	}
	buf := make([]byte, total)
	base := uint64(uintptr(unsafe.Pointer(&buf[0])))
	le := binary.LittleEndian
	off := 0
	for i, f := range fs {
		e := buf[off:]
		if i < len(fs)-1 {
			le.PutUint32(e, uint32(sizes[i]))
		}
		le.PutUint32(e[4:], uint32(f.Total/4096))
		le.PutUint32(e[8:], inUse[i])
		le.PutUint32(e[12:], peak[i])
		name := utf16.Encode([]rune(f.Name))
		for j, c := range name {
			le.PutUint16(e[pfInfoSize+2*j:], c)
		}
		le.PutUint16(e[16:], uint16(2*len(name)))
		le.PutUint64(e[24:], base+uint64(off+pfInfoSize))
		off += sizes[i]
	}
	return buf
}

func TestPageFileParse(t *testing.T) {
	buf := buildPageFiles([]PageFile{{Name: `\??\C:\pagefile.sys`, Total: 8 << 30}, {Name: `\??\D:\swap.sys`, Total: 1 << 30}},
		[]uint32{1000, 5}, []uint32{2000, 7})
	got, err := parsePageFiles(buf)
	want := []PageFile{{`\??\C:\pagefile.sys`, 8 << 30, 1000 * 4096, 2000 * 4096}, {`\??\D:\swap.sys`, 1 << 30, 5 * 4096, 7 * 4096}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v err %v", got, err)
	}
	for _, n := range []int{10, 31, 40} { // cut inside an entry header or its name
		if _, err := parsePageFiles(buf[:n]); err == nil {
			t.Errorf("%d bytes parsed", n)
		}
	}
	if got, err := parsePageFiles(nil); got != nil || err != nil { // need 0: no page files
		t.Errorf("empty: %+v %v", got, err)
	}
	// Name length running past the end of the buffer.
	long := slices.Clone(buf)
	binary.LittleEndian.PutUint16(long[16:], 0xfff0)
	if _, err := parsePageFiles(long); err == nil {
		t.Error("name past the buffer parsed")
	}
	// Next offset below the entry size.
	short := slices.Clone(buf)
	binary.LittleEndian.PutUint32(short, 16)
	if _, err := parsePageFiles(short); err == nil {
		t.Error("next offset below 32 parsed")
	}
	// Name pointer outside the buffer.
	bad := slices.Clone(buf)
	binary.LittleEndian.PutUint64(bad[24:], 1)
	if _, err := parsePageFiles(bad); err == nil {
		t.Error("wild name pointer parsed")
	}
}

func TestCompressedFromSnapshot(t *testing.T) {
	f, p := newFakeWin(5, fakeProc{pid: 10, create: 1, image: "a.exe", privWS: 1 << 20},
		fakeProc{pid: 90, create: 2, image: "Memory Compression", privWS: 300 << 20})
	f.scan(t, p, t0, 0)
	if c := p.Shared.Compressed(); c == nil || *c != 300<<20 {
		t.Fatalf("compressed %v", c)
	}
	f.procs = f.procs[:1]
	f.scan(t, p, t0.Add(time.Second), 0)
	if c := p.Shared.Compressed(); c != nil {
		t.Fatalf("stale compressed %d", *c)
	}
	// A failed scan after a good one clears it.
	f.procs = append(f.procs, fakeProc{pid: 90, create: 2, image: "Memory Compression", privWS: 5 << 20})
	f.scan(t, p, t0.Add(2*time.Second), 0)
	if c := p.Shared.Compressed(); c == nil || *c != 5<<20 {
		t.Fatalf("compressed %v", c)
	}
	p.Snap = func([]byte) ([]byte, error) { return nil, errors.New("snapshot failed") }
	if _, _, _, _, err := p.Sample(t0.Add(3*time.Second), 0); err == nil || p.Shared.Compressed() != nil {
		t.Fatalf("after failed scan: %v %v", err, p.Shared.Compressed())
	}
}

func TestWinMemPartialCounters(t *testing.T) {
	w, _ := winFromCounters(pdhData{cModified: {"": 1 << 20}, cFreeZero: {"": 2 << 20}, cStandbyCore: {"": 3}, cStandbyNormal: {"": 4}}, satNames)
	if w.MemStandby != 0 || w.MemModified != 1<<20 || w.MemFree != 2<<20 {
		t.Fatalf("missing reserve part: %+v", w)
	}
}

func TestPageFileErrorReportedOnce(t *testing.T) {
	sh := &WinShared{}
	fail := true
	s := &satCore{Shared: sh, collect: func() (pdhData, error) { return pdhData{}, nil }, onAC: func() bool { return true },
		names: func() (map[string]Adapter, error) { return satNames, nil },
		pageFiles: func() ([]PageFile, error) {
			if fail {
				return nil, errors.New("denied")
			}
			return nil, nil
		}}
	wf := &WinFiller{Shared: sh}
	var evs []int
	for i := range 4 {
		fail = i < 3
		s.sample(t0.Add(time.Duration(i) * time.Second))
		if i == 0 {
			continue // first collect is discarded
		}
		f := Frame{Win: &Win{}}
		wf.Extra(t0, &f)
		evs = append(evs, len(f.Events))
		if len(f.Events) == 1 && (f.Events[0].Kind != "probe-error" || !strings.Contains(f.Events[0].Text, "denied")) {
			t.Fatalf("event %+v", f.Events[0])
		}
	}
	if !slices.Equal(evs, []int{1, 0, 0}) {
		t.Fatalf("events per frame %v", evs)
	}
}
