// The local action layer: End, End tree, CPU/disk/memory priority and service Stop/Restart. Every
// action re-checks the target's PID and start first, and Windows-critical processes are never ended. No UI here: actionview.go
// adds the buttons and confirmations, elevate_windows.go the elevated helper.
package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// serviceRe is the service names Usual Suspects acts on, in the window and the helper alike: real names carry spaces and
// parentheses ("Steam Client Service"); quoting (EscapeArg, psQuote) and the helper's SCM check keep them inert.
var serviceRe = regexp.MustCompile(`^[A-Za-z0-9 _.()-]{1,80}$`)

// svcNameText refuses a service name outside serviceRe.
func svcNameText(name string) string {
	return "Usual Suspects does not act on the service name " + name + " (only letters, digits, spaces and _ . ( ) -); nothing was done."
}

type actKind string // "end", "close" (ask to close), "tree", "cpu", "io", "mem", "svcstop", "svcrestart"

type actTarget struct {
	PID                        int
	Start                      uint64 // FILETIME = procRow.Start on this computer (the snapshot CreateTime)
	Friendly, Tech, Path, User string
	Services                   []string // the row's services (procRow.Services)
	Service                    string   // svcstop/svcrestart: one of Services
}

type actRequest struct {
	Kind    actKind
	Target  actTarget
	Value   int        // cpu: an index into cpuClasses; io: 0 very low, 1 low, 2 normal; mem: 1..5 (MEMORY_PRIORITY_*)
	Members []procNode // tree: the members confirmed, re-checked at the click
}

type actResult struct {
	OK                  bool
	Text, Before, After string // Before/After: priority readings, for the log
	Denied              bool   // an OS call failed with access denied (by error value, never by text)
	Ended               int    // End and End tree: the processes actually ended
	logNote             string // the window's log outcome, shown after Text; never sent by the helper
}

// procNode is one process of a snapshot. PPID is the snapshot's parent PID, which tree building needs.
type procNode struct {
	PID, PPID int
	Start     uint64
	Name      string
	Depth     int
}

type procOps interface {
	createTime(pid int) (uint64, error) // from the NtQuerySystemInformation snapshot, the collector's source
	selfPID() int
	protection(pid int) (critical, ppl bool, err error) // err when OpenProcess is denied
	snapshot() ([]procNode, error)
	// The acting calls open pid once and act through that handle only if its creation time is start (else errChanged).
	terminate(pid int, start uint64) error
	getCPU(pid int, start uint64) (uint32, error)
	setCPU(pid int, start uint64, class uint32) error
	getIO(pid int, start uint64) (uint32, error)
	setIO(pid int, start uint64, level uint32) error
	getMem(pid int, start uint64) (uint32, error)
	setMem(pid int, start uint64, level uint32) error
	svcRebootsOnFailure(name string) (bool, error)
	pidServices() (map[int][]string, error) // the running services by hosting PID, from the SCM
	svcStop(name string, wait time.Duration) error
	svcStart(name string) error
	// askClose posts WM_CLOSE to pid's visible top-level windows but the shell's (askEach), through a handle that
	// pins the process (start checked as for terminate); asked counts the posts that succeeded.
	askClose(pid int, start uint64) (asked int, err error)
}

// topWin is a visible top-level window of a process: its handle and window class.
type topWin struct {
	h     uintptr
	class string
}

// shellClasses are the desktop's own windows (wallpaper, taskbars): an ask never closes them.
var shellClasses = []string{"Progman", "WorkerW", "Shell_TrayWnd", "Shell_SecondaryTrayWnd"}

// askEach posts to each window that is not the shell's; asked counts only the posts that succeeded, err is the last
// failure, but a denial once seen is kept so the UAC retry is offered (a refused post is never "asked").
func askEach(ws []topWin, post func(h uintptr) error) (asked int, err error) {
	for _, w := range ws {
		if slices.Contains(shellClasses, w.class) {
			continue
		}
		if e := post(w.h); e != nil {
			if !isDenied(err) {
				err = e
			}
			continue
		}
		asked++
	}
	return asked, err
}

// explorerText refuses an ask to Explorer, which owns the desktop and the taskbar.
const explorerText = "Usual Suspects never asks Explorer to close: it runs the desktop and the taskbar."

// closeReason is endReason for an ask, which Explorer never gets.
func closeReason(o procOps, t actTarget) string {
	if normProg(t.Tech) == "explorer" {
		return explorerText
	}
	return endReason(o, t)
}

