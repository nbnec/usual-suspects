package main

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/widget"
	"golang.org/x/sys/windows"
)

// fakeClip stands in for the Win32 private write in every test: no test reaches the user's clipboard
// (TestPrivateFormatsWindows calls writePrivate itself, opt-in).
var fakeClip struct {
	sync.Mutex
	text  string
	ok    bool
	fail  error
	block chan struct{} // non-nil: a write waits for it to close, as if holding the clipboard
}

func init() {
	privateWrite = func(_ uintptr, s string) error {
		fakeClip.Lock()
		block := fakeClip.block
		fakeClip.Unlock()
		if block != nil {
			<-block
		}
		fakeClip.Lock()
		defer fakeClip.Unlock()
		if fakeClip.fail != nil {
			return fakeClip.fail
		}
		fakeClip.text, fakeClip.ok = s, true
		return nil
	}
}

// takePrivate is the last private write since the previous take.
func takePrivate() (string, bool) {
	fakeClip.Lock()
	defer fakeClip.Unlock()
	s, ok := fakeClip.text, fakeClip.ok
	fakeClip.text, fakeClip.ok = "", false
	return s, ok
}

// drainCopy draws c's frames until the private copy in flight has come back.
func drainCopy(t *testing.T, c *ctl, now time.Time) {
	t.Helper()
	for i := 0; i < 200 && c.u.cp.res != nil; i++ {
		time.Sleep(5 * time.Millisecond)
		c.drawAt(now, func(gtx layout.Context) layout.Dimensions { c.u.clipTake(gtx); return layout.Dimensions{} })
	}
	if c.u.cp.res != nil {
		t.Fatal("the private copy did not come back")
	}
}

const clipSecret = `tool.exe --password=` + `zq7-synthetic-secret`

func TestCopyToastNeverContent(t *testing.T) {
	takePrivate()
	for _, private := range []bool{false, true} {
		c := newCtl()
		now := time.Now()
		c.drawAt(now, func(gtx layout.Context) layout.Dimensions {
			c.u.copyOut(gtx, "Command line", clipSecret, private)
			return layout.Dimensions{}
		})
		drainCopy(t, c, now)
		want := "Command line copied · " + strconv.Itoa(len([]rune(clipSecret))) + " characters"
		if c.u.tst.text != want || strings.Contains(c.u.tst.text, "zq7") {
			t.Fatalf("private %v: toast %q, want %q", private, c.u.tst.text, want)
		}
		_, gio, _ := c.r.WriteClipboard()
		priv, _ := takePrivate()
		if private && (priv != clipSecret || len(gio) != 0) || !private && (priv != "" || string(gio) != clipSecret) {
			t.Fatalf("private %v: Win32 write %q, Gio write %q", private, priv, gio)
		}
	}
}

func TestCopiedMark1500ms(t *testing.T) {
	c := newCtl()
	var b, other widget.Clickable
	t0 := time.Now()
	c.drawAt(t0, func(gtx layout.Context) layout.Dimensions {
		c.u.copyMarked(gtx, &b, "PID", "4242", true)
		return layout.Dimensions{}
	})
	drainCopy(t, c, t0)
	takePrivate()
	at := func(d time.Duration, b *widget.Clickable) (label string, wake time.Time, ok bool) {
		c.drawAt(t0.Add(d), func(gtx layout.Context) layout.Dimensions {
			label = c.u.copiedMark(gtx, b, "Copy")
			return layout.Dimensions{}
		})
		wake, ok = c.r.WakeupTime()
		return
	}
	for _, d := range []time.Duration{0, 1499 * time.Millisecond} {
		if l, w, ok := at(d, &b); l != "✓ Copied" || !ok || !w.Equal(t0.Add(1500*time.Millisecond)) {
			t.Fatalf("at %v: %q, wakeup (%v, %v), want the mark and the 1.5 s wakeup", d, l, w.Sub(t0), ok)
		}
	}
	if l, _, _ := at(0, &other); l != "Copy" {
		t.Fatalf("another button shows %q", l)
	}
	if l, _, ok := at(1500*time.Millisecond, &b); l != "Copy" || ok {
		t.Fatalf("at 1.5 s: %q, wakeup %v", l, ok)
	}
}

