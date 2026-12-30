// The server catalogue: the commands the window offers for a process, a service, a container or the host.
// It only builds text for the user to copy; nothing here runs anything.
package main

import (
	"fmt"
	"regexp"
	"strings"
)

// remoteSched is sda's active disk scheduler. The window has no live source for it, so it is
// a constant: update it if the server's kernel or disk changes.
const remoteSched = "none"

type selSpan struct{ From, To int64 } // unix s; zero: no selection (`span` is a text span, ui.go)

const composeNote = " If this container is part of a compose stack, `docker compose up` may recreate it."

// The lockout sets: what keeps the user's access and every service up. Stop, TERM, KILL, the OOM preference and memory
// caps are never built for them, nor TERM, KILL and the OOM preference for any process inside a locked unit
// (matched on the server's real process names, not only unit names).
func lockoutProc(comm string) bool {
	switch comm {
	case "dockerd", "containerd", "dbus-daemon", "dbus-broker", "sshd", "sshd-session", "systemd", "tailscaled", "init":
		return true
	}
	return strings.HasPrefix(comm, "containerd-shim") || strings.HasPrefix(comm, "systemd-")
}

// lockoutUnit takes the full unit name (validTarget admits only *.service).
func lockoutUnit(unit string) bool {
	switch unit {
	case "tailscaled.service", "ssh.service", "sshd.service", "docker.service", "containerd.service", "dbus.service":
		return true
	}
	return strings.HasPrefix(unit, "systemd-")
}

// lockedGroup keeps a mapped group; an unmapped one (no cgroups yet, an ambiguous name, daybook's fallback leaf name)
// becomes the locked unit the row's Group names, so procCmds' lockout never fails open for lack of a cgroup match.
func lockedGroup(group remoteTarget, rowGroup string) remoteTarget {
	if group.Kind != tNone {
		return group
	}
	for _, u := range []string{rowGroup + ".service", rowGroup} {
		if strings.HasSuffix(u, ".service") && lockoutUnit(u) {
			return remoteTarget{Kind: tUnit, Unit: u}
		}
	}
	return group
}

// restartNote: whether a unit restart is offered, and what it drops.
func restartNote(unit string) (string, bool) {
	switch unit {
	case "tailscaled.service", "ssh.service", "sshd.service":
		return " Note: your ssh session and this tab drop for a few seconds.", true
	case "docker.service", "containerd.service":
		return " Note: every container restarts, Jellyfin included.", true
	}
	return "", !lockoutUnit(unit)
}

func lockedText(name string) string {
	return "never offered for " + name + ": the remote needs it to stay reachable and running"
}

// refusedAll: an invalid target gets one refused entry, so the always-refusing prefix stays a backstop.
func refusedAll(why string) []remoteCmd {
	return []remoteCmd{{Title: "Commands", Refused: "not built: " + why}}
}

func one(title, changes, bash string, w ...string) remoteCmd {
	return remoteCmd{Title: title, Changes: changes, Steps: []step{{"Run", bash}}, Words: w}
}

func withUndo(c remoteCmd, bash string) remoteCmd {
	c.Undo = &step{"Undo", bash}
	return c
}

const readOnly = "Nothing (read-only)."