// cpuClasses are the offered priority classes, lowest first. Realtime is never offered.
var cpuClasses = []struct {
	Name  string
	Class uint32
}{
	{"Low (idle)", 0x40}, {"Below normal", 0x4000}, {"Normal", 0x20}, {"Above normal", 0x8000}, {"High", 0x80},
}

var (
	ioNames  = []string{"very low", "low", "normal", "high"}
	memNames = []string{"", "very low", "low", "medium", "below normal", "normal"} // MEMORY_PRIORITY_VERY_LOW = 1 .. NORMAL = 5
)

// windowsNames are processes Windows cannot run without, matched case-insensitively, with or without ".exe".
var windowsNames = []string{"system", "idle", "registry", "memory compression", "secure system", "smss.exe", "csrss.exe",
	"wininit.exe", "services.exe", "lsass.exe", "lsaiso.exe", "winlogon.exe", "fontdrvhost.exe", "dwm.exe"}

// neverStopped are services Usual Suspects never stops, nor ends their host.
var neverStopped = []string{"RpcSs", "RpcEptMapper", "DcomLaunch", "LSM", "SamSs", "PlugPlay", "Power",
	"BrokerInfrastructure", "CoreMessagingRegistrar", "SystemEventsBroker", "Schedule", "EventLog", "mpssvc", "BFE",
	"WinDefend"}

const svcWait = 30 * time.Second

// pplText is the refusal for a protected (PPL) process: no End and no priority change.
const pplText = "Windows protects this process."

// errNotRunning: createTime found no process with the PID in the snapshot (any other error is a failed read).
var errNotRunning = errors.New("not running")

// errChanged: the PID's process at handle-open time is not the one confirmed (PID reuse).
var errChanged = errors.New("the process changed since you confirmed")

func foldIn(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

func procLabel(name string, pid int) string { return name + " (PID " + strconv.Itoa(pid) + ")" }

// localReason is the refusal that needs no access: PID 0 or 4, a Windows name, or the window itself.
func localReason(o procOps, pid int, name string) string {
	switch {
	case pid == 0 || pid == 4:
		return "Windows needs this process; Usual Suspects never ends it."
	case foldIn(windowsNames, name) || foldIn(windowsNames, name+".exe"):
		return "Windows needs " + name + "; Usual Suspects never ends it."
	case pid == o.selfPID():
		return "This is Usual Suspects' own window."
	}
	return ""
}

// svcReason refuses a service in the never-stopped set or one whose recovery reboots the computer (read live; a
// failed read refuses too).
func svcReason(o procOps, name string) string {
	if foldIn(neverStopped, name) {
		return "Windows needs the service " + name + "; Usual Suspects never stops it or ends its process."
	}
	reboots, err := o.svcRebootsOnFailure(name)
	if err != nil {
		return "Can't read the recovery actions of the service " + name + ": " + err.Error()
	}
	if reboots {
		return "The service " + name + " restarts the computer when it fails; Usual Suspects never stops it or ends its process."
	}
	return ""
}

// protReason is "" for an ordinary process, a refusal for a critical or protected one, or "verify" if unreadable.
func protReason(o procOps, pid int) string {
	crit, ppl, err := o.protection(pid)
	switch {
	case err != nil:
		return "verify"
	case crit:
		return "Windows needs this process (it is marked critical); Usual Suspects never ends it."
	case ppl:
		return pplText
	}
	return ""
}

// endReason is "" if End/End tree may proceed, "verify" if the protection can't be read unelevated, else the refusal.
// Order: the checks that need no access, then the services, then protection, so a listed name never prompts.
func endReason(o procOps, t actTarget) string {
	if why := localReason(o, t.PID, t.Tech); why != "" {
		return why
	}
	for _, s := range t.Services {
		if why := svcReason(o, s); why != "" {
			return why
		}
	}
	return protReason(o, t.PID)
}

// memberReason is endReason for a tree member, whose services the snapshot does not carry.
func memberReason(o procOps, n procNode) string {
	if why := localReason(o, n.PID, n.Name); why != "" {
		return procLabel(n.Name, n.PID) + " is in this tree. " + why
	}
	return ""
}

// treeMembers returns root's descendants, deepest first, or why the tree is refused. A process is a member only if its
// parent PID matches and it started after that parent, at every level, so a reused parent PID adopts no one.
func treeMembers(o procOps, root actTarget) ([]procNode, string) {
	snap, err := o.snapshot()
	if err != nil {
		return nil, "Process snapshot: " + err.Error()
	}
	if !slices.ContainsFunc(snap, func(n procNode) bool { return n.PID == root.PID && n.Start == root.Start }) {
		return nil, procLabel(root.Tech, root.PID) + " is no longer the same process; nothing was done."
	}
	kids := map[int][]procNode{}
	for _, n := range snap {
		if n.PID != n.PPID {
			kids[n.PPID] = append(kids[n.PPID], n)
		}
	}
	var out []procNode
	var walk func(pid int, start uint64, depth int)
	walk = func(pid int, start uint64, depth int) {
		for _, k := range kids[pid] {
			if k.Start > start {
				k.Depth = depth
				out = append(out, k)
				walk(k.PID, k.Start, depth+1)
			}
		}
	}
	walk(root.PID, root.Start, 1)
	slices.SortStableFunc(out, func(a, b procNode) int { return b.Depth - a.Depth })
	switch why := treeReason(o, root, out); why {
	case "":
	case "verify": // the members still go to the confirmation, which then asks for administrator
		return out, why
	default:
		return nil, why
	}
	return out, ""
}

// treeReason checks the root and every member, the access-free checks for all of them before any protection read.
func treeReason(o procOps, root actTarget, members []procNode) string {
	if why := localReason(o, root.PID, root.Tech); why != "" {
		return why
	}
	for _, m := range members {
		if why := memberReason(o, m); why != "" {
			return why
		}
	}
	for _, s := range root.Services {
		if why := svcReason(o, s); why != "" {
			return why
		}
	}
	if why := protReason(o, root.PID); why != "" {
		return why
	}
	for _, m := range members {
		switch why := protReason(o, m.PID); why {
		case "":
		case "verify":
			return why
		default:
			return procLabel(m.Name, m.PID) + " is in this tree. " + why
		}
	}
	return ""
}

func refuse(text string) actResult { return actResult{Text: text} }

// startHint is the command that starts a service an action left stopped.
func startHint(svc string) string {
	return " To start it again, in an elevated PowerShell 7: Start-Service -Name " + psQuote(svc)
}

// isDenied: Win32 calls fail with ERROR_ACCESS_DENIED, the Nt* ones with STATUS_ACCESS_DENIED.
func isDenied(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.STATUS_ACCESS_DENIED)
}

