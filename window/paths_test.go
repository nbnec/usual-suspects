package main

import (
	"strings"
	"testing"
)

func TestElevateStaleTextPath(t *testing.T) {
	if !strings.Contains(staleText, `<the folder you installed from>\install.ps1`) {
		t.Errorf("staleText %q", staleText)
	}
}