// procCmds: commands for process t, whose service or container is group (zero when it has none, from targetsFor).
func procCmds(t remoteTarget, group remoteTarget) []remoteCmd {
	if t.Kind != tProc {
		return refusedAll("not a process")
	}
	if err := validTarget(t); err != nil {
		return refusedAll(err.Error())
	}
	p, pid := identityPrefix(t), t.PID
	nice := func(n int) string {
		return p + fmt.Sprintf(`ps -L -o tid,ni -p %d; for t in /proc/%d/task/*; do renice --priority %d -p ${t##*/}; done`, pid, pid, n)
	}
	oom := func(v int) string {
		return p + fmt.Sprintf(`cat /proc/%d/oom_score_adj; echo %d > /proc/%d/oom_score_adj`, pid, v, pid)
	}
	oomUndo := p + fmt.Sprintf(`echo 0 > /proc/%d/oom_score_adj`, pid)
	const niceTail = "per thread; lasts until the process exits; new threads start at the old value; the undo sets the normal value (0), not the previous one. It prints the current values first."
	const oomTail = "lasts until the process exits; the undo sets the normal value (0), not the previous one. It prints the current value first."

	cs := []remoteCmd{
		one("Command line", readOnly+" "+remoteCfg.label()+" never sends command lines; this prints it there.",
			p+fmt.Sprintf(`tr "\0" " " </proc/%d/cmdline; echo`, pid), "tr", "echo"),
		one("End politely (TERM)", "Asks the process to exit; it can save and clean up first; systemd or docker may start it again.",
			p+fmt.Sprintf(`kill -TERM %d`, pid), "kill"),
		one("End forcefully (KILL)", "Ends it at once: cannot save or clean up; try TERM first; systemd or docker may start it again.",
			p+fmt.Sprintf(`kill -KILL %d`, pid), "kill"),
	}
	cs = append(cs,
		withUndo(one("CPU priority: set to 10 (lower)", "Lowers its CPU priority to 10: "+niceTail, nice(10), "ps", "for", "renice"), nice(0)),
		one("CPU priority: set to 0 (normal)", "Sets its CPU priority to the normal value (0): "+niceTail, nice(0), "ps", "for", "renice"),
	)
	cs = append(cs, ioniceCmds(t, remoteSched)...)
	cs = append(cs,
		withUndo(one("OOM: kill this first", "When memory runs out, the kernel kills it first (500); "+oomTail, oom(500), "cat", "echo", "oom_score_adj"), oomUndo),
		withUndo(one("OOM: protect partly", "When memory runs out, the kernel kills it later (-500); "+oomTail, oom(-500), "cat", "echo", "oom_score_adj"), oomUndo),
	)
	// End and the OOM entries are refused for the lockout (the OOM undo writes 0, stripping a daemon's own protection);
	// every acting entry is refused for an unknown comm, since the lockout can't be checked.
	why, all := "", false
	switch {
	case t.Comm == "":
		why, all = "not built: the process name is unknown, so Usual Suspects can't check that it is not one it never ends", true
	case lockoutProc(t.Comm):
		why = lockedText(t.Comm)
	case group.Kind == tUnit && lockoutUnit(group.Unit):
		why = "runs inside " + group.Unit + ", which Usual Suspects never stops; the remote needs it to stay reachable and running"
	}
	for i, c := range cs {
		ending := strings.HasPrefix(c.Title, "End ") || strings.HasPrefix(c.Title, "OOM: ")
		if why != "" && c.Refused == "" && (ending || all && !strings.HasPrefix(c.Changes, readOnly)) {
			cs[i] = remoteCmd{Title: c.Title, Refused: why}
		}
	}
	return cs
}

// ioniceCmds builds the disk-priority entries for a scheduler: BFQ honours classes and levels, mq-deadline the class
// only, none neither. t must already be a valid process target.
func ioniceCmds(t remoteTarget, sched string) []remoteCmd {
	low, idle := "Disk priority: low", "Disk priority: idle"
	switch sched {
	case "bfq", "mq-deadline":
	default:
		why := "has no effect on this remote (disk scheduler " + sched + ")"
		return []remoteCmd{{Title: low, Refused: why}, {Title: idle, Refused: why}}
	}
	p, pid := identityPrefix(t), t.PID
	io := func(c string) string {
		return p + fmt.Sprintf(`ionice -p %d; for t in /proc/%d/task/*; do ionice %s -p ${t##*/}; done`, pid, pid, c)
	}
	const tail = "per thread; lasts until the process exits; new threads start at the old value; the undo sets the default class (0), not the previous one. It prints the current value first."
	lowC := withUndo(one(low, "Best effort, lowest level (class 2, level 7): "+tail, io("-c 2 -n 7"), "ionice", "for"), io("-c 0"))
	if sched == "mq-deadline" {
		lowC = remoteCmd{Title: low, Refused: "not offered: the mq-deadline scheduler honours the class only, not the level"}
	}
	return []remoteCmd{lowC,
		withUndo(one(idle, "Uses the disk only when nothing else does (class 3): "+tail, io("-c 3"), "ionice", "for"), io("-c 0"))}
}

