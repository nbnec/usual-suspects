package sample

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	iphlpapi        = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetIfTable2 = iphlpapi.NewProc("GetIfTable2")
)

const (
	ifTableHeader = 8 // MIB_IF_TABLE2: NumEntries ULONG, then padding to the rows' 8-byte alignment
	ifTableMax    = 4096
)

var ifRowSize = int(unsafe.Sizeof(windows.MibIfRow2{})) // 1352 in the SDK; TestIfRowStride checks it against the live table

// NewAdapterSampler reads the interface table of the OS. It never opens a VPN client or changes an adapter.
func NewAdapterSampler() *AdapterSampler { return &AdapterSampler{Read: readIfTable} }

// readIfTable is one GetIfTable2 call. The table is kernel-allocated: it is freed on every path, and the rows are
// copied out first.
func readIfTable() ([]ifRow, error) {
	if err := procGetIfTable2.Find(); err != nil {
		return nil, err
	}
	var p unsafe.Pointer
	if r, _, _ := procGetIfTable2.Call(uintptr(unsafe.Pointer(&p))); r != 0 {
		return nil, fmt.Errorf("GetIfTable2: %w", windows.Errno(r))
	}
	if p == nil {
		return nil, errors.New("GetIfTable2: no table")
	}
	defer windows.FreeMibTable(p)
	n := int(*(*uint32)(p))
	if n > ifTableMax {
		return nil, fmt.Errorf("GetIfTable2: %d rows", n)
	}
	return parseIfTable(unsafe.Slice((*byte)(p), ifTableHeader+n*ifRowSize))
}

// parseIfTable reads a MIB_IF_TABLE2 buffer. The rows are copied, so b may be freed after.
func parseIfTable(b []byte) ([]ifRow, error) {
	if len(b) < ifTableHeader {
		return nil, errors.New("interface table: truncated")
	}
	n := int(*(*uint32)(unsafe.Pointer(&b[0])))
	if n > ifTableMax || len(b) < ifTableHeader+n*ifRowSize {
		return nil, fmt.Errorf("interface table: %d rows in %d bytes", n, len(b))
	}
	out := make([]ifRow, 0, n)
	for i := range n {
		var r windows.MibIfRow2 // a copy: the buffer need not be 8-aligned
		copy(unsafe.Slice((*byte)(unsafe.Pointer(&r)), ifRowSize), b[ifTableHeader+i*ifRowSize:])
		out = append(out, ifRow{Luid: r.InterfaceLuid, Name: windows.UTF16ToString(r.Alias[:]), Desc: windows.UTF16ToString(r.Description[:]),
			Type: r.Type, Flags: r.InterfaceAndOperStatusFlags, Oper: r.OperStatus, In: r.InOctets, Out: r.OutOctets})
	}
	return out, nil
}
