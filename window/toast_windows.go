// Windows toast notifications: a WinRT ToastGeneric toast for the AppUserModelID usualsuspects.window, which is
// registered under HKCU (name, icon) and by a per-user Start-menu shortcut carrying it (without the shortcut Windows
// showed no toast for the unpackaged exe), so its toasts show and stay in Notification Center (the legacy balloon,
// osnote_windows.go, does not stay). Pure Go through combase.dll and ole32.dll; IIDs and vtable slots are from the
// Windows SDK 10.0.22621.0 headers (winrt/windows.ui.notifications.h, winrt/windows.data.xml.dom.h, um/ShObjIdl_core.h,
// um/propsys.h, um/ObjIdl.h, um/propkey.h).
package main

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	combase                    = windows.NewLazySystemDLL("combase.dll")
	procRoInitialize           = combase.NewProc("RoInitialize")
	procRoUninitialize         = combase.NewProc("RoUninitialize")
	procRoGetActivationFactory = combase.NewProc("RoGetActivationFactory")
	procRoActivateInstance     = combase.NewProc("RoActivateInstance")
	procWindowsCreateString    = combase.NewProc("WindowsCreateString")
	procWindowsDeleteString    = combase.NewProc("WindowsDeleteString")
	procMessageBoxW            = user32.NewProc("MessageBoxW")
)

var (
	// IToastNotificationManagerStatics, windows.ui.notifications.h:6206
	iidToastManagerStatics = windows.GUID{Data1: 0x50ac103f, Data2: 0xd235, Data3: 0x4598, Data4: [8]byte{0xbb, 0xef, 0x98, 0xfe, 0x4d, 0x1a, 0x3a, 0xd4}}
	// IToastNotifier, windows.ui.notifications.h:6362
	iidToastNotifier = windows.GUID{Data1: 0x75927b93, Data2: 0x03f3, Data3: 0x41ec, Data4: [8]byte{0x91, 0xd3, 0x6e, 0x5b, 0xac, 0x1b, 0x38, 0xe7}}
	// IToastNotificationFactory, windows.ui.notifications.h:5864
	iidToastFactory = windows.GUID{Data1: 0x04124b20, Data2: 0x82c6, Data3: 0x4229, Data4: [8]byte{0xb1, 0x09, 0xfd, 0x9e, 0xd4, 0x66, 0x2b, 0x53}}
	// IXmlDocumentIO, windows.data.xml.dom.h:1384
	iidXMLDocumentIO = windows.GUID{Data1: 0x6cd0e74e, Data2: 0xee65, Data3: 0x4489, Data4: [8]byte{0x9e, 0xbf, 0xca, 0x43, 0xe8, 0x7b, 0xa6, 0x37}}
	// IXmlDocument, windows.data.xml.dom.h:1242
	iidXMLDocument = windows.GUID{Data1: 0xf7f3a506, Data2: 0x1e87, Data3: 0x42d6, Data4: [8]byte{0xbc, 0xfb, 0xb8, 0xc8, 0x09, 0xfa, 0x54, 0x94}}
)

// Vtable slots: IUnknown 0-2, IInspectable 3-5, then the interface's own methods in header order (the C Vtbl structs).
const (
	slotQueryInterface            = 0
	slotRelease                   = 2
	slotCreateToastNotifierWithId = 7 // IToastNotificationManagerStatics: CreateToastNotifier 6, CreateToastNotifierWithId 7
	slotShow                      = 6 // IToastNotifier: Show 6, Hide 7, get_Setting 8
	slotGetSetting                = 8
	slotLoadXML                   = 6 // IXmlDocumentIO
	slotCreateToastNotification   = 6 // IToastNotificationFactory
)

// comObj is a COM/WinRT interface pointer: its first word is the vtable. The array type only bounds the index (up to
// IShellLinkW.SetPath, slot 20; TestToastSlotsFitVtable); only the slots used are read.
type comObj struct{ vtbl *[32]uintptr }

