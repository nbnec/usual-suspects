// Display formats: the clock and the memory unit, chosen by the Units and Clock settings ("" is the default).
package main

import "fmt"

// clockLayout is a time layout for the clock setting; the default is 24 h.
func clockLayout(clock string, withSec bool) string {
	switch {
	case clock == "12h" && withSec:
		return "3:04:05 PM"
	case clock == "12h":
		return "3:04 PM"
	case withSec:
		return "15:04:05"
	}
	return "15:04"
}

func (u *ui) clock(withSec bool) string { return clockLayout(u.settings.Clock, withSec) }

// memUnit is the factor from bytes and the label of the memory unit; the default is GiB.
func (u *ui) memUnit() (scale float64, label string) {
	if u.settings.Units == "GB" {
		return 1e-9, "GB"
	}
	return 1.0 / (1 << 30), "GiB"
}

// gibText is a memory figure in GiB whatever the setting: the memory caps of the server menu are in GiB.
func gibText(b float64) string { return fmt.Sprintf("%.1f GiB", b/(1<<30)) }
