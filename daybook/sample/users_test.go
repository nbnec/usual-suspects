package sample

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUserNamesPasswdChange(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(pw, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := 0
	ok := true
	u := &UserNames{Passwd: pw, Lookup: func(uid string) (string, bool) { calls++; return "alice", ok }}
	u.Changed() // first call records the time
	u.Name("1000")
	u.Name("1000")
	if calls != 1 || u.Changed() {
		t.Fatalf("calls = %d, want 1 and Changed false", calls)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(pw, later, later); err != nil {
		t.Fatal(err)
	}
	if !u.Changed() || u.Changed() {
		t.Fatal("Changed must be true exactly once after the mtime moves")
	}
	u.Name("1000")
	if calls != 2 {
		t.Errorf("calls = %d, want a new lookup after the change", calls)
	}
	ok = false // a failure is cached too, until the next change
	u.Changed()
	if err := os.Chtimes(pw, later.Add(time.Hour), later.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	u.Changed()
	if n, got := u.Name("2000"); n != "2000" || got {
		t.Errorf("failure = %q %v", n, got)
	}
	u.Name("2000")
	if calls != 3 {
		t.Errorf("calls = %d, want the failure cached", calls)
	}
	ok = true // the failure is looked up again after the next passwd change
	later = later.Add(2 * time.Hour)
	if err := os.Chtimes(pw, later, later); err != nil {
		t.Fatal(err)
	}
	if !u.Changed() {
		t.Fatal("Changed must be true after the mtime moves")
	}
	if n, got := u.Name("2000"); n != "alice" || !got || calls != 4 {
		t.Errorf("after change = %q %v, calls %d; want a fresh lookup", n, got, calls)
	}
}
