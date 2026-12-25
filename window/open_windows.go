package main

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procILCreateFromPathW          = shell32.NewProc("ILCreateFromPathW")
	procILFree                     = shell32.NewProc("ILFree")
	procSHOpenFolderAndSelectItems = shell32.NewProc("SHOpenFolderAndSelectItems")
)

// inSTA runs f on a locked, COM-initialised thread (the shell needs an STA), as realShellExecEx does.
func inSTA(f func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); err == nil || err == syscall.Errno(windows.S_FALSE) {
		defer windows.CoUninitialize()
	}
	return f()
}

// shellOpen opens address u with the shell's "open" verb: the default browser.
func shellOpen(u string) error {
	return inSTA(func() error {
		verb, _ := windows.UTF16PtrFromString("open")
		file, err := windows.UTF16PtrFromString(u)
		if err != nil {
			return err
		}
		// SEE_MASK_NOASYNC | SEE_MASK_FLAG_NO_UI; show SW_SHOWNORMAL
		si := shellExecuteInfo{mask: 0x100 | 0x400, hwnd: mainHWND.Load(), verb: verb, file: file, show: 1}
		si.size = uint32(unsafe.Sizeof(si))
		if r, _, err := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&si))); r == 0 {
			return err
		}
		return nil
	})
}

// shellSelect opens an Explorer window on p's folder with p selected.
func shellSelect(p string) error {
	return inSTA(func() error {
		path, err := windows.UTF16PtrFromString(p)
		if err != nil {
			return err
		}
		pidl, _, _ := procILCreateFromPathW.Call(uintptr(unsafe.Pointer(path)))
		if pidl == 0 {
			return errors.New("the file is not there")
		}
		defer procILFree.Call(pidl)
		if hr, _, _ := procSHOpenFolderAndSelectItems.Call(pidl, 0, 0, 0); hr != 0 {
			return fmt.Errorf("Explorer refused (0x%08X)", uint32(hr))
		}
		return nil
	})
}
