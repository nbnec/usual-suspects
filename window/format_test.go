package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestClockFormats(t *testing.T) {
	for _, c := range []struct {
		clock   string
		withSec bool
		want    string
	}{
		{"", false, "15:04"}, {"24h", true, "15:04:05"}, {"12h", false, "3:04 PM"}, {"12h", true, "3:04:05 PM"},
	} {
		u := &ui{settings: &settings{Clock: c.clock}}
		if got := u.clock(c.withSec); got != c.want {
			t.Errorf("clock %q withSec %v = %q, want %q", c.clock, c.withSec, got, c.want)
		}
	}
}

func TestMemUnit(t *testing.T) {
	for _, c := range []struct{ units, want string }{{"", "2.00 GiB"}, {"GiB", "2.00 GiB"}, {"GB", "2.15 GB"}} {
		u := &ui{settings: &settings{Units: c.units}}
		scale, label := u.memUnit()
		if got := fmt.Sprintf("%.2f %s", 2*(1<<30)*scale, label); got != c.want {
			t.Errorf("units %q reads %q, want %q", c.units, got, c.want)
		}
	}
}

func TestGibText(t *testing.T) {
	if got := gibText(3 << 29); got != "1.5 GiB" {
		t.Errorf("gibText = %q", got)
	}
}

func TestClockSettingReachesText(t *testing.T) {
	tf := clockLayout("12h", true)
	if got := startText(133000000000000123, true, tf); !strings.HasSuffix(got, "AM") && !strings.HasSuffix(got, "PM") {
		t.Errorf("start text %q is not 12 h", got)
	}
	since := time.Date(2026, 1, 1, 21, 5, 0, 0, time.Local)
	if got := localDownState(since, nil, clockLayout("12h", false)); got != "collector down since 9:05 PM" {
		t.Errorf("down state %q", got)
	}
	f := redFlag{ID: "x", Host: tabLocal, What: "w", Since: since.Unix()}
	if _, b := alertFile("mypc", f, "warn", since, clockLayout("12h", false)); !strings.Contains(string(b), "since 9:05 PM") {
		t.Errorf("alert %s", b)
	}
}
