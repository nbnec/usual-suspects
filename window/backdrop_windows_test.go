package main

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// The window asks Windows for dark mode (DWMWA_USE_IMMERSIVE_DARK_MODE, 20, = 1) once, on its first HWND, whatever the
// backdrop (here a system that wants solid, so no backdrop call); a refusal (an older Windows) is one stderr line and is
// not retried.
func TestDarkModeAttributeSet(t *testing.T) {
	solid := true
	dark := applyDarkMode
	u, calls := backdropUI(t, nil, &solid)
	applyDarkMode = dark // the real one, down to the DWM call
	type set struct {
		h, attr uintptr
		v       int32
	}
	var got []set
	oldSet, oldErr := dwmSetInt, os.Stderr
	dwmSetInt = func(h, attr uintptr, v int32) error {
		got = append(got, set{h, attr, v})
		return errors.New("refused")
	}
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = f
	t.Cleanup(func() { dwmSetInt, os.Stderr = oldSet, oldErr; f.Close() })
	u.pollBackdrop()
	for range 3 {
		layoutOnce(u)
	}
	if len(got) != 1 || got[0] != (set{0x1234, 20, 1}) {
		t.Fatalf("DWM calls %v, want one {0x1234 20 1}", got)
	}
	if len(*calls) != 0 {
		t.Fatalf("backdrop calls %v with the system wanting solid", *calls)
	}
	b, _ := os.ReadFile(f.Name())
	if n := strings.Count(string(b), "dark mode: refused"); n != 1 {
		t.Fatalf("stderr %q: want the refusal logged once", b)
	}
}
