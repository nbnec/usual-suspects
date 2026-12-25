package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// No clickable draws a "[label]" any more: a source check over the drawing calls, so a bracket button can't come back.
// Brackets in recorded test text (a.shown, sideLines) and in plain text ("[masked]") are not drawn as a button.
func TestNoBracketButtons(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	draw := regexp.MustCompile(`\b(label|wrapLabel|ctlText|hdrTxt|hdrBtn|btnFace|button)\(.*"\[`)
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		n++
		for i, l := range strings.Split(string(b), "\n") {
			if draw.MatchString(l) {
				t.Errorf("%s:%d draws a bracket label: %s", f, i+1, strings.TrimSpace(l))
			}
		}
	}
	if n < 50 {
		t.Fatalf("read %d source files; run from the package folder", n)
	}
}
