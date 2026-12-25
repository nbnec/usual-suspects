//go:build !windows

package main

import "errors"

// applyBackdrop: no system backdrop off Windows; the window stays solid.
var applyBackdrop = func(hwnd uintptr, acrylic bool) error { return errors.New("system backdrop: unsupported on this OS") }

// applyDarkMode: no DWM off Windows.
var applyDarkMode = func(hwnd uintptr) error { return nil }

// systemWantsSolid: off Windows the window is always solid.
var systemWantsSolid = func() bool { return true }
