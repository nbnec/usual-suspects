//go:build !windows

package main

import (
	"os"
	"path"
)

const configPath = "/etc/daybook/daybook.conf"

// tier0FlushSec is the store's FlushSec: the Linux service stops cleanly (systemd), and 10 s would put the busy budget 4.6 % under the 100 MB/day hard fail.
const tier0FlushSec = 60

// Built-ins are neutral: internet_addr, watcher_ip, cifs_share, mount_path, mount_host, mount_port and tailscale_socket are
// empty (off) until daybook.conf sets them, and a probe whose key is empty is not started (deps_linux.go).
func defaultConfig() Config {
	cred := "/etc/daybook/credentials"
	if d := os.Getenv("CREDENTIALS_DIRECTORY"); d != "" {
		cred = path.Join(d, "media")
	}
	return Config{
		DataDir:        "/var/lib/daybook",
		MaskExtraFile:  "/etc/daybook/mask-extra.conf",
		SocketPath:     "/run/daybook/stream.sock",
		CIFSStats:      "/proc/fs/cifs/Stats",
		SpaceFile:      "/var/lib/daybook/space.json",
		NamesFile:      "/var/lib/daybook/containers.json",
		MediaCredPath:  cred,
		TopN:           20,
		ProcScanSec:    1,
		DiskFloorBytes: 2 << 30,
		T1Days:         30,
		PaceReads:      true,
	}
}

// checkDataRoot is Windows-only: on Linux the unit's StateDirectory creates the data dir.
func checkDataRoot(Config) error { return nil }

// logConfigError is Windows-only: on Linux the unit's stderr goes to the journal.
func logConfigError(error) {}
