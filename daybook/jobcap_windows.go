package main

import (
	"fmt"
	"os"
	"runtime/debug"
	"unsafe"

	"golang.org/x/sys/windows"

	"daybook/capctl"
	"daybook/memlock"
)

// memLock is the memory-lock sweep; nil: no sweep. Written only in applyLimits, before Run (called by serve) starts the tick goroutine.
var memLock *memlock.Sweeper

// jobCPURate is JOBOBJECT_CPU_RATE_CONTROL_INFORMATION (x/sys lacks it); CpuRate is the union's first member.
type jobCPURate struct {
	ControlFlags uint32
	CpuRate      uint32
}

const (
	jobCPURateEnable  = 0x1
	jobCPURateHardCap = 0x4
)

// applyLimits puts this process into a new Job Object with a hard CPU cap (CpuRate counts against all CPUs:
// 1/100 % of the machine) and a process memory limit, then sets the Go soft memory limit to 3/4 of it. The cap starts
// at capRates' floor (the fixed cpu_rate, when set); setRate moves it while the process runs. On failure the collector
// runs uncapped, setRate is nil and state says why.
func applyLimits(cfg Config) (state string, setRate func(uint32) error, err error) {
	debug.SetMemoryLimit(int64(cfg.MemLimitMB) << 20 * 3 / 4) // also when the job fails: the GC target stands alone
	fail := func(step string, err error) (string, func(uint32) error, error) {
		return failText(step, err, cfg), nil, fmt.Errorf("%s: %w", step, err)
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fail("CreateJobObject", err)
	}
	// The job lives as long as this process: its handle is never closed on success (setRate keeps using it).
	floor, ceil := capRates(cfg)
	if err := setJobRate(job, floor); err != nil {
		windows.CloseHandle(job)
		return fail("cpu rate", err)
	}
	var m windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	m.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
	m.ProcessMemoryLimit = uintptr(cfg.MemLimitMB) << 20
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&m)), uint32(unsafe.Sizeof(m))); err != nil {
		windows.CloseHandle(job)
		return fail("memory limit", err)
	}
	if err := windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
		windows.CloseHandle(job)
		return fail("AssignProcessToJobObject", err)
	}
	lockMB, note := lockBudget(cfg)
	ws, lockOK := pinWorkingSet(cfg.WSMinMB, cfg.MemLimitMB, lockMB)
	if lockMB == 0 {
		ws += ", " + note
	}
	if lockOK {
		memLock = memlock.Start(lockMB, func(s string) { fmt.Fprintln(os.Stderr, "daybook:", s) }) // stderr is daybook.log
	}
	return limitsText(cfg, floor, ceil) + ", " + ws + ", " + raisePriority(),
		func(rate uint32) error { return setJobRate(job, rate) }, nil
}

// lockBudget is the VirtualLock budget in MiB: mem_lock_mb shrunk to mem_limit_mb + 256 (only a defaulted one can be above it),
// 0 when off or under 32 MiB after the shrink, with the note the limits string shows then.
func lockBudget(cfg Config) (mb int, note string) {
	if cfg.MemLockMB == 0 {
		return 0, "mem lock off"
	}
	if mb = min(cfg.MemLockMB, cfg.MemLimitMB+256); mb < 32 { // + 256: image pages are not charged as commit
		return 0, "mem lock off: mem_limit_mb too small"
	}
	return mb, ""
}

// failText is the limits string when the job failed: without a job there is no quota call, so a budget is off too.
func failText(step string, err error, cfg Config) string {
	s := "limits: failed: " + step + ": " + err.Error()
	if cfg.MemLockMB > 0 {
		s += ", mem lock off: no job"
	}
	return s
}

// limitsText is the cap part of the limits string; it keeps the "limits: ok" prefix the window and prodDeps match on.
func limitsText(cfg Config, floor, ceil uint32) string {
	rate := fmt.Sprint(floor)
	if floor != ceil {
		rate = fmt.Sprintf("adaptive %d..%d", floor, ceil)
	}
	return fmt.Sprintf("limits: ok cpu_rate %s mem %d MiB", rate, cfg.MemLimitMB)
}

// setJobRate sets the job's hard CPU cap (ENABLE | HARD_CAP) to rate; it takes effect on the running process.
func setJobRate(job windows.Handle, rate uint32) error {
	r := jobCPURate{ControlFlags: jobCPURateEnable | jobCPURateHardCap, CpuRate: rate}
	_, err := windows.SetInformationJobObject(job, windows.JobObjectCpuRateControlInformation,
		uintptr(unsafe.Pointer(&r)), uint32(unsafe.Sizeof(r)))
	return err
}

// raisePriority lifts the process out of Task Scheduler's below-normal default, to above normal. The hard cap already bounds
// its CPU; below normal only made it wait seconds for a core on a saturated machine, and a tick over 1 s shed 30 s of
// process data until the shed rule went by the tick's own CPU (26 such holes in 50 min under heavy foreground load; a 1.4 s wait at normal lost a second).
// Every collector thread, history readers included, then ranks above normal-class programs (only the tick thread is higher).
// Capped, so it cannot hog; not HIGH or REALTIME, which could delay the user's foreground programs. A failure keeps the
// cap: noted, not fatal.
func raisePriority() string {
	if err := windows.SetPriorityClass(windows.CurrentProcess(), windows.ABOVE_NORMAL_PRIORITY_CLASS); err != nil {
		return "priority unchanged: " + err.Error()
	}
	return "priority above normal"
}

