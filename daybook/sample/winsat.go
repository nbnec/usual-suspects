package sample

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"
)

// PDH counter paths of the saturation query (English names, so a localised Windows reads the same).
const (
	cDiskRead       = `\PhysicalDisk(_Total)\Avg. Disk sec/Read`
	cDiskWrite      = `\PhysicalDisk(_Total)\Avg. Disk sec/Write`
	cDiskQueue      = `\PhysicalDisk(_Total)\Current Disk Queue Length`
	cPageReads      = `\Memory\Page Reads/sec`
	cCommitted      = `\Memory\Committed Bytes`
	cCommitLim      = `\Memory\Commit Limit`
	cModified       = `\Memory\Modified Page List Bytes`
	cStandbyCore    = `\Memory\Standby Cache Core Bytes`
	cStandbyNormal  = `\Memory\Standby Cache Normal Priority Bytes`
	cStandbyReserve = `\Memory\Standby Cache Reserve Bytes`
	cFreeZero       = `\Memory\Free & Zero Page List Bytes`
	cPerf           = `\Processor Information(*)\% Processor Performance` // _Total and per thread
	cFreq           = `\Processor Information(_Total)\Processor Frequency`
	cDPC            = `\Processor Information(_Total)\% DPC Time`
	cIntr           = `\Processor Information(_Total)\% Interrupt Time`
	cEngine         = `\GPU Engine(*)\Utilization Percentage`
	cProcDed        = `\GPU Process Memory(*)\Dedicated Usage`
	cProcShared     = `\GPU Process Memory(*)\Shared Usage`
	cAdDed          = `\GPU Adapter Memory(*)\Dedicated Usage`
	cAdShared       = `\GPU Adapter Memory(*)\Shared Usage`
	cThermalHP      = `\Thermal Zone Information(*)\High Precision Temperature` // tenths of a kelvin
	cThermalTemp    = `\Thermal Zone Information(*)\Temperature`                // kelvin
	cThermalPassive = `\Thermal Zone Information(*)\% Passive Limit`
	cThermalReasons = `\Thermal Zone Information(*)\Throttle Reasons`
)

var satCounters = []string{cDiskRead, cDiskWrite, cDiskQueue, cPageReads, cCommitted, cCommitLim, cModified, cStandbyCore, cStandbyNormal, cStandbyReserve, cFreeZero, cPerf, cFreq, cDPC, cIntr,
	cEngine, cProcDed, cProcShared, cAdDed, cAdShared, cThermalHP, cThermalTemp, cThermalPassive, cThermalReasons}

// pdhData is one collect: counter path -> instance name -> value. A counter or instance without valid data is absent.
type pdhData map[string]map[string]float64

// Adapter is a display adapter's identity, keyed by LUID in PDH's lower-cased "luid_0x…_0x…" form.
type Adapter struct {
	Name   string
	NVIDIA bool
}

const namesEvery = 10 * time.Minute

// satCore is WinSat without the Windows bindings. Sample runs single-flight in the sat slot; ResetRates comes
// from the tick goroutine.
type satCore struct {
	Shared  *WinShared
	collect func() (pdhData, error)
	onAC    func() bool
	names   func() (map[string]Adapter, error)
	// ctxSw is each CPU's cumulative context switches (PDH's System object costs 6.9 ms per collect); nil: none.
	ctxSw func() ([]uint32, error)
	// pageFiles reads the paging files each collect; nil, or an error: Win.PageFiles stays empty.
	pageFiles func() ([]PageFile, error)

	reset    atomic.Bool
	prevCtx  []uint32 // nil: no baseline
	prevAt   time.Time
	primed   bool
	adapters map[string]Adapter
	namesAt  time.Time
}

// ResetRates (after a sleep) discards the next collect and refreshes the adapter names.
func (s *satCore) ResetRates() { s.reset.Store(true) }

