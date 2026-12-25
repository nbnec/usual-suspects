package main

import (
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// toastFakes swaps the toast, the balloon, the registry and the shortcut for recorders, with the window open (mainHWND
// 1), a fresh log dedup and stderr captured; logs() gives the stderr lines written so far.
type toastFakes struct {
	mu                sync.Mutex
	toasts, balloons  [][2]string
	toastErr          error
	key, lnk          bool
	lnks              int // createShortcut calls
	registers, unregs int
	exe               string
}

func newToastFakes(t *testing.T) (*toastFakes, func() []string) {
	t.Helper()
	f := &toastFakes{}
	st, sn, ra, ua, cs, rs, h, seen := showToast, shellNotify, registerAUMID, unregisterAUMID, createShortcut, removeShortcut, mainHWND.Load(), toastSeen
	t.Cleanup(func() {
		showToast, shellNotify, registerAUMID, unregisterAUMID, createShortcut, removeShortcut, toastSeen = st, sn, ra, ua, cs, rs, seen
		mainHWND.Store(h)
	})
	toastSeen = new(sync.Map)
	mainHWND.Store(1)
	showToast = func(title, body string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.toasts = append(f.toasts, [2]string{title, body})
		return f.toastErr
	}
	shellNotify = func(msg uintptr, d *notifyIconData) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		if msg == nimAdd {
			f.balloons = append(f.balloons, [2]string{"", ""})
		}
		return true
	}
	registerAUMID = func(string) error { f.mu.Lock(); f.key = true; f.registers++; f.mu.Unlock(); return nil }
	unregisterAUMID = func() error { f.mu.Lock(); f.key = false; f.unregs++; f.mu.Unlock(); return nil }
	createShortcut = func(exe string) error { f.mu.Lock(); f.lnk, f.exe = true, exe; f.lnks++; f.mu.Unlock(); return nil }
	removeShortcut = func() error { f.mu.Lock(); f.lnk = false; f.mu.Unlock(); return nil }

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	var out strings.Builder
	done := make(chan struct{})
	go func() { io.Copy(&out, r); close(done) }()
	var once sync.Once
	stop := func() { once.Do(func() { os.Stderr = old; w.Close(); <-done }) }
	t.Cleanup(stop)
	t.Cleanup(osNoteClear) // runs before the fakes are restored: no balloon's 10-s delete reaches the real shell
	return f, func() []string {
		stop()
		return strings.FieldsFunc(out.String(), func(r rune) bool { return r == '\n' })
	}
}

func (f *toastFakes) counts() (toasts, balloons int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.toasts), len(f.balloons)
}

const flagTitle, flagBody = "Usual Suspects · This computer flag", "◆ Critical disk D: 4 % free"

// With the window open the notifier's show uses the toast, with the flag text, and no balloon.
func TestToastUsedWhenOn(t *testing.T) {
	f, logs := newToastFakes(t)
	if err := notifyShow(flagTitle, flagBody); err != nil {
		t.Fatal(err)
	}
	if n, b := f.counts(); n != 1 || b != 0 || f.toasts[0] != [2]string{flagTitle, flagBody} {
		t.Fatalf("toasts %v, balloons %d", f.toasts, b)
	}
	if l := logs(); len(l) != 0 {
		t.Errorf("logged %q", l)
	}
}

// Any other toast error (a failed step, an STA thread) shows the balloon and returns nil; one stderr line per distinct
// step and HRESULT, never the toast's text.
func TestToastFallsBack(t *testing.T) {
	f, logs := newToastFakes(t)
	for _, e := range []string{"toast: Show failed (0x80070005)", "toast: Show failed (0x80070005)",
		"toast: thread already in an STA (0x80010106)", "toast: Show failed (0x80070005)"} {
		f.mu.Lock()
		f.toastErr = errors.New(e)
		f.mu.Unlock()
		if err := notifyShow(flagTitle, flagBody); err != nil {
			t.Fatalf("%s: %v", e, err)
		}
	}
	if n, b := f.counts(); n != 4 || b != 4 {
		t.Fatalf("toasts %d, balloons %d, want 4 and 4", n, b)
	}
	l := logs()
	if len(l) != 2 || !strings.Contains(l[0], "0x80070005") || !strings.Contains(l[1], "0x80010106") {
		t.Fatalf("log %q, want one line per HRESULT", l)
	}
	for _, s := range l {
		if strings.Contains(s, "disk D") || strings.Contains(s, "Critical") {
			t.Errorf("toast text in the log: %q", s)
		}
	}
}

// Windows notifications turned off by the user: nothing is shown (no toast, no balloon), nil, one stderr line.
func TestToastRespectsOSSetting(t *testing.T) {
	f, logs := newToastFakes(t)
	f.toastErr = errToastDisabled
	for range 3 {
		if err := notifyShow(flagTitle, flagBody); err != nil {
			t.Fatal(err)
		}
	}
	if _, b := f.counts(); b != 0 {
		t.Fatalf("%d balloons", b)
	}
	if l := logs(); len(l) != 1 {
		t.Fatalf("log %q, want one line", l)
	}
}

