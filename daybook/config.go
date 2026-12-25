package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"daybook/capctl"
)

type Config struct {
	DataDir, SocketPath, InternetAddr, WatcherIP  string
	CIFSStats, CIFSShare                          string
	MountPath, MountHost, SpaceFile               string
	SpaceRemote                                   string // read by the daybook-space helper, not by the collector
	NamesFile, TailscaleSocket, MediaCredPath     string
	MaskExtraFile                                 string // optional extra masking rules (add only; see package mask)
	JobsFile, ConstableFile, NVMLPath, JobWrapper string // Windows only
	MountPort, TopN, ProcScanSec                  int
	CPURate, MemLimitMB, WSMinMB, MemLockMB       int // Windows only: fixed Job Object CPU cap (1/100 %; 0 = unset: adaptive), memory limit, working-set floor (MiB, 0 = off), VirtualLock budget (MiB, 0 = off)
	CPUFloorPct, CPUCeilingPct                    int // Windows only: the adaptive hard cap's range, % of one core (unused with cpu_rate)
	T1Days, T2Days                                int // retention of 1-min and 1-h history; T2Days 0 = 2 calendar years
	DiskFloorBytes                                uint64
	PaceReads                                     bool               // history reads pace themselves to the CPU cap (pace_reads on|off); off: unpaced, a measurement baseline
	StartSeq                                      uint64             // set by main from the store, not a file key
	Limits                                        string             // set by main: applyLimits' state, not a file key
	SetRate                                       func(uint32) error // set by main: moves the job's CPU rate; nil: no job (or Linux), not a file key
	Cap                                           *capctl.Ctl        // set by main with SetRate: the cap controller, whose rate the read pacer reads; not a file key
	MaskErr                                       []string           // set by main: LoadExtra problems, one event text each, not a file key
}

