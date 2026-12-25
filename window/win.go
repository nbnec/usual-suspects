// Windows API helpers: adapter byte counters, ICMP ping, file version strings, disk space and window placement.
package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	iphlpapi          = windows.NewLazySystemDLL("iphlpapi.dll")
	pIcmpCreateFile   = iphlpapi.NewProc("IcmpCreateFile")
	pIcmpSendEcho     = iphlpapi.NewProc("IcmpSendEcho")
	user32            = windows.NewLazySystemDLL("user32.dll")
	pEnumDisplayMons  = user32.NewProc("EnumDisplayMonitors")
	pGetMonitorInfoW  = user32.NewProc("GetMonitorInfoW")
	pEnumDisplayDevW  = user32.NewProc("EnumDisplayDevicesW")
	pSetWindowPos     = user32.NewProc("SetWindowPos")
	pShowWindow       = user32.NewProc("ShowWindow")
	pMonitorFromPoint = user32.NewProc("MonitorFromPoint")
	pLoadImageW       = user32.NewProc("LoadImageW")
	pSendMessageW     = user32.NewProc("SendMessageW")
	pFindWindowExW    = user32.NewProc("FindWindowExW")
	pGetClassNameW    = user32.NewProc("GetClassNameW")
	pIsIconic         = user32.NewProc("IsIconic")
	pSetForeground    = user32.NewProc("SetForegroundWindow")
)

// The live window is one per user session: a second start (the Start-menu Usual Suspects.lnk, a double-click) would run its
// own flags and notifier (duplicate toasts and alert files). Variables so tests fake the name and the window.
var (
	instanceMutex = func() (windows.Handle, error) {
		return windows.CreateMutex(nil, false, windows.StringToUTF16Ptr(InstanceMutexName))
	}
	// bringForward raises the running window: titled WindowTitle with a Gio class (the first instance's exe base name)
	// starting "usualsuspects", so an Explorer window on a folder with that title is never picked. None yet: nothing.
	bringForward = func() {
		title := windows.StringToUTF16Ptr(WindowTitle)
		var h uintptr
		for {
			if h, _, _ = pFindWindowExW.Call(0, h, 0, uintptr(unsafe.Pointer(title))); h == 0 {
				return
			}
			var cls [64]uint16
			n, _, _ := pGetClassNameW.Call(h, uintptr(unsafe.Pointer(&cls[0])), uintptr(len(cls)))
			if strings.HasPrefix(strings.ToLower(windows.UTF16ToString(cls[:n])), strings.ToLower(strings.TrimSuffix(WindowExe, ".exe"))) {
				break
			}
		}
		if r, _, _ := pIsIconic.Call(h); r != 0 { // only when minimised: a restore un-maximises the panel placement
			pShowWindow.Call(h, windows.SW_RESTORE)
		}
		pSetForeground.Call(h)
	}
)

// instanceHandle holds the name for the process lifetime; the kernel frees it when the process ends (a swap's kill too).
var instanceHandle windows.Handle

// otherWindowRunning takes the single-instance name unless exempt (-shot, -demo, -notify-test); when another process
// holds it, it raises that window and reports true (the caller exits). Any other failure lets this window run.
func otherWindowRunning(exempt bool) bool {
	if exempt {
		return false
	}
	h, err := instanceMutex()
	if err == windows.ERROR_ALREADY_EXISTS {
		windows.CloseHandle(h)
		bringForward()
		return true
	}
	if err != nil {
		os.Stderr.WriteString("single instance: " + err.Error() + "; running anyway\n")
		return false
	}
	instanceHandle = h
	return false
}

// setIcon gives the window (title bar, taskbar, Alt-Tab) the dashboard icon from usualsuspects.ico next to the exe; the exe has no
// embedded icon resource (no resource compiler on this machine). Missing file = default icon, nothing else changes.
func setIcon(hwnd uintptr) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	p, err := windows.UTF16PtrFromString(filepath.Join(filepath.Dir(exe), "usualsuspects.ico"))
	if err != nil {
		return
	}
	const imageIcon, lrLoadFromFile, wmSetIcon = 1, 0x10, 0x80
	for _, s := range []struct{ which, px uintptr }{{0, 16}, {1, 48}} { // ICON_SMALL, ICON_BIG
		if h, _, _ := pLoadImageW.Call(0, uintptr(unsafe.Pointer(p)), imageIcon, s.px, s.px, lrLoadFromFile); h != 0 {
			pSendMessageW.Call(hwnd, wmSetIcon, s.which, h)
		}
	}
}

// nicCounters returns the adapter's total bytes sent and received (GetIfEntry2, the same counters Task Manager uses).
func nicCounters(alias string) (sent, recv uint64, ok bool) {
	ifc, err := net.InterfaceByName(alias)
	if err != nil {
		return 0, 0, false
	}
	var row windows.MibIfRow2
	row.InterfaceIndex = uint32(ifc.Index)
	if windows.GetIfEntry2Ex(windows.MibIfEntryNormal, &row) != nil {
		return 0, 0, false
	}
	return row.OutOctets, row.InOctets, true
}

// adapterInfo is what route detection reads of one adapter (GetAdaptersAddresses).
type adapterInfo struct {
	Alias, Desc string
	IfType      uint32
	Up          bool
	Gateway     string // first IPv4 gateway, "" if none (an fe80:: or other IPv6 gateway does not count)
	Metric      uint32 // Ipv4Metric
}

