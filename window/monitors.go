// Monitor choice: the window opens maximized on the monitor named by -panel or settings.monitor, or stays on Windows'
// primary monitor. A monitor is told apart by its device ID (EnumDisplayDevices, e.g. MONITOR\<EDID id>\{...}) or by
// the friendly name from the display configuration (QueryDisplayConfig + DisplayConfigGetDeviceInfo, e.g. "Example
// Display 24"); EnumDisplayDevices' own DeviceString is usually "Generic PnP Monitor" and is not used. Struct layouts and
// constants are from the Windows SDK 10.0.22621.0 headers (um/wingdi.h, um/winuser.h).
package main

import (
	"image"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pGetDisplayConfigBufferSizes = user32.NewProc("GetDisplayConfigBufferSizes") // winuser.h:13140
	pQueryDisplayConfig          = user32.NewProc("QueryDisplayConfig")          // winuser.h:13158
	pDisplayConfigGetDeviceInfo  = user32.NewProc("DisplayConfigGetDeviceInfo")  // winuser.h:13171
)

const (
	qdcOnlyActivePaths      = 0x00000002 // QDC_ONLY_ACTIVE_PATHS, wingdi.h:3253
	infoGetSourceName       = 1          // DISPLAYCONFIG_DEVICE_INFO_GET_SOURCE_NAME, wingdi.h:3033
	infoGetTargetName       = 2          // DISPLAYCONFIG_DEVICE_INFO_GET_TARGET_NAME, wingdi.h:3034
	errorInsufficientBuffer = 122        // ERROR_INSUFFICIENT_BUFFER: the paths changed between the size and the query
)

// dcLUID is LUID (winnt.h): the adapter.
type dcLUID struct {
	Low  uint32
	High int32
}

// dcPath is DISPLAYCONFIG_PATH_INFO, wingdi.h:3005, 72 bytes: DISPLAYCONFIG_PATH_SOURCE_INFO (wingdi.h:2950, 20 bytes) and
// DISPLAYCONFIG_PATH_TARGET_INFO (wingdi.h:2973, 48 bytes; its rational refresh rate is two uint32s) and flags.
type dcPath struct {
	SrcAdapter dcLUID
	SrcID      uint32
	SrcModeIdx uint32
	SrcStatus  uint32
	TgtAdapter dcLUID
	TgtID      uint32
	TgtModeIdx uint32
	TgtTech    uint32
	Rotation   uint32
	Scaling    uint32
	RefreshN   uint32
	RefreshD   uint32
	ScanLine   uint32
	Available  int32
	TgtStatus  uint32
	Flags      uint32
}

// dcMode is DISPLAYCONFIG_MODE_INFO, wingdi.h:2931, 64 bytes (type, id, adapter, then a union whose largest member,
// the target mode's DISPLAYCONFIG_VIDEO_SIGNAL_INFO, is 48 bytes). Only its size matters: QueryDisplayConfig fills it.
type dcMode [64]byte

// dcHeader is DISPLAYCONFIG_DEVICE_INFO_HEADER, wingdi.h:3057, 20 bytes.
type dcHeader struct {
	Type      uint32
	Size      uint32
	AdapterID dcLUID
	ID        uint32
}

// dcSourceName is DISPLAYCONFIG_SOURCE_DEVICE_NAME, wingdi.h:3071 (CCHDEVICENAME = 32): the GDI name, e.g. \\.\DISPLAY1.
type dcSourceName struct {
	Header dcHeader
	GDI    [32]uint16
}

// dcTargetName is DISPLAYCONFIG_TARGET_DEVICE_NAME, wingdi.h:3092 (its flags are one UINT32, wingdi.h:3077).
type dcTargetName struct {
	Header     dcHeader
	Flags      uint32
	Tech       uint32
	EdidMfg    uint16
	EdidProd   uint16
	Connector  uint32
	Friendly   [64]uint16
	DevicePath [128]uint16
}

// monitorInfo is one attached monitor: its device ID, its friendly name ("" when the display configuration has none),
// and its work area (the screen minus the taskbar) in virtual-screen coordinates.
type monitorInfo struct {
	ID, Name string
	Work     image.Rectangle
}

// label is what Settings › Display shows and what a user types into settings.monitor.
func (m monitorInfo) label() string {
	if m.Name != "" {
		return m.Name
	}
	return m.ID
}

// Seams: tests swap them so no test reads the real displays or moves a real window.
var (
	listMonitors   = realMonitors
	applyPlacement = realPlacement
)

// effectiveMonitor is the monitor request: the -panel flag when set, else settings.monitor. "" asks for the primary one.
func effectiveMonitor(flagValue string, s *settings) string {
	if v := strings.TrimSpace(flagValue); v != "" {
		return v
	}
	return strings.TrimSpace(s.Monitor)
}

// pickMonitor returns the first monitor whose device ID or friendly name contains want, case-insensitively. An empty
// want, or no match, picks none: the window stays on the primary monitor.
func pickMonitor(mons []monitorInfo, want string) (monitorInfo, bool) {
	if want = strings.ToUpper(want); want == "" {
		return monitorInfo{}, false
	}
	for _, m := range mons {
		if strings.Contains(strings.ToUpper(m.ID), want) || strings.Contains(strings.ToUpper(m.Name), want) {
			return m, true
		}
	}
	return monitorInfo{}, false
}

