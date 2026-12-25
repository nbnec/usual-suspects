package main

import (
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The toast XML escapes title and body, stays well-formed, and gives both texts back unchanged.
func TestToastXMLEscapes(t *testing.T) {
	title, body := `a<b & "c"`, "x>y'\nz</text>"
	s := toastXML(title, body)
	if strings.Contains(s, "a<b") || strings.Contains(s, "z</text></text>") || strings.Contains(s, "& ") {
		t.Fatalf("raw markup in %q", s)
	}
	var doc struct {
		Binding struct {
			Template string   `xml:"template,attr"`
			Text     []string `xml:"text"`
		} `xml:"visual>binding"`
	}
	if err := xml.Unmarshal([]byte(s), &doc); err != nil {
		t.Fatalf("not well-formed: %v\n%s", err, s)
	}
	if doc.Binding.Template != "ToastGeneric" || len(doc.Binding.Text) != 2 || doc.Binding.Text[0] != title || doc.Binding.Text[1] != body {
		t.Fatalf("got %+v from %s", doc.Binding, s)
	}
}

// get_Setting: Enabled shows, and so does ERROR_NOT_FOUND (no settings entry yet); the user's own off switches are
// errToastDisabled; policy, manifest, unknown values and any other failed call are ordinary errors (balloon fallback).
func TestToastSettingMapping(t *testing.T) {
	for _, c := range []struct {
		v        int32
		hr       uint32
		ok, user bool
	}{
		{0, 0, true, false},
		{1, 0, false, true},
		{2, 0, false, true},
		{3, 0, false, false},
		{4, 0, false, false},
		{99, 0, false, false},
		{0, 0x80070490, true, false},  // ERROR_NOT_FOUND: setting unknown, Show decides
		{1, 0x80070490, true, false},  // the value is not read then
		{0, 0x80004005, false, false}, // any other failure
	} {
		err := toastSettingErr(c.v, c.hr)
		if (err == nil) != c.ok || errors.Is(err, errToastDisabled) != c.user {
			t.Errorf("setting %d hr 0x%08X: %v", c.v, c.hr, err)
		}
	}
	if err := toastSettingErr(0, 0x80004005); err == nil || !strings.Contains(err.Error(), "0x80004005") {
		t.Errorf("a failed get_Setting names its HRESULT: %v", err)
	}
}

// The IIDs, CLSID and property key as written equal the SDK header strings.
func TestToastIIDs(t *testing.T) {
	for want, g := range map[string]string{
		"{50AC103F-D235-4598-BBEF-98FE4D1A3AD4}": iidToastManagerStatics.String(),
		"{75927B93-03F3-41EC-91D3-6E5BAC1B38E7}": iidToastNotifier.String(),
		"{04124B20-82C6-4229-B109-FD9ED4662B53}": iidToastFactory.String(),
		"{6CD0E74E-EE65-4489-9EBF-CA43E87BA637}": iidXMLDocumentIO.String(),
		"{F7F3A506-1E87-42D6-BCFB-B8C809FA5494}": iidXMLDocument.String(),
		"{00021401-0000-0000-C000-000000000046}": clsidShellLink.String(),
		"{000214F9-0000-0000-C000-000000000046}": iidShellLinkW.String(),
		"{886D8EEB-8CF2-4446-8D02-CDBA1DBDCF99}": iidPropertyStore.String(),
		"{0000010B-0000-0000-C000-000000000046}": iidPersistFile.String(),
		"{9F4C2855-9F79-4B39-A8D0-E1D42DE1D5F3}": pkeyAppUserModelID.fmtid.String(),
	} {
		if g != want {
			t.Errorf("IID %s, want %s", g, want)
		}
	}
}

// fakeReg is the HKCU key and the Start-menu shortcut as two flags; tests never touch either.
type fakeReg struct{ key, lnk bool }

// fakeToastTest swaps registry, shortcut, toast and message box for fakes; lnkErr fails createShortcut.
func fakeToastTest(t *testing.T, toastErr, lnkErr error) (reg *fakeReg, shown *[][2]string, box *[]string) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	r, sh, bx := &fakeReg{}, [][2]string{}, []string{}
	ra, ua, cs, rs, tn, mb := registerAUMID, unregisterAUMID, createShortcut, removeShortcut, showToast, messageBox
	t.Cleanup(func() {
		registerAUMID, unregisterAUMID, createShortcut, removeShortcut, showToast, messageBox = ra, ua, cs, rs, tn, mb
	})
	registerAUMID = func(icon string) error {
		if icon != `C:\x\usualsuspects.ico` {
			t.Errorf("icon %q", icon)
		}
		r.key = true
		return nil
	}
	unregisterAUMID = func() error { r.key = false; return nil }
	createShortcut = func(exe string) error {
		if exe != `C:\x\usualsuspects.exe` {
			t.Errorf("shortcut target %q", exe)
		}
		if lnkErr != nil {
			return lnkErr
		}
		r.lnk = true
		return nil
	}
	removeShortcut = func() error { r.lnk = false; return nil }
	showToast = func(title, body string) error {
		if !r.key {
			t.Error("toast before the AUMID was registered")
		}
		sh = append(sh, [2]string{title, body})
		return toastErr
	}
	messageBox = func(text string, failed bool) {
		if !r.key && toastErr == nil {
			t.Error("key removed before the owner saw the box")
		}
		bx = append(bx, text)
	}
	return r, &sh, &bx
}

