package main

import (
	"errors"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// backdropUI is a ui on the Settings tab of a fake window (HWND 0x1234) whose backdrop calls are fakes: apply answers
// with err, dark mode with nil, systemWantsSolid with *solid, and both run inline. calls counts the apply calls.
func backdropUI(t *testing.T, err error, solid *bool) (*ui, *[]bool) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	var calls []bool
	oldApply, oldDark, oldSolid, oldGo, oldH := applyBackdrop, applyDarkMode, systemWantsSolid, goBackdrop, mainHWND.Load()
	applyBackdrop = func(h uintptr, acrylic bool) error { calls = append(calls, acrylic); return err }
	applyDarkMode = func(uintptr) error { return nil }
	systemWantsSolid = func() bool { return *solid }
	goBackdrop = func(f func()) { f() }
	mainHWND.Store(0x1234)
	t.Cleanup(func() {
		applyBackdrop, applyDarkMode, systemWantsSolid, goBackdrop = oldApply, oldDark, oldSolid, oldGo
		mainHWND.Store(oldH)
	})
	u := newUI(newStore())
	u.tab = tabSettings
	return u, &calls
}

// With the system asking for solid (Transparency effects off, Battery Saver, High Contrast) the window is solid: no
// Acrylic and an opaque Bg frame fill; once the system allows it again, Acrylic comes back with the Backing fill.
func TestBackdropFallsBackSolid(t *testing.T) {
	solid := true
	u, _ := backdropUI(t, nil, &solid)
	u.pollBackdrop()
	layoutOnce(u)
	layoutOnce(u)
	if u.acrylicOn() || u.frameFill() != u.tok.Bg {
		t.Fatalf("system wants solid: acrylic %v, fill %v (want opaque Bg %v)", u.acrylicOn(), u.frameFill(), u.tok.Bg)
	}
	solid = false
	u.pollBackdrop()
	layoutOnce(u)
	if !u.acrylicOn() || u.frameFill() != u.tok.Backing {
		t.Fatalf("system allows it: acrylic %v, fill %v (want Backing %v)", u.acrylicOn(), u.frameFill(), u.tok.Backing)
	}
	u.settings.Glass = glassSolid // the user's choice wins over a capable system, at once
	layoutOnce(u)
	if u.acrylicOn() || u.frameFill() != u.tok.Bg {
		t.Fatalf("setting solid: acrylic %v, fill %v", u.acrylicOn(), u.frameFill())
	}
}

// A refused DwmSetWindowAttribute (an older Windows) leaves the window solid, and the refusal is not retried every frame.
func TestBackdropRefusedStaysSolid(t *testing.T) {
	solid := false
	u, calls := backdropUI(t, errors.New("refused"), &solid)
	for range 5 {
		layoutOnce(u)
	}
	if u.acrylicOn() || u.frameFill() != u.tok.Bg {
		t.Fatalf("refused: acrylic %v, fill %v", u.acrylicOn(), u.frameFill())
	}
	if len(*calls) != 1 || !(*calls)[0] {
		t.Fatalf("apply calls %v, want one Acrylic request", *calls)
	}
}