// call invokes vtable slot n with the object as the first argument; the error names the step and the HRESULT only.
// uintptrescapes (as LazyProc.Call): out-param pointers passed as uintptr are moved to the heap, so a stack copy
// before the syscall cannot leave them stale (unsafe.Pointer rule 4 covers only syscall.Syscall* itself).
//
//go:uintptrescapes
func (o *comObj) call(step string, n int, args ...uintptr) error {
	hr, _, _ := syscall.SyscallN(o.vtbl[n], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return hrErr(step, hr)
}

func (o *comObj) release() {
	if o != nil {
		syscall.SyscallN(o.vtbl[slotRelease], uintptr(unsafe.Pointer(o)))
	}
}

func (o *comObj) query(iid *windows.GUID) (*comObj, error) {
	var p *comObj
	err := o.call("QueryInterface", slotQueryInterface, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&p)))
	return p, err
}

func hrErr(step string, hr uintptr) error {
	if int32(hr) < 0 {
		return fmt.Errorf("toast: %s failed (0x%08X)", step, uint32(hr))
	}
	return nil
}

// hstring makes an HSTRING; the caller frees it with WindowsDeleteString.
func hstring(s string) (uintptr, error) {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	var h uintptr
	hr, _, _ := procWindowsCreateString.Call(uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&h)))
	return h, hrErr("WindowsCreateString", hr)
}

// withHString passes an HSTRING of s to f and frees it after.
func withHString(s string, f func(h uintptr) error) error {
	h, err := hstring(s)
	if err != nil {
		return err
	}
	defer procWindowsDeleteString.Call(h)
	return f(h)
}

func activationFactory(class string, iid *windows.GUID) (*comObj, error) {
	var p *comObj
	err := withHString(class, func(h uintptr) error {
		hr, _, _ := procRoGetActivationFactory.Call(h, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&p)))
		return hrErr("RoGetActivationFactory", hr)
	})
	return p, err
}

// errToastDisabled: the user turned notifications off for Usual Suspects or for all apps; nothing is shown (no balloon).
var errToastDisabled = errors.New("Windows notifications are off (for Usual Suspects or for all apps)")

// toastSettingErr maps IToastNotifier.get_Setting (NotificationSetting, windows.ui.notifications.h:2890-2894) and its
// HRESULT: Enabled shows; DisabledForApplication/DisabledForUser are the user's choice; policy, manifest, an unknown
// value or a failed call are ordinary errors, so the caller falls back to the balloon. ERROR_NOT_FOUND (seen for the
// fresh registry-only AUMID) means "setting unknown": Show decides.
func toastSettingErr(v int32, hr uint32) error {
	const errorNotFound = 0x80070490
	if hr == errorNotFound {
		return nil
	}
	if err := hrErr("get_Setting", uintptr(hr)); err != nil {
		return err
	}
	switch v {
	case 0:
		return nil
	case 1, 2:
		return errToastDisabled
	}
	return fmt.Errorf("toast: notifications blocked (setting %d)", v)
}

// toastXML is a ToastGeneric toast with title and body, both escaped.
func toastXML(title, body string) string {
	var b strings.Builder
	b.WriteString(`<toast><visual><binding template="ToastGeneric"><text>`)
	xml.EscapeText(&b, []byte(title))
	b.WriteString(`</text><text>`)
	xml.EscapeText(&b, []byte(body))
	b.WriteString(`</text></binding></visual></toast>`)
	return b.String()
}

