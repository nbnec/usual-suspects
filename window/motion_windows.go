package main

import (
	"sync"
	"unsafe"
)

// reducedMotion follows Windows' "Animation effects" switch: SPI_GETCLIENTAREAANIMATION false.
// Read once, never per frame; a var so tests can swap it.
var reducedMotion = sync.OnceValue(func() bool {
	const spiGetClientAreaAnimation = 0x1042
	var on int32 // BOOL
	r, _, _ := user32.NewProc("SystemParametersInfoW").Call(spiGetClientAreaAnimation, 0, uintptr(unsafe.Pointer(&on)), 0)
	return r != 0 && on == 0
})