// Glass: the default ("" = Panels) and soft edges on are left out of the file; the old backdrop key is read once
// ("solid" becomes Glass "solid", no key the default) and never written again; a bad value falls back to the default.
func TestGlassSettingRoundTripAndMigration(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	write := func(js string) {
		os.MkdirAll(filepath.Dir(settingsPath()), 0o755)
		if err := os.WriteFile(settingsPath(), []byte(js), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	saved := func() string { b, _ := os.ReadFile(settingsPath()); return string(b) }
	s := &settings{}
	s.save()
	if b := saved(); strings.Contains(b, `"glass"`) || strings.Contains(b, `"hard_edges"`) || strings.Contains(b, `"backdrop"`) {
		t.Fatalf("the defaults are written: %s", b)
	}
	for _, c := range []struct{ file, want string }{
		{`{"backdrop":"solid"}`, glassSolid},
		{`{}`, ""},
		{`{"backdrop":"solid","glass":"whole"}`, glassWhole}, // an explicit glass key wins
		{`{"glass":"chrome"}`, glassChrome},
		{`{"glass":"panels"}`, ""},
		{`{"glass":"frosted"}`, ""},
	} {
		write(c.file)
		got := loadSettings()
		if got.Glass != c.want {
			t.Errorf("%s: glass %q, want %q", c.file, got.Glass, c.want)
		}
		got.save()
		if b := saved(); strings.Contains(b, `"backdrop"`) {
			t.Errorf("%s: the old key is written again: %s", c.file, b)
		}
		if got2 := loadSettings(); got2.Glass != c.want {
			t.Errorf("%s: after a save, glass %q, want %q", c.file, got2.Glass, c.want)
		}
	}
	write(`{"hard_edges":true}`)
	if got := loadSettings(); !got.HardEdges {
		t.Fatal("hard_edges did not load")
	}
}

// Text over the Acrylic backing is Text1 only: Text2 and Text3 there turn Text1; alert colours and opaque surfaces keep theirs.
func TestTextOverBackingIsText1(t *testing.T) {
	solid := false
	u, _ := backdropUI(t, nil, &solid)
	k := u.tok
	if u.onBacking(k.Text2) != k.Text2 || u.onBacking(k.Text3) != k.Text3 {
		t.Fatal("solid: text colours changed")
	}
	layoutOnce(u)
	if !u.acrylicOn() {
		t.Fatal("acrylic did not come on")
	}
	for _, c := range []struct{ in, want color.NRGBA }{{k.Text1, k.Text1}, {k.Text2, k.Text1}, {k.Text3, k.Text1}, {k.Warn, k.Warn}, {k.Crit, k.Crit}} {
		if got := u.onBacking(c.in); got != c.want {
			t.Errorf("onBacking(%v) = %v, want %v", c.in, got, c.want)
		}
	}
	items := []hdrItem{{"a", k.Text3}, {"b", k.Text2}, {"c", k.Warn}}
	u.backingItems(items)
	if items[0].col != k.Text1 || items[1].col != k.Text1 || items[2].col != k.Warn {
		t.Fatalf("status items over the backing: %v", items)
	}
}

// The 5-s system poll asks for a frame only when the answer changes: an idle window gets no extra frames.
func TestBackdropPollInvalidatesOnlyOnChange(t *testing.T) {
	solid := false
	u, _ := backdropUI(t, nil, &solid)
	n := 0
	u.invalidate = func() { n++ }
	for _, v := range []bool{false, false, true, true, true, false, false} {
		solid = v
		u.pollBackdrop()
	}
	if n != 2 {
		t.Fatalf("%d invalidations, want 2 (one per change)", n)
	}
}

// An Acrylic answer that lands after a newer request (here: the user picks Solid while the DWM call runs) shows
// nothing: the accepted request is stored with its number, and only the newest request counts.
func TestBackdropLateAnswerIgnored(t *testing.T) {
	solid := false
	u, _ := backdropUI(t, nil, &solid)
	var queued []func()
	goBackdrop = func(f func()) { queued = append(queued, f) }
	applyBackdrop = func(h uintptr, acrylic bool) error {
		if acrylic { // the UI goroutine moves on while the call runs
			u.settings.Glass = glassSolid
			u.syncBackdrop()
		}
		return nil
	}
	layoutOnce(u)
	if len(queued) != 1 {
		t.Fatalf("%d requests, want the Acrylic one", len(queued))
	}
	queued[0]()           // runs the Acrylic call, which is overtaken during it and still succeeds
	u.settings.Glass = "" // the setting alone would allow Acrylic again
	if u.acrylicOn() {
		t.Fatal("a late Acrylic answer turned Acrylic on after a newer request")
	}
}
