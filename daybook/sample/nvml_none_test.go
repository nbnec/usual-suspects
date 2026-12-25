package sample

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A missing nvml.dll is "no NVIDIA driver", not an error, unless the gate knows an NVIDIA adapter is installed.
func TestNVMLMissingDLL(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	f := newFakeNVML()
	f.initErr = fmt.Errorf("nvmlInit_v2: %w", ErrNoNVML)
	p := &nvmlPoller{api: f}
	if gs, st := p.sample(now, NVMLGate{}); gs != nil || st != "nvidia: none" {
		t.Fatalf("no adapter: %v %q", gs, st)
	}
	// still inside the 10 min retry: no second Init, same state
	if _, st := p.sample(now.Add(time.Minute), NVMLGate{}); st != "nvidia: none" || f.calls["init"] != 1 {
		t.Fatalf("within retry: %q, %d inits", st, f.calls["init"])
	}
	// the gate now knows an NVIDIA adapter: retry at once, and report the broken install as an error
	if _, st := p.sample(now.Add(2*time.Minute), NVMLGate{Known: true, Load: 5}); !strings.HasPrefix(st, "nvml: unavailable: ") || f.calls["init"] != 2 {
		t.Fatalf("adapter known: %q, %d inits", st, f.calls["init"])
	}
	// after the 10 min retry with no adapter, Init runs again
	if _, st := p.sample(now.Add(13*time.Minute), NVMLGate{}); st != "nvidia: none" || f.calls["init"] != 3 {
		t.Fatalf("after retry: %q, %d inits", st, f.calls["init"])
	}

	g := &nvmlPoller{api: f}
	if _, st := g.sample(now, NVMLGate{Known: true, Load: 5}); !strings.HasPrefix(st, "nvml: unavailable: ") {
		t.Fatalf("broken install: %q", st)
	}
}
