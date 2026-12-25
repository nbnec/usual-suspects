package main

// The history log's place (%LOCALAPPDATA%), the pipeline view being off unless settings name a folder, and the health read.
// Synthetic fixtures only.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHistDirLocalAppData(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	if got, want := histDir(), filepath.Join(tmp, "usualsuspects", "history"); got != want {
		t.Fatalf("histDir = %q, want %q", got, want)
	}
}

// A -shot run deletes no history file; a normal start removes those older than 30 days.
func TestShotKeepsOldHistory(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	p := filepath.Join(histDir(), "20260901.csv")
	writeFile(t, p, "time\n")
	old := time.Now().Add(-40 * 24 * time.Hour)
	os.Chtimes(p, old, old)
	newStore().startHistory(true)
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("-shot deleted the old file: %v", err)
	}
	newStore().startHistory(false)
	if _, err := os.Stat(p); err == nil {
		t.Fatal("a normal start kept a 40-day-old file")
	}
}

func TestPipelineOffByDefault(t *testing.T) {
	oldBase, oldQueue := base, queueDir
	t.Cleanup(func() { base, queueDir = oldBase, oldQueue })
	var starts atomic.Int32
	started := make(chan struct{}, 1)
	old := runSlowFn
	runSlowFn = func(*store, <-chan struct{}) { starts.Add(1); started <- struct{}{} }
	t.Cleanup(func() { runSlowFn = old })

	if d := (&settings{}).PipelineDir; d != "" {
		t.Fatalf("PipelineDir default %q, want empty", d)
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	if s := loadSettings(); s.PipelineDir != "" {
		t.Fatalf("loaded default PipelineDir %q", s.PipelineDir)
	}
	st := newStore()
	st.startPipeline("")
	time.Sleep(20 * time.Millisecond)
	if starts.Load() != 0 || !reflect.DeepEqual(st.pipe, pipeline{}) {
		t.Fatalf("off: %d starts, pipe %+v", starts.Load(), st.pipe)
	}

	// Set: base and queueDir follow the folder, and the poll starts once.
	dir := t.TempDir()
	st.startPipeline(dir)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("runSlow not started with PipelineDir set")
	}
	if base != dir || queueDir != filepath.Join(dir, "queue") {
		t.Fatalf("base %q queueDir %q", base, queueDir)
	}
}

// constable-health.json is read on the general side, whether or not a pipeline folder is set.
func TestRunHealthReads(t *testing.T) {
	old := healthPath
	t.Cleanup(func() { healthPath = old })
	healthPath = filepath.Join(t.TempDir(), "constable-health.json")
	writeFile(t, healthPath, `{"late": 4}`)
	st := newStore()
	st.readHealth()
	st.mu.Lock()
	late, _ := st.health["late"].(float64)
	st.mu.Unlock()
	if late != 4 {
		t.Fatalf("health = %v", st.health)
	}
}

// The history header ends with the two ping columns, and a day file written with it loads the second one.
func TestHistoryHeaderAndPing2Load(t *testing.T) {
	want := []string{"time", "wifi_up", "wifi_down"}
	for _, g := range groups {
		want = append(want, g.slug+"_up", g.slug+"_down")
	}
	want = append(want, "router_ms", "ping2_ms")
	if got := histCols(); !reflect.DeepEqual(got, want) {
		t.Fatalf("histCols = %v, want %v", got, want)
	}

	t.Setenv("LOCALAPPDATA", t.TempDir())
	at := time.Now().Add(-60 * time.Second)
	row := make([]string, len(want))
	row[0], row[len(row)-1] = at.Format("2006-01-02T15:04:05"), "31"
	writeFile(t, filepath.Join(histDir(), at.Format("20060102")+".csv"), strings.Join(want, ",")+"\n"+strings.Join(row, ",")+"\n")
	st := newStore()
	st.loadHistory(false)
	if _, _, b := st.lat.view(0); len(b) != 1 || b[0] != 31 {
		t.Fatalf("latency ring second values %v, want [31]", b)
	}
}