// LoadConfig applies key=value lines from path over the defaults. A missing file means defaults;
// an unknown or repeated key is an error, so a typo never falls back silently.
func LoadConfig(path string) (Config, error) {
	c := defaultConfig()
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	defer f.Close()
	strs := map[string]*string{
		"data_dir": &c.DataDir, "socket_path": &c.SocketPath, "internet_addr": &c.InternetAddr,
		"watcher_ip": &c.WatcherIP, "cifs_stats": &c.CIFSStats, "cifs_share": &c.CIFSShare,
		"mount_path": &c.MountPath, "mount_host": &c.MountHost, "space_file": &c.SpaceFile, "space_remote": &c.SpaceRemote,
		"names_file": &c.NamesFile, "tailscale_socket": &c.TailscaleSocket, "media_cred_path": &c.MediaCredPath,
		"jobs_file": &c.JobsFile, "job_wrapper": &c.JobWrapper, "constable_file": &c.ConstableFile, "nvml_path": &c.NVMLPath, "mask_extra_file": &c.MaskExtraFile,
	}
	ints := map[string]*int{"mount_port": &c.MountPort, "top_n": &c.TopN, "mem_limit_mb": &c.MemLimitMB, "t1_days": &c.T1Days}
	seen := map[string]bool{}
	memLockSet := false        // only a set mem_lock_mb is checked against mem_limit_mb + 256
	wsMinSet := false          // only a set ws_min_mb is checked against mem_limit_mb; a defaulted one shrinks (pinWorkingSet)
	var rateSet, pctSet string // the cap keys set, for the error naming both
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" {
			return c, fmt.Errorf("%s:%d: want key=value", path, n)
		}
		if seen[k] {
			return c, fmt.Errorf("%s:%d: %s set twice", path, n, k)
		}
		seen[k] = true
		switch {
		case strs[k] != nil:
			if v == "" {
				return c, fmt.Errorf("%s:%d: %s is empty", path, n, k)
			}
			*strs[k] = v
		case ints[k] != nil:
			i, err := strconv.Atoi(v)
			if err != nil || i <= 0 {
				return c, fmt.Errorf("%s:%d: %s must be a positive integer", path, n, k)
			}
			*ints[k] = i
		case k == "proc_scan_sec":
			i, err := strconv.Atoi(v)
			if err != nil || (i != 1 && i != 2 && i != 5) {
				return c, fmt.Errorf("%s:%d: %s must be 1, 2 or 5", path, n, k)
			}
			c.ProcScanSec = i
		case k == "cpu_rate": // JOBOBJECT_CPU_RATE_CONTROL_INFORMATION.CpuRate: 1..10000
			i, err := strconv.Atoi(v)
			if err != nil || i < 1 || i > 10000 {
				return c, fmt.Errorf("%s:%d: %s must be 1..10000", path, n, k)
			}
			c.CPURate, rateSet = i, k
		case k == "cpu_floor_pct" || k == "cpu_ceiling_pct": // % of one core; floor <= ceiling is checked after the whole file
			i, err := strconv.Atoi(v)
			if top := capctl.CPUCount() * 100; err != nil || i < 1 || i > top {
				return c, fmt.Errorf("%s:%d: %s must be 1..%d (cpu count x 100)", path, n, k, top)
			}
			if k == "cpu_floor_pct" {
				c.CPUFloorPct = i
			} else {
				c.CPUCeilingPct = i
			}
			pctSet = k
		case k == "t2_days":
			i, err := strconv.Atoi(v)
			if err != nil || i < 0 {
				return c, fmt.Errorf("%s:%d: %s must be 0 (2 years) or a positive integer", path, n, k)
			}
			c.T2Days = i
		case k == "ws_min_mb": // MiB, 0 = off; checked against mem_limit_mb after the whole file
			i, err := strconv.Atoi(v)
			if err != nil || i < 0 || (i > 0 && i < 16) {
				return c, fmt.Errorf("%s:%d: %s must be 0 (off) or at least 16", path, n, k)
			}
			c.WSMinMB, wsMinSet = i, true
		case k == "mem_lock_mb": // MiB, 0 = off; checked against mem_limit_mb + 256 after the whole file
			i, err := strconv.Atoi(v)
			if err != nil || i < 0 || (i > 0 && i < 32) {
				return c, fmt.Errorf("%s:%d: %s must be 0 (off) or at least 32", path, n, k)
			}
			c.MemLockMB, memLockSet = i, true
		case k == "pace_reads":
			if v != "on" && v != "off" {
				return c, fmt.Errorf("%s:%d: %s must be on or off", path, n, k)
			}
			c.PaceReads = v == "on"
		case k == "disk_floor_bytes":
			u, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				return c, fmt.Errorf("%s:%d: %s must be a byte count", path, n, k)
			}
			c.DiskFloorBytes = u
		default:
			return c, fmt.Errorf("%s:%d: unknown key %q", path, n, k)
		}
	}
	if err := sc.Err(); err != nil {
		return c, err
	}
	if wsMinSet && c.MemLimitMB > 0 && c.WSMinMB > c.MemLimitMB*3/4 { // MemLimitMB is 0 (unused) on Linux
		return c, fmt.Errorf("%s: ws_min_mb %d is above 3/4 of mem_limit_mb %d (%d)", path, c.WSMinMB, c.MemLimitMB, c.MemLimitMB*3/4)
	}
	if memLockSet && c.MemLimitMB > 0 && c.MemLockMB > c.MemLimitMB+256 { // image pages are not charged as commit: the job limit plus an image allowance
		return c, fmt.Errorf("%s: mem_lock_mb %d is above mem_limit_mb %d + 256 (%d)", path, c.MemLockMB, c.MemLimitMB, c.MemLimitMB+256)
	}
	if rateSet != "" && pctSet != "" {
		return c, fmt.Errorf("%s: %s and %s are both set: cpu_rate is a fixed cap, the percentages an adaptive one; keep one", path, rateSet, pctSet)
	}
	if c.CPUCeilingPct > 0 && c.CPUFloorPct > c.CPUCeilingPct { // both 0 (unused) on Linux unless set
		return c, fmt.Errorf("%s: cpu_floor_pct %d is above cpu_ceiling_pct %d", path, c.CPUFloorPct, c.CPUCeilingPct)
	}
	return c, nil
}

// capRates is the hard cap's floor and ceiling as CpuRate values: a set cpu_rate is fixed (floor = ceiling), otherwise
// the percentages of one core. applyLimits and the controller both take it, so the limits string and the steps agree.
func capRates(c Config) (floor, ceil uint32) {
	if c.CPURate > 0 {
		return uint32(c.CPURate), uint32(c.CPURate)
	}
	n := capctl.CPUCount()
	return capctl.Rate(float64(c.CPUFloorPct), n), capctl.Rate(float64(c.CPUCeilingPct), n)
}

// restartTask restarts the Windows collector; run it in an elevated PowerShell 7.
const restartTask = `Stop-ScheduledTask -TaskPath '\usualsuspects\' -TaskName 'daybook'; Start-ScheduledTask -TaskPath '\usualsuspects\' -TaskName 'daybook'`

// mediaConfHint explains a media.conf that exists but cannot be read (a missing one means media is off, no problem).
// media.conf is read only at start, so the fix ends with the restart; the command stands alone on its line.
func mediaConfHint(err error, path string) error {
	return fmt.Errorf("%w; fix the permissions of %s or remove it, then restart the collector, in an elevated PowerShell 7:\n%s", err, path, restartTask)
}
