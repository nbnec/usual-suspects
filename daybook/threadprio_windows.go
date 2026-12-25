package main

import "golang.org/x/sys/windows"

// x/sys lacks SetThreadPriority (and its constants).
var procSetThreadPriority = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadPriority")

const threadPriorityHighest = 2 // THREAD_PRIORITY_HIGHEST

// boostTickThread raises the calling thread (run() locks it for the tick loop) one step above its class's normal.
// The job's hard CPU cap still bounds the process, so this only shortens the wait for a core. "" on success.
func boostTickThread() string {
	h, err := windows.GetCurrentThread()
	if err != nil {
		return "thread priority unchanged: " + err.Error()
	}
	if r, _, err := procSetThreadPriority.Call(uintptr(h), threadPriorityHighest); r == 0 {
		return "thread priority unchanged: " + err.Error()
	}
	return ""
}
