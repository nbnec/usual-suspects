// Friendly process names for the process table, from the procs reply and the service table only: nothing here
// opens a path the collector names, so programName and versionString stay out of it.
package main

import (
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// friendlyName is a row's name for people: its services' display names, a task's group, the file description before
// " - ", else the comm. svc nil means a server row, whose cgroup names it. A Windows row's group is a task's when it is not
// one of daybook's other kinds (GroupOf in daybook\sample\wingroup.go): a service row has Services, an app's group is its
// lower-cased image name without ".exe", and "unattributed" and "unknown" are the fallbacks.
func friendlyName(r procRow, svc map[string]string) string {
	if svc == nil {
		if r.Group != "" {
			return r.Group
		}
		return r.Comm
	}
	if len(r.Services) > 0 {
		n := r.Services[0]
		if d := svc[n]; d != "" {
			n = d
		}
		if len(r.Services) > 1 {
			n += " +" + strconv.Itoa(len(r.Services)-1)
		}
		return n
	}
	if g := r.Group; g != "" && !strings.EqualFold(g, normProg(r.Comm)) && g != "unattributed" && g != "unknown" {
		return g
	}
	if d, _, _ := strings.Cut(r.Desc, " - "); strings.TrimSpace(d) != "" {
		return strings.TrimSpace(d)
	}
	return r.Comm
}

// serviceDisplayNames maps each Win32 service's name to its display name, from the service control manager.
func serviceDisplayNames() (map[string]string, error) {
	h, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return nil, err
	}
	defer windows.CloseServiceHandle(h)
	var buf []byte
	var need, n uint32
	for {
		var p *byte
		if len(buf) > 0 {
			p = &buf[0]
		}
		err = windows.EnumServicesStatusEx(h, windows.SC_ENUM_PROCESS_INFO, windows.SERVICE_WIN32, windows.SERVICE_STATE_ALL, p, uint32(len(buf)), &need, &n, nil, nil)
		if err == nil {
			break
		}
		if err != windows.ERROR_MORE_DATA {
			return nil, err
		}
		buf = make([]byte, len(buf)+int(need)) // no resume handle: the next call enumerates from the start
	}
	out := make(map[string]string, n)
	if n == 0 {
		return out, nil
	}
	for _, s := range unsafe.Slice((*windows.ENUM_SERVICE_STATUS_PROCESS)(unsafe.Pointer(&buf[0])), n) {
		out[windows.UTF16PtrToString(s.ServiceName)] = windows.UTF16PtrToString(s.DisplayName)
	}
	return out, nil
}
