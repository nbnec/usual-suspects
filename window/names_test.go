package main

import (
	"fmt"
	"testing"
)

// constable names an exited process "pid N (exited)": one string per PID, which must not grow the cache.
func TestExitedPidNotCached(t *testing.T) {
	p := "pid 4242424 (exited)"
	if got := programName(p); got != "exited process" {
		t.Fatalf("programName(%q) = %q", p, got)
	}
	progMu.Lock()
	_, cached := progCache[p]
	progMu.Unlock()
	if cached {
		t.Fatal("an exited PID was cached")
	}
}

// A path from the localhost UDP port is opened only if it is a local drive path: a UNC path makes os.Stat and
// GetFileVersionInfo contact the host (NTLM) on the UI goroutine.
func TestOpenablePath(t *testing.T) {
	for p, want := range map[string]bool{
		`c:\windows\notepad.exe`:     true,
		`\\host\share\a.exe`:         false,
		`//host/share/a.exe`:         false,
		`\\?\UNC\host\share\a.exe`:   false,
		`\\?\c:\windows\notepad.exe`: false,
		`\\.\c:\windows\notepad.exe`: false,
		`\??\UNC\host\share\a.exe`:   false, // Go reads \??\ as a volume
		`\??\c:\windows\notepad.exe`: false,
		`a.exe`:                      false,
		`pid 1 (exited)`:             false,
	} {
		if got := openablePath(p); got != want {
			t.Errorf("openablePath(%q) = %v, want %v", p, got, want)
		}
	}
}

// progCache holds one entry per distinct path: past progCacheMax it starts over instead of growing.
func TestProgCacheBounded(t *testing.T) {
	progMu.Lock()
	for i := len(progCache); i < progCacheMax; i++ {
		progCache[fmt.Sprintf("x%d.exe", i)] = "x"
	}
	progMu.Unlock()
	programName("one-more.exe")
	progMu.Lock()
	n := len(progCache)
	progMu.Unlock()
	if n > progCacheMax {
		t.Fatalf("progCache has %d entries, max %d", n, progCacheMax)
	}
}

// Row 32: a Chocolatey shim without its own description says "ShimGen generated shim - Chocolatey Shim"; that names nothing,
// so the file name is used. A shim with a real description keeps it.
func TestDescNameSkipsGenericShim(t *testing.T) {
	for d, want := range map[string]string{
		"ShimGen generated shim - Chocolatey Shim": "",
		"7-Zip Console - Chocolatey Shim":          "7-Zip Console",
		"Firefox":                                  "Firefox",
		"":                                         "",
	} {
		if got := descName(d); got != want {
			t.Errorf("descName(%q) = %q, want %q", d, got, want)
		}
	}
}
