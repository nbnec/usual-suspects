//go:build !windows

package capctl

import "runtime"

// CPUCount is the logical CPU count (no Job Object cap off Windows; used for the config range check).
func CPUCount() int { return runtime.NumCPU() }
