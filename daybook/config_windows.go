package main

import (
	"fmt"
	"os"
	"path/filepath"
)

const configPath = DaybookDir + `\daybook.conf`

// tier0FlushSec is the store's FlushSec: the Windows collector is killed hard (Stop-Process), never closed: a hard stop loses at most this much.
const tier0FlushSec = 10

func defaultConfig() Config {
	return Config{
		DataDir:        DaybookDir,
		SocketPath:     SocketPath,
		MaskExtraFile:  DaybookDir + `\mask-extra.conf`,
		ProcScanSec:    2,
		TopN:           20,
		DiskFloorBytes: 2 << 30,
		// JobsFile stays empty: job groups are off until a jobs file is named.
		ConstableFile: ConstableDir + `\constable.json`,
		NVMLPath:      `C:\Windows\System32\nvml.dll`,
		MediaCredPath: DaybookDir + `\media.conf`,
		CPUFloorPct:   15, // adaptive hard cap (cpu_rate unset): 15 % of one core on a busy machine
		CPUCeilingPct: 50, // up to 50 % when it is idle
		MemLimitMB:    300,
		WSMinMB:       200, // about the steady total working set, catch-up peaks included (p95 176, max 184 MiB)
		MemLockMB:     384, // image pages (exe + DLLs incl. NVML, >= 98 MiB measured) plus private commit up to the 225-MiB Go soft limit; about 1.2 % of 32 GB
		T1Days:        7,
		T2Days:        7,
		PaceReads:     true,
	}
}

// checkDataRoot refuses to start when DataDir's parent (DataRoot in the default layout) is missing: the installer creates
// it with the right ACL, and SYSTEM creating it here would give it ProgramData's inherited one.
func checkDataRoot(cfg Config) error {
	root := filepath.Dir(filepath.Clean(cfg.DataDir))
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return fmt.Errorf("daybook: %s is missing; install Usual Suspects with install.ps1", root)
	}
	return nil
}
