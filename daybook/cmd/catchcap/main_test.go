package main

import "testing"

func TestParseLine(t *testing.T) {
	cases := []struct {
		name   string
		line   string
		frame  bool
		t      int64
		commit uint64
	}{
		{"frame", `{"kind":"frame","frame":{"seq":7,"t":1793689951,"host":{},"self":{"cpu":1.5,"rss":9,"mem_commit":123456,"tickMs":2}}}`, true, 1793689951, 123456},
		{"frame without commit", `{"kind":"frame","frame":{"seq":7,"t":42,"self":{"cpu":0}}}`, true, 42, 0},
		{"ping", `{"kind":"ping","t":1793689951000,"rx":1}`, false, 0, 0},
		{"lag", `{"kind":"lag"}`, false, 0, 0},
		{"garbled frame", `{"kind":"frame","frame":{"seq":x`, true, 0, 0},
	}
	for _, c := range cases {
		frame, tt, commit := parseLine([]byte(c.line))
		if frame != c.frame || tt != c.t || commit != c.commit {
			t.Errorf("%s: got (%v, %d, %d), want (%v, %d, %d)", c.name, frame, tt, commit, c.frame, c.t, c.commit)
		}
	}
}

func TestSplit(t *testing.T) {
	// first line at 2.7 s; a 3 s gap before a batch start; sub-second gaps are encode/send.
	at := []float64{2.7, 2.8, 2.9, 5.9, 6.0, 6.1}
	store, other := split(at, 6.1)
	if store < 5.69 || store > 5.71 || other < 0.39 || other > 0.41 {
		t.Errorf("split = (%.2f, %.2f), want (5.70, 0.40)", store, other)
	}
}
