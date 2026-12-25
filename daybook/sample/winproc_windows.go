package sample

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"

	"daybook/mask"
)

// WinHostSampler reads host CPU and memory. Not safe for concurrent use.
type WinHostSampler struct {
	Shared *WinShared // gets per-CPU load

	perf [64]systemProcessorPerformanceInformation // one processor group at most
	prev []cpuTimes
}

// ResetRates drops the CPU baseline (after a sleep): the next sample has no CPU %.
func (h *WinHostSampler) ResetRates() { h.prev = nil }

// Sample returns the host reading and the cumulative busy time of all CPUs in 100 ns.
func (h *WinHostSampler) Sample(now time.Time) (Host, uint64, error) {
	var out Host
	var n uint32
	if err := windows.NtQuerySystemInformation(windows.SystemProcessorPerformanceInformation,
		unsafe.Pointer(&h.perf[0]), uint32(unsafe.Sizeof(h.perf)), &n); err != nil {
		return out, 0, err
	}
	cur := make([]cpuTimes, int(n)/int(unsafe.Sizeof(h.perf[0])))
	var busy uint64
	for i := range cur {
		p := h.perf[i]
		cur[i] = cpuTimes{Idle: uint64(p.IdleTime), Kernel: uint64(p.KernelTime), User: uint64(p.UserTime)}
		busy += busyOf(cur[i])
	}
	out.NCPU = len(cur)
	pct, cores, ok := hostCPU(h.prev, cur)
	if ok {
		out.CPU = pct
	}
	if h.Shared != nil {
		h.Shared.SetCores(cores)
	}
	h.prev = cur

	m, err := globalMemoryStatus()
	if err != nil {
		return out, busy, err
	}
	out.Mem = Mem{Used: m.TotalPhys - m.AvailPhys, Available: m.AvailPhys}
	// Root space is best effort, as on Linux.
	if free, total, err := statFree(`C:\`); err == nil {
		out.RootFree, out.RootTotal = free, total
	}
	return out, busy, nil
}

// WinSnap is the live WinProcSampler.Snap: a SystemProcessInformation snapshot into buf, grown when too small.
func WinSnap(buf []byte) ([]byte, error) {
	if cap(buf) == 0 {
		buf = make([]byte, 1<<20)
	}
	buf = buf[:cap(buf)]
	for range 8 {
		var need uint32
		err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &need)
		if err == nil {
			return buf[:need], nil
		}
		if !errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) {
			return buf[:0], err
		}
		buf = make([]byte, max(int(need), len(buf))+64<<10) // headroom: processes start between calls
	}
	return buf[:0], errors.New("process snapshot: buffer kept growing")
}

// NewWinOpen returns the live WinProcSampler.Open. Not safe for concurrent use (one buffer, one SID cache).
// It fails only when the process can't be opened; a part that can't be read stays empty.
func NewWinOpen() func(pid int) (exe, cmdline, user string, err error) {
	sids := sidCache{}
	name := make([]uint16, 1024)
	buf := make([]byte, 4096)
	return func(pid int) (string, string, string, error) {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err != nil {
			return "", "", "", err
		}
		defer windows.CloseHandle(h)
		var exe, cmdline, user string
		if n := uint32(len(name)); windows.QueryFullProcessImageName(h, 0, &name[0], &n) == nil {
			exe = windows.UTF16ToString(name[:n])
		}
		cmdline, buf = queryCmdline(h, buf)
		var tok windows.Token
		if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok) == nil {
			if tu, err := tok.GetTokenUser(); err == nil {
				sid := tu.User.Sid
				user = sids.user(sid.String(), func() (string, error) {
					acc, dom, _, err := sid.LookupAccount("")
					return dom + `\` + acc, err
				})
			}
			tok.Close()
		}
		return exe, cmdline, user, nil
	}
}

// queryCmdline reads h's command line into buf (grown once when too small, up to 1 MiB; the buffer in use is returned).
// A line that can't be read comes back empty.
func queryCmdline(h windows.Handle, buf []byte) (string, []byte) {
	for range 2 {
		var need uint32
		err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &need)
		if err == nil {
			return (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0])).String(), buf // Buffer points into buf; String copies
		}
		if !errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) || need <= uint32(len(buf)) || need > 1<<20 {
			break
		}
		buf = make([]byte, need)
	}
	return "", buf
}

// errIdentity: the PID exists but is not the process the caller meant, or no longer exists.
type errIdentity struct {
	pid   int
	start uint64
}

func (e errIdentity) Error() string {
	return fmt.Sprintf("process %d with start %d is gone or its PID was reused", e.pid, e.start)
}

// maxCmdlineReply caps the text of one cmdline reply, in bytes.
const maxCmdlineReply = 16 << 10

// revealAllowed says whether a process running as sid may have its line served unmasked: ordinary local and domain
// accounts only. The collector runs as SYSTEM, so it can open what the requesting owner process cannot, and reveal must
// not hand out the lines of system, NT SERVICE (S-1-5-80), DWM and UMFD (S-1-5-90, S-1-5-96) or IIS pool accounts.
func revealAllowed(sid string) bool { return strings.HasPrefix(sid, "S-1-5-21-") }

// tokenSID is the SID string of h's token user (a var so tests can make it fail).
var tokenSID = func(h windows.Handle) (string, error) {
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return "", err
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return "", err
	}
	return tu.User.Sid.String(), nil
}

// WinCmdline reads the live command line of the process pid, which must still be the one that started at start (the
// snapshot's Create FILETIME). The line is masked unless reveal; reveal is honoured only for a process whose token
// user is readable and an ordinary account (revealAllowed), else the masked line comes back (masked true). It keeps no copy, and no
// error text carries the line. Safe for concurrent use. OpenProcess and the queries are short kernel calls, so there
// is no time budget.
func WinCmdline(pid int, start uint64, reveal bool) (line string, masked bool, err error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", false, fmt.Errorf("process %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(h, &c, &e, &k, &u); err != nil {
		return "", false, fmt.Errorf("process %d: %w", pid, err)
	}
	if uint64(c.HighDateTime)<<32|uint64(c.LowDateTime) != start {
		return "", false, errIdentity{pid, start}
	}
	line, _ = queryCmdline(h, make([]byte, 4096))
	if line == "" {
		return "", false, fmt.Errorf("process %d: command line not readable", pid)
	}
	if sid, err := tokenSID(h); reveal && (err != nil || !revealAllowed(sid)) {
		reveal = false // fail closed
	}
	if !reveal {
		return mask.Ingest(line, maxCmdlineReply), true, nil
	}
	line = strings.ToValidUTF8(line, "")
	if len(line) > maxCmdlineReply {
		n := maxCmdlineReply
		for !utf8.RuneStart(line[n]) {
			n--
		}
		line = line[:n]
	}
	return line, false, nil
}
