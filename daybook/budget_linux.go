package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// budgetFromCPUMax is the CPU-s per s a cgroup v2 cpu.max allows ("quota period"; Linux's CPUQuota=10 % with its 1-s period is
// "100000 1000000", 0.1), and whether there is a cap at all. No cap ("max ..."), a missing or unreadable file, or anything it cannot
// parse gives capped false with 0.1, a tenth of one core: shedBudget's value for the shed rule, never one to pace reads to.
func budgetFromCPUMax(path string) (budget float64, capped bool) {
	const fallback = shedBudget0
	b, err := os.ReadFile(path)
	if err != nil {
		return fallback, false
	}
	q, p, ok := strings.Cut(strings.TrimSpace(string(b)), " ")
	quota, err1 := strconv.ParseFloat(q, 64)
	period, err2 := strconv.ParseFloat(p, 64)
	if !ok || err1 != nil || err2 != nil || quota <= 0 || period <= 0 {
		return fallback, false
	}
	return quota / period, true
}

// shedBudget is the shed rule's CPU budget on Linux: the unit's cpu.max, or 0.1 when uncapped.
func shedBudget(Config) float64 {
	b, _ := budgetFromCPUMax(cpuMaxPath("/proc/self/cgroup", "/sys/fs/cgroup"))
	return b
}

// cpuMaxPath is the cpu.max under root (/sys/fs/cgroup) of this process's own cgroup, from the cgroup v2 line
// ("0::/path") of cgroupFile (/proc/self/cgroup); "" when there is none (cgroup v1, or no file).
func cpuMaxPath(cgroupFile, root string) string {
	b, err := os.ReadFile(cgroupFile)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(l, "0::"); ok {
			return filepath.Join(root, p, "cpu.max")
		}
	}
	return ""
}

// paceRate is the read pacer's rate on Linux: the unit's cpu.max, never at a ceiling; nil (reads unpaced) when the
// cgroup has no cap, as on Windows without a job.
func paceRate(Config) func() (float64, bool) {
	return paceRateFrom("/proc/self/cgroup", "/sys/fs/cgroup")
}

// paceRateFrom is paceRate with its files named, for tests.
// shortcut: cpu.max is read once at start; a systemctl set-property on the running unit needs a collector restart.
func paceRateFrom(cgroupFile, root string) func() (float64, bool) {
	b, capped := budgetFromCPUMax(cpuMaxPath(cgroupFile, root))
	if !capped {
		return nil
	}
	return func() (float64, bool) { return b, false }
}