// groupCmds: commands for a service or a container. capGiB is the UI's memory cap choice (1, 2 or 4); memAnon is
// the group's current anonymous memory, from the newest frame (for the
// "uses about" text and the above-current-use guard). Restart has no Undo (it has no inverse).
func groupCmds(t remoteTarget, sel selSpan, capGiB int, memAnon uint64) []remoteCmd {
	if t.Kind != tUnit && t.Kind != tContainer {
		return refusedAll("not a service or container")
	}
	if err := validTarget(t); err != nil {
		return refusedAll(err.Error())
	}
	p := identityPrefix(t)
	capWhy := ""
	switch {
	case capGiB != 1 && capGiB != 2 && capGiB != 4:
		capWhy = fmt.Sprintf("the cap must be 1, 2 or 4 GiB, not %d", capGiB)
	case uint64(capGiB)<<30 <= memAnon:
		capWhy = "the cap must be above the current use (about " + gibText(float64(memAnon)) + ")"
	}
	ranged := sel.From > 0 && sel.To > sel.From
	logsWhat := " The last 15 minutes."
	if ranged {
		logsWhat = " The selected range."
	}

	if t.Kind == tUnit {
		u, name := t.Unit, strings.TrimSuffix(t.Unit, ".service")
		logs := p + `journalctl -u ` + u + ` --since -15min --no-pager`
		if ranged {
			logs = p + fmt.Sprintf(`journalctl -u %s --since @%d --until @%d --no-pager`, u, sel.From, sel.To)
		}
		verb := func(v string) string { return p + `systemctl ` + v + ` -- ` + u }
		restart := one("Restart", "Stops and starts the service; it is unavailable for a moment.", verb("restart"), "systemctl")
		if note, ok := restartNote(u); ok {
			restart.Changes += note
		} else {
			restart = remoteCmd{Title: "Restart", Refused: lockedText(name)}
		}
		stop := one("Stop", "Stops the service until you start it again, or until the next boot if it is enabled.", verb("stop"), "systemctl")
		mem := withUndo(one("Memory soft limit (MemoryHigh)",
			fmt.Sprintf("Sets a soft memory limit of %d GiB: slows it down above the limit, does not kill; until reboot; it uses about %s now.", capGiB, gibText(float64(memAnon))),
			p+fmt.Sprintf(`systemctl set-property --runtime -- %s MemoryHigh=%dG`, u, capGiB), "systemctl", "MemoryHigh"),
			p+`systemctl set-property --runtime -- `+u+` MemoryHigh=infinity`)
		if lockoutUnit(u) {
			stop = remoteCmd{Title: "Stop", Refused: lockedText(name)}
			mem = remoteCmd{Title: mem.Title, Refused: lockedText(name)}
		} else if capWhy != "" {
			mem = remoteCmd{Title: mem.Title, Refused: capWhy}
		}
		return []remoteCmd{
			one("Status", readOnly, verb("status --no-pager"), "systemctl"),
			one("Logs", readOnly+logsWhat, logs, "journalctl"),
			one("Process tree", readOnly, p+`systemd-cgls --no-pager -u `+u, "systemd-cgls"),
			restart, stop,
			one("Start", "Starts the service if it is stopped.", verb("start"), "systemctl"),
			mem,
		}
	}

	c := t.CID
	logs := p + `docker logs --since 15m ` + c
	if ranged {
		logs = p + fmt.Sprintf(`docker logs --since %d --until %d %s`, sel.From, sel.To, c)
	}
	mem := one("Memory hard limit",
		fmt.Sprintf("Sets a memory limit of %d GiB, a hard limit: the container is killed if it goes above; lasts until the container is recreated; no undo: removed only by recreating the container; it uses about %s now.", capGiB, gibText(float64(memAnon))),
		p+fmt.Sprintf(`docker update --memory %dg --memory-swap %dg %s`, capGiB, capGiB, c), "docker update")
	if capWhy != "" {
		mem = remoteCmd{Title: mem.Title, Refused: capWhy}
	}
	cs := []remoteCmd{
		one("Status", readOnly, p+`docker ps --filter id=`+c+` --no-trunc`, "docker ps"),
		one("Logs", readOnly+logsWhat, logs, "docker logs"),
		one("Restart", "Stops and starts the container; it is unavailable for a moment.", p+`docker restart `+c, "docker restart"),
		one("Stop", "Stops the container (TERM, then KILL after a grace period) until you start it again.", p+`docker stop `+c, "docker stop"),
		one("Start", "Starts the container if it is stopped.", p+`docker start `+c, "docker start"),
		mem,
	}
	for i := range cs {
		if cs[i].Refused == "" {
			cs[i].Changes += composeNote
		}
	}
	return cs
}