// toastNotify shows one toast for ToastAUMID. Blocking; called off the UI goroutine. WinRT runs on this locked thread
// in the MTA (no message pump needed).
func toastNotify(title, body string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const rpcEChangedMode = 0x80010106
	hr, _, _ := procRoInitialize.Call(1) // RO_INIT_MULTITHREADED
	switch uint32(hr) {
	case 0, 1: // S_OK, S_FALSE: ours to balance; deferred first so it runs after every Release and string free
		defer procRoUninitialize.Call()
	case rpcEChangedMode:
		return errors.New("toast: thread already in an STA (0x80010106)")
	default:
		return hrErr("RoInitialize", hr)
	}

	mgr, err := activationFactory("Windows.UI.Notifications.ToastNotificationManager", &iidToastManagerStatics)
	if err != nil {
		return err
	}
	defer mgr.release()
	var notifier *comObj
	if err := withHString(ToastAUMID, func(h uintptr) error {
		return mgr.call("CreateToastNotifierWithId", slotCreateToastNotifierWithId, h, uintptr(unsafe.Pointer(&notifier)))
	}); err != nil {
		return err
	}
	defer notifier.release()
	var setting int32
	shr, _, _ := syscall.SyscallN(notifier.vtbl[slotGetSetting], uintptr(unsafe.Pointer(notifier)), uintptr(unsafe.Pointer(&setting)))
	if err := toastSettingErr(setting, uint32(shr)); err != nil {
		return err
	}

	var insp *comObj
	if err := withHString("Windows.Data.Xml.Dom.XmlDocument", func(h uintptr) error {
		hr, _, _ := procRoActivateInstance.Call(h, uintptr(unsafe.Pointer(&insp)))
		return hrErr("RoActivateInstance", hr)
	}); err != nil {
		return err
	}
	defer insp.release()
	xio, err := insp.query(&iidXMLDocumentIO)
	if err != nil {
		return err
	}
	defer xio.release()
	if err := withHString(toastXML(title, body), func(h uintptr) error {
		return xio.call("LoadXml", slotLoadXML, h)
	}); err != nil {
		return err
	}
	doc, err := insp.query(&iidXMLDocument)
	if err != nil {
		return err
	}
	defer doc.release()

	fac, err := activationFactory("Windows.UI.Notifications.ToastNotification", &iidToastFactory)
	if err != nil {
		return err
	}
	defer fac.release()
	var toast *comObj
	if err := fac.call("CreateToastNotification", slotCreateToastNotification, uintptr(unsafe.Pointer(doc)), uintptr(unsafe.Pointer(&toast))); err != nil {
		return err
	}
	defer toast.release()
	return notifier.call("Show", slotShow, uintptr(unsafe.Pointer(toast)))
}

