//go:build windows

package main

import (
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

var procGetThreadPriority = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetThreadPriority")

// TestBoostTickThreadReal: on a locked thread, the boost reads back as THREAD_PRIORITY_HIGHEST.
func TestBoostTickThreadReal(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread() // the thread keeps no raised priority: the boost is undone below
	h, _ := windows.GetCurrentThread()
	defer procSetThreadPriority.Call(uintptr(h), 0)
	if msg := boostTickThread(); msg != "" {
		t.Fatal(msg)
	}
	r, _, err := procGetThreadPriority.Call(uintptr(h))
	if int32(r) != threadPriorityHighest {
		t.Fatalf("thread priority %d (%v), want %d", int32(r), err, threadPriorityHighest)
	}
}
