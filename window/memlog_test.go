package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestMemLogLine(t *testing.T) {
	runtime.GC() // /gc/heap/live is 0 until the first cycle
	dir := t.TempDir()
	stop := startMemLog(dir, 5*time.Millisecond, 0, 3)
	var files []string
	for end := time.Now().Add(3 * time.Second); len(files) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		files, _ = filepath.Glob(filepath.Join(dir, "memlog-*.ndjson"))
	}
	stop()
	if len(files) == 0 {
		t.Fatal("no memlog file")
	}
	f, err := os.Open(files[0])
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		t.Fatal("empty memlog")
	}
	var m map[string]any
	if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"t", "private", "ws", "heap_live", "go_mapped", "non_go", "gc", "tab", "frames_remote", "frames_local", "series_remote", "series_local"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing key %q in %s", k, sc.Text())
		}
	}
	if m["private"].(float64) <= 0 || m["heap_live"].(float64) <= 0 {
		t.Errorf("private/heap_live not positive: %s", sc.Text())
	}
	if d := time.Since(time.Unix(int64(m["t"].(float64)), 0)); d < -2*time.Second || d > 2*time.Second {
		t.Errorf("t is %v from now", d)
	}
}

func TestMemLogKeepsNewestProfiles(t *testing.T) {
	dir := t.TempDir()
	stop := startMemLog(dir, time.Hour, 10*time.Millisecond, 3)
	// the Windows timer ticks at ~15 ms and a loaded machine skips ticks: wait for the keep limit, then for pruning to bite
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if files, _ := filepath.Glob(filepath.Join(dir, "heap-*.pprof")); len(files) >= 3 {
			break
		}
	}
	time.Sleep(60 * time.Millisecond)
	stop()
	if files, _ := filepath.Glob(filepath.Join(dir, "heap-*.pprof")); len(files) != 3 {
		t.Fatalf("%d heap profiles, want 3: %v", len(files), files)
	}
}

func TestMemLogOffByDefault(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	memLogMaybe(false, false)()
	memLogMaybe(true, true)() // -shot ignores -memlog
	if _, err := os.Stat(filepath.Join(os.Getenv("LOCALAPPDATA"), "usualsuspects")); err == nil {
		t.Fatal("the prof dir was created without -memlog")
	}
}
