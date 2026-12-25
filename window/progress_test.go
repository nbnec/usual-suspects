package main

import "testing"

// The "never moves back" memory was keyed by the display name, and every TV upload is named "Season NN", so one season
// inherited another's size and showed 100 % from its first second.
func TestBarProgressSameNameNewUpload(t *testing.T) {
	barMem.src, barMem.done = "", 0
	if got := barProgress(uploadKey("Season 02", "2026-10-29T10:00:00"), 19.6e9); got != 19.6e9 {
		t.Fatalf("first upload: got %v", got)
	}
	if got := barProgress(uploadKey("Season 02", "2026-10-29T12:00:00"), 1e9); got != 1e9 {
		t.Fatalf("new upload with the same name inherited the old progress: got %v, want 1e9", got)
	}
}

func TestBarProgressNeverMovesBack(t *testing.T) {
	barMem.src, barMem.done = "", 0
	k := uploadKey("Season 01", "2026-10-30T05:00:00")
	barProgress(k, 5e9)
	if got := barProgress(k, 4e9); got != 5e9 {
		t.Fatalf("same upload moved back: got %v, want 5e9", got)
	}
}