// failed is the refusal for an OS call that returned err.
func failed(text string, err error) actResult { return actResult{Text: text, Denied: isDenied(err)} }

// act performs r after re-checking the target's identity and the action's rules.
func act(o procOps, r actRequest) actResult {
	t := r.Target
	if st, err := o.createTime(t.PID); err != nil || st != t.Start {
		return refuse(procLabel(t.Tech, t.PID) + " has exited or its PID was reused; nothing was done.")
	}
	switch r.Kind {
	case "end":
		if why := endReason(o, t); why != "" {
			return refuse(why)
		}
		if err := o.terminate(t.PID, t.Start); err != nil {
			return failed(err.Error(), err)
		}
		return actResult{OK: true, Text: "Ended " + procLabel(t.Tech, t.PID) + ".", Ended: 1}
	case "close":
		if why := closeReason(o, t); why != "" {
			return refuse(why)
		}
		n, err := o.askClose(t.PID, t.Start)
		switch {
		case n == 1:
			return actResult{OK: true, Text: "Asked 1 window to close…"}
		case n > 1:
			return actResult{OK: true, Text: fmt.Sprintf("Asked %d windows to close…", n)}
		case err != nil: // nothing asked: a denied post (UIPI) sends the UI to the elevated path
			return failed(err.Error(), err)
		}
		return refuse(procLabel(t.Tech, t.PID) + " has no window to ask; nothing was done.")
	case "tree":
		return actTree(o, t, r.Members)
	case "cpu", "io", "mem":
		return actPriority(o, r.Kind, t.PID, t.Start, r.Value)
	case "svcstop", "svcrestart":
		if t.Service == "" || !slices.Contains(t.Services, t.Service) {
			return refuse(procLabel(t.Tech, t.PID) + " does not host the service " + t.Service + ".")
		}
		if why := svcReason(o, t.Service); why != "" {
			return refuse(why)
		}
		if err := o.svcStop(t.Service, svcWait); err != nil {
			return failed(err.Error(), err)
		}
		if r.Kind == "svcstop" {
			return actResult{OK: true, Text: "Stopped the service " + t.Service + "." + startHint(t.Service)}
		}
		if err := o.svcStart(t.Service); err != nil {
			return failed("Stopped the service "+t.Service+", but it did not start again: "+err.Error()+startHint(t.Service), err)
		}
		return actResult{OK: true, Text: "Restarted the service " + t.Service + "."}
	}
	return refuse("Unknown action " + string(r.Kind) + ".")
}