// pickRoute: the up Ethernet or Wi-Fi adapter with an IPv4 gateway and the lowest metric. Tunnels, loopback and virtual types are
// out by IfType; a VPN's TAP adapter reports as Ethernet, so a "TAP-" or "Wintun" description is out too. A non-empty alias
// (any case) limits the search to that adapter.
func pickRoute(list []adapterInfo, alias string) (name, gateway string, ok bool) {
	var best adapterInfo
	for _, a := range list {
		if !a.Up || a.Gateway == "" || (a.IfType != windows.IF_TYPE_ETHERNET_CSMACD && a.IfType != windows.IF_TYPE_IEEE80211) ||
			strings.Contains(a.Desc, "TAP-") || strings.Contains(a.Desc, "Wintun") ||
			(alias != "" && !strings.EqualFold(a.Alias, alias)) {
			continue
		}
		if !ok || a.Metric < best.Metric {
			best, ok = a, true
		}
	}
	return best.Alias, best.Gateway, ok
}

// adapters lists the IPv4 adapters with their gateways.
func adapters() []adapterInfo {
	size := uint32(32 << 10)
	var buf []byte
	for i := 0; i < 4; i++ { // the size can grow between the two calls
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_INET, windows.GAA_FLAG_INCLUDE_GATEWAYS, 0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			break
		}
		if err != windows.ERROR_BUFFER_OVERFLOW {
			return nil
		}
	}
	var out []adapterInfo
	for a := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); a != nil; a = a.Next {
		ai := adapterInfo{Alias: windows.UTF16PtrToString(a.FriendlyName), Desc: windows.UTF16PtrToString(a.Description),
			IfType: a.IfType, Up: a.OperStatus == windows.IfOperStatusUp, Metric: a.Ipv4Metric}
		for g := a.FirstGatewayAddress; g != nil && ai.Gateway == ""; g = g.Next {
			if ip := g.Address.IP().To4(); ip != nil {
				ai.Gateway = ip.String()
			}
		}
		out = append(out, ai)
	}
	return out
}

// adapterRoute is pickRoute over this machine's adapters.
func adapterRoute(alias string) (name, gateway string, ok bool) { return pickRoute(adapters(), alias) }

// defaultRoute: the adapter and gateway the machine reaches the internet by.
func defaultRoute() (alias, gateway string, ok bool) { return adapterRoute("") }

// pinger keeps one ICMP handle; ping returns the round trip in ms, or -1 when there was no reply.
type pinger struct{ h uintptr }

func newPinger() *pinger {
	h, _, _ := pIcmpCreateFile.Call()
	return &pinger{h: h}
}

func (p *pinger) ping(ip string) float64 {
	a := net.ParseIP(ip).To4()
	if a == nil || p.h == 0 {
		return -1
	}
	addr := uint32(a[0]) | uint32(a[1])<<8 | uint32(a[2])<<16 | uint32(a[3])<<24
	payload := make([]byte, 32)
	reply := make([]byte, 28+32+64) // ICMP_ECHO_REPLY (28 bytes on x64 with alignment) + data + slack
	n, _, _ := pIcmpSendEcho.Call(p.h, uintptr(addr), uintptr(unsafe.Pointer(&payload[0])), 32, 0,
		uintptr(unsafe.Pointer(&reply[0])), uintptr(len(reply)), 1500)
	if n == 0 {
		return -1
	}
	status := *(*uint32)(unsafe.Pointer(&reply[4]))
	rtt := *(*uint32)(unsafe.Pointer(&reply[8]))
	if status != 0 {
		return -1
	}
	return float64(rtt)
}

// versionString reads a StringFileInfo value (FileDescription, ProductName) from an executable.
func versionString(path, key string) string {
	size, err := windows.GetFileVersionInfoSize(path, nil)
	if err != nil || size == 0 {
		return ""
	}
	buf := make([]byte, size)
	if windows.GetFileVersionInfo(path, 0, size, unsafe.Pointer(&buf[0])) != nil {
		return ""
	}
	var ptr unsafe.Pointer
	var n uint32
	var langs [][2]uint16
	if windows.VerQueryValue(unsafe.Pointer(&buf[0]), `\VarFileInfo\Translation`, unsafe.Pointer(&ptr), &n) == nil && n >= 4 {
		arr := unsafe.Slice((*uint16)(ptr), n/2)
		for i := 0; i+1 < len(arr); i += 2 {
			langs = append(langs, [2]uint16{arr[i], arr[i+1]})
		}
	}
	langs = append(langs, [2]uint16{0x0409, 0x04B0}, [2]uint16{0x0409, 0x04E4})
	for _, l := range langs {
		q := `\StringFileInfo\` + hex4(l[0]) + hex4(l[1]) + `\` + key
		if windows.VerQueryValue(unsafe.Pointer(&buf[0]), q, unsafe.Pointer(&ptr), &n) == nil && n > 1 {
			s := strings.TrimSpace(windows.UTF16PtrToString((*uint16)(ptr)))
			if s != "" {
				return s
			}
		}
	}
	return ""
}

func hex4(v uint16) string {
	const d = "0123456789abcdef"
	return string([]byte{d[v>>12&15], d[v>>8&15], d[v>>4&15], d[v&15]})
}

func diskFree(root string) uint64 {
	var free uint64
	p, _ := windows.UTF16PtrFromString(root)
	if windows.GetDiskFreeSpaceEx(p, &free, nil, nil) != nil {
		return 0
	}
	return free
}

// hidden runs a console program without a console window flashing up.
func hidden(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	return cmd
}
