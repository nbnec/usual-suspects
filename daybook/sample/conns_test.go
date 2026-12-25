package sample

import "testing"

func tcpTable4(rows ...[2]uint32) []byte { // {state, pid}
	b := le.AppendUint32(nil, uint32(len(rows)))
	for _, r := range rows {
		row := make([]byte, tcp4RowSize)
		le.PutUint32(row[tcp4StateOff:], r[0])
		le.PutUint32(row[tcp4PidOff:], r[1])
		le.PutUint32(row[4:], 0xdeadbeef) // an address, which must never matter
		b = append(b, row...)
	}
	return b
}

func tcpTable6(rows ...[2]uint32) []byte {
	b := le.AppendUint32(nil, uint32(len(rows)))
	for _, r := range rows {
		row := make([]byte, tcp6RowSize)
		le.PutUint32(row[tcp6StateOff:], r[0])
		le.PutUint32(row[tcp6PidOff:], r[1])
		b = append(b, row...)
	}
	return b
}

func TestConnsPerPID(t *testing.T) {
	got := map[int]int{}
	if err := addTCPConns(tcpTable4([2]uint32{5, 100}, [2]uint32{5, 100}, [2]uint32{2, 100}, [2]uint32{5, 200}, [2]uint32{12, 200}), tcp4RowSize, tcp4StateOff, tcp4PidOff, got); err != nil {
		t.Fatal(err)
	}
	if err := addTCPConns(tcpTable6([2]uint32{5, 100}, [2]uint32{2, 300}, [2]uint32{8, 300}), tcp6RowSize, tcp6StateOff, tcp6PidOff, got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[100] != 3 || got[200] != 1 || got[300] != 1 {
		t.Errorf("per PID (listeners and DELETE_TCB not counted): %v", got)
	}
	whole := tcpTable4([2]uint32{5, 1}, [2]uint32{5, 2})
	for name, b := range map[string][]byte{"short": whole[:len(whole)-1], "no header": {1, 0}, "empty": nil} {
		if err := addTCPConns(b, tcp4RowSize, tcp4StateOff, tcp4PidOff, map[int]int{}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