// hostCmds: the cleanups have no Undo (they delete; their Changes say "cannot be undone").
func hostCmds() []remoteCmd {
	clean := func(title, changes, size, act string, w ...string) remoteCmd {
		return remoteCmd{Title: title, Changes: changes, Steps: []step{{"Size now", size}, {"Clean up", act}}, Words: w}
	}
	return []remoteCmd{
		one("Usage per service", readOnly, `systemd-cgtop -n 2 -d 1 -b --order=cpu`, "systemd-cgtop"),
		one("Folder sizes", readOnly, `du -xsh /var/lib/docker /var/log/journal /var/cache/apt 2>/dev/null`, "du"),
		clean("Clean up Docker", "Deletes dangling images (untagged, unused) and the build cache; cannot be undone; tagged images, containers and volumes stay.",
			`docker system df`, `docker image prune -f; docker builder prune -f`, "docker system df", "docker image prune", "docker builder prune"),
		clean("Clean up the journal", "Deletes journal files older than 14 days; cannot be undone.",
			`journalctl --disk-usage`, `journalctl --vacuum-time=14d`, "journalctl"),
		clean("Clean up apt's package cache", "Deletes downloaded package files; cannot be undone; apt downloads them again when needed.",
			`du -xsh /var/cache/apt/archives`, `apt-get clean`, "du", "apt-get"),
	}
}

var userGroupName = regexp.MustCompile(` \(user\)(-\d+)?$`)

// targetsFor maps a server process row to its own target and its group's, using the newest frame's cgroups.
// cg is the matched cgroup (its name and current memory, for the UI); why says why there is no group target.
// A login session (a cgroup of kind "user", or a row group named "<user> (user)", optionally clash-suffixed "-<digits>") never gets one: its Stop, Restart,
// cap and docker commands would hit the person's whole session. The name test covers a tick where the user group is
// missing and a same-named container is the only match; trusting a name can only refuse, never build.
func targetsFor(row procRow, cgs []serverCgroup) (proc, group remoteTarget, cg serverCgroup, why string) {
	proc = remoteTarget{Kind: tProc, PID: row.PID, Start: row.Start, Comm: row.Comm}
	const userWhy = "in a login session, not a service or container"
	if userGroupName.MatchString(row.Group) {
		return proc, remoteTarget{}, serverCgroup{}, userWhy
	}
	var m []serverCgroup
	for _, g := range cgs {
		if row.Group != "" && g.Name == row.Group {
			m = append(m, g)
		}
	}
	for _, g := range m {
		if g.Kind == "user" {
			return proc, remoteTarget{}, serverCgroup{}, userWhy
		}
	}
	switch {
	case len(m) == 0:
		return proc, remoteTarget{}, serverCgroup{}, "not in a service or container"
	case len(m) > 1:
		// daybook suffixes clashes within a kind, so two matches are a service and a container.
		return proc, remoteTarget{}, serverCgroup{}, "ambiguous: a service and a container share this name"
	}
	g := m[0]
	switch {
	case g.Kind == "container" && strings.HasPrefix(g.ID, "docker-") && strings.HasSuffix(g.ID, ".scope"):
		return proc, remoteTarget{Kind: tContainer, CID: strings.TrimSuffix(strings.TrimPrefix(g.ID, "docker-"), ".scope")}, g, ""
	case g.Kind == "service" && strings.HasSuffix(g.ID, ".service"):
		return proc, remoteTarget{Kind: tUnit, Unit: g.ID}, g, ""
	}
	return proc, remoteTarget{}, serverCgroup{}, "not in a service or container"
}