// actTree ends the confirmed members still in the tree, deepest first, then the root. Membership is derived again at the
// click, with every rule checked on it: a confirmed member that has left the tree is skipped and named, and a process
// that joined it after the confirmation is not ended.
func actTree(o procOps, root actTarget, members []procNode) actResult {
	fresh, why := treeMembers(o, root)
	if why != "" {
		return refuse(why)
	}
	in := map[procID]bool{}
	for _, n := range fresh {
		in[procID{n.PID, n.Start}] = true
	}
	var live []procNode
	var gone, notEnded []string
	denied := false
	for _, m := range members {
		if !in[procID{m.PID, m.Start}] {
			gone = append(gone, procLabel(m.Name, m.PID))
			continue
		}
		live = append(live, m)
	}
	for _, m := range live { // deepest first: both callers pass treeMembers' order
		if err := o.terminate(m.PID, m.Start); err != nil {
			notEnded, denied = append(notEnded, procLabel(m.Name, m.PID)+": "+err.Error()), denied || isDenied(err)
		}
	}
	if err := o.terminate(root.PID, root.Start); err != nil {
		notEnded, denied = append(notEnded, procLabel(root.Tech, root.PID)+": "+err.Error()), denied || isDenied(err)
	}
	ended := len(live) + 1 - len(notEnded)
	text := fmt.Sprintf("Ended %d of %d processes in the tree of %s.", ended, len(live)+1, procLabel(root.Tech, root.PID))
	if len(gone) > 0 {
		text += " No longer in the tree, skipped: " + strings.Join(gone, ", ") + "."
	}
	if len(notEnded) > 0 {
		text += " Not ended: " + strings.Join(notEnded, "; ") + "."
	}
	return actResult{OK: len(notEnded) == 0, Text: text, Denied: denied, Ended: ended}
}

// actPriority range-checks v and refuses a protected process the window can open; one it can't open is tried, and the
// error (access denied) sends the UI to the elevated path.
func actPriority(o procOps, k actKind, pid int, start uint64, v int) actResult {
	var get func(int, uint64) (uint32, error)
	var set func(int, uint64, uint32) error
	var val uint32
	switch k {
	case "cpu":
		if v < 0 || v >= len(cpuClasses) {
			return refuse("CPU priority " + strconv.Itoa(v) + " is out of range.")
		}
		val, get, set = cpuClasses[v].Class, o.getCPU, o.setCPU
	case "io":
		if v < 0 || v > 2 {
			return refuse("Disk priority " + strconv.Itoa(v) + " is out of range.")
		}
		val, get, set = uint32(v), o.getIO, o.setIO
	case "mem":
		if v < 1 || v > 5 {
			return refuse("Memory priority " + strconv.Itoa(v) + " is out of range.")
		}
		val, get, set = uint32(v), o.getMem, o.setMem
	}
	name := func(x uint32) string { return prioName(k, x) }
	if _, ppl, err := o.protection(pid); err == nil && ppl {
		return refuse(pplText)
	}
	read := func() string {
		if x, err := get(pid, start); err == nil {
			return name(x)
		}
		return "unknown"
	}
	before := read()
	if err := set(pid, start, val); err != nil {
		return actResult{Text: err.Error(), Before: before, After: before, Denied: isDenied(err)}
	}
	after := read()
	return actResult{OK: true, Text: "Priority now " + after + ".", Before: before, After: after}
}

// prioName is a priority reading as the UI and the log show it.
func prioName(k actKind, x uint32) string {
	switch k {
	case "cpu":
		for _, c := range cpuClasses {
			if c.Class == x {
				return c.Name
			}
		}
		return fmt.Sprintf("%#x", x)
	case "io":
		return pick(ioNames, x)
	}
	return pick(memNames, x)
}

func pick(names []string, i uint32) string {
	if int(i) < len(names) && names[i] != "" {
		return names[i]
	}
	return strconv.Itoa(int(i))
}