func (s *satCore) sample(now time.Time) (Win, error) {
	reset := s.reset.Swap(false)
	if reset || s.namesAt.IsZero() || now.Sub(s.namesAt) >= namesEvery {
		n, err := s.names()
		if err != nil { // fallback: adapters named gpu-<4hex>, NVML polled without the idle gate
			fmt.Fprintf(os.Stderr, "daybook: adapter names: %v\n", err)
			n = nil
		}
		s.adapters, s.namesAt = n, now
	}
	var cs []uint32
	if s.ctxSw != nil {
		cs, _ = s.ctxSw() // a failed read leaves no baseline: the next rate is skipped
	}
	prevCtx, prevAt := s.prevCtx, s.prevAt
	s.prevCtx, s.prevAt = cs, now
	d, err := s.collect()
	if err != nil || reset || !s.primed {
		if s.Shared != nil {
			s.Shared.SetGPUByPID(nil)
		}
		if err != nil {
			return Win{}, err
		}
		s.primed = true // rates need two collects: the first after open or a sleep spans nothing useful
		return Win{}, ErrSkip
	}
	w, pids := winFromCounters(d, s.adapters)
	w.OnAC = s.onAC()
	w.CtxSwitches = ctxRate(prevCtx, cs, now.Sub(prevAt).Seconds())
	if s.pageFiles != nil {
		var err error
		var msg string
		if w.PageFiles, err = s.pageFiles(); err != nil {
			msg = "page file information: " + err.Error()
		}
		if s.Shared != nil {
			s.Shared.SetPageFileErr(msg)
		}
	}
	if s.Shared != nil {
		s.Shared.SetGPUByPID(pids)
	}
	return w, nil
}

const (
	interruptInfoSize = 24  // SYSTEM_INTERRUPT_INFORMATION; ContextSwitches is its first uint32
	maxCtxRate        = 1e7 // context switches per second: above this the layout is not what we think
)

// ctxCounts parses n bytes of SYSTEM_INTERRUPT_INFORMATION into per-CPU context-switch counts. It refuses a length
// that is not whole entries or an entry count other than ncpu: the layout is undocumented.
func ctxCounts(buf []byte, n uint32, ncpu int) ([]uint32, bool) {
	if n%interruptInfoSize != 0 {
		return nil, false
	}
	k := min(int(n/interruptInfoSize), len(buf)/interruptInfoSize)
	if k == 0 || k != ncpu {
		return nil, false
	}
	out := make([]uint32, k)
	for i := range out {
		out[i] = binary.LittleEndian.Uint32(buf[i*interruptInfoSize:])
	}
	return out, true
}

// ctxRate is the context-switch rate between two readings, or nil when there is none or it is implausible
// (0 or above maxCtxRate).
func ctxRate(prev, cur []uint32, secs float64) *float64 {
	if cur == nil || len(cur) != len(prev) || secs <= 0 {
		return nil
	}
	var n uint64
	for i := range cur {
		n += uint64(cur[i] - prev[i]) // uint32 arithmetic: a wrap is still the right delta
	}
	r := float64(n) / secs
	if r == 0 || r > maxCtxRate {
		return nil
	}
	return &r
}

// one is the value of a single-instance counter.
func one(m map[string]float64) float64 {
	if v, ok := m["_Total"]; ok {
		return v
	}
	for _, v := range m {
		return v
	}
	return 0
}

func adapterKey(luid string, names map[string]Adapter) (key, name string) {
	a, ok := names[luid]
	switch {
	case ok && a.NVIDIA:
		return "nvidia", a.Name
	case ok && strings.Contains(strings.ToLower(a.Name), "intel"):
		return "intel", a.Name
	}
	return "gpu-" + luid[len(luid)-4:], a.Name
}

// coreIndex parses a per-thread Processor Information instance "<group>,<n>"; _Total instances are not cores.
func coreIndex(inst string) (group, n int, ok bool) {
	g, c, found := strings.Cut(inst, ",")
	gi, err1 := strconv.Atoi(g)
	ci, err2 := strconv.Atoi(c)
	return gi, ci, found && err1 == nil && err2 == nil
}

