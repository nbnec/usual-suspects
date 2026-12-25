package memlock

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestNextSlot(t *testing.T) {
	start := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	first := nextSlot(start, start)
	if want := start.Add(15500 * time.Millisecond); !first.Equal(want) || first.Unix()%10 != 5 {
		t.Fatalf("first slot %v, want %v", first, want)
	}
	if next := nextSlot(first, start); !next.Equal(first.Add(10 * time.Second)) {
		t.Fatalf("after %v: %v, want 10 s later", first, next)
	}
}

// enablePrivilege enables SeIncreaseWorkingSetPrivilege (a copy of package main's enableWorkingSetPrivilege).
func enablePrivilege() {
	var tok windows.Token
	if windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok) != nil {
		return
	}
	defer tok.Close()
	tp := windows.Tokenprivileges{PrivilegeCount: 1}
	tp.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
	if windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr("SeIncreaseWorkingSetPrivilege"), &tp.Privileges[0].Luid) != nil {
		return
	}
	windows.AdjustTokenPrivileges(tok, false, &tp, 0, nil, nil)
}

// TestHelperRealSweep is the child of TestRealSweepLocksAndForgets (the raised quota stays in the child): it prints
// "QUOTA <err>" when the quota cannot be raised, else one "PASS <n> <wall ms> <locked> <image> <fail> <err>" line per pass.
func TestHelperRealSweep(t *testing.T) {
	if os.Getenv("DAYBOOK_HELPER_MEMLOCK") == "" {
		t.Skip("helper process only")
	}
	const mib = 1 << 20
	enablePrivilege()
	if err := windows.SetProcessWorkingSetSizeEx(windows.CurrentProcess(), 640*mib, 704*mib, 0x9); err != nil {
		fmt.Println("QUOTA", err)
		os.Exit(0)
	}
	var buf [2]uintptr
	one := []byte{1}
	for i := range buf {
		p, err := windows.VirtualAlloc(0, 64*mib, windows.MEM_COMMIT|windows.MEM_RESERVE, windows.PAGE_READWRITE)
		if err != nil {
			fmt.Println("ALLOC", err)
			os.Exit(3)
		}
		for off := uintptr(0); off < 64*mib; off += 4096 { // WriteProcessMemory takes a uintptr: vet's unsafeptr stays clean
			windows.WriteProcessMemory(windows.CurrentProcess(), p+off, &one[0], 1, nil)
		}
		buf[i] = p
	}
	s := New(winOS{}, 512, time.Now)
	n := 0
	pass := func() {
		t0 := time.Now()
		for !s.Slice(time.Second) {
		}
		n++
		p, _ := s.Last()
		fmt.Printf("PASS %d %d %d %d %d %v\n", n, time.Since(t0).Milliseconds(), p.LockedMB, p.ImageMB, p.Fail, s.doneErr)
	}
	pass()
	pass()
	fmt.Println("DECOMMIT", windows.VirtualFree(buf[0], 64*mib, windows.MEM_DECOMMIT)) // what Go's scavenger does
	pass()
	fmt.Println("RELEASE", windows.VirtualFree(buf[1], 0, windows.MEM_RELEASE))
	pass()
	os.Exit(0)
}

// TestRealSweepLocksAndForgets: a real sweep locks the buffers and some image, without failures, and a decommitted or
// released range drops out of the next pass's total.
func TestRealSweepLocksAndForgets(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperRealSweep$")
	cmd.Env = append(os.Environ(), "DAYBOOK_HELPER_MEMLOCK=1")
	out, err := cmd.CombinedOutput()
	s := string(out)
	t.Logf("child:\n%s", s)
	if i := strings.Index(s, "QUOTA "); i >= 0 {
		if strings.Contains(strings.ToLower(s[i:]), "privilege") {
			t.Skipf("cannot raise the quota: %s", s[i:])
		}
		t.Fatalf("quota: %s", s[i:])
	}
	if err != nil {
		t.Fatalf("helper: %v", err)
	}
	type pass struct{ ms, locked, image, fail int }
	var ps []pass
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		var n int
		var p pass
		if _, err := fmt.Sscanf(l, "PASS %d %d %d %d %d", &n, &p.ms, &p.locked, &p.image, &p.fail); err == nil {
			ps = append(ps, p)
		}
	}
	if len(ps) != 4 {
		t.Fatalf("%d PASS lines, want 4", len(ps))
	}
	if p := ps[1]; p.locked < 128 || p.image <= 0 || p.fail != 0 {
		t.Fatalf("pass 2 %+v: want LockedMB >= 128, ImageMB > 0, Fail 0", p)
	}
	if ps[2].locked > ps[1].locked-60 || ps[3].locked > ps[2].locked-60 {
		t.Fatalf("locked %d -> %d (decommit) -> %d (release): want drops of at least 60 MiB", ps[1].locked, ps[2].locked, ps[3].locked)
	}
}
