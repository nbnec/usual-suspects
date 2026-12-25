// Ask to close: WM_CLOSE to a process's visible top-level windows, as clicking their X does. The
// probe found an unelevated post to an elevated window refused (UIPI, error 5) and
// an elevated one reaching both, so a denied ask goes through the helper as End does.
package main

import (
	"errors"
	"fmt"
	"sync"

	"golang.org/x/sys/windows"
)

var pPostMessageW = user32.NewProc("PostMessageW")

// The EnumWindows callback is made once (callback slots are never freed); winMu guards what it collects.
var (
	winMu    sync.Mutex
	winOf    uint32
	winFound []topWin
	winEnum  = windows.NewCallback(func(h windows.HWND, _ uintptr) uintptr {
		var pid uint32
		if _, err := windows.GetWindowThreadProcessId(h, &pid); err == nil && pid == winOf && windows.IsWindowVisible(h) {
			buf := make([]uint16, 256)
			if n, err := windows.GetClassName(h, &buf[0], int32(len(buf))); err == nil && n > 0 { // unreadable class: never asked
				winFound = append(winFound, topWin{h: uintptr(h), class: windows.UTF16ToString(buf[:n])})
			}
		}
		return 1 // go on
	})
)

// pidWindows lists pid's visible top-level windows.
func pidWindows(pid uint32) ([]topWin, error) {
	winMu.Lock()
	defer winMu.Unlock()
	winOf, winFound = pid, nil
	if err := windows.EnumWindows(winEnum, nil); err != nil {
		return nil, fmt.Errorf("EnumWindows: %w", err)
	}
	return winFound, nil
}

func postClose(h uintptr) error {
	const wmClose = 0x0010
	if r, _, err := pPostMessageW.Call(h, wmClose, 0, 0); r == 0 {
		return fmt.Errorf("PostMessageW: %w", err)
	}
	return nil
}

// askClose holds pid open (start checked) while it lists and asks its windows, so the PID can't be reused meanwhile.
func (winOps) askClose(pid int, start uint64) (asked int, err error) {
	err = withStart(pid, start, 0, func(windows.Handle) error {
		ws, err := pidWindows(uint32(pid))
		if err != nil {
			return err
		}
		asked, err = askEach(ws, func(h uintptr) error {
			var owner uint32 // a handle freed since the listing may now be another process's window
			if _, err := windows.GetWindowThreadProcessId(windows.HWND(h), &owner); err != nil || owner != uint32(pid) {
				return errors.New("the window closed before it was asked")
			}
			return postClose(h)
		})
		return err
	})
	return asked, err
}
