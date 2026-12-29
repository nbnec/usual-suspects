// Readable names: executable path -> program name.
package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const progCacheMax = 4096 // distinct paths kept; past it the cache starts over

var (
	progMu    sync.Mutex
	progCache = map[string]string{}
	descSplit = regexp.MustCompile(`\s+[-–]\s+`)
)

// programName: overrides first, then the executable's FileDescription (cut at " - "), then the file name.
func programName(path string) string {
	if strings.HasPrefix(path, "pid ") { // constable's "pid N (exited)": one string per PID, so never cached
		return "exited process"
	}
	progMu.Lock()
	if n, ok := progCache[path]; ok {
		progMu.Unlock()
		return n
	}
	progMu.Unlock()
	p := path
	base := filepath.Base(p)
	name := ""
	switch {
	case strings.Contains(p, `\jellyfin mpv shim\`):
		name = "Jellyfin MPV Shim"
	case strings.Contains(p, `\chocolatey\lib\rsync\`) && strings.HasSuffix(p, `\ssh.exe`):
		name = "rsync upload (ssh)"
	case strings.HasSuffix(p, `\rsync.exe`):
		name = "rsync"
	case strings.HasSuffix(p, `\rclone.exe`):
		name = "rclone"
	case strings.HasSuffix(p, `\system32\openssh\ssh.exe`):
		name = "OpenSSH client"
	case strings.HasPrefix(base, "claude.exe"):
		name = "Claude Code"
	case strings.HasSuffix(p, `\svchost.exe`):
		name = "Windows services (svchost)"
	case p == "system":
		name = "Windows kernel (System)"
	case p == "idle":
		name = "Idle"
	case strings.HasSuffix(p, `\jellyfin\jellyfin.exe`):
		name = "Jellyfin server"
	case base == "python.exe" || base == "pythonw.exe":
		parts := strings.Split(p, `\`)
		name = "Python"
		for i, x := range parts {
			if x == ".venv" && i > 0 {
				name = "Python: " + parts[i-1]
			}
		}
	}
	if name == "" && openablePath(p) {
		if _, err := os.Stat(p); err == nil {
			d := versionString(p, "FileDescription")
			if d == "" {
				d = versionString(p, "ProductName")
			}
			name = descName(d)
		}
	}
	// An executable deleted or replaced (updater) while running lives on under \$recycle.bin\ with a binary file name, which
	// drew as rows of U+FFFD.
	if name == "" && strings.Contains(p, `\$recycle.bin\`) {
		name = "Deleted program (still running)"
	}
	if name == "" {
		name = strings.Map(func(r rune) rune {
			if r == utf8.RuneError || !unicode.IsPrint(r) {
				return -1
			}
			return r
		}, base)
		if name == "" {
			name = "unnamed program"
		}
	}
	progMu.Lock()
	if len(progCache) >= progCacheMax {
		clear(progCache)
	}
	progCache[path] = name
	progMu.Unlock()
	return name
}

// descName is a version-info description cut at " - "; "" when it names nothing (a Chocolatey shim with no description of
// its own says "ShimGen generated shim"), so the caller falls back to the file name.
func descName(d string) string {
	n := strings.TrimSpace(descSplit.Split(d, 2)[0])
	if n == "ShimGen generated shim" {
		return ""
	}
	return n
}

// openablePath: a drive-letter path only (c:\...). The path comes from the unauthenticated localhost UDP port, and a UNC or
// device path (\\host\share, \\?\UNC\..., \??\UNC\..., //host/share) makes os.Stat and GetFileVersionInfo contact the host
// (NTLM) on the UI goroutine.
func openablePath(p string) bool { return len(filepath.VolumeName(p)) == 2 && filepath.IsAbs(p) }
