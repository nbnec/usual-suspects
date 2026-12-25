//go:build windows

package sample

import (
	"os"
	"testing"
)

func TestVerCacheLive(t *testing.T) {
	reads := 0
	c := &VerCache{read: func(exe string) (string, string) { reads++; return readVersion(exe) }}
	exe := os.Getenv("SystemRoot") + `\System32\notepad.exe`
	desc, company := c.Lookup(exe)
	if desc == "" || company == "" {
		t.Fatalf("notepad: %q %q", desc, company)
	}
	if d2, c2 := c.Lookup(exe); d2 != desc || c2 != company || reads != 1 {
		t.Fatalf("second lookup: %q %q, %d reads", d2, c2, reads)
	}
	missing := os.Getenv("SystemRoot") + `\System32\no-such-file.exe`
	if d, co := c.Lookup(missing); d != "" || co != "" {
		t.Fatalf("missing file: %q %q", d, co)
	}
	c.Lookup(missing)
	if reads != 2 {
		t.Fatalf("a failure was not cached: %d reads", reads)
	}
}

func TestVerCacheResets(t *testing.T) {
	reads := 0
	c := &VerCache{read: func(string) (string, string) { reads++; return "", "" }}
	for i := range verCacheMax + 1 {
		c.Lookup(string(rune('a'+i%26)) + string(rune(i)))
	}
	if len(c.m) > verCacheMax {
		t.Fatalf("%d entries", len(c.m))
	}
}