const aumidKey = `Software\Classes\AppUserModelId\` + ToastAUMID

// registerAUMID and unregisterAUMID write and remove the HKCU key that gives ToastAUMID its name and icon (HKCU only,
// never elevated); variables so tests never touch the real registry (TestMain).
var (
	registerAUMID = func(iconPath string) error {
		k, _, err := registry.CreateKey(registry.CURRENT_USER, aumidKey, registry.SET_VALUE)
		if err != nil {
			return err
		}
		defer k.Close()
		if err := k.SetStringValue("DisplayName", ProductName); err != nil {
			return err
		}
		return k.SetStringValue("IconUri", iconPath)
	}
	unregisterAUMID = func() error { // an absent key is fine
		if err := registry.DeleteKey(registry.CURRENT_USER, aumidKey); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
)

var (
	ole32                = windows.NewLazySystemDLL("ole32.dll")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")

	// CLSID_ShellLink, um/ShObjIdl_core.h:28845
	clsidShellLink = windows.GUID{Data1: 0x00021401, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	// IShellLinkW, um/ShObjIdl_core.h:12534
	iidShellLinkW = windows.GUID{Data1: 0x000214f9, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	// IPropertyStore, um/propsys.h:516
	iidPropertyStore = windows.GUID{Data1: 0x886d8eeb, Data2: 0x8cf2, Data3: 0x4446, Data4: [8]byte{0x8d, 0x02, 0xcd, 0xba, 0x1d, 0xbd, 0xcf, 0x99}}
	// IPersistFile, um/ObjIdl.h:11075
	iidPersistFile = windows.GUID{Data1: 0x0000010b, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	// PKEY_AppUserModel_ID (System.AppUserModel.ID), um/propkey.h:8327
	pkeyAppUserModelID = struct {
		fmtid windows.GUID
		pid   uint32
	}{windows.GUID{Data1: 0x9f4c2855, Data2: 0x9f79, Data3: 0x4b39, Data4: [8]byte{0xa8, 0xd0, 0xe1, 0xd4, 0x2d, 0xe1, 0xd5, 0xf3}}, 5}
)

// Vtable slots from the C Vtbl structs: IShellLinkW (um/ShObjIdl_core.h:12608) SetWorkingDirectory 9 (:12663),
// SetIconLocation 17 (:12706), SetPath 20 (:12724); IPropertyStore (um/propsys.h:542) SetValue 6 (:579), Commit 7
// (:585); IPersistFile (um/ObjIdl.h:11100) Save 6 (:11135).
const (
	slotSetWorkingDirectory = 9
	slotSetIconLocation     = 17
	slotSetPath             = 20
	slotSetValue            = 6
	slotCommit              = 7
	slotSave                = 6
)

// propVariantStr is a PROPVARIANT holding VT_LPWSTR (24 bytes on amd64: vt, three reserved words, the union).
type propVariantStr struct {
	vt      uint16
	_, _, _ uint16
	val     *uint16
	_       uintptr
}

// shortcutPath is Usual Suspects.lnk in the user's Start-menu Programs folder.
func shortcutPath() (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_Programs, 0)
	return filepath.Join(dir, "Usual Suspects.lnk"), err
}

// createShortcut and removeShortcut write and remove the per-user Start-menu shortcut to the window exe that carries
// System.AppUserModel.ID = ToastAUMID: Windows accepts toasts for an unpackaged app's AUMID only with such a shortcut
// (a run with the registry key alone showed none). Variables so tests never touch the Start menu.
var (
	createShortcut = func(exePath string) error {
		lnk, err := shortcutPath()
		if err != nil {
			return err
		}
		return inSTA(func() error {
			var sl *comObj
			hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidShellLink)), 0, windows.CLSCTX_INPROC_SERVER,
				uintptr(unsafe.Pointer(&iidShellLinkW)), uintptr(unsafe.Pointer(&sl)))
			if err := hrErr("CoCreateInstance(ShellLink)", hr); err != nil {
				return err
			}
			defer sl.release()
			dir := filepath.Dir(exePath)
			exe, err1 := windows.UTF16PtrFromString(exePath)
			wd, err2 := windows.UTF16PtrFromString(dir)
			ico, err3 := windows.UTF16PtrFromString(filepath.Join(dir, "usualsuspects.ico"))
			id, err4 := windows.UTF16PtrFromString(ToastAUMID)
			at, err5 := windows.UTF16PtrFromString(lnk)
			if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
				return err
			}
			if err := sl.call("SetPath", slotSetPath, uintptr(unsafe.Pointer(exe))); err != nil {
				return err
			}
			if err := sl.call("SetWorkingDirectory", slotSetWorkingDirectory, uintptr(unsafe.Pointer(wd))); err != nil {
				return err
			}
			if err := sl.call("SetIconLocation", slotSetIconLocation, uintptr(unsafe.Pointer(ico)), 0); err != nil {
				return err
			}
			ps, err := sl.query(&iidPropertyStore)
			if err != nil {
				return err
			}
			defer ps.release()
			pv := propVariantStr{vt: 31, val: id} // VT_LPWSTR, shared/wtypes.h:865
			if err := ps.call("SetValue", slotSetValue, uintptr(unsafe.Pointer(&pkeyAppUserModelID)), uintptr(unsafe.Pointer(&pv))); err != nil {
				return err
			}
			if err := ps.call("Commit", slotCommit); err != nil {
				return err
			}
			pf, err := sl.query(&iidPersistFile)
			if err != nil {
				return err
			}
			defer pf.release()
			return pf.call("IPersistFile.Save", slotSave, uintptr(unsafe.Pointer(at)), 1)
		})
	}
	removeShortcut = func() error {
		lnk, err := shortcutPath()
		if err != nil {
			return err
		}
		if err := os.Remove(lnk); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
)

// registerToast gives ToastAUMID its HKCU key (name, icon) and its Start-menu shortcut; both are tried, and the errors
// joined. unregisterToast removes only the key: the shortcut is the window's own Start-menu entry (startupIdentity).
func registerToast(exePath string) error {
	return errors.Join(registerAUMID(filepath.Join(filepath.Dir(exePath), "usualsuspects.ico")), createShortcut(exePath))
}

func unregisterToast() error { return unregisterAUMID() }

// oneLine joins a multi-error's lines.
func oneLine(err error) string { return strings.ReplaceAll(err.Error(), "\n", "; ") }

// The -toast-test toast and message box; variables so tests show neither.
var (
	showToast  = toastNotify
	messageBox = func(text string, failed bool) {
		const mbIconError, mbIconInfo, mbSetForeground = 0x10, 0x40, 0x10000
		flags := uintptr(mbIconInfo | mbSetForeground)
		if failed {
			flags = mbIconError | mbSetForeground
		}
		t, _ := windows.UTF16PtrFromString(text)
		c, _ := windows.UTF16PtrFromString("Usual Suspects toast test")
		procMessageBoxW.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), flags)
	}
)

// toastTestPath is where -toast-test writes its one-line result (the box's text can be lost).
func toastTestPath() string { return filepath.Join(filepath.Dir(settingsPath()), "toast-test.txt") }

// toastTestRun is -toast-test: write a "started" result line, register (key and shortcut), show one test toast (no
// window gate) even when a setup step failed, overwrite the result line, report in a message box, and remove both again
// when the Windows-notification setting is off. The box is shown before the removal, so the user can check Notification
// Center while they still name the toast. The result names steps and HRESULTs only, never the toast's text.
func toastTestRun(osNotifyOn bool, exePath string) error {
	p := toastTestPath()
	werr := os.MkdirAll(filepath.Dir(p), 0o755)
	if werr == nil { // first: a run that stops later still leaves a line
		werr = os.WriteFile(p, []byte(time.Now().Format(time.RFC3339)+" started\n"), 0o644)
	}
	setupErr := registerToast(exePath)
	err := showToast(ProductName, "Test notification")
	result, box := "shown", "Toast shown. Check Notification Center before closing this box."
	if err != nil {
		result, box = oneLine(err), "Toast not shown: "+oneLine(err)
	}
	if setupErr != nil {
		result = "setup: " + oneLine(setupErr) + "; " + result
		box += "\n\nSetup problem: " + oneLine(setupErr)
	}
	if werr == nil {
		werr = os.WriteFile(p, []byte(time.Now().Format(time.RFC3339)+" "+result+"\n"), 0o644)
	}
	if werr != nil {
		box += "\n\nResult not written: " + werr.Error()
	} else {
		box += "\n\nResult written to " + p
	}
	messageBox(box, err != nil || setupErr != nil)
	var uerr error
	if !osNotifyOn {
		uerr = unregisterToast()
	}
	return errors.Join(setupErr, err, uerr)
}

// toastTestMain reads os_notify without changing the settings file, runs the test and gives the exit code. An unreadable
// file keeps the key and shortcut afterwards, as startToast does.
func toastTestMain() int {
	settingsReadOnly = true
	exe, err := os.Executable()
	if err == nil {
		s := loadSettings()
		err = toastTestRun(s.OSNotify || s.unread, exe) // unread: the defaults' "off" is not the user's choice
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "toast-test:", oneLine(err)) // steps and HRESULTs only, never a toast body
		return 1
	}
	return 0
}

// toastRegMu orders the registration runs; toastRegWG lets tests wait for them.
var (
	toastRegMu sync.Mutex
	toastRegWG sync.WaitGroup
)

// startToast makes the live window (not -shot or -demo) follow the Windows-notification setting with the toast
// registration, and applies it now: on re-points the shortcut at this exe (re-creating overwrites), off removes leftovers.
// Not when the settings are not saved (noSave: an unreadable file gave defaults), which would remove the user's key.
func (u *ui) startToast(shot, demo bool) {
	if shot || demo || u.settings.noSave {
		return
	}
	u.toastReg = true
	startupIdentity()
	u.syncToastReg()
}

// startupIdentity runs on every live start, whatever os_notify says: it (re)writes the per-user Start-menu shortcut for the
// running exe. A failure is logged and never stops the window. Off the UI goroutine (COM STA); the lock is taken here, before
// syncToastReg's goroutine can take it, so this finishes first.
func startupIdentity() {
	toastRegWG.Add(1)
	toastRegMu.Lock()
	go func() {
		defer toastRegWG.Done()
		defer toastRegMu.Unlock()
		exe, err := os.Executable()
		if err == nil {
			err = createShortcut(exe)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "toast registration:", oneLine(err)) // steps and HRESULTs only
		}
	}()
}

// syncToastReg registers (setting on) or unregisters (off) off the UI goroutine: the shortcut is COM on its own STA
// thread. The runs are serialised and each applies the setting as it is when it runs, so quick switching ends right.
func (u *ui) syncToastReg() {
	if !u.toastReg {
		return
	}
	toastRegWG.Add(1)
	go func() {
		defer toastRegWG.Done()
		toastRegMu.Lock()
		defer toastRegMu.Unlock()
		u.settings.mu.Lock()
		on := u.settings.OSNotify
		u.settings.mu.Unlock()
		var err error
		if !on {
			err = unregisterToast()
		} else if exe, e := os.Executable(); e != nil {
			err = e
		} else {
			err = registerToast(exe)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "toast registration:", oneLine(err)) // steps and HRESULTs only
		}
	}()
}
