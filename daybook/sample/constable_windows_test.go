//go:build windows

package sample

import (
	"os"
	"testing"
	"time"
)

// Read-only smoke test against the live constable.json; skipped when constable is not installed.
func TestConstableLiveFile(t *testing.T) {
	const p = `C:\ProgramData\usualsuspects\constable\constable.json`
	if _, err := os.Stat(p); err != nil {
		t.Skip("no constable.json")
	}
	got, at, err := (&ConstableReader{Path: p}).Read(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d programs, t=%d", len(got), at)
}
