// The add-on hooks are called from the pipeline poll and the collector packet, in both builds (the test sets its own add-on).
package main

import (
	"net/http"
	"testing"
	"time"
)

// One runSlow cycle calls Poll and Files once each (Files closes stop, so the cycle stores nothing and returns); one
// collector packet calls Feed once.
func TestPipelineAddonHooksCalled(t *testing.T) {
	oldAddon, oldBase, oldQueue := addon, base, queueDir
	t.Cleanup(func() { addon, base, queueDir = oldAddon, oldBase, oldQueue })
	dir := t.TempDir()
	s := newStore()
	s.setPipelineDir(dir)
	stop := make(chan struct{})
	var polls, files, feeds int
	var gotDir string
	addon = pipeAddon{
		Poll: func(*http.Client, *pipeline) { polls++ },
		Files: func(_ *store, _ *pipeline, d string, _ <-chan struct{}) {
			files++
			gotDir = d
			close(stop)
		},
		Feed: func(*store, float64, map[string][2]float64) { feeds++ },
	}
	done := make(chan struct{})
	go func() { s.runSlow(stop); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("runSlow did not return after Files closed stop")
	}
	if polls != 1 || files != 1 || gotDir != dir {
		t.Errorf("one cycle: Poll %d, Files %d (dir %q), want 1, 1 (%q)", polls, files, gotDir, dir)
	}
	s.packet([]byte(`{"t":1000,"p":{"c:\\x\\firefox.exe":[1,2,0,0]}}`))
	if feeds != 1 {
		t.Errorf("one packet: Feed %d, want 1", feeds)
	}
}
