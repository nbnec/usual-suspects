//go:build linux

package main

import "golang.org/x/sys/unix"

func osThreadID() uint64 { return uint64(unix.Gettid()) }
