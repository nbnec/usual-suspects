package sample

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestIfRowStride proves MibIfRow2's size against the live table: every row, the last included, must agree with the
// same adapter read alone by GetIfEntry2Ex. A wrong stride would read garbage for the rows past the first.
func TestIfRowStride(t *testing.T) {
	if ifRowSize != 1352 {
		t.Fatalf("MibIfRow2 is %d bytes, the SDK's MIB_IF_ROW2 is 1352", ifRowSize)
	}
	var p unsafe.Pointer
	if r, _, _ := procGetIfTable2.Call(uintptr(unsafe.Pointer(&p))); r != 0 {
		t.Fatal(windows.Errno(r))
	}
	defer windows.FreeMibTable(p)
	n := int(*(*uint32)(p))
	rows, err := parseIfTable(unsafe.Slice((*byte)(p), ifTableHeader+n*ifRowSize))
	if err != nil || n < 2 {
		t.Fatalf("%d rows, %v", n, err)
	}
	for i, r := range rows {
		var e windows.MibIfRow2
		e.InterfaceLuid = r.Luid
		if err := windows.GetIfEntry2Ex(0, &e); err != nil {
			t.Fatalf("row %d: %v", i, err)
		}
		if windows.UTF16ToString(e.Alias[:]) != r.Name || e.Type != r.Type || e.OperStatus != r.Oper || e.InterfaceAndOperStatusFlags != r.Flags {
			t.Fatalf("row %d (%q) differs from GetIfEntry2Ex (%q): the stride is wrong", i, r.Name, windows.UTF16ToString(e.Alias[:]))
		}
	}
}

func TestParseIfTableSynthetic(t *testing.T) {
	rows := make([]windows.MibIfRow2, 3)
	for i, name := range []string{"Tailscale", "Wi-Fi", "vEthernet (WSL (Hyper-V firewall))"} {
		copy(rows[i].Alias[:], windows.StringToUTF16(name))
		rows[i].InterfaceLuid, rows[i].Type, rows[i].OperStatus, rows[i].InOctets, rows[i].OutOctets = uint64(i+1), 53, 1, uint64(100*(i+1)), uint64(i+1)
	}
	b := append([]byte{0xFF}, le.AppendUint32(nil, 3)...)[1:] // an offset slice: the buffer need not be 8-aligned
	b = append(b, 0, 0, 0, 0)
	b = append(b, unsafe.Slice((*byte)(unsafe.Pointer(&rows[0])), len(rows)*ifRowSize)...)
	got, err := parseIfTable(b)
	if err != nil || len(got) != 3 || got[2].Name != "vEthernet (WSL (Hyper-V firewall))" || got[1].In != 200 || got[2].Out != 3 || got[0].Luid != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	for name, bad := range map[string][]byte{"short": b[:len(b)-1], "empty": nil, "huge count": append(le.AppendUint32(nil, 1<<30), 0, 0, 0, 0)} {
		if _, err := parseIfTable(bad); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
