// The private clipboard write: Gio sets CF_UNICODETEXT only, so copies of process details and command lines go through
// Usual Suspects' own Win32 write, which also keeps them out of clipboard history, cloud sync and clipboard monitors.
package main

import (
	"errors"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pOpenClipboard            = user32.NewProc("OpenClipboard")
	pCloseClipboard           = user32.NewProc("CloseClipboard")
	pEmptyClipboard           = user32.NewProc("EmptyClipboard")
	pSetClipboardData         = user32.NewProc("SetClipboardData")
	pRegisterClipboardFormatW = user32.NewProc("RegisterClipboardFormatW")
	pGlobalAlloc              = kernel32.NewProc("GlobalAlloc")
	pGlobalLock               = kernel32.NewProc("GlobalLock")
	pGlobalUnlock             = kernel32.NewProc("GlobalUnlock")
	pGlobalFree               = kernel32.NewProc("GlobalFree")
	pRtlMoveMemory            = kernel32.NewProc("RtlMoveMemory")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x2
)

// privateFormats are set with a DWORD 0 beside the text: no monitor processing, no history, no cloud upload.
var privateFormats = []string{"ExcludeClipboardContentFromMonitorProcessing", "CanIncludeInClipboardHistory", "CanUploadToCloudClipboard"}

// writePrivate puts text and the private formats on the clipboard, owned by hwnd. It opens the clipboard once, with no
// retry, and on any failure leaves nothing of text there. Call it on a locked OS thread.
func writePrivate(hwnd uintptr, text string) error {
	if hwnd == 0 { // EmptyClipboard with no owner wipes the clipboard, then SetClipboardData fails
		return errors.New("no window yet")
	}
	if r, _, err := pOpenClipboard.Call(hwnd); r == 0 {
		return err
	}
	defer pCloseClipboard.Call()
	if r, _, err := pEmptyClipboard.Call(); r == 0 {
		return err
	}
	err := setPrivate(text)
	if err != nil {
		pEmptyClipboard.Call() // never the text without its formats
	}
	return err
}

func setPrivate(text string) error {
	u := append(utf16.Encode([]rune(text)), 0)
	if err := setData(cfUnicodeText, unsafe.Slice((*byte)(unsafe.Pointer(&u[0])), 2*len(u))); err != nil {
		return err
	}
	for _, f := range privateFormats {
		name, _ := windows.UTF16PtrFromString(f)
		id, _, err := pRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(name)))
		if id == 0 {
			return err
		}
		if err := setData(id, []byte{0, 0, 0, 0}); err != nil {
			return err
		}
	}
	return nil
}

// setData hands a copy of data to the open clipboard as format; the clipboard owns the memory once that succeeds.
func setData(format uintptr, data []byte) error {
	h, _, err := pGlobalAlloc.Call(gmemMoveable, uintptr(max(len(data), 1)))
	if h == 0 {
		return err
	}
	p, _, err := pGlobalLock.Call(h)
	if p == 0 {
		pGlobalFree.Call(h)
		return err
	}
	if len(data) > 0 {
		pRtlMoveMemory.Call(p, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	}
	pGlobalUnlock.Call(h)
	if r, _, err := pSetClipboardData.Call(format, h); r == 0 {
		pGlobalFree.Call(h)
		return err
	}
	return nil
}
