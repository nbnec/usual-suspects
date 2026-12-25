//go:build !windows

package main

import "gioui.org/io/key"

// keyDown: no key-state query off Windows, so a key counts as down (the conservative answer: a modal waits for
// an Enter Release or another key, and a held Esc is swallowed until its Release).
var keyDown = func(key.Name) bool { return true }