const testExe = `C:\x\usualsuspects.exe`

// -toast-test with the Windows-notification setting off leaves no key (the shortcut is the window's own and stays); on, both stay. One toast, one
// box, one result line.
func TestToastTestFlagLeavesNoKey(t *testing.T) {
	for _, on := range []bool{false, true} {
		reg, sh, box := fakeToastTest(t, nil, nil)
		if err := toastTestRun(on, testExe); err != nil {
			t.Fatalf("on=%v: %v", on, err)
		}
		if reg.key != on || !reg.lnk { // the shortcut is the window's own entry and stays
			t.Errorf("on=%v: key %v, shortcut %v left", on, reg.key, reg.lnk)
		}
		if len(*sh) != 1 || (*sh)[0] != [2]string{"Usual Suspects", "Test notification"} {
			t.Errorf("on=%v: toasts %v", on, *sh)
		}
		if len(*box) != 1 || !strings.HasPrefix((*box)[0], "Toast shown") || !strings.Contains((*box)[0], toastTestPath()) {
			t.Errorf("on=%v: box %v", on, *box)
		}
	}
	reg, _, box := fakeToastTest(t, errors.New("toast: Show failed (0x80070005)"), nil)
	if err := toastTestRun(false, testExe); err == nil || reg.key || !reg.lnk || len(*box) != 1 || !strings.Contains((*box)[0], "0x80070005") {
		t.Errorf("failed toast: err %v, reg %+v, box %v", err, *reg, *box)
	}
}

// registerToast creates the key and the shortcut, unregisterToast removes only the key; a shortcut failure is reported and the
// key is still written.
func TestToastRegisterBoth(t *testing.T) {
	reg, _, _ := fakeToastTest(t, nil, nil)
	if err := registerToast(testExe); err != nil || !reg.key || !reg.lnk {
		t.Fatalf("register: %v, %+v", err, *reg)
	}
	if err := unregisterToast(); err != nil || reg.key || !reg.lnk { // only the key goes
		t.Fatalf("unregister: %v, %+v", err, *reg)
	}
	reg, _, _ = fakeToastTest(t, nil, errors.New("toast: IPersistFile.Save failed (0x80070005)"))
	if err := registerToast(testExe); err == nil || !strings.Contains(err.Error(), "IPersistFile.Save") || !reg.key {
		t.Fatalf("shortcut failure: %v, %+v", err, *reg)
	}
}

