package sample

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// WinServices lists the active Win32 services by the PID that hosts them (Grouper.Services).
func WinServices() (map[int][]string, error) {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return nil, err
	}
	defer windows.CloseServiceHandle(m)
	out := map[int][]string{}
	buf := make([]byte, 64<<10)
	var resume uint32
	for {
		var need, n uint32
		err := windows.EnumServicesStatusEx(m, windows.SC_ENUM_PROCESS_INFO, windows.SERVICE_WIN32, windows.SERVICE_ACTIVE,
			&buf[0], uint32(len(buf)), &need, &n, &resume, nil)
		if err != nil && err != windows.ERROR_MORE_DATA {
			return nil, err
		}
		if n == 0 && err != nil { // not even one entry fits
			buf = make([]byte, max(int(need), 2*len(buf)))
			continue
		}
		// The names point into buf, which is not reused before they are copied out.
		for _, e := range unsafe.Slice((*windows.ENUM_SERVICE_STATUS_PROCESS)(unsafe.Pointer(&buf[0])), n) {
			if pid := int(e.ServiceStatusProcess.ProcessId); pid != 0 {
				out[pid] = append(out[pid], windows.UTF16PtrToString(e.ServiceName))
			}
		}
		if err == nil {
			return out, nil
		}
	}
}
