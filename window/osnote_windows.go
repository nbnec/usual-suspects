// Windows notifications for local flags: a legacy Shell_NotifyIconW balloon from the window's
// own HWND. A probe showed it works from the unpackaged exe with no
// AppUserModelID or shortcut, and that such balloons are not kept in Notification Center: NIM_DELETE leaves nothing.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// notifyIconData is NOTIFYICONDATAW (shellapi.h), 976 bytes on amd64.
type notifyIconData struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uTimeout         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     uintptr
}

var procShellNotifyIconW = shell32.NewProc("Shell_NotifyIconW")

const osNoteHold = 10 * time.Second // the tray icon stays this long: enough for the balloon to show

// shellNotify is Shell_NotifyIconW; tests replace it.
var shellNotify = func(msg uintptr, d *notifyIconData) bool {
	r, _, _ := procShellNotifyIconW.Call(msg, uintptr(unsafe.Pointer(d)))
	return r != 0
}

// The tray icons still held, by uID (one per notification, so two in one second do not replace each other), with
// their HWND; osNoteMu also orders an add against osNoteClear, so no icon is added after the exit's cleanup.
var (
	osNoteMu   sync.Mutex
	osNoteLive = map[uint32]uintptr{}
	osNoteID   uint32
)

// osNoteIcon is usualsuspects.ico next to the exe at 16 px (the window's own icon file, setIcon), loaded once and kept; 0 (a
// blank icon) when it is missing.
var osNoteIcon = sync.OnceValue(func() uintptr {
	exe, err := os.Executable()
	if err != nil {
		return 0
	}
	p, err := windows.UTF16PtrFromString(filepath.Join(filepath.Dir(exe), "usualsuspects.ico"))
	if err != nil {
		return 0
	}
	const imageIcon, lrLoadFromFile = 1, 0x10
	h, _, _ := pLoadImageW.Call(0, uintptr(unsafe.Pointer(p)), imageIcon, 16, 16, lrLoadFromFile)
	return h
})

// putUTF16 copies s into dst, cut to leave the terminating NUL.
func putUTF16(dst []uint16, s string) {
	u := utf16.Encode([]rune(s))
	copy(dst[:len(dst)-1], u)
}

const nimAdd, nimDelete = 0, 2

// osNotify shows title and body as a Windows notification from the window, then removes its tray icon after
// osNoteHold. Called off the UI goroutine (the notifier's). Refused once the window is gone (mainHWND 0).
func osNotify(title, body string) error {
	osNoteMu.Lock()
	defer osNoteMu.Unlock()
	hwnd := mainHWND.Load()
	if hwnd == 0 {
		return errors.New("no window")
	}
	const nifIcon, nifTip, nifInfo, niifInfo = 0x2, 0x4, 0x10, 0x1
	osNoteID++
	d := notifyIconData{hWnd: hwnd, uID: osNoteID, uFlags: nifIcon | nifTip | nifInfo, hIcon: osNoteIcon(), dwInfoFlags: niifInfo}
	d.cbSize = uint32(unsafe.Sizeof(d))
	putUTF16(d.szTip[:], ProductName)
	putUTF16(d.szInfoTitle[:], title)
	putUTF16(d.szInfo[:], body)
	if !shellNotify(nimAdd, &d) {
		return errors.New("Shell_NotifyIconW refused the notification")
	}
	id := d.uID
	osNoteLive[id] = hwnd
	time.AfterFunc(osNoteHold, func() {
		osNoteMu.Lock()
		defer osNoteMu.Unlock()
		if h, ok := osNoteLive[id]; ok {
			osNoteDelete(id, h)
		}
	})
	return nil
}

// osNoteDelete removes one tray icon; the caller holds osNoteMu.
func osNoteDelete(id uint32, hwnd uintptr) {
	d := notifyIconData{hWnd: hwnd, uID: id}
	d.cbSize = uint32(unsafe.Sizeof(d))
	shellNotify(nimDelete, &d)
	delete(osNoteLive, id)
}

// osNoteClear removes every tray icon still held (the window's exit, after mainHWND is cleared), so none is left behind.
func osNoteClear() {
	osNoteMu.Lock()
	defer osNoteMu.Unlock()
	for id, h := range osNoteLive {
		osNoteDelete(id, h)
	}
}

// toastSeen holds the toast errors already logged (step and HRESULT; never a toast's text): one stderr line each.
var toastSeen = new(sync.Map)

// notifyShow is the notifier's Windows notification: the toast (it stays in Notification Center); the balloon when the
// toast fails; nothing when the user turned Windows notifications off for Usual Suspects. nil unless nothing could be shown
// where something should have been, so the notifier's retry never repeats a shown alert or a refused one. Refused once
// the window is gone (mainHWND 0). Called off the UI goroutine (the notifier's).
func notifyShow(title, body string) error {
	if mainHWND.Load() == 0 {
		return errors.New("no window")
	}
	err := showToast(title, body)
	if err == nil {
		return nil
	}
	if _, seen := toastSeen.LoadOrStore(err.Error(), true); !seen {
		fmt.Fprintln(os.Stderr, "notify: Windows toast not shown:", err)
	}
	if errors.Is(err, errToastDisabled) {
		return nil
	}
	return osNotify(title, body)
}