// pinWorkingSet sets a hard working-set minimum of minMB MiB, so a machine short of memory cannot trim the collector's own
// pages (a trim from 125 to 89 MB made the next scans wait up to 1.5 s on page-ins). The maximum (maxMB) is
// soft: the API needs one at least the minimum, and it adds no limit. A floor above 3/4 of maxMB (the Go heap target) can
// only be a defaulted one, since config rejects a set one: it shrinks to that figure, and is off under 16 MiB.
// A failure keeps the other limits: noted, not fatal.
// With a lock budget (lockMB > 0) one call sets a hard minimum of max(that floor, lockMB+32) and a soft maximum 64 above
// it: locked pages count against the minimum, and 32 MiB is headroom over the budget (TestLockQuotaExhaustion: 1 MiB used).
// The lock part bypasses the 3/4 rule, which keeps the floor under the Go heap target; locked pages stay within the
// budget, which config caps at mem_limit_mb + 256 (image pages are not charged as commit). lockOK is true when that call succeeded; on failure the floor is set as
// without a budget.
func pinWorkingSet(minMB, maxMB, lockMB int) (text string, lockOK bool) {
	setMB := minMB
	text = "ws min off"
	if minMB > 0 && minMB > maxMB*3/4 {
		if minMB = maxMB * 3 / 4; minMB < 16 {
			minMB, text = 0, "ws min off: mem_limit_mb too small"
		}
	}
	if minMB > 0 {
		text = fmt.Sprintf("ws min %d MiB", minMB)
	}
	if minMB == 0 && lockMB == 0 {
		return text, false
	}
	enableWorkingSetPrivilege()
	me := windows.CurrentProcess()
	if lockMB > 0 {
		q := max(minMB, lockMB+32)
		err := windows.SetProcessWorkingSetSizeEx(me, uintptr(q)<<20, uintptr(q+64)<<20,
			windows.QUOTA_LIMITS_HARDWS_MIN_ENABLE|windows.QUOTA_LIMITS_HARDWS_MAX_DISABLE)
		if err == nil {
			var lo, hi uintptr
			var flags uint32
			windows.GetProcessWorkingSetSizeEx(me, &lo, &hi, &flags)
			if lo == 0 { // read-back failed (it returns nothing): show the requested minimum
				lo = uintptr(q) << 20
			}
			return fmt.Sprintf("%s, mem lock %d MiB (quota %d MiB)", text, lockMB, lo>>20), true
		}
		ws, _ := pinWorkingSet(setMB, maxMB, 0)
		return ws + ", mem lock failed: " + err.Error(), false
	}
	if err := windows.SetProcessWorkingSetSizeEx(me, uintptr(minMB)<<20, uintptr(maxMB)<<20,
		windows.QUOTA_LIMITS_HARDWS_MIN_ENABLE|windows.QUOTA_LIMITS_HARDWS_MAX_DISABLE); err != nil {
		return "ws min failed: " + err.Error(), false
	}
	return text, false
}

// enableWorkingSetPrivilege enables SeIncreaseWorkingSetPrivilege, which raising the minimum above the current working set
// needs; tokens hold it Disabled. Best-effort: AdjustTokenPrivileges reports no partial success (ERROR_NOT_ALL_ASSIGNED
// comes back as nil), so SetProcessWorkingSetSizeEx's own error is the one reported.
func enableWorkingSetPrivilege() {
	var tok windows.Token
	if windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok) != nil {
		return
	}
	defer tok.Close()
	tp := windows.Tokenprivileges{PrivilegeCount: 1}
	tp.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
	if windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr("SeIncreaseWorkingSetPrivilege"), &tp.Privileges[0].Luid) != nil {
		return
	}
	windows.AdjustTokenPrivileges(tok, false, &tp, 0, nil, nil)
}

// shedBudget is the shed rule's CPU budget, CPU-s per s: the job's floor rate (the fixed cpu_rate, or the adaptive cap's
// floor), which the controller never goes below; shedBudget0 when the collector runs without a job.
func shedBudget(cfg Config) float64 {
	if cfg.Cap == nil {
		return shedBudget0
	}
	return capctl.Pct(cfg.Cap.Floor(), capctl.CPUCount()) / 100
}

// paceRate is the read pacer's rate: the cap controller's current rate as CPU-s per s, and whether it is at the ceiling
// (reads then run unpaced). nil when the collector runs uncapped (applyLimits failed): nothing to pace against.
func paceRate(cfg Config) func() (float64, bool) {
	if cfg.Cap == nil {
		return nil
	}
	n := capctl.CPUCount()
	return func() (float64, bool) { return capctl.Pct(cfg.Cap.PaceRate(), n) / 100, cfg.Cap.AtCeiling() }
}