func TestPrivateCopyNoFallback(t *testing.T) {
	takePrivate()
	fakeClip.Lock()
	fakeClip.fail = errors.New("OpenClipboard: access denied")
	fakeClip.Unlock()
	t.Cleanup(func() { fakeClip.Lock(); fakeClip.fail = nil; fakeClip.Unlock() })
	c := newCtl()
	var b widget.Clickable
	now := time.Now()
	c.drawAt(now, func(gtx layout.Context) layout.Dimensions {
		c.u.copyMarked(gtx, &b, "Command line", clipSecret, true)
		return layout.Dimensions{}
	})
	drainCopy(t, c, now)
	if _, gio, ok := c.r.WriteClipboard(); ok {
		t.Fatalf("a failed private copy fell back to Gio: %q", gio)
	}
	if s, ok := takePrivate(); ok {
		t.Fatalf("written: %q", s)
	}
	if c.u.tst.text != "Clipboard busy, nothing copied" || c.u.cp.mark != nil {
		t.Fatalf("toast %q, mark %v", c.u.tst.text, c.u.cp.mark)
	}
}

// The AI copy of the range never carries the command line, masked or revealed; the field copies are private.
func TestAICopyNeverRevealed(t *testing.T) {
	u, s, h := localLive(t)
	v := selectFirst(t, u, s)
	fetchMasked(t, u, s, h, v)
	reveal(t, u, s, h, v, `,"op":"cmdline","cmdline":`+strconv.Quote(revealedLine))
	now := time.Now().Unix()
	s.selA, s.selB = now-120, now-60
	drawFrames(u, 1)
	txt, ok := copied(u, s.copyBtn.Click)
	if !ok || !strings.Contains(txt, "Usual Suspects pointer: This computer") {
		t.Fatalf("no AI copy: %q (%v)", txt, ok)
	}
	if strings.Contains(txt, "zq7") || strings.Contains(txt, "proc-a.exe --") || strings.Contains(txt, "Command line") {
		t.Fatalf("the AI copy carries a command line:\n%s", txt)
	}
	if a := rowAIText(v, tabLocal); strings.Contains(a, "zq7") || strings.Contains(a, "--token") {
		t.Fatalf("the row's AI text carries a command line:\n%s", a)
	}
}

func TestRowAIText(t *testing.T) {
	row := procRowView{ID: procID{4242, 7}, Count: 1, Friendly: "Demo Tool", Tech: "demo.exe", User: "demo-user",
		Start: "Tue 17 Nov 09:00", Path: `C:\demo\demo.exe`, Company: "Demo Co", CPU: 12.5, Mem: 100 << 20,
		IO: math.NaN(), Write: math.NaN(), GPU: 3, Net: math.NaN(), Conns: 4}
	got := rowAIText(row, tabLocal)
	want := "Usual Suspects process: This computer\nName: Demo Tool (demo.exe)\nPID: 4242\nStarted: Tue 17 Nov 09:00\nUser: demo-user\n" +
		"Path: C:\\demo\\demo.exe\nCompany: Demo Co\nCPU %: 12.5\nMemory MB: 100\nGPU %: 3.0\nConns: 4\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	for _, c := range []struct{ friendly, tech, want string }{
		{"demo.exe", "demo.exe", "Name: demo.exe\n"}, // the same name once
		{"svc ×3", "", "Name: svc ×3\n"},             // a group merge blanks Tech: no empty parentheses
	} {
		r := row
		r.Friendly, r.Tech = c.friendly, c.tech
		if got := rowAIText(r, tabLocal); !strings.Contains(got, "\n"+c.want) {
			t.Fatalf("Friendly %q Tech %q:\n%s", c.friendly, c.tech, got)
		}
	}
	other := row // a second member with its own path and company
	other.ID, other.Path, other.Company, other.Conns = procID{4243, 8}, `C:\other\demo.exe`, "Other Co", -1
	merged := groupRows([]procRowView{row, other}, groupName)
	if len(merged) != 1 || merged[0].Count != 2 {
		t.Fatalf("merge: %+v", merged)
	}
	// merged: no PID, start, path or company (one member's); Conns unknown in one member: no line
	if got := rowAIText(merged[0], "remote"); strings.Contains(got, "PID") || strings.Contains(got, "Started") ||
		strings.Contains(got, "Path") || strings.Contains(got, "Company") || strings.Contains(got, "Conns") ||
		!strings.HasPrefix(got, "Usual Suspects process: box1\n") {
		t.Fatalf("merged row:\n%s", got)
	}
}

