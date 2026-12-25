package capctl

import "golang.org/x/sys/windows"

// CPUCount is the logical CPUs CpuRate counts against: every active processor in every group.
func CPUCount() int { return int(windows.GetActiveProcessorCount(windows.ALL_PROCESSOR_GROUPS)) }
