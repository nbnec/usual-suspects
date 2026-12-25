// Package sample holds the frame types shared by samplers, store and stream.
package sample

import "errors"

// ErrSkip from a sampler means "no reading this tick, and nothing changed": no error, no events.
var ErrSkip = errors.New("sample skipped")

// Frame is one second of data. T is the host's wall-clock unix seconds.
type Frame struct {
	Seq     uint64    `json:"seq"`
	T       int64     `json:"t"`
	Host    Host      `json:"host"`
	Cgroups []Cgroup  `json:"cgroups"`
	Procs   []Proc    `json:"procs"`
	Other   ProcOther `json:"other"`
	Probes  Probes    `json:"probes"`
	Media   []Session `json:"media"`
	Self    Self      `json:"self"`
	Events  []Event   `json:"events"`
	Recon   *Recon    `json:"recon,omitzero"` // nil: no reconciliation this tick (first scan, shed)
	Win     *Win      `json:"win,omitzero"`   // Windows-only host detail; nil on Linux
	// MediaStatus is the last poll result per app ("ok" or "unavailable: ..."), for the health file only:
	// it stays in-process, never stored or streamed.
	MediaStatus map[string]string `json:"-"`
}

type Host struct {
	CPU       CPUPct `json:"cpu"`
	Mem       Mem    `json:"mem"`
	PSI       PSI    `json:"psi"`
	RootFree  uint64 `json:"rootFree"`
	RootTotal uint64 `json:"rootTotal"`
	NCPU      int    `json:"ncpu"` // cpuN lines in /proc/stat
	// Cores is per-core CPU in cpuN order, same buckets as CPU. Nil on the first read, when the core count
	// changes, when any core counter goes backwards, and on Windows (which uses Win.Cores).
	Cores []CoreCPU `json:"cores,omitzero"`
}

// CoreCPU is one core's share of its own time, in percent.
type CoreCPU struct {
	User   float64 `json:"user,omitzero"`
	System float64 `json:"system,omitzero"`
	IOWait float64 `json:"ioWait,omitzero"`
	Steal  float64 `json:"steal,omitzero"`
}

type CPUPct struct {
	User   float64 `json:"user"`
	System float64 `json:"system"`
	IOWait float64 `json:"ioWait"`
	Steal  float64 `json:"steal"`
	Idle   float64 `json:"idle"`
}

type Mem struct {
	Used      uint64 `json:"used"`
	Cache     uint64 `json:"cache"`
	Available uint64 `json:"available"`
	SwapUsed  uint64 `json:"swapUsed"`
}

// PSI: *Some/*Full are avg10 percent; *Us are stall microseconds per second (from total=).
type PSI struct {
	CPUSome   float64 `json:"cpuSome"`
	MemSome   float64 `json:"memSome"`
	MemFull   float64 `json:"memFull"`
	IOSome    float64 `json:"ioSome"`
	IOFull    float64 `json:"ioFull"`
	CPUSomeUs float64 `json:"cpuSomeUs"`
	MemSomeUs float64 `json:"memSomeUs"`
	MemFullUs float64 `json:"memFullUs"`
	IOSomeUs  float64 `json:"ioSomeUs"`
	IOFullUs  float64 `json:"ioFullUs"`
}

type Cgroup struct {
	ID           string  `json:"id"` // cgroup leaf, e.g. docker-<id>.scope
	Name         string  `json:"name"`
	Kind         string  `json:"kind"` // "container" | "service" | "user"
	CPU          float64 `json:"cpu"`  // % of one core
	MemAnon      uint64  `json:"memAnon"`
	MemFile      uint64  `json:"memFile"`
	IORead       float64 `json:"ioRead"` // B/s
	IOWrite      float64 `json:"ioWrite"`
	PSI          PSI     `json:"psi"`
	ThrottledPct float64 `json:"throttledPct"`
	NoIO         bool    `json:"noIO,omitempty"` // no io.stat (user slices): IORead and IOWrite are not measured
}

type Proc struct {
	PID     int     `json:"pid"`
	Start   uint64  `json:"start"`
	Comm    string  `json:"comm"`
	Cmdline string  `json:"cmdline"`
	Group   string  `json:"group"`
	CPU     float64 `json:"cpu"`
	RSS     uint64  `json:"rss"`
	// Windows only (zero on Linux, so omitted).
	IO      float64   `json:"io,omitzero"`      // B/s read+write
	IORead  float64   `json:"-"`                // in-process only: the group aggregation splits IO
	IOWrite float64   `json:"ioWrite,omitzero"` // B/s written; stored and streamed ("who wrote most")
	GPU     float64   `json:"gpu,omitzero"`     // max over adapters, for ranking
	GPUs    []ProcGPU `json:"gpus,omitzero"`
	User    string    `json:"user,omitzero"`
}