// winFromCounters builds the saturation, CPU-speed and per-adapter GPU part of Win, and the per-process GPU map
// (one ProcGPU per adapter, Mem = dedicated + shared) for WinShared.
func winFromCounters(d pdhData, names map[string]Adapter) (Win, map[int][]ProcGPU) {
	w := Win{
		DiskReadMs:   one(d[cDiskRead]) * 1000,
		DiskWriteMs:  one(d[cDiskWrite]) * 1000,
		DiskQueue:    one(d[cDiskQueue]),
		HardFaults:   one(d[cPageReads]),
		CommitUsed:   uint64(one(d[cCommitted])),
		CommitLimit:  uint64(one(d[cCommitLim])),
		CPUPerfPct:   d[cPerf]["_Total"],
		CPUMHz:       one(d[cFreq]),
		DPCPct:       one(d[cDPC]),
		InterruptPct: one(d[cIntr]),
		MemModified:  uint64(one(d[cModified])),
		MemFree:      uint64(one(d[cFreeZero])),
		Zones:        thermalZones(d),
	}
	type core struct {
		g, n int
		v    float64
	}
	var cores []core
	for inst, v := range d[cPerf] {
		if g, n, ok := coreIndex(inst); ok {
			cores = append(cores, core{g, n, v})
		}
	}
	slices.SortFunc(cores, func(a, b core) int { return cmp.Or(cmp.Compare(a.g, b.g), cmp.Compare(a.n, b.n)) })
	for _, c := range cores {
		w.Cores = append(w.Cores, Core{PerfPct: c.v})
	}

	// Standby is the sum of three counters; a missing part would under-report it, so it stays 0.
	if len(d[cStandbyCore]) > 0 && len(d[cStandbyNormal]) > 0 && len(d[cStandbyReserve]) > 0 {
		w.MemStandby = uint64(one(d[cStandbyCore]) + one(d[cStandbyNormal]) + one(d[cStandbyReserve]))
	}

	perPID, perAd := GPUAggregate(d[cEngine])
	byLUID := map[string]*GPU{}
	gpu := func(luid string) *GPU {
		if g := byLUID[luid]; g != nil {
			return g
		}
		key, name := adapterKey(luid, names)
		g := &GPU{Key: key, Name: name, LUID: luid, Engines: map[string]float64{}}
		byLUID[luid] = g
		return g
	}
	for luid, types := range perAd {
		g := gpu(luid)
		for typ, v := range types {
			g.Engines[typ] = v
			g.Util = max(g.Util, v)
		}
	}
	for _, c := range []struct {
		path string
		dst  func(*GPU) *uint64
	}{{cAdDed, func(g *GPU) *uint64 { return &g.DedicatedUsed }}, {cAdShared, func(g *GPU) *uint64 { return &g.SharedUsed }}} {
		for inst, v := range d[c.path] {
			if luid, _, ok := cutLUID(inst); ok {
				*c.dst(gpu(luid)) = uint64(v)
			}
		}
	}
	for _, g := range byLUID {
		w.GPU = append(w.GPU, *g)
	}
	slices.SortFunc(w.GPU, func(a, b GPU) int { return strings.Compare(a.Key, b.Key) })

	type pidLUID struct {
		pid  int
		luid string
	}
	mem := map[pidLUID]uint64{}
	for _, path := range []string{cProcDed, cProcShared} {
		for inst, v := range d[path] {
			pid, rest, ok := cutPID(inst)
			luid, _, ok2 := cutLUID(rest)
			if ok && ok2 && v > 0 {
				mem[pidLUID{pid, luid}] += uint64(v)
			}
		}
	}
	pids := map[int][]ProcGPU{}
	add := func(pid int, luid string, g ProcGPU) {
		g.Key, _ = adapterKey(luid, names)
		g.Mem = mem[pidLUID{pid, luid}]
		pids[pid] = append(pids[pid], g)
	}
	for pid, m := range perPID {
		for luid, g := range m {
			add(pid, luid, g)
		}
	}
	for k := range mem {
		if _, ok := perPID[k.pid][k.luid]; !ok { // memory held without load
			add(k.pid, k.luid, ProcGPU{})
		}
	}
	for _, list := range pids {
		slices.SortFunc(list, func(a, b ProcGPU) int { return strings.Compare(a.Key, b.Key) })
	}
	return w, pids
}

