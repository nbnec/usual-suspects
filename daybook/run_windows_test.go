//go:build windows

package main

import "golang.org/x/sys/windows"

func osThreadID() uint64 { return uint64(windows.GetCurrentThreadId()) }