// ProcGPU is one process's load on one adapter. Mem is its dedicated + shared GPU memory there.
type ProcGPU struct {
	Key  string  `json:"key"`
	Util float64 `json:"util"`
	Kind string  `json:"kind"` // the engine type with the highest load
	Mem  uint64  `json:"mem"`
}

type ProcOther struct {
	CPU   float64 `json:"cpu"`
	RSS   uint64  `json:"rss"`
	Count int     `json:"count"`
}

// Probes: nil latency means no answer.
type Probes struct {
	InternetMs     *float64 `json:"internetMs"`
	WatcherMs      *float64 `json:"watcherMs"`
	WatcherOffline bool     `json:"watcherOffline"`
	WatcherRx      float64  `json:"watcherRx"` // B/s
	WatcherTx      float64  `json:"watcherTx"`
	MountMs        *float64 `json:"mountMs"`
	MountState     string   `json:"mountState"`
	MountFree      uint64   `json:"mountFree"`
	MountTotal     uint64   `json:"mountTotal"`
	SpaceFree      uint64   `json:"spaceFree"`
	SpaceTotal     uint64   `json:"spaceTotal"`
	SpaceAt        int64    `json:"spaceAt"`
}

type Session struct {
	App    string `json:"app"`
	User   string `json:"user"`
	Title  string `json:"title"`
	Client string `json:"client"`
	Method string `json:"method"`
	Start  int64  `json:"start"`
	// Bitrate is bits per second; 0 = unknown.
	Bitrate int64 `json:"bitrate,omitzero"`
	// Key is an opaque per-session index ("s1", "s2", ...) set only for CountOnly polls, so stripped sessions stay distinct.
	Key string `json:"key,omitzero"`
}

type Self struct {
	CPU         float64 `json:"cpu"`
	RSS         uint64  `json:"rss"`
	MemCommit   uint64  `json:"mem_commit,omitzero"` // Windows: commit (PrivateUsage) bytes; 0 on Linux
	TickMs      float64 `json:"tickMs"`
	Missed      int     `json:"missed"`
	Shed        bool    `json:"shed"`
	Paused      bool    `json:"paused"`           // 1-s history paused (disk low)
	ProcScanSec int     `json:"procScanSec"`      // seconds between per-process scans
	ScanT       int64   `json:"scanT"`            // T of the scan the frame's Procs came from; 0 with no procs
	ScanFromT   int64   `json:"scanFromT"`        // start of the interval that scan's rates cover (the previous successful scan's T); 0 when unknown
	Limits      string  `json:"limits,omitzero"`  // Windows: Job Object state ("limits: ok ..." or "limits: failed: ..."); "" on Linux
	CapRate     uint32  `json:"capRate,omitzero"` // Windows: the hard cap's CpuRate in force during this second (the last one the job accepted); 0: no job, or Linux
	// The tick's cost, to tell why a tick ran slow. nil: not measured (no clock, a failed read, or a frame older than
	// these fields); a pointer, not a -1, because the store drops zero values and older frames lack the fields.
	TickCPUMs     *float64 `json:"tickCpuMs,omitzero"`     // the tick thread's CPU over the tick
	TickProcCPUMs *float64 `json:"tickProcCpuMs,omitzero"` // the whole process's CPU over the tick
	ScanMs        *float64 `json:"scanMs,omitzero"`        // wall time of the scan delivered in this frame (ScanT names it); nil when none was delivered
	ScanCPUMs     *float64 `json:"scanCpuMs,omitzero"`     // the scan worker thread's CPU for the delivered scan; nil inline (it is then inside tickCpuMs)
	GCPauseMs     *float64 `json:"gcPauseMs,omitzero"`     // GC stop-the-world pauses over the tick: an upper bound (bucket tops), except a pause in the open last (+Inf) bucket, which counts at its lower bound
	GCCPUMs       *float64 `json:"gcCpuMs,omitzero"`       // GC CPU the runtime booked over the tick; it books a cycle's CPU at mark termination, so the tick in which a cycle ends gets the whole cycle, other ticks read 0, and a cycle ending between two reads is missed (mark-worker bursts: tickProcCpuMs - tickCpuMs with gcCycles > 0)
	GCCycles      *int     `json:"gcCycles,omitzero"`      // GC cycles completed over the tick
	LockedMB      *int     `json:"lockedMB,omitzero"`      // Windows: MiB locked by the last completed memory-lock pass (image and private); nil: lock off or no pass yet. Locks from earlier passes are never undone, so the total actually locked can be higher, bounded by the working-set quota (the larger of ws min and budget + 32 MiB)
	LockedImageMB *int     `json:"lockedImageMB,omitzero"` // the image share of LockedMB
	LockFail      *int     `json:"lockFail,omitzero"`      // regions that pass skipped for budget or that VirtualLock refused; a pointer so 0 survives the store
	LockRefused   *int     `json:"lockRefused,omitzero"`   // regions VirtualLock refused as unlockable (error 87, e.g. NVML's read-only page); counted apart from LockFail
	// Where a slow tick's time went (ticks of stageMinTickMs or more); nil on other ticks. Wall ms per stage:
	// pre, slots, host, groups, scan, self, win, extra.<filler>, and rest (the tick's time outside every named stage).
	Stages map[string]float64 `json:"stages,omitzero"`
	// How late the timer woke the loop, ms from the second boundary it aimed at; nil under 1 ms and after a sleep or a clock step.
	// The sleep and clock-step rules apply on Windows only: Linux sets no intervals, so a forward step there shows as a
	// WakeMs the size of the step.
	WakeMs *float64 `json:"wakeMs,omitzero"`
	// The previous loop pass's time after its tick (shed check, notes and their log line, the cap step, out), ms; nil under 1 ms.
	TailMs *float64 `json:"tailMs,omitzero"`
}