// thermalZones reads the zones, sorted by name. High Precision is preferred per zone; a value of 0 is firmware without it.
// A zone with no temperature at all is left out.
func thermalZones(d pdhData) []ThermalZone {
	temps := map[string]float64{}
	for name, k := range d[cThermalTemp] {
		if k > 0 {
			temps[name] = k - kelvin0C
		}
	}
	for name, k := range d[cThermalHP] {
		if k > 0 {
			temps[name] = k/10 - kelvin0C
		}
	}
	var out []ThermalZone
	for name, c := range temps {
		out = append(out, ThermalZone{Name: name, TempC: c, PassivePct: d[cThermalPassive][name], Reasons: uint32(d[cThermalReasons][name])})
	}
	slices.SortFunc(out, func(a, b ThermalZone) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// WinFiller is the Win-assembly deps.extra filler: run queue and per-CPU load from WinShared, network per program
// from Net. It leaves frames without Win (Linux) alone. Tick goroutine only; Net runs in its own slot, because the file
// it reads can wait many seconds on a busy disk.
type WinFiller struct {
	Shared   *WinShared
	Net      func(now time.Time) ([]NetProg, int64, error) // nil: no network data
	NetEvery time.Duration                                 // 0: constableEvery
	net      bgSlot[netRead]
	netErr   string
	pfErr    string
}

type netRead struct {
	progs []NetProg
	at    int64
	err   error
}

const (
	constableEvery  = 500 * time.Millisecond // under a tick, so timer jitter never skips one
	constableMaxAge = 10 * time.Second       // constable's own t older than this is a stalled ETW ticker, not live data
)

// Resume tells the filler that the machine woke from a sleep.
func (wf *WinFiller) Resume() { wf.net.resume() }

func (wf *WinFiller) Extra(_ time.Time, f *Frame) {
	w := f.Win
	if w == nil {
		return
	}
	w.RunQueue = wf.Shared.RunQueue()
	w.MemCompressed = wf.Shared.Compressed()
	if msg := wf.Shared.PageFileErr(); msg != "" && msg != wf.pfErr { // once per distinct error
		f.Events = append(f.Events, Event{T: f.T, Kind: "probe-error", Text: msg})
	}
	wf.pfErr = wf.Shared.PageFileErr()
	util := wf.Shared.Cores()
	if n := len(util); n > len(w.Cores) {
		w.Cores = append(w.Cores, make([]Core, n-len(w.Cores))...)
	}
	for i, u := range util {
		w.Cores[i].Util = u
	}
	if wf.Net == nil {
		return
	}
	wf.net.kick(cmp.Or(wf.NetEvery, constableEvery), func() netRead {
		progs, at, err := wf.Net(time.Now())
		return netRead{progs, at, err}
	})
	msg := ""
	r, ok := wf.net.fresh(constableMaxAge)
	if since, stuck := wf.net.stuck(constableMaxAge); stuck {
		msg = fmt.Sprintf("constable: read stuck since %d", since.Unix())
	} else if ok && r.err != nil {
		msg = "constable: " + r.err.Error()
	}
	if ok && r.err == nil && f.T-r.at <= int64(constableMaxAge/time.Second) {
		w.Net, w.NetAt = r.progs, r.at
	}
	if msg != "" && msg != wf.netErr { // once per distinct error
		f.Events = append(f.Events, Event{T: f.T, Kind: "probe-error", Text: msg})
	}
	wf.netErr = msg
}

const pfInfoSize = 32 // SYSTEM_PAGEFILE_INFORMATION: NextEntryOffset, TotalSize, TotalInUse, PeakUsage (uint32), UNICODE_STRING

// parsePageFiles reads the SystemPageFileInformation entries in buf (sizes in 4 KiB pages, names as absolute
// pointers into buf, as in the process snapshot) and returns them in bytes.
func parsePageFiles(buf []byte) ([]PageFile, error) {
	if len(buf) == 0 {
		return nil, nil
	}
	le := binary.LittleEndian
	base := uint64(uintptr(unsafe.Pointer(unsafe.SliceData(buf))))
	var out []PageFile
	for off := 0; ; {
		if off > len(buf)-pfInfoSize {
			return nil, errors.New("page file information: truncated")
		}
		e := buf[off:]
		pf := PageFile{Total: uint64(le.Uint32(e[4:])) * 4096, Used: uint64(le.Uint32(e[8:])) * 4096, Peak: uint64(le.Uint32(e[12:])) * 4096}
		if l := uint64(le.Uint16(e[16:])) &^ 1; l > 0 {
			p := le.Uint64(e[24:])
			if p < base || p-base > uint64(len(buf)) || l > uint64(len(buf))-(p-base) {
				return nil, errors.New("page file information: bad name")
			}
			s := buf[p-base : p-base+l]
			u := make([]uint16, l/2)
			for i := range u {
				u[i] = le.Uint16(s[2*i:])
			}
			pf.Name = string(utf16.Decode(u))
		}
		out = append(out, pf)
		next := int(le.Uint32(e))
		if next == 0 {
			return out, nil
		}
		if next < pfInfoSize {
			return nil, errors.New("page file information: bad offset")
		}
		off += next
	}
}
