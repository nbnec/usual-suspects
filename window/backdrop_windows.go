package main

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	pDwmSetWindowAttribute = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")
	pGetSystemPowerStatus  = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemPowerStatus")
	pSystemParametersInfo  = user32.NewProc("SystemParametersInfoW")
)

// applyBackdrop sets the window's system backdrop: Acrylic (DWMSBT_TRANSIENTWINDOW) or none, with the redirection
// bitmap's alpha honoured (attribute 39, new in Windows 11 24H2; older builds refuse it and the window stays solid).
// Off the UI goroutine. A var so tests fake it.
var applyBackdrop = func(hwnd uintptr, acrylic bool) error {
	const dwmwaRedirectionBitmapAlpha, dwmwaSystemBackdropType = 39, 38
	typ := int32(1) // DWMSBT_NONE
	if acrylic {
		typ = 3 // DWMSBT_TRANSIENTWINDOW: Acrylic
	}
	for _, a := range []struct {
		attr uintptr
		val  int32
	}{{dwmwaRedirectionBitmapAlpha, 1}, {dwmwaSystemBackdropType, typ}} {
		v := a.val
		if r, _, _ := pDwmSetWindowAttribute.Call(hwnd, a.attr, uintptr(unsafe.Pointer(&v)), 4); r != 0 {
			return fmt.Errorf("DwmSetWindowAttribute(%d) = %#x", a.attr, uint32(r))
		}
	}
	return nil
}

// applyDarkMode asks for the dark title bar and the dark DWM backdrop tint (DWMWA_USE_IMMERSIVE_DARK_MODE, 20, = 1;
// older builds refuse it). Off the UI goroutine. A var so tests fake it.
var applyDarkMode = func(hwnd uintptr) error { return dwmSetInt(hwnd, 20, 1) }

// dwmSetInt is DwmSetWindowAttribute with a 4-byte value. A var so tests fake it.
var dwmSetInt = func(hwnd, attr uintptr, v int32) error {
	if r, _, _ := pDwmSetWindowAttribute.Call(hwnd, attr, uintptr(unsafe.Pointer(&v)), 4); r != 0 {
		return fmt.Errorf("DwmSetWindowAttribute(%d) = %#x", attr, uint32(r))
	}
	return nil
}

// systemWantsSolid: Transparency effects off, Battery Saver on, or High Contrast on. A failed read counts as
// "no": the user's switches are what is read, not guessed. A var so tests fake it.
var systemWantsSolid = func() bool {
	if k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE); err == nil {
		v, _, err := k.GetIntegerValue("EnableTransparency")
		k.Close()
		if err == nil && v == 0 {
			return true
		}
	}
	var ps systemPowerStatus
	if r, _, _ := pGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&ps))); r != 0 && ps.systemStatus&1 != 0 {
		return true // Battery Saver
	}
	const spiGetHighContrast, hcfHighContrastOn = 0x0042, 1
	hc := highContrast{}
	hc.size = uint32(unsafe.Sizeof(hc))
	r, _, _ := pSystemParametersInfo.Call(spiGetHighContrast, uintptr(hc.size), uintptr(unsafe.Pointer(&hc)), 0)
	return r != 0 && hc.flags&hcfHighContrastOn != 0
}

// highContrast is HIGHCONTRASTW.
type highContrast struct {
	size, flags uint32
	scheme      uintptr
}

// systemPowerStatus is SYSTEM_POWER_STATUS; systemStatus bit 0 is Battery Saver.
type systemPowerStatus struct {
	acLine, battery, percent, systemStatus uint8
	life, full                             uint32
}
