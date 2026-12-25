package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A rotate that cannot rename (here daybook.log.1 is a folder) appends to the existing log instead of leaving none.
func TestLogRotateFailureAppends(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "daybook.log")
	old := strings.Repeat("x", logRotateAt)
	if err := os.WriteFile(p, []byte(old), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p+".1", 0o750); err != nil {
		t.Fatal(err)
	}
	f, err := openLogFile(p)
	if err != nil {
		t.Fatalf("no log: %v", err)
	}
	f.WriteString("after\n")
	f.Close()
	b, _ := os.ReadFile(p)
	if !strings.HasPrefix(string(b), old) || !strings.Contains(string(b), "log rotate failed") || !strings.HasSuffix(string(b), "after\n") {
		t.Fatalf("log tail %q", b[len(old):])
	}

	os.Remove(p + ".1") // and a rotate that works moves the old log aside
	f, err = openLogFile(p)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi, err := os.Stat(p); err != nil || fi.Size() != 0 {
		t.Fatalf("new log %v %v", fi, err)
	}
	if fi, err := os.Stat(p + ".1"); err != nil || fi.Size() <= int64(len(old)) {
		t.Fatalf("rotated log %v %v", fi, err)
	}
}

// A conf that fails to load is logged to daybook.log (one line, time and error), appended, and the exit is non-zero.
func TestConfigErrorReachesLog(t *testing.T) {
	dir := t.TempDir()
	old := configErrLog
	configErrLog = filepath.Join(dir, "daybook.log")
	defer func() { configErrLog = old }()
	if err := os.WriteFile(configErrLog, []byte("earlier\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "daybook.conf")
	if err := os.WriteFile(conf, []byte("no_such_key = 1\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if code := runService(conf); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	b, _ := os.ReadFile(configErrLog)
	s := string(b)
	if !strings.HasPrefix(s, "earlier\n") || !strings.Contains(s, `unknown key "no_such_key"`) || strings.Count(s, "\n") != 2 {
		t.Fatalf("log %q", s)
	}
}
