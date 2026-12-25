package main

import "gioui.org/io/key"

var pGetAsyncKeyState = user32.NewProc("GetAsyncKeyState")

// keyDown reports whether Enter or Esc is physically down now (GetAsyncKeyState). A var so tests can swap it.
var keyDown = func(n key.Name) bool {
	vk := uintptr(0x1B) // VK_ESCAPE
	if n == key.NameReturn {
		vk = 0x0D // VK_RETURN
	}
	r, _, _ := pGetAsyncKeyState.Call(vk)
	return r&0x8000 != 0
}
