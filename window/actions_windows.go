package main

import (
	"errors"
	"fmt"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

// winOps is procOps on this machine, unelevated. Every error names the call that failed.
type winOps struct{}

var (
	kernel32                  = windows.NewLazySystemDLL("kernel32.dll")
	procIsProcessCritical     = kernel32.NewProc("IsProcessCritical")
	procGetProcessInformation = kernel32.NewProc("GetProcessInformation")
	procSetProcessInformation = kernel32.NewProc("SetProcessInformation")
)

const (
	processMemoryPriority      = 0 // PROCESS_INFORMATION_CLASS
	processProtectionLevelInfo = 7
	protectionLevelNone        = 0xFFFFFFFE
)

// snapshotProcs returns the SystemProcessInformation snapshot (the collector's source, daybook/sample/winproc_windows.go).
func snapshotProcs() ([]procNode, error) {
	buf := make([]byte, 1<<20)
	for range 8 {
		var need uint32
		err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &need)
		if errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) {
			buf = make([]byte, max(int(need), len(buf))+64<<10) // headroom: processes start between calls
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("NtQuerySystemInformation: %w", err)
		}
		var out []procNode
		for off := 0; ; {
			p := (*windows.SYSTEM_PROCESS_INFORMATION)(unsafe.Pointer(&buf[off]))
			out = append(out, procNode{PID: int(p.UniqueProcessID), PPID: int(p.InheritedFromUniqueProcessID),
				Start: uint64(p.CreateTime), Name: p.ImageName.String()})
			if p.NextEntryOffset == 0 {
				return out, nil
			}
			off += int(p.NextEntryOffset)
		}
	}
	return nil, errors.New("NtQuerySystemInformation: buffer kept growing")
}

func (winOps) snapshot() ([]procNode, error) { return snapshotProcs() }

// shortcut: a full snapshot per lookup (~1 MB, a few ms); fine for a click and the ask's wait (ten lookups over 10 s),
// not for a tight loop.
func (winOps) createTime(pid int) (uint64, error) {
	snap, err := snapshotProcs()
	if err != nil {
		return 0, err
	}
	for _, n := range snap {
		if n.PID == pid {
			return n.Start, nil
		}
	}
	return 0, fmt.Errorf("process %d is %w", pid, errNotRunning)
}

func (winOps) selfPID() int { return os.Getpid() }

