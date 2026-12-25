package main

import (
	"os"
	"strings"
	"testing"
)

// Unregistering removes only the HKCU key, never the Start-menu shortcut.
func TestUnregisterKeepsShortcut(t *testing.T) {
	reg, _, _ := fakeToastTest(t, nil, nil)
	registerToast(testExe)
	removed := 0
	removeShortcut = func() error { removed++; return nil }
	if err := unregisterToast(); err != nil || reg.key || removed != 0 {
		t.Fatalf("err %v, key %v, removeShortcut calls %d", err, reg.key, removed)
	}
}

// A live start writes the shortcut for the running exe once, whatever os_notify says; -shot and -demo write none.
func TestShortcutMadeAtStartWithNotifyOff(t *testing.T) {
	f, _ := newToastFakes(t)
	u := &ui{settings: &settings{OSNotify: false}, notify: newNotifier("", (&sink{}).write)}
	u.startToast(false, false)
	toastRegWG.Wait()
	if exe, _ := os.Executable(); f.lnks != 1 || f.exe != exe {
		t.Fatalf("shortcut calls %d at %q", f.lnks, f.exe)
	}
	for _, c := range [][2]bool{{true, false}, {false, true}} {
		f, _ := newToastFakes(t)
		u := &ui{settings: &settings{OSNotify: false}, notify: newNotifier("", (&sink{}).write)}
		u.startToast(c[0], c[1])
		toastRegWG.Wait()
		if f.lnks != 0 {
			t.Errorf("shot %v demo %v: %d shortcut calls", c[0], c[1], f.lnks)
		}
	}
}

// The UAC helper is the installed window itself; the stale text names no folder of the owner and no old flag.
func TestActHelperIsInstalledWindow(t *testing.T) {
	if !strings.HasPrefix(actHelper, ProgramDir) || !strings.HasSuffix(actHelper, `\usualsuspects.exe`) {
		t.Errorf("actHelper %q", actHelper)
	}
	if strings.Contains(staleText, `D:\`) || strings.Contains(staleText, "-WindowAct") {
		t.Errorf("staleText %q", staleText)
	}
}