// copyOut is the only clipboard write: no other Gio write, and the Win32 one only in clip_windows.go.
func TestOnlyCopyOutWritesClipboard(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		if c := strings.Count(src, "clipboard.WriteCmd"); c > 0 {
			if f != "details.go" || c != 1 {
				t.Errorf("%s: %d clipboard.WriteCmd", f, c)
			}
			n += c
		}
		if strings.Contains(src, "SetClipboardData") && f != "clip_windows.go" {
			t.Errorf("%s: a Win32 clipboard write", f)
		}
	}
	if n != 1 {
		t.Fatalf("%d clipboard.WriteCmd in all, want the one in copyMarked", n)
	}
}

// The real Win32 write: CF_UNICODETEXT and the three private formats. Opt-in, as it uses the user's clipboard; it saves
// the clipboard first and restores it, and skips unless the clipboard holds only plain text (or nothing).
func TestPrivateFormatsWindows(t *testing.T) {
	if os.Getenv("USUALSUSPECTS_CLIPBOARD_TEST") != "1" {
		t.Skip("set USUALSUSPECTS_CLIPBOARD_TEST=1: this test writes the real clipboard (and restores it)")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var (
		pCreateWindowExW  = user32.NewProc("CreateWindowExW")
		pDestroyWindow    = user32.NewProc("DestroyWindow")
		pEnumFormats      = user32.NewProc("EnumClipboardFormats")
		pGetClipboardData = user32.NewProc("GetClipboardData")
		pGlobalSize       = kernel32.NewProc("GlobalSize")
	)
	cls, _ := windows.UTF16PtrFromString("STATIC")
	const hwndMessage = ^uintptr(2) // HWND_MESSAGE (-3): a message-only window to own the clipboard
	hwnd, _, err := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), 0, 0, 0, 0, 0, 0, hwndMessage, 0, 0, 0)
	if hwnd == 0 {
		t.Fatal("CreateWindowExW:", err)
	}
	defer pDestroyWindow.Call(hwnd)
	open := func() { // retried: a clipboard monitor opens it briefly after each change (the product never retries)
		t.Helper()
		for i := 0; ; i++ {
			r, _, err := pOpenClipboard.Call(hwnd)
			if r != 0 {
				return
			}
			if i == 50 {
				t.Fatal("OpenClipboard:", err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	read := func(f uintptr) ([]byte, bool) {
		h, _, _ := pGetClipboardData.Call(f)
		if h == 0 {
			return nil, false
		}
		n, _, _ := pGlobalSize.Call(h)
		p, _, _ := pGlobalLock.Call(h)
		if p == 0 {
			return nil, false
		}
		defer pGlobalUnlock.Call(h)
		b := make([]byte, n)
		if n > 0 {
			pRtlMoveMemory.Call(uintptr(unsafe.Pointer(&b[0])), p, n)
		}
		return b, true
	}
	type item struct {
		f    uintptr
		data []byte
	}
	plain := map[uintptr]bool{1: true, 7: true, 13: true, 16: true} // CF_TEXT, CF_OEMTEXT, CF_UNICODETEXT, CF_LOCALE
	var ids []uintptr
	for _, name := range privateFormats {
		p, _ := windows.UTF16PtrFromString(name)
		id, _, _ := pRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(p)))
		ids, plain[id] = append(ids, id), true
	}
	var saved []item
	open()
	for f, _, _ := pEnumFormats.Call(0); f != 0; f, _, _ = pEnumFormats.Call(f) {
		if !plain[f] { // an image, file list, OLE or app format: its bytes alone may not restore it
			pCloseClipboard.Call()
			t.Skipf("the clipboard holds format %#x, which this test can't restore: copy plain text (Notepad) and run again", f)
		}
		if b, ok := read(f); ok {
			saved = append(saved, item{f, b})
		}
	}
	pCloseClipboard.Call()
	defer func() { // restore exactly what was there
		open()
		defer pCloseClipboard.Call()
		pEmptyClipboard.Call()
		for _, it := range saved {
			if err := setData(it.f, it.data); err != nil {
				t.Errorf("restoring format %#x: %v", it.f, err)
			}
		}
	}()

	const text = "Usual Suspects clipboard test · synthetic"
	if err := writePrivate(hwnd, text); err != nil {
		t.Fatal("writePrivate:", err)
	}
	open()
	defer pCloseClipboard.Call()
	b, ok := read(cfUnicodeText)
	if !ok || len(b) < 2 {
		t.Fatal("no CF_UNICODETEXT")
	}
	u16 := unsafe.Slice((*uint16)(unsafe.Pointer(&b[0])), len(b)/2)
	if i := slices.Index(u16, 0); i >= 0 {
		u16 = u16[:i]
	}
	if got := string(utf16.Decode(u16)); got != text {
		t.Fatalf("text %q, want %q", got, text)
	}
	for i, id := range ids {
		name := privateFormats[i]
		d, ok := read(id)
		if !ok || len(d) < 4 || d[0]|d[1]|d[2]|d[3] != 0 {
			t.Fatalf("format %s: %v %v, want a DWORD 0", name, d, ok)
		}
	}
}

// A legend's copy: action (a fix command) goes through Gio, in the next frame.
func TestLegendCopyThroughGio(t *testing.T) {
	u, s := lapUI(t, ServerView{}, lvOverview)
	drawFrames(u, 1)
	s.doAction(layout.Context{}, "copy:Start-ScheduledTask demo")
	var r input.Router
	drawRouted(u, &r)
	if _, b, ok := r.WriteClipboard(); !ok || string(b) != "Start-ScheduledTask demo" || s.copyReq != "" {
		t.Fatalf("copied %q (%v), pending %q", b, ok, s.copyReq)
	}
	if u.tst.text != "Command copied · 24 characters" {
		t.Fatalf("toast %q", u.tst.text)
	}
}

// No window yet: the private write refuses before OpenClipboard (EmptyClipboard with no owner would wipe the clipboard).
func TestPrivateWriteNeedsWindow(t *testing.T) {
	if err := writePrivate(0, "x"); err == nil {
		t.Fatal("a private write with no window went ahead")
	}
}

// A private copy while one still holds the clipboard is ignored: no false "busy" for the first, no second open.
func TestOverlappingPrivateCopyIgnored(t *testing.T) {
	takePrivate()
	block := make(chan struct{})
	fakeClip.Lock()
	fakeClip.block = block
	fakeClip.Unlock()
	t.Cleanup(func() { fakeClip.Lock(); fakeClip.block = nil; fakeClip.Unlock() })
	c := newCtl()
	var a, b widget.Clickable
	now := time.Now()
	c.drawAt(now, func(gtx layout.Context) layout.Dimensions {
		c.u.copyMarked(gtx, &a, "Path", "first", true)
		c.u.copyMarked(gtx, &b, "PID", "second", true)
		return layout.Dimensions{}
	})
	if c.u.cp.kind != "Path" || c.u.cp.btn != &a {
		t.Fatalf("the second copy replaced the first in flight: kind %q", c.u.cp.kind)
	}
	close(block)
	drainCopy(t, c, now)
	if s, _ := takePrivate(); s != "first" || c.u.tst.text != "Path copied · 5 characters" || c.u.cp.mark != &a {
		t.Fatalf("written %q, toast %q", s, c.u.tst.text)
	}
}

// The details buttons are reused across rows: a new selection drops the "✓ Copied" mark.
func TestCopiedMarkClearedOnRowChange(t *testing.T) {
	u, s, _ := localLive(t)
	v := selectFirst(t, u, s)
	d := &s.proc.det
	if _, ok := copied(u, d.fieldBtn[fieldTech].Click); !ok || u.cp.mark != &d.fieldBtn[fieldTech] {
		t.Fatalf("no mark after a copy: %v", u.cp.mark)
	}
	s.proc.sel = procID{v.ID.PID, v.ID.Start + 1}
	drawFrames(u, 1)
	if u.cp.mark != nil {
		t.Fatal("the mark stayed on the next row's button")
	}
}
