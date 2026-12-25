package main

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"gioui.org/io/event"
	"gioui.org/io/key"
)

// shown records what the notifier would show as Windows notifications; tests never show a real one.
type shown struct {
	mu   sync.Mutex
	list [][2]string
}

func (s *shown) show(title, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, [2]string{title, body})
	return nil
}

func (s *shown) all() [][2]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][2]string(nil), s.list...)
}

// osNotifier is a notifier with the Windows notification on through the fake.
func osNotifier(dir string, w func(string, []byte) error) (*notifier, *shown) {
	sh := &shown{}
	n := newNotifier(dir, w)
	n.show = sh.show
	n.setOS(true)
	return n, sh
}

// With no alerts folder the Windows notification alone goes out, titled and carrying the flag line; recovery too.
func TestOSNotifyWithoutAlertsFolder(t *testing.T) {
	s := &sink{}
	n, sh := osNotifier("", s.write)
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0, "15:04", false)
	n.wait()
	got := sh.all()
	if s.count() != 0 || len(got) != 1 || got[0][0] != "Usual Suspects · This computer flag" || got[0][1] != "◆ Critical disk D: 4 % free" {
		t.Fatalf("files %d, shown %q", s.count(), got)
	}
	for i := range 300 { // gone long enough: the recovery
		n.update(tabLocal, nil, flagSettings{}, t0.Add(time.Hour+time.Duration(i)*time.Second), "15:04", false)
	}
	n.wait()
	if got = sh.all(); len(got) != 2 || !strings.Contains(got[1][1], "disk D: 4 % free") || !strings.HasPrefix(got[1][1], "Recovered") {
		t.Fatalf("after the clear: %q", got)
	}
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(time.Hour+6*time.Minute), "15:04", false) // past the hour: shown
	for i := range 300 {                                                                                // a completed recovery (gone 200 s): shown
		n.update(tabLocal, nil, flagSettings{}, t0.Add(time.Hour+7*time.Minute+time.Duration(i)*time.Second), "15:04", false)
	}
	n.wait()
	if got = sh.all(); len(got) != 4 || !strings.HasPrefix(got[3][1], "Recovered") {
		t.Fatalf("raise and recovery past the hour: %q", got)
	}
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(time.Hour+15*time.Minute), "15:04", false) // 9 min after the last raise
	n.wait()
	if got = sh.all(); len(got) != 4 {
		t.Errorf("%d shown, want no second raise within the hour: %q", len(got), got)
	}
}

// Quiet hours hold a Warning and let a Critical through, as for the folder; both outputs carry the same events.
func TestOSNotifyFollowsQuietHours(t *testing.T) {
	s := &sink{}
	n, sh := osNotifier("x", s.write)
	set := flagSettings{Quiet: "23:00-07:00", Notify: map[string]string{"commit": "folder"}}
	night := time.Date(2026, 11, 13, 3, 0, 0, 0, time.Local)
	w := redFlag{ID: "commit", Level: flagWarn, What: "commit 85 % of limit", Act: "x"}
	n.update(tabLocal, []redFlag{w, critFlag()}, set, night, "15:04", false)
	n.wait()
	if got := sh.all(); len(got) != 1 || s.count() != 1 || !strings.Contains(got[0][1], "Critical") {
		t.Fatalf("at night: files %d, shown %q", s.count(), got)
	}
	n.update(tabLocal, []redFlag{w, critFlag()}, set, night.Add(5*time.Hour), "15:04", false)
	n.wait()
	if got := sh.all(); len(got) != 2 || s.count() != 2 || got[1][1] != "▲ Warning commit 85 % of limit" {
		t.Errorf("after quiet hours: files %d, shown %q", s.count(), got)
	}
}

// Off unless switched on: a new settings file has it off, and an alert-folder notifier shows nothing.
func TestOSNotifyOffByDefault(t *testing.T) {
	if (&settings{}).OSNotify {
		t.Fatal("os_notify defaults on")
	}
	s, sh := &sink{}, &shown{}
	n := newNotifier("x", s.write)
	n.show = sh.show
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0, "15:04", false)
	n.wait()
	if s.count() != 1 || len(sh.all()) != 0 {
		t.Errorf("files %d, shown %q", s.count(), sh.all())
	}
	n2 := newNotifier("", s.write)
	n2.show = sh.show
	n2.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0, "15:04", false)
	n2.wait()
	if n2.started || len(sh.all()) != 0 {
		t.Errorf("no output on: started %v, shown %q", n2.started, sh.all())
	}
}

