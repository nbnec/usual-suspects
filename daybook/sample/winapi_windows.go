package sample

import (
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows APIs x/sys v0.39.0 lacks.
var (
	kernelbase                     = windows.NewLazySystemDLL("kernelbase.dll")
	procQueryInterruptTime         = kernelbase.NewProc("QueryInterruptTime")
	procQueryUnbiasedInterruptTime = kernelbase.NewProc("QueryUnbiasedInterruptTime")
	procK32GetProcessMemoryInfo    = kernelbase.NewProc("K32GetProcessMemoryInfo")
	procGlobalMemoryStatusEx       = kernelbase.NewProc("GlobalMemoryStatusEx")
)

// InterruptTimes returns the interrupt time with (biased) and without (unbiased) time spent asleep.
func InterruptTimes() (biased, unbiased time.Duration, err error) {
	var b, u uint64 // 100 ns units
	if err = procQueryInterruptTime.Find(); err != nil {
		return 0, 0, err
	}
	procQueryInterruptTime.Call(uintptr(unsafe.Pointer(&b)))
	if ok, _, e := procQueryUnbiasedInterruptTime.Call(uintptr(unsafe.Pointer(&u))); ok == 0 {
		return 0, 0, e
	}
	return time.Duration(b) * 100, time.Duration(u) * 100, nil
}

// processMemoryCountersEx2 is PROCESS_MEMORY_COUNTERS_EX2 (psapi.h, Windows 10 1809+).
type processMemoryCountersEx2 struct {
	cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
	PrivateUsage               uintptr
	PrivateWorkingSetSize      uintptr
	SharedCommitUsage          uint64
}

// PrivateWorkingSet returns the process's private working set and its commit (PrivateUsage) in bytes.
func PrivateWorkingSet(h windows.Handle) (ws, commit uint64, err error) {
	var c processMemoryCountersEx2
	c.cb = uint32(unsafe.Sizeof(c))
	if ok, _, e := procK32GetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&c)), uintptr(c.cb)); ok == 0 {
		return 0, 0, e
	}
	return uint64(c.PrivateWorkingSetSize), uint64(c.PrivateUsage), nil
}

// systemProcessorPerformanceInformation is SYSTEM_PROCESSOR_PERFORMANCE_INFORMATION (winternl.h); times in 100 ns.
type systemProcessorPerformanceInformation struct {
	IdleTime, KernelTime, UserTime int64 // KernelTime includes IdleTime
	DpcTime, InterruptTime         int64
	InterruptCount                 uint32
	_                              uint32
}

// memoryStatusEx is MEMORYSTATUSEX (sysinfoapi.h).
type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func globalMemoryStatus() (memoryStatusEx, error) {
	m := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	if err := procGlobalMemoryStatusEx.Find(); err != nil {
		return m, err
	}
	if ok, _, e := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); ok == 0 {
		return m, e
	}
	return m, nil
}

var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procGetSystemPowerStatus = kernel32.NewProc("GetSystemPowerStatus")

	pdhDLL                           = windows.NewLazySystemDLL("pdh.dll")
	procPdhOpenQueryW                = pdhDLL.NewProc("PdhOpenQueryW")
	procPdhAddEnglishCounterW        = pdhDLL.NewProc("PdhAddEnglishCounterW")
	procPdhCollectQueryData          = pdhDLL.NewProc("PdhCollectQueryData")
	procPdhGetFormattedCounterArrayW = pdhDLL.NewProc("PdhGetFormattedCounterArrayW")
	procPdhCloseQuery                = pdhDLL.NewProc("PdhCloseQuery")

	gdi32                      = windows.NewLazySystemDLL("gdi32.dll")
	procD3DKMTEnumAdapters2    = gdi32.NewProc("D3DKMTEnumAdapters2")
	procD3DKMTQueryAdapterInfo = gdi32.NewProc("D3DKMTQueryAdapterInfo")
	procD3DKMTCloseAdapter     = gdi32.NewProc("D3DKMTCloseAdapter")
)

// systemPowerStatus is SYSTEM_POWER_STATUS (winbase.h).
type systemPowerStatus struct {
	ACLineStatus        uint8 // 0 offline, 1 online, 255 unknown
	BatteryFlag         uint8
	BatteryLifePercent  uint8
	SystemStatusFlag    uint8
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

// onACPower reports whether the machine runs on AC. Unknown or a failed call counts as AC (no battery claim).
func onACPower() bool {
	var s systemPowerStatus
	if procGetSystemPowerStatus.Find() != nil {
		return true
	}
	if ok, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&s))); ok == 0 {
		return true
	}
	return s.ACLineStatus != 0
}

// pdhCall checks the proc exists, calls it and turns a non-zero PDH_STATUS into an error.
func pdhCall(p *windows.LazyProc, args ...uintptr) (uint32, error) {
	if err := p.Find(); err != nil {
		return 0, err
	}
	r, _, _ := p.Call(args...)
	if r != 0 {
		return uint32(r), fmt.Errorf("%s: 0x%08x", p.Name, uint32(r))
	}
	return 0, nil
}

const (
	pdhFmtDouble       = 0x200
	pdhMoreData        = 0x800007D2
	pdhCstatusValid    = 0
	pdhCstatusNewData  = 1
	kmtqaiRegistryInfo = 8 // KMTQAITYPE_ADAPTERREGISTRYINFO
)

// pdhFmtItem is PDH_FMT_COUNTERVALUE_ITEM_W with a double value.
type pdhFmtItem struct {
	name   *uint16
	status uint32
	_      uint32
	value  float64
}

// d3dkmtAdapterInfo is D3DKMT_ADAPTERINFO (d3dkmthk.h).
type d3dkmtAdapterInfo struct {
	hAdapter uint32
	luidLow  uint32
	luidHigh int32
	sources  uint32
	precise  int32
}

// d3dkmtEnumAdapters2 is D3DKMT_ENUMADAPTERS2.
type d3dkmtEnumAdapters2 struct {
	n    uint32
	list *d3dkmtAdapterInfo
}

// d3dkmtQueryAdapterInfo is D3DKMT_QUERYADAPTERINFO.
type d3dkmtQueryAdapterInfo struct {
	hAdapter uint32
	typ      uint32
	data     unsafe.Pointer
	size     uint32
}

// d3dkmtAdapterRegistryInfo is D3DKMT_ADAPTERREGISTRYINFO.
type d3dkmtAdapterRegistryInfo struct {
	adapter, bios, dac, chip [windows.MAX_PATH]uint16
}

// contextSwitches reads SYSTEM_INTERRUPT_INFORMATION (phnt layout; winternl.h keeps it opaque, 24 bytes per CPU).
// Its per-CPU ContextSwitches matched PDH's System\Context Switches/sec within 2 % (probe), at 0.07 ms
// instead of the 6.9 ms the System object costs in PDH. ctxCounts checks the layout against the CPU count.
func contextSwitches() ([]uint32, error) {
	var buf [64 * interruptInfoSize]byte // one processor group at most, as WinHostSampler
	var n uint32
	if err := windows.NtQuerySystemInformation(windows.SystemInterruptInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &n); err != nil {
		return nil, err
	}
	cs, ok := ctxCounts(buf[:], n, int(windows.GetActiveProcessorCount(windows.ALL_PROCESSOR_GROUPS)))
	if !ok {
		return nil, errors.New("SystemInterruptInformation: unexpected layout")
	}
	return cs, nil
}