// placeOnPanel maximizes the window on the monitor want names; with "" or no such monitor it maximizes where it opened
// (Windows' primary monitor). Monitors are not listed at all for "".
func placeOnPanel(hwnd uintptr, want string) {
	if want == "" {
		applyPlacement(hwnd, nil)
		return
	}
	if m, ok := pickMonitor(listMonitors(), want); ok {
		applyPlacement(hwnd, &m.Work)
		return
	}
	applyPlacement(hwnd, nil)
}

// realPlacement moves the window to *work when given, then maximizes it.
func realPlacement(hwnd uintptr, work *image.Rectangle) {
	if work != nil {
		const swpNoZOrder, swpNoActivate = 0x0004, 0x0010
		pSetWindowPos.Call(hwnd, 0, uintptr(work.Min.X), uintptr(work.Min.Y), uintptr(work.Dx()), uintptr(work.Dy()), swpNoZOrder|swpNoActivate)
	}
	pShowWindow.Call(hwnd, 3) // SW_MAXIMIZE
}

// friendlyNames maps each active display's GDI name (upper case, e.g. \\.\DISPLAY1) to its monitor's friendly name.
// Any API failure gives the names found so far; the caller then falls back to the device ID.
func friendlyNames() map[string]string {
	out := map[string]string{}
	var paths []dcPath
	var modes []dcMode
	var np, nm uint32
	for range 3 {
		if r, _, _ := pGetDisplayConfigBufferSizes.Call(qdcOnlyActivePaths, uintptr(unsafe.Pointer(&np)), uintptr(unsafe.Pointer(&nm))); r != 0 || np == 0 {
			return out
		}
		paths, modes = make([]dcPath, np), make([]dcMode, max(nm, 1))
		r, _, _ := pQueryDisplayConfig.Call(qdcOnlyActivePaths, uintptr(unsafe.Pointer(&np)), uintptr(unsafe.Pointer(&paths[0])),
			uintptr(unsafe.Pointer(&nm)), uintptr(unsafe.Pointer(&modes[0])), 0)
		if r == errorInsufficientBuffer {
			continue
		}
		if r != 0 {
			return out
		}
		break
	}
	for _, p := range paths[:min(int(np), len(paths))] {
		var src dcSourceName
		src.Header = dcHeader{Type: infoGetSourceName, Size: uint32(unsafe.Sizeof(src)), AdapterID: p.SrcAdapter, ID: p.SrcID}
		var tgt dcTargetName
		tgt.Header = dcHeader{Type: infoGetTargetName, Size: uint32(unsafe.Sizeof(tgt)), AdapterID: p.TgtAdapter, ID: p.TgtID}
		if r, _, _ := pDisplayConfigGetDeviceInfo.Call(uintptr(unsafe.Pointer(&src))); r != 0 {
			continue
		}
		if r, _, _ := pDisplayConfigGetDeviceInfo.Call(uintptr(unsafe.Pointer(&tgt))); r != 0 {
			continue
		}
		out[strings.ToUpper(windows.UTF16ToString(src.GDI[:]))] = windows.UTF16ToString(tgt.Friendly[:])
	}
	return out
}

// realMonitors lists the attached monitors with their device IDs, friendly names and work areas.
func realMonitors() []monitorInfo {
	names := friendlyNames()
	var out []monitorInfo
	cb := syscall.NewCallback(func(hmon, hdc, lprc, data uintptr) uintptr {
		var mi struct {
			Size          uint32
			Monitor, Work struct{ L, T, R, B int32 }
			Flags         uint32
			Device        [32]uint16
		}
		mi.Size = uint32(unsafe.Sizeof(mi))
		if r, _, _ := pGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi))); r == 0 {
			return 1
		}
		var dd struct {
			Size         uint32
			DeviceName   [32]uint16
			DeviceString [128]uint16
			StateFlags   uint32
			DeviceID     [128]uint16
			DeviceKey    [128]uint16
		}
		dd.Size = uint32(unsafe.Sizeof(dd))
		if r, _, _ := pEnumDisplayDevW.Call(uintptr(unsafe.Pointer(&mi.Device[0])), 0, uintptr(unsafe.Pointer(&dd)), 0); r != 0 {
			out = append(out, monitorInfo{
				ID:   windows.UTF16ToString(dd.DeviceID[:]),
				Name: names[strings.ToUpper(windows.UTF16ToString(mi.Device[:]))],
				Work: image.Rect(int(mi.Work.L), int(mi.Work.T), int(mi.Work.R), int(mi.Work.B)),
			})
		}
		return 1
	})
	pEnumDisplayMons.Call(0, 0, cb, 0)
	return out
}

// monitorsCaption sits under the Display panel's monitor list.
const monitorsCaption = "To open on one, write its name as \"monitor\" in settings.json, or start with -panel. Empty: the primary monitor."