// Recon is the per-process CPU sum before scaling and host busy CPU, both % of one core.
type Recon struct {
	Raw  float64 `json:"raw"`
	Host float64 `json:"host"`
}

// Event kinds: container-start, container-stop, service-start, service-stop, peer-online, peer-offline,
// probe-stuck, probe-error, clock-step, recording-paused, recording-resumed, flight-recording, store-drops, shed,
// history-read;
// Windows only: task-start, task-stop, sleep-resume, collector-start, net-state, power-state.
type Event struct {
	T    int64  `json:"t"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// Win is the Windows host detail. Rates are per second, times in ms, sizes in bytes.
type Win struct {
	DiskReadMs   float64   `json:"diskReadMs"`
	DiskWriteMs  float64   `json:"diskWriteMs"`
	DiskQueue    float64   `json:"diskQueue"`
	HardFaults   float64   `json:"hardFaults"`
	CommitUsed   uint64    `json:"commitUsed"`
	CommitLimit  uint64    `json:"commitLimit"`
	RunQueue     float64   `json:"runQueue"`
	CPUPerfPct   float64   `json:"cpuPerfPct"`
	CPUMHz       float64   `json:"cpuMHz"`
	DPCPct       float64   `json:"dpcPct"`
	InterruptPct float64   `json:"interruptPct"`
	CtxSwitches  *float64  `json:"ctxSwitches,omitzero"` // nil: no rate, or the source failed its layout/plausibility check
	SatState     string    `json:"satState"`             // "ok", or why the PDH values above (and GPU) are absent: pdh: stuck since T, …
	Cores        []Core    `json:"cores"`                // one per logical processor, in index order
	OnAC         bool      `json:"onAC"`
	GPU          []GPU     `json:"gpu"`
	GPUState     string    `json:"gpuState"`
	Net          []NetProg `json:"net"`
	NetAt        int64     `json:"netAt"` // T of the constable.json sample behind Net
	// Memory composition (PDH) and page files; additive, absent from records and frames that predate them.
	MemModified   uint64     `json:"memModified,omitzero"`
	MemStandby    uint64     `json:"memStandby,omitzero"`    // core + normal priority + reserve
	MemFree       uint64     `json:"memFree,omitzero"`       // free + zero page lists
	MemCompressed *uint64    `json:"memCompressed,omitzero"` // RAM held by the "Memory Compression" process; nil: not found
	PageFiles     []PageFile `json:"pageFiles,omitzero"`
	// Disk space; additive. Drives: fixed drives on internal disks only (USB and removable are skipped, fail closed).
	Drives     []Drive     `json:"drives,omitzero"`
	Known      []KnownSize `json:"known,omitzero"`
	KnownCPUMs float64     `json:"knownCPUMs,omitzero"` // CPU of the last known-size walk
	// Temperatures and battery; additive, each absent where the laptop has no such feature. Disks: internal NVMe only.
	Disks        []DiskTemp    `json:"disks,omitzero"`
	BatteryTempC *float64      `json:"batteryTempC,omitzero"`
	Battery      *Battery      `json:"battery,omitzero"`
	Zones        []ThermalZone `json:"zones,omitzero"`
	// Adapters: every non-loopback, non-filter adapter that has a rate, from the OS interface counters (not constable).
	Adapters []NetAdapter `json:"adapters,omitzero"`
	// Connectivity: the raw NLM_CONNECTIVITY flags from Windows' network list manager (no packets sent). Nil: the read
	// failed or is stale; 0 is a reading (disconnected).
	Connectivity *uint32 `json:"connectivity,omitzero"`
}

// NetAdapter is one network adapter. Rx and Tx are bytes per second since the previous read.
type NetAdapter struct {
	Name string  `json:"name"`
	Desc string  `json:"desc,omitzero"`
	Up   bool    `json:"up"`
	Rx   float64 `json:"rx"`
	Tx   float64 `json:"tx"`
}

// DiskTemp is one internal NVMe disk: its temperature and the threshold it warns at, in °C.
type DiskTemp struct {
	Index int     `json:"index,omitzero"`
	Model string  `json:"model,omitzero"`
	TempC float64 `json:"tempC,omitzero"`
	WarnC float64 `json:"warnC,omitzero"`
}

// Battery is a charge reading. Nil: unknown. A rate is negative while discharging, and 0 is a reading (AC, full).
type Battery struct {
	CapacityMWh *float64 `json:"capacityMWh,omitzero"`
	FullMWh     *float64 `json:"fullMWh,omitzero"`
	RateMW      *float64 `json:"rateMW,omitzero"`
}

// ThermalZone is one ACPI thermal zone. Reasons is the raw Throttle Reasons mask.
type ThermalZone struct {
	Name       string  `json:"name,omitzero"`
	TempC      float64 `json:"tempC,omitzero"`
	PassivePct float64 `json:"passivePct,omitzero"`
	Reasons    uint32  `json:"reasons,omitzero"`
}

// Drive is one included fixed drive. State is "" or "unavailable: <err>" (a locked or vanished volume).
type Drive struct {
	Root  string `json:"root,omitzero"`
	Free  uint64 `json:"free,omitzero"`
	Total uint64 `json:"total,omitzero"`
	State string `json:"state,omitzero"`
}

// KnownSize is a named size, measured every 5 min. Names carry no user names. Since is the unix start of the completed
// walk behind a temp size. State is "", "partial: <n> entries so far, <q> folders queued" or "unavailable: <err>".
type KnownSize struct {
	Name  string `json:"name,omitzero"`
	Bytes uint64 `json:"bytes,omitzero"`
	Since int64  `json:"since,omitzero"`
	State string `json:"state,omitzero"`
}

// PageFile is one paging file in bytes (SystemPageFileInformation).
type PageFile struct {
	Name  string `json:"name"`
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
	Peak  uint64 `json:"peak"`
}

// Core: effective MHz = PerfPct / 100 x base MHz, computed in the window.
type Core struct {
	Util    float64 `json:"util"`
	PerfPct float64 `json:"perfPct"`
}

// GPU is one adapter. The pointer fields are NVIDIA-only and nil when not polled.
type GPU struct {
	Key           string             `json:"key"` // nvidia | intel | gpu-<4hex>: a stable series key
	Name          string             `json:"name"`
	LUID          string             `json:"luid"`
	Util          float64            `json:"util"`    // max over engine types
	Engines       map[string]float64 `json:"engines"` // % per engine type, PDH names lower-cased
	DedicatedUsed uint64             `json:"dedicatedUsed"`
	SharedUsed    uint64             `json:"sharedUsed"`
	TempC         *float64           `json:"tempC,omitzero"`
	PowerW        *float64           `json:"powerW,omitzero"`
	PowerLimitW   *float64           `json:"powerLimitW,omitzero"`
	ClockMHz      *float64           `json:"clockMHz,omitzero"`
	MemClockMHz   *float64           `json:"memClockMHz,omitzero"`
	VideoClockMHz *float64           `json:"videoClockMHz,omitzero"`
	MaxClockMHz   *float64           `json:"maxClockMHz,omitzero"`
	MemCtlPct     *float64           `json:"memCtlPct,omitzero"`
	EncPct        *float64           `json:"encPct,omitzero"`
	DecPct        *float64           `json:"decPct,omitzero"`
	PState        *int               `json:"pState,omitzero"`
	Throttle      uint64             `json:"throttle,omitzero"` // NVML throttle-reasons bitmask
	MemTotal      uint64             `json:"memTotal,omitzero"`
}

// NetProg is one program's network rate in B/s (from constable.json).
type NetProg struct {
	Name string  `json:"name"`
	Up   float64 `json:"up"`
	Down float64 `json:"down"`
}

// ProcDetail is what the procs reply adds to a row: friendly names that never ride in frames.
type ProcDetail struct {
	Exe, Desc, Company string
	Services           []string
}
