// The elevated helper: the same exe, installed to an admin-only folder by install.ps1 (the
// installed usualsuspects.exe itself), started with -act through one UAC prompt per action. The window sends only the PID, start, kind, value, service
// name and confirmed members; the helper reads everything else itself, runs every rule again and writes its result to a
// file under %TEMP% that the window reads and removes. Command lines are never sent, logged or written.
package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// actHelper is the helper the UAC prompt runs (a var for tests). Only an administrator can write there.
var actHelper = ProgramDir + `\` + WindowExe

// shellExecEx starts exe elevated with params, owned by the window hwnd, and returns its process handle (a seam for tests).
var shellExecEx = realShellExecEx

const (
	adminText = "Administrator action: "
	staleText = `Administrator actions need the installed build. Reinstall in an elevated PowerShell 7: & '<the folder you installed from>\install.ps1'`
)

var (
	shell32             = windows.NewLazySystemDLL("shell32.dll")
	procShellExecuteExW = shell32.NewProc("ShellExecuteExW")
)

// shellExecuteInfo is SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	size, mask              uint32
	hwnd                    uintptr
	verb, file, params, dir *uint16
	show                    int32
	instApp, idList         uintptr
	class                   *uint16
	keyClass                uintptr
	hotKey                  uint32
	iconOrMonitor           uintptr
	process                 windows.Handle
}

// realShellExecEx runs ShellExecuteExW "runas" on a locked, COM-initialised thread (the shell needs an STA: inSTA).
func realShellExecEx(exe, params string, hwnd uintptr) (h windows.Handle, err error) {
	err = inSTA(func() error {
		verb, _ := windows.UTF16PtrFromString("runas")
		file, err := windows.UTF16PtrFromString(exe)
		if err != nil {
			return err
		}
		par, err := windows.UTF16PtrFromString(params)
		if err != nil {
			return err
		}
		// SEE_MASK_NOCLOSEPROCESS | SEE_MASK_NOASYNC | SEE_MASK_FLAG_NO_UI; show SW_HIDE
		si := shellExecuteInfo{mask: 0x40 | 0x100 | 0x400, hwnd: hwnd, verb: verb, file: file, params: par}
		si.size = uint32(unsafe.Sizeof(si))
		if r, _, err := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&si))); r == 0 {
			return err
		}
		if si.process == 0 {
			return errors.New("no process handle")
		}
		h = si.process
		return nil
	})
	return h, err
}

func fileSHA256(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// helperStale is why the helper must not be started ("" when it is this exe's exact build): an older helper would
// answer newer arguments.
func helperStale() string {
	self, err := os.Executable()
	if err != nil {
		return adminText + "can't find the window's own exe: " + err.Error()
	}
	mine, err := fileSHA256(self)
	if err != nil {
		return adminText + "can't read the window's own exe: " + err.Error()
	}
	if theirs, err := fileSHA256(actHelper); err != nil || !bytes.Equal(mine, theirs) {
		return staleText
	}
	return ""
}

// actParams is the helper's command line after the exe: only identifiers, each quoted.
func actParams(r actRequest, result string) string {
	p := []string{"-act", "-kind", string(r.Kind), "-pid", strconv.Itoa(r.Target.PID), "-start", strconv.FormatUint(r.Target.Start, 10)}
	if r.Kind != "close" { // the helper refuses a close that carries a value
		p = append(p, "-value", strconv.Itoa(r.Value))
	}
	if r.Target.Service != "" {
		p = append(p, "-service", r.Target.Service)
	}
	if r.Kind == "tree" && len(r.Members) > 0 {
		var ms []string
		for _, m := range r.Members {
			ms = append(ms, strconv.Itoa(m.PID)+":"+strconv.FormatUint(m.Start, 10))
		}
		p = append(p, "-members", strings.Join(ms, ","))
	}
	p = append(p, "-result", result)
	for i := range p {
		p[i] = windows.EscapeArg(p[i])
	}
	return strings.Join(p, " ")
}

// runElevated runs r in the helper behind one UAC prompt owned by hwnd, waiting up to wait for its result.
func runElevated(r actRequest, hwnd uintptr, wait time.Duration) actResult {
	if hwnd == 0 { // a parentless prompt can open behind the window, unseen
		return refuse(adminText + "no window to show the UAC prompt on yet; nothing was done. Try again in a moment.")
	}
	if r.Target.Service != "" && !serviceRe.MatchString(r.Target.Service) { // the button refuses it already
		return refuse(svcNameText(r.Target.Service))
	}
	if why := helperStale(); why != "" {
		return refuse(why)
	}
	rnd := make([]byte, 16)
	rand.Read(rnd)
	path := filepath.Join(os.TempDir(), "usualsuspects-act-"+hex.EncodeToString(rnd)+".json")
	h, err := shellExecEx(actHelper, actParams(r, path), hwnd)
	switch {
	case errors.Is(err, windows.ERROR_CANCELLED):
		return refuse(adminText + "cancelled at the UAC prompt; nothing was done.")
	case err != nil:
		return refuse(adminText + "ShellExecuteEx: " + err.Error() + "; nothing was done.")
	}
	defer windows.CloseHandle(h)
	unknown := refuse(adminText + "result unknown: it may still have happened; check the process list.")
	if ev, _ := windows.WaitForSingleObject(h, uint32(wait.Milliseconds())); ev != windows.WAIT_OBJECT_0 {
		return unknown // still running (it may write the file later) or the wait failed
	}
	defer os.Remove(path)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return unknown
	}
	var res actResult
	if b, err := os.ReadFile(path); code != 0 || err != nil || json.Unmarshal(b, &res) != nil {
		if code == 3 { // only actMain's refusal, before any action, says nothing was done
			return refuse(adminText + "helper exited with code 3: it refused its arguments (for example, %TEMP% differs for the administrator account); nothing was done.")
		}
		return refuse(fmt.Sprintf(adminText+"helper exited with code %d and no readable result; result unknown: it may still have happened; check the process list.", code))
	}
	return res
}

var (
	actKinds  = []actKind{"end", "close", "tree", "cpu", "io", "mem", "svcstop", "svcrestart"}
	digitsRe  = regexp.MustCompile(`^[0-9]{1,20}$`)
	membersRe = regexp.MustCompile(`^[0-9]{1,20}:[0-9]{1,20}(,[0-9]{1,20}:[0-9]{1,20})*$`)
	resultRe  = regexp.MustCompile(`^usualsuspects-act-[0-9a-f]{32}\.json$`)
)

// helperArgs is all the helper takes from the window.
type helperArgs struct {
	kind       actKind
	pid, value int
	start      uint64
	service    string
	members    map[procID]bool // tree: the confirmed members, by PID and start
}

// actMain is the helper (-act): 0 done (result written), 3 bad arguments (nothing written, nothing done), 1 the action
// ran but its result could not be written. 2 is Go's own exit for a panic or fatal error, so it is never "bad arguments".
// It never loads settings or history, listens on no port and writes nothing but the result file.
func actMain(args []string) int {
	bad := func(why string) int {
		fmt.Fprintln(os.Stderr, "usualsuspects -act: "+why)
		return 3
	}
	fs := flag.NewFlagSet("-act", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	kind, pid, start, value := fs.String("kind", "", ""), fs.String("pid", "", ""), fs.String("start", "", ""), fs.String("value", "0", "")
	service, members, result := fs.String("service", "", ""), fs.String("members", "", ""), fs.String("result", "", "")
	if err := fs.Parse(args); err != nil {
		return bad(err.Error())
	}
	if fs.NArg() > 0 {
		return bad("unexpected arguments")
	}
	a := helperArgs{kind: actKind(*kind), service: *service, members: map[procID]bool{}}
	if !slices.Contains(actKinds, a.kind) {
		return bad("-kind: not an action")
	}
	if a.kind == "close" {
		valued := false
		fs.Visit(func(f *flag.Flag) { valued = valued || f.Name == "value" })
		if valued {
			return bad("-value: not for close")
		}
	}
	if !digitsRe.MatchString(*pid) || !digitsRe.MatchString(*start) || !digitsRe.MatchString(*value) {
		return bad("-pid, -start and -value must be digits")
	}
	var e1, e2, e3 error
	a.pid, e1 = strconv.Atoi(*pid)
	a.start, e2 = strconv.ParseUint(*start, 10, 64)
	a.value, e3 = strconv.Atoi(*value)
	if e1 != nil || e2 != nil || e3 != nil {
		return bad("-pid, -start or -value out of range")
	}
	svcKind := a.kind == "svcstop" || a.kind == "svcrestart"
	if svcKind != serviceRe.MatchString(a.service) || !svcKind && a.service != "" {
		return bad("-service: a service name for a service action only")
	}
	if *members != "" {
		if a.kind != "tree" || !membersRe.MatchString(*members) {
			return bad("-members: pid:start pairs for a tree only")
		}
		for _, m := range strings.Split(*members, ",") {
			p, s, _ := strings.Cut(m, ":")
			pn, err1 := strconv.Atoi(p)
			sn, err2 := strconv.ParseUint(s, 10, 64)
			if err1 != nil || err2 != nil {
				return bad("-members out of range")
			}
			a.members[procID{pn, sn}] = true
		}
	}
	if !filepath.IsAbs(*result) || !strings.EqualFold(filepath.Dir(*result), filepath.Clean(os.TempDir())) || !resultRe.MatchString(filepath.Base(*result)) {
		return bad("-result: not a usualsuspects-act-<random>.json in %TEMP%")
	}
	f, err := createResult(*result)
	if err != nil {
		return bad("-result: " + err.Error())
	}
	b, _ := json.Marshal(helperAct(winOps{}, a))
	_, err = f.Write(b)
	if err := errors.Join(err, f.Close()); err != nil {
		fmt.Fprintln(os.Stderr, "usualsuspects -act: writing the result: "+err.Error())
		return 1
	}
	return 0
}

// createResult creates p (O_EXCL) through a handle on its folder whose final path must be %TEMP% itself: the elevated
// %TEMP% comes from the user-writable HKCU\Environment, and a junction or redirect there is refused.
func createResult(p string) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(p))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	d, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(d.Fd()), &buf[0], uint32(len(buf)), 0)
	if err != nil || n >= uint32(len(buf)) {
		return nil, fmt.Errorf("GetFinalPathNameByHandle: %v", err)
	}
	if got := strings.TrimPrefix(windows.UTF16ToString(buf[:n]), `\\?\`); !strings.EqualFold(got, filepath.Clean(os.TempDir())) {
		return nil, fmt.Errorf("%%TEMP%% resolves to %s, not itself", got)
	}
	return root.OpenFile(filepath.Base(p), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// helperAct is the elevated side's whole decision, and the security boundary: it trusts the window for nothing but the
// identifiers in a. The process name comes from its own snapshot and every process's services from its own SCM read
// (none readable: refuse); act then re-checks identity on the handle and runs endReason, svcReason and the tree
// rules elevated; a tree's members are each checked for services and are only the requested ones still in the
// fresh tree, never one more.
func helperAct(o procOps, a helperArgs) actResult {
	snap, err := o.snapshot()
	if err != nil {
		return refuse("Process snapshot: " + err.Error())
	}
	i := slices.IndexFunc(snap, func(n procNode) bool { return n.PID == a.pid && n.Start == a.start })
	if i < 0 {
		return refuse(procLabel("The process", a.pid) + " has exited or its PID was reused; nothing was done.")
	}
	svcs, err := o.pidServices()
	if err != nil {
		return refuse("Can't read which services each process hosts, so nothing was done: " + err.Error())
	}
	t := actTarget{PID: a.pid, Start: a.start, Tech: snap[i].Name, Services: svcs[a.pid], Service: a.service}
	r := actRequest{Kind: a.kind, Target: t, Value: a.value}
	if a.kind == "tree" {
		fresh, why := treeMembers(o, t)
		if why != "" {
			return refuse(elevatedText(why))
		}
		for _, m := range fresh {
			for _, s := range svcs[m.PID] {
				if why := svcReason(o, s); why != "" {
					return refuse(procLabel(m.Name, m.PID) + " is in this tree. " + why)
				}
			}
		}
		for _, m := range fresh {
			if a.members[procID{m.PID, m.Start}] {
				r.Members = append(r.Members, m)
			}
		}
	}
	res := act(o, r)
	res.Text = elevatedText(res.Text)
	return res
}

// elevatedText words "verify" for the helper, where no further elevation is possible.
func elevatedText(s string) string {
	if s == "verify" {
		return "Windows did not let Usual Suspects check this process's protection even as administrator; nothing was done."
	}
	return s
}
