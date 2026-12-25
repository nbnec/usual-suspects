// The server command model: the window builds copyable commands for the user to paste into PowerShell 7; it never runs them.
// Every command is one bash string inside single quotes on the ssh line, so no built step may contain a single quote,
// and every target field that reaches a command is validated against a strict pattern first.
package main

import (
	"fmt"
	"regexp"
)

type targetKind int

const (
	tNone targetKind = iota
	tProc
	tUnit
	tContainer
)

type remoteTarget struct {
	Kind  targetKind
	PID   int    // tProc
	Start uint64 // tProc: /proc/<pid>/stat field 22 (jiffies), = procRow.Start on the server
	Unit  string // tUnit: "<name>.service", the cgroup leaf
	CID   string // tContainer: 64 hex from the leaf "docker-<id>.scope"
	Comm  string // tProc: the server's comm for the PID (targetsFor); the lockout matches it, so empty refuses every acting entry; never in a command
}

type step struct{ Label, Bash string }

type remoteCmd struct {
	Title, Changes string   // Changes: what it changes, for how long, its limits; "Nothing (read-only)." for inspections
	Steps          []step   // usually one; cleanups have "Size now" then the action
	Undo           *step    // non-nil for every lasting change
	Words          []string // command words explained, in order (keys of words)
	Refused        string   // non-empty: not built, and why
}

// The ssh the constructor's copyable text shares (remoteSSH, built from the settings in remotesettings.go). The window
// never runs it: it holds no root ssh (the bandwidth controller publishes the server's state in bw-state.json;
// TestNoRootSSHInWindow).
const sshExe = `C:\Windows\System32\OpenSSH\ssh.exe`

// remoteSSH is the admin ssh call the user pastes.
func remoteSSH() string { return remoteCfg.adminSSH() }

var (
	reUnit = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]{0,199}\.service$`)
	reCID  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// validTarget names the offending field. The patterns admit no space, quote, $, ;, backtick, backslash, newline or
// non-ASCII rune, and no leading "-" (which a command would read as an option).
func validTarget(t remoteTarget) error {
	switch t.Kind {
	case tProc:
		if t.PID <= 1 {
			return fmt.Errorf("PID %d: must be above 1", t.PID)
		}
		if t.Start == 0 {
			return fmt.Errorf("Start: unknown (0), so the process cannot be checked")
		}
	case tUnit:
		if !reUnit.MatchString(t.Unit) {
			return fmt.Errorf("Unit %q: not a plain <name>.service", t.Unit)
		}
	case tContainer:
		if !reCID.MatchString(t.CID) {
			return fmt.Errorf("CID %q: not 64 lower-case hex digits", t.CID)
		}
	default:
		return fmt.Errorf("Kind %d: no target", t.Kind)
	}
	return nil
}

// identityPrefix checks on the server that the target is still the one selected, and stops with exit 1 if not.
// Host commands take none; an invalid target, tNone included, gets a prefix that always refuses.
func identityPrefix(t remoteTarget) string {
	if validTarget(t) != nil {
		return `{ echo "refused: invalid target"; exit 1; }; `
	}
	switch t.Kind {
	case tProc:
		// Field 22 of /proc/<pid>/stat is the 20th after the ") " that ends the comm field (comm may hold spaces).
		return fmt.Sprintf(`s=$(sed -E "s/^.*\) //" /proc/%d/stat 2>/dev/null | cut -d" " -f20); [ "$s" = %d ] || { echo "refused: process %d is gone or changed (start $s, expected %d)"; exit 1; }; `,
			t.PID, t.Start, t.PID, t.Start)
	case tUnit:
		return fmt.Sprintf(`systemctl cat -- %s >/dev/null 2>&1 || { echo "refused: unit %s does not exist"; exit 1; }; `, t.Unit, t.Unit)
	default: // tContainer
		return fmt.Sprintf(`docker inspect --type container %s >/dev/null 2>&1 || { echo "refused: container %s is gone"; exit 1; }; `, t.CID, t.CID[:12])
	}
}

// psLine is the PowerShell 7 line the user pastes: the ssh call with the bash string in single quotes.
func psLine(bash string) string { return remoteSSH() + " '" + bash + "'" }
