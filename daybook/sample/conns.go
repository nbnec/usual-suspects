package sample

import (
	"encoding/binary"
	"errors"
)

// TCP_TABLE_OWNER_PID_ALL tables: a ULONG row count, then fixed rows. Only the state and the owning PID are read; the
// addresses and ports in the rows are never touched.
const (
	tcpTableHeader = 4
	tcp4RowSize    = 24 // MIB_TCPROW_OWNER_PID: State, LocalAddr, LocalPort, RemoteAddr, RemotePort, OwningPid
	tcp4StateOff   = 0
	tcp4PidOff     = 20
	tcp6RowSize    = 56 // MIB_TCP6ROW_OWNER_PID: 16 B addr, scope, port, 16 B addr, scope, port, State, OwningPid
	tcp6StateOff   = 48
	tcp6PidOff     = 52
	tcpStateListen = 2
	tcpStateDelete = 12 // DELETE_TCB: gone
)

// addTCPConns adds the open connections per PID of one table to into. A short buffer is an error, not a count.
func addTCPConns(b []byte, rowSize, stateOff, pidOff int, into map[int]int) error {
	if len(b) < tcpTableHeader {
		return errors.New("tcp table: truncated")
	}
	n := int(binary.LittleEndian.Uint32(b))
	if n < 0 || n > (len(b)-tcpTableHeader)/rowSize {
		return errors.New("tcp table: short buffer")
	}
	for i := range n {
		row := b[tcpTableHeader+i*rowSize:]
		if st := binary.LittleEndian.Uint32(row[stateOff:]); st != tcpStateListen && st != tcpStateDelete {
			into[int(binary.LittleEndian.Uint32(row[pidOff:]))]++
		}
	}
	return nil
}
