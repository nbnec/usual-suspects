package sample

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetExtendedTcpTable = iphlpapi.NewProc("GetExtendedTcpTable")

const tcpTableOwnerPIDAll = 5

// TCPConnsByPID counts open TCP connections per PID, IPv4 and IPv6. It needs no elevation and changes nothing. The
// procs reply calls it once.
func TCPConnsByPID() (map[int]int, error) {
	out := map[int]int{}
	for _, t := range []struct{ af, row, state, pid int }{
		{windows.AF_INET, tcp4RowSize, tcp4StateOff, tcp4PidOff}, {windows.AF_INET6, tcp6RowSize, tcp6StateOff, tcp6PidOff}} {
		b, err := tcpTable(uint32(t.af))
		if err != nil {
			return nil, err
		}
		if err := addTCPConns(b, t.row, t.state, t.pid, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// tcpTable retries while the table grows between the size query and the read.
func tcpTable(af uint32) ([]byte, error) {
	if err := procGetExtendedTcpTable.Find(); err != nil {
		return nil, err
	}
	var buf []byte
	for range 5 {
		size := uint32(len(buf))
		var p uintptr
		if len(buf) > 0 {
			p = uintptr(unsafe.Pointer(&buf[0]))
		}
		r, _, _ := procGetExtendedTcpTable.Call(p, uintptr(unsafe.Pointer(&size)), 0, uintptr(af), tcpTableOwnerPIDAll, 0)
		switch windows.Errno(r) {
		case 0:
			return buf[:size], nil
		case windows.ERROR_INSUFFICIENT_BUFFER:
			buf = make([]byte, size+size/4+4096)
		default:
			return nil, windows.Errno(r)
		}
	}
	return nil, windows.ERROR_INSUFFICIENT_BUFFER
}