// Through the notifier with no alerts folder: a balloon fallback and a user-disabled toast both count as sent, so the
// flag is not retried a minute later.
func TestShowReturnsNilAfterFallback(t *testing.T) {
	for _, e := range []error{errors.New("toast: Show failed (0x80070005)"), errToastDisabled} {
		f, _ := newToastFakes(t)
		f.toastErr = e
		n := newNotifier("", (&sink{}).write)
		if n.show == nil {
			t.Fatal("no show")
		}
		n.setOS(true)
		for i := range 5 {
			n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(time.Duration(i*61)*time.Second), "15:04", false)
			n.wait()
		}
		n.mu.Lock()
		_, retry := n.retry[critFlag().ID]
		n.mu.Unlock()
		if c, _ := f.counts(); c != 1 || retry {
			t.Errorf("%v: %d toasts tried, retry set %v; want 1 and no retry", e, c, retry)
		}
	}
}

// The window gone (mainHWND 0): no toast, no balloon, an error.
func TestNoToastAfterClose(t *testing.T) {
	f, _ := newToastFakes(t)
	mainHWND.Store(0)
	if err := notifyShow(flagTitle, flagBody); err == nil {
		t.Fatal("shown after close")
	}
	if n, b := f.counts(); n != 0 || b != 0 {
		t.Fatalf("toasts %d, balloons %d", n, b)
	}
}

// The live window registers when the setting turns on (at the running exe) and removes the key (not the shortcut) when it
// turns off; a quick on-off ends unregistered.
func TestToastSettingOffUnregisters(t *testing.T) {
	f, _ := newToastFakes(t)
	u := &ui{settings: &settings{}, notify: newNotifier("", (&sink{}).write)}
	u.startToast(false, false) // live, setting off: removes leftovers
	toastRegWG.Wait()
	u.setOSNotify(true)
	toastRegWG.Wait()
	exe, _ := os.Executable()
	if !f.key || !f.lnk || f.exe != exe {
		t.Fatalf("on: key %v, shortcut %v at %q", f.key, f.lnk, f.exe)
	}
	u.setOSNotify(false)
	toastRegWG.Wait()
	if f.key || !f.lnk { // off removes the key only; the shortcut is the window's Start-menu entry
		t.Fatalf("off: key %v, shortcut %v", f.key, f.lnk)
	}
	u.setOSNotify(true)
	u.setOSNotify(false)
	toastRegWG.Wait()
	if f.key || !f.lnk {
		t.Fatalf("on-off: key %v, shortcut %v", f.key, f.lnk)
	}
}

// -shot and -demo never touch the registry or the Start menu, at startup or on the switch; the live window registers at
// startup when the setting is on (re-pointing the shortcut at the running exe).
func TestNoRegistryInShotOrDemo(t *testing.T) {
	for _, on := range []bool{true, false} { // settings not saved (unreadable file, defaults): the user's key and entry stay
		f, _ := newToastFakes(t)
		u := &ui{settings: &settings{OSNotify: on, noSave: true}, notify: newNotifier("", (&sink{}).write)}
		u.startToast(false, false)
		u.setOSNotify(!on)
		toastRegWG.Wait()
		if f.registers+f.unregs != 0 || f.lnk {
			t.Errorf("noSave, on %v: %d registers, %d unregisters, shortcut %v", on, f.registers, f.unregs, f.lnk)
		}
	}
	for _, c := range [][2]bool{{true, false}, {false, true}} {
		f, _ := newToastFakes(t)
		u := &ui{settings: &settings{OSNotify: true}, notify: newNotifier("", (&sink{}).write)}
		u.startToast(c[0], c[1])
		u.setOSNotify(false)
		u.setOSNotify(true)
		toastRegWG.Wait()
		if f.registers+f.unregs != 0 || f.lnk {
			t.Errorf("shot %v demo %v: %d registers, %d unregisters, shortcut %v", c[0], c[1], f.registers, f.unregs, f.lnk)
		}
	}
	f, _ := newToastFakes(t)
	u := &ui{settings: &settings{OSNotify: true}, notify: newNotifier("", (&sink{}).write)}
	u.startToast(false, false)
	toastRegWG.Wait()
	if exe, _ := os.Executable(); !f.key || !f.lnk || f.exe != exe {
		t.Fatalf("live start: key %v, shortcut %v at %q", f.key, f.lnk, f.exe)
	}
}

// -toast-test writes its result file before it registers anything, so a run that stops later still leaves a line.
func TestToastTestStartedLine(t *testing.T) {
	fakeToastTest(t, nil, nil)
	ra := registerAUMID
	registerAUMID = func(icon string) error {
		if b, err := os.ReadFile(toastTestPath()); err != nil || !strings.HasSuffix(string(b), " started\n") {
			t.Errorf("before registering: %q, %v", b, err)
		}
		return ra(icon)
	}
	if err := toastTestRun(false, testExe); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(toastTestPath()); !strings.HasSuffix(string(b), " shown\n") || strings.Count(string(b), "\n") != 1 {
		t.Fatalf("final %q", b)
	}
}

// The caption under the Windows-notification switch says what is shown and when nothing is.
func TestToastCaption(t *testing.T) {
	u, _ := flagsUI(t, flagSettings{})
	for _, l := range []string{"Shown as a Windows notification that stays in the notification centre.",
		"If Windows notifications are off for Usual Suspects, nothing is shown."} {
		if !slices.Contains(u.stg.drawn, l) {
			t.Errorf("caption %q not drawn", l)
		}
	}
}
