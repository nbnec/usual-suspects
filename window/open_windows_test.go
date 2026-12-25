package main

import (
	"path/filepath"
	"testing"
)

// The shell procs exist (LazyProc.Call panics on a missing one, on a goroutine with no recover), and shellSelect runs
// its STA and path lookup on a missing file without opening anything.
func TestShellProcsAndMissingFile(t *testing.T) {
	for _, p := range []interface{ Find() error }{procILCreateFromPathW, procILFree, procSHOpenFolderAndSelectItems, procShellExecuteExW} {
		if err := p.Find(); err != nil {
			t.Fatal(err)
		}
	}
	if err := shellSelect(filepath.Join(t.TempDir(), "missing.exe")); err == nil || err.Error() != "the file is not there" {
		t.Fatalf("missing file: %v", err)
	}
}
