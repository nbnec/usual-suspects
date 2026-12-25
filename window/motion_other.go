//go:build !windows

package main

// reducedMotion: no system switch is read off Windows.
var reducedMotion = func() bool { return false }