// A shortcut failure still lets the toast run, and the box and the result line name it.
func TestToastTestShortcutFailure(t *testing.T) {
	_, sh, box := fakeToastTest(t, nil, errors.New("toast: IPersistFile.Save failed (0x80070005)"))
	err := toastTestRun(true, testExe)
	if err == nil || len(*sh) != 1 || len(*box) != 1 || !strings.Contains((*box)[0], "Setup problem: toast: IPersistFile.Save failed (0x80070005)") {
		t.Fatalf("err %v, toasts %v, box %v", err, *sh, *box)
	}
	b, rerr := os.ReadFile(toastTestPath())
	if rerr != nil || !strings.Contains(string(b), "setup: toast: IPersistFile.Save failed (0x80070005); shown") {
		t.Fatalf("result file %q, %v", b, rerr)
	}
}

// The result file is one line: the time and "shown" or the failed step with its HRESULT, never the toast's text.
func TestToastTestResultFile(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{{nil, " shown\n"}, {errors.New("toast: Show failed (0x80070005)"), " toast: Show failed (0x80070005)\n"}} {
		fakeToastTest(t, c.err, nil)
		toastTestRun(false, testExe)
		b, err := os.ReadFile(toastTestPath())
		s := string(b)
		if err != nil || !strings.HasSuffix(s, c.want) || strings.Count(s, "\n") != 1 || strings.Contains(s, "Test notification") {
			t.Fatalf("result %q, %v", s, err)
		}
		if _, err := time.Parse(time.RFC3339, s[:strings.IndexByte(s, ' ')]); err != nil {
			t.Fatalf("time in %q: %v", s, err)
		}
	}
}

// Every vtable slot used fits comObj's array (a slot past it panics on the first real call; the shortcut's are fakes in
// tests).
func TestToastSlotsFitVtable(t *testing.T) {
	n := len(comObj{}.vtbl)
	for _, s := range []int{slotQueryInterface, slotRelease, slotCreateToastNotifierWithId, slotShow, slotGetSetting, slotLoadXML,
		slotCreateToastNotification, slotSetWorkingDirectory, slotSetIconLocation, slotSetPath, slotSetValue, slotCommit, slotSave} {
		if s >= n {
			t.Errorf("slot %d >= vtable array %d", s, n)
		}
	}
}

// -toast-test keeps the key and shortcut when the settings file exists but cannot be read (torn, or held by AV), as
// startToast does: its defaults say "off" without being the user's choice. A readable "off" and no file remove both.
func TestToastTestUnreadableSettingsKeepsKey(t *testing.T) {
	ro := settingsReadOnly
	t.Cleanup(func() { settingsReadOnly = ro })
	for _, c := range []struct {
		name string
		file string // "" no file
		hold bool
		keep bool
	}{
		{"torn", `{"os_notify":true,"tab`, false, true},
		{"held", `{"os_notify":true}`, true, true},
		{"readable off", `{"os_notify":false}`, false, false},
		{"no file", "", false, false},
	} {
		reg, _, _ := fakeToastTest(t, nil, nil)
		registerAUMID = func(string) error { reg.key = true; return nil } // toastTestMain registers the test binary
		createShortcut = func(string) error { reg.lnk = true; return nil }
		if c.file != "" {
			os.MkdirAll(filepath.Dir(settingsPath()), 0o755)
			os.WriteFile(settingsPath(), []byte(c.file), 0o644)
		}
		release := func() {}
		if c.hold {
			release = holdFile(t, settingsPath(), 0)
		}
		toastTestMain()
		release()
		if reg.key != c.keep || !reg.lnk {
			t.Errorf("%s: key %v, shortcut %v; want key %v, shortcut kept", c.name, reg.key, reg.lnk, c.keep)
		}
		if b, _ := os.ReadFile(settingsPath()); string(b) != c.file {
			t.Errorf("%s: settings file now %q", c.name, b)
		}
	}
}