// The body is the flag's own line; its action (here the collector's PowerShell command line) never reaches the title or
// the body, raised or recovered.
func TestOSNotifyNoCommandLine(t *testing.T) {
	f := redFlag{ID: "collector", Level: flagCrit, Since: t0.Unix(), What: "stream not live for 12 min 0 s (collector down)",
		Act: "This computer's tab shows the stream state; if it stays down, start the collector task: " + localStartCmd}
	n, sh := osNotifier("", (&sink{}).write)
	n.update(tabLocal, []redFlag{f}, flagSettings{}, t0, "15:04", false)
	for i := range 300 {
		n.update(tabLocal, nil, flagSettings{}, t0.Add(time.Duration(i+1)*time.Second), "15:04", false)
	}
	n.wait()
	got := sh.all()
	if len(got) != 2 {
		t.Fatalf("shown %q", got)
	}
	for _, g := range got {
		b := g[0] + g[1]
		if strings.Contains(b, localStartCmd) || strings.Contains(b, "Start-ScheduledTask") || strings.Contains(b, "PowerShell") ||
			strings.Contains(b, "start the collector task") {
			t.Errorf("notification carries the action's command line: %q", g)
		}
	}
}

// With no folder, a failed notification is not counted as sent: the flag is retried no sooner than 60 s later, and
// shown once then.
func TestOSNotifyFailureRetried(t *testing.T) {
	n := newNotifier("", (&sink{}).write)
	var mu sync.Mutex
	fail, calls := true, 0
	n.show = func(title, body string) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if fail {
			return errors.New("no window yet")
		}
		return nil
	}
	n.setOS(true)
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0, "15:04", false)
	n.wait()
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(30*time.Second), "15:04", false)
	n.wait()
	mu.Lock()
	c := calls
	fail = false
	mu.Unlock()
	if c != 1 {
		t.Fatalf("%d tries within the retry minute, want 1", c)
	}
	for i := range 5 {
		n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(time.Duration(61+i)*time.Second), "15:04", false)
	}
	n.wait()
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Errorf("%d tries after the retry minute, want 2 (one failed, one shown)", calls)
	}
}

// Every tray icon still held is removed at exit; with the window gone (HWND 0) nothing is added. Through the
// shellNotify seam: no real notification.
func TestOSNoteClearedAtExit(t *testing.T) {
	old, oldH := shellNotify, mainHWND.Load()
	t.Cleanup(func() { shellNotify = old; mainHWND.Store(oldH) })
	var adds, dels []uint32
	shellNotify = func(msg uintptr, d *notifyIconData) bool {
		if msg == 0 {
			adds = append(adds, d.uID)
		} else {
			dels = append(dels, d.uID)
		}
		return true
	}
	mainHWND.Store(1)
	if osNotify("t", "b") != nil || osNotify("t", "b") != nil {
		t.Fatal("osNotify failed through the fake")
	}
	mainHWND.Store(0)
	osNoteClear()
	if len(adds) != 2 || !slices.Equal(slices.Sorted(slices.Values(dels)), adds) {
		t.Fatalf("added %v, removed %v", adds, dels)
	}
	if osNotify("t", "b") == nil || len(adds) != 2 {
		t.Errorf("a notification after the window went: added %v", adds)
	}
	osNoteClear()
	if len(dels) != 2 {
		t.Errorf("removed twice: %v", dels)
	}
}

// NOTIFYICONDATAW as measured on amd64.
func TestNotifyIconDataSize(t *testing.T) {
	if runtime.GOARCH == "amd64" && unsafe.Sizeof(notifyIconData{}) != 976 {
		t.Fatalf("NOTIFYICONDATAW %d bytes, want 976", unsafe.Sizeof(notifyIconData{}))
	}
}

// A failed folder write shows nothing; the retry a minute later writes and shows once.
func TestOSNotifyWaitsForFailedWrite(t *testing.T) {
	s := &sink{fail: true}
	n, sh := osNotifier("x", s.write)
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0, "15:04", false)
	n.wait()
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(30*time.Second), "15:04", false)
	n.wait()
	if len(sh.all()) != 0 {
		t.Fatalf("shown after a failed write: %q", sh.all())
	}
	s.mu.Lock()
	s.fail = false
	s.mu.Unlock()
	for i := range 5 {
		n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(time.Duration(61+i)*time.Second), "15:04", false)
	}
	n.wait()
	if s.count() != 1 || len(sh.all()) != 1 {
		t.Errorf("after the retry: files %d, shown %q", s.count(), sh.all())
	}
}

// The Red flags switch saves os_notify and turns the notifier's Windows output on and off.
func TestOSNotifySwitch(t *testing.T) {
	u, r := flagsUI(t, flagSettings{})
	u.notify.show = (&shown{}).show
	b := &u.stg.osNote
	if !slices.Contains(u.stg.tags, event.Tag(b)) || b.Value {
		t.Fatalf("switch drawn %v, on %v", slices.Contains(u.stg.tags, event.Tag(b)), b.Value)
	}
	for _, want := range []bool{true, false} {
		r.Source().Execute(key.FocusCmd{Tag: b})
		drawRouted(u, r)
		pressKey(r, key.NameSpace, 0)
		drawRouted(u, r)
		u.notify.mu.Lock()
		on := u.notify.os
		u.notify.mu.Unlock()
		if u.settings.OSNotify != want || on != want || !u.settings.dirty {
			t.Fatalf("want %v: saved %v, notifier %v, dirty %v", want, u.settings.OSNotify, on, u.settings.dirty)
		}
		u.settings.dirty = false
	}
}
