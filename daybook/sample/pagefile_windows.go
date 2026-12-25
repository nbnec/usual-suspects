package sample

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// pageFileReader reads SystemPageFileInformation (unelevated access is checked live; the collector runs as SYSTEM).
// The kernel writes absolute name pointers into buf, so buf must stay put: it lives in this heap object, never on
// a goroutine stack that can move.
type pageFileReader struct{ buf []byte }

func (r *pageFileReader) read() ([]PageFile, error) {
	if r.buf == nil {
		r.buf = make([]byte, 4<<10)
	}
	for range 4 {
		var need uint32
		err := windows.NtQuerySystemInformation(windows.SystemPageFileInformation, unsafe.Pointer(&r.buf[0]), uint32(len(r.buf)), &need)
		if err == nil {
			return parsePageFiles(r.buf[:min(int(need), len(r.buf))]) // need 0: no page files
		}
		if !errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) {
			return nil, err
		}
		r.buf = make([]byte, max(int(need), len(r.buf))+1<<10)
	}
	return nil, errors.New("page file information: size kept changing")
}
