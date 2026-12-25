package sample

import (
	"os"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procQueryThreadCycleTime = kernel32.NewProc("QueryThreadCycleTime")

// ThreadCPU is this thread's CPU time from its cycle count, negative when that fails. The caller holds LockOSThread.
func ThreadCPU() time.Duration {
	hz := CycleHz()
	if hz <= 0 || procQueryThreadCycleTime.Find() != nil {
		return -1
	}
	var c uint64 // escapes to the heap through Call's uintptrescapes
	if r, _, _ := procQueryThreadCycleTime.Call(uintptr(windows.CurrentThread()), uintptr(unsafe.Pointer(&c))); r == 0 {
		return -1
	}
	return time.Duration(float64(c) / hz * float64(time.Second))
}

// openDirShared opens a directory that stays deletable while a cut walk holds it (FILE_SHARE_DELETE, which os.Open
// lacks). The final component is not followed, so a folder swapped for a junction after the check yields no entries.
func openDirShared(path string) (dirReader, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// NewKnownSizes reads this computer's known sizes. C: is the system drive.
func NewKnownSizes(m *DiskMap) *KnownSizes {
	one := func(p string) func() []string { return func() []string { return []string{p} } }
	w := &knownWalker{CPU: ThreadCPU, Max: knownStopCPU, Now: time.Now, walks: []*tempWalk{
		{Name: "temp.windows", Roots: one(`C:\Windows\Temp`), Open: openDirShared},
		{Name: "temp.systemtemp", Roots: one(`C:\Windows\SystemTemp`), Open: openDirShared},
		{Name: "temp.users", Roots: func() []string { return userTemps(`C:\Users`) }, Open: openDirShared},
	}, C: func() []KnownSize {
		rows := appendFile(nil, "hiberfil", `C:\hiberfil.sys`)
		rows = appendFile(rows, "swapfile", `C:\swapfile.sys`)
		return append(rows, suffixSize("shadow", `C:\System Volume Information`, shadowSuffix))
	}}
	return &KnownSizes{Drives: m.drives, Run: func(drives []fixedDrive) knownResult {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		return w.sizes(drives)
	}}
}