// tokenUser is the window's own token user, DOMAIN\name as the collector writes a process's user; "" when unreadable,
// and then every action goes elevated.
func tokenUser() string {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return ""
	}
	acc, dom, _, err := tu.User.Sid.LookupAccount("")
	if err != nil {
		return ""
	}
	return dom + `\` + acc
}

// withProc opens pid with access and runs f on the handle.
func withProc(pid int, access uint32, f func(windows.Handle) error) error {
	h, err := windows.OpenProcess(access, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("OpenProcess: %w", err)
	}
	defer windows.CloseHandle(h)
	return f(h)
}

// withStart opens pid once, with access plus PROCESS_QUERY_LIMITED_INFORMATION, and runs f on that handle only if the
// process's creation time is start. The handle pins the process, so the PID can't be reused between check and act.
func withStart(pid int, start uint64, access uint32, f func(windows.Handle) error) error {
	return withProc(pid, access|windows.PROCESS_QUERY_LIMITED_INFORMATION, func(h windows.Handle) error {
		var c, e, k, u windows.Filetime
		if err := windows.GetProcessTimes(h, &c, &e, &k, &u); err != nil {
			return fmt.Errorf("GetProcessTimes: %w", err)
		}
		if uint64(c.HighDateTime)<<32|uint64(c.LowDateTime) != start {
			return errChanged
		}
		return f(h)
	})
}

// callErr makes a BOOL-returning kernel32 call and names it in the error.
func callErr(name string, p *windows.LazyProc, a ...uintptr) error {
	if r, _, err := p.Call(a...); r == 0 {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (winOps) protection(pid int) (crit, ppl bool, err error) {
	err = withProc(pid, windows.PROCESS_QUERY_LIMITED_INFORMATION, func(h windows.Handle) error {
		var c int32
		if err := callErr("IsProcessCritical", procIsProcessCritical, uintptr(h), uintptr(unsafe.Pointer(&c))); err != nil {
			return err
		}
		lvl := uint32(protectionLevelNone)
		if err := callErr("GetProcessInformation", procGetProcessInformation, uintptr(h), processProtectionLevelInfo, uintptr(unsafe.Pointer(&lvl)), 4); err != nil {
			return err
		}
		crit, ppl = c != 0, lvl != protectionLevelNone
		return nil
	})
	return crit, ppl, err
}

func (winOps) terminate(pid int, start uint64) error {
	return withStart(pid, start, windows.PROCESS_TERMINATE, func(h windows.Handle) error {
		if err := windows.TerminateProcess(h, 1); err != nil {
			return fmt.Errorf("TerminateProcess: %w", err)
		}
		return nil
	})
}

func (winOps) getCPU(pid int, start uint64) (c uint32, err error) {
	err = withStart(pid, start, 0, func(h windows.Handle) error {
		if c, err = windows.GetPriorityClass(h); err != nil {
			return fmt.Errorf("GetPriorityClass: %w", err)
		}
		return nil
	})
	return c, err
}

func (winOps) setCPU(pid int, start uint64, class uint32) error {
	return withStart(pid, start, windows.PROCESS_SET_INFORMATION, func(h windows.Handle) error {
		if err := windows.SetPriorityClass(h, class); err != nil {
			return fmt.Errorf("SetPriorityClass: %w", err)
		}
		return nil
	})
}

func (winOps) getIO(pid int, start uint64) (l uint32, err error) {
	err = withStart(pid, start, 0, func(h windows.Handle) error {
		if err := windows.NtQueryInformationProcess(h, windows.ProcessIoPriority, unsafe.Pointer(&l), 4, nil); err != nil {
			return fmt.Errorf("NtQueryInformationProcess: %w", err)
		}
		return nil
	})
	return l, err
}

func (winOps) setIO(pid int, start uint64, level uint32) error {
	return withStart(pid, start, windows.PROCESS_SET_INFORMATION, func(h windows.Handle) error {
		if err := windows.NtSetInformationProcess(h, windows.ProcessIoPriority, unsafe.Pointer(&level), 4); err != nil {
			return fmt.Errorf("NtSetInformationProcess: %w", err)
		}
		return nil
	})
}

func (winOps) getMem(pid int, start uint64) (l uint32, err error) {
	err = withStart(pid, start, 0, func(h windows.Handle) error {
		return callErr("GetProcessInformation", procGetProcessInformation, uintptr(h), processMemoryPriority, uintptr(unsafe.Pointer(&l)), 4)
	})
	return l, err
}

func (winOps) setMem(pid int, start uint64, level uint32) error {
	return withStart(pid, start, windows.PROCESS_SET_INFORMATION, func(h windows.Handle) error {
		return callErr("SetProcessInformation", procSetProcessInformation, uintptr(h), processMemoryPriority, uintptr(unsafe.Pointer(&level)), 4)
	})
}

// withService opens name with narrow rights (SC_MANAGER_CONNECT, not mgr.Connect's full access) and runs f.
func withService(name string, access uint32, f func(windows.Handle) error) error {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return fmt.Errorf("OpenSCManager: %w", err)
	}
	defer windows.CloseServiceHandle(m)
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	h, err := windows.OpenService(m, n, access)
	if err != nil {
		return fmt.Errorf("OpenService %s: %w", name, err)
	}
	defer windows.CloseServiceHandle(h)
	return f(h)
}

func (winOps) svcRebootsOnFailure(name string) (reboots bool, err error) {
	err = withService(name, windows.SERVICE_QUERY_CONFIG, func(h windows.Handle) error {
		acts, err := (&mgr.Service{Name: name, Handle: h}).RecoveryActions()
		if err != nil {
			return fmt.Errorf("QueryServiceConfig2 %s: %w", name, err)
		}
		for _, a := range acts {
			reboots = reboots || a.Type == mgr.ComputerReboot
		}
		return nil
	})
	return reboots, err
}

// pidServices lists the running Win32 services by the PID that hosts them (EnumServicesStatusEx, as mgr.ListServices).
func (winOps) pidServices() (map[int][]string, error) {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT|windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return nil, fmt.Errorf("OpenSCManager: %w", err)
	}
	defer windows.CloseServiceHandle(m)
	var buf []byte
	for range 8 {
		var need, n uint32
		var p *byte
		if len(buf) > 0 {
			p = &buf[0]
		}
		err := windows.EnumServicesStatusEx(m, windows.SC_ENUM_PROCESS_INFO, windows.SERVICE_WIN32, windows.SERVICE_ACTIVE, p, uint32(len(buf)), &need, &n, nil, nil)
		if errors.Is(err, windows.ERROR_MORE_DATA) && need > uint32(len(buf)) {
			buf = make([]byte, need+4<<10) // headroom: services start between calls
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("EnumServicesStatusEx: %w", err)
		}
		out := map[int][]string{}
		if n == 0 {
			return out, nil
		}
		for _, s := range unsafe.Slice((*windows.ENUM_SERVICE_STATUS_PROCESS)(unsafe.Pointer(&buf[0])), n) {
			if pid := int(s.ServiceStatusProcess.ProcessId); pid != 0 {
				out[pid] = append(out[pid], windows.UTF16PtrToString(s.ServiceName))
			}
		}
		return out, nil
	}
	return nil, errors.New("EnumServicesStatusEx: buffer kept growing")
}

// svcStop asks name to stop and polls every 500 ms until it has, or wait has passed.
func (winOps) svcStop(name string, wait time.Duration) error {
	return withService(name, windows.SERVICE_STOP|windows.SERVICE_QUERY_STATUS, func(h windows.Handle) error {
		var st windows.SERVICE_STATUS
		if err := windows.ControlService(h, windows.SERVICE_CONTROL_STOP, &st); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return fmt.Errorf("ControlService %s: %w", name, err)
		}
		for end := time.Now().Add(wait); ; time.Sleep(500 * time.Millisecond) {
			if err := windows.QueryServiceStatus(h, &st); err != nil {
				return fmt.Errorf("QueryServiceStatus %s: %w", name, err)
			}
			if st.CurrentState == windows.SERVICE_STOPPED {
				return nil
			}
			if time.Now().After(end) {
				return fmt.Errorf("the service %s did not stop within %s", name, wait)
			}
		}
	})
}

func (winOps) svcStart(name string) error {
	return withService(name, windows.SERVICE_START, func(h windows.Handle) error {
		if err := windows.StartService(h, 0, nil); err != nil {
			return fmt.Errorf("StartService %s: %w", name, err)
		}
		return nil
	})
}
