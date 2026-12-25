package main

import (
	"strings"
	"testing"
)

var (
	tpProc = remoteTarget{Kind: tProc, PID: 4242, Start: 99, Comm: "worker"}
	tpUnit = remoteTarget{Kind: tUnit, Unit: "job-x.service"}
	tpCtr  = remoteTarget{Kind: tContainer, CID: testCID}
)

func cmdByTitle(t *testing.T, cmds []remoteCmd, title string) remoteCmd {
	t.Helper()
	for _, c := range cmds {
		if c.Title == title {
			return c
		}
	}
	t.Fatalf("no command titled %q", title)
	return remoteCmd{}
}

func stepBash(c remoteCmd) []string {
	var b []string
	for _, s := range c.Steps {
		b = append(b, s.Bash)
	}
	return b
}

// golden checks a built command's steps (and undo, "" for none) byte for byte.
func golden(t *testing.T, cmds []remoteCmd, title string, undo string, steps ...string) remoteCmd {
	t.Helper()
	c := cmdByTitle(t, cmds, title)
	if c.Refused != "" {
		t.Errorf("%s: refused: %s", title, c.Refused)
		return c
	}
	if got := stepBash(c); strings.Join(got, "\n") != strings.Join(steps, "\n") {
		t.Errorf("%s: steps\n got %q\nwant %q", title, got, steps)
	}
	switch {
	case undo == "" && c.Undo != nil:
		t.Errorf("%s: unexpected undo %q", title, c.Undo.Bash)
	case undo != "" && c.Undo == nil:
		t.Errorf("%s: no undo, want %q", title, undo)
	case undo != "" && c.Undo.Bash != undo:
		t.Errorf("%s: undo\n got %q\nwant %q", title, c.Undo.Bash, undo)
	}
	return c
}

func TestProcGolden(t *testing.T) {
	p := identityPrefix(tpProc)
	cs := procCmds(tpProc, remoteTarget{})
	golden(t, cs, "Command line", "", p+`tr "\0" " " </proc/4242/cmdline; echo`)
	golden(t, cs, "End politely (TERM)", "", p+`kill -TERM 4242`)
	k := golden(t, cs, "End forcefully (KILL)", "", p+`kill -KILL 4242`)
	if !strings.Contains(k.Changes, "cannot save or clean up; try TERM first; systemd or docker may start it again") {
		t.Errorf("KILL Changes: %q", k.Changes)
	}
	r := golden(t, cs, "CPU priority: set to 10 (lower)", p+reniceBody(4242, 0), p+reniceBody(4242, 10))
	if !strings.Contains(r.Changes, "per thread; lasts until the process exits; new threads start at the old value; the undo sets the normal value (0), not the previous one") {
		t.Errorf("renice Changes: %q", r.Changes)
	}
	golden(t, cs, "CPU priority: set to 0 (normal)", "", p+reniceBody(4242, 0)) // the normal value is its own undo
	if want := `ps -L -o tid,ni -p 4242; for t in /proc/4242/task/*; do renice --priority 10 -p ${t##*/}; done`; reniceBody(4242, 10) != want {
		t.Errorf("renice body drifted: %s", reniceBody(4242, 10))
	}
	golden(t, cs, "OOM: kill this first", p+`echo 0 > /proc/4242/oom_score_adj`, p+`cat /proc/4242/oom_score_adj; echo 500 > /proc/4242/oom_score_adj`)
	golden(t, cs, "OOM: protect partly", p+`echo 0 > /proc/4242/oom_score_adj`, p+`cat /proc/4242/oom_score_adj; echo -500 > /proc/4242/oom_score_adj`)
	for _, ti := range []string{"Disk priority: low", "Disk priority: idle"} {
		if c := cmdByTitle(t, cs, ti); c.Refused != "has no effect on this remote (disk scheduler none)" || len(c.Steps) != 0 {
			t.Errorf("%s on the server (sched %s): refused %q, %d steps", ti, remoteSched, c.Refused, len(c.Steps))
		}
	}
}

func TestUnitGolden(t *testing.T) {
	p := identityPrefix(tpUnit)
	cs := groupCmds(tpUnit, selSpan{}, 2, 1<<30)
	golden(t, cs, "Status", "", p+`systemctl status --no-pager -- job-x.service`)
	golden(t, cs, "Logs", "", p+`journalctl -u job-x.service --since -15min --no-pager`)
	golden(t, cs, "Process tree", "", p+`systemd-cgls --no-pager -u job-x.service`)
	for _, v := range []string{"Restart", "Stop", "Start"} {
		golden(t, cs, v, "", p+`systemctl `+strings.ToLower(v)+` -- job-x.service`)
	}
	m := golden(t, cs, "Memory soft limit (MemoryHigh)", p+`systemctl set-property --runtime -- job-x.service MemoryHigh=infinity`,
		p+`systemctl set-property --runtime -- job-x.service MemoryHigh=2G`)
	if !strings.Contains(m.Changes, "slows it down above the limit, does not kill; until reboot; it uses about 1.0 GiB now") {
		t.Errorf("MemoryHigh Changes: %q", m.Changes)
	}
	cs = groupCmds(tpUnit, selSpan{From: 1700000000, To: 1700000600}, 2, 1<<30)
	golden(t, cs, "Logs", "", p+`journalctl -u job-x.service --since @1700000000 --until @1700000600 --no-pager`)
}

func TestContainerGolden(t *testing.T) {
	p := identityPrefix(tpCtr)
	cs := groupCmds(tpCtr, selSpan{}, 4, 3<<29)
	golden(t, cs, "Status", "", p+`docker ps --filter id=`+testCID+` --no-trunc`)
	golden(t, cs, "Logs", "", p+`docker logs --since 15m `+testCID)
	for _, v := range []string{"Restart", "Stop", "Start"} {
		golden(t, cs, v, "", p+`docker `+strings.ToLower(v)+` `+testCID)
	}
	m := golden(t, cs, "Memory hard limit", "", p+`docker update --memory 4g --memory-swap 4g `+testCID)
	for _, s := range []string{"a hard limit: the container is killed if it goes above", "removed only by recreating the container", "it uses about 1.5 GiB now"} {
		if !strings.Contains(m.Changes, s) {
			t.Errorf("memory Changes lacks %q: %q", s, m.Changes)
		}
	}
	for _, c := range cs {
		if !strings.Contains(c.Changes, "If this container is part of a compose stack, `docker compose up` may recreate it.") {
			t.Errorf("%s: no compose note: %q", c.Title, c.Changes)
		}
	}
	cs = groupCmds(tpCtr, selSpan{From: 1700000000, To: 1700000600}, 4, 0)
	golden(t, cs, "Logs", "", p+`docker logs --since 1700000000 --until 1700000600 `+testCID)
}

func TestHostGolden(t *testing.T) {
	cs := hostCmds()
	golden(t, cs, "Usage per service", "", `systemd-cgtop -n 2 -d 1 -b --order=cpu`)
	golden(t, cs, "Folder sizes", "", `du -xsh /var/lib/docker /var/log/journal /var/cache/apt 2>/dev/null`)
	golden(t, cs, "Clean up Docker", "", `docker system df`, `docker image prune -f; docker builder prune -f`)
	golden(t, cs, "Clean up the journal", "", `journalctl --disk-usage`, `journalctl --vacuum-time=14d`)
	golden(t, cs, "Clean up apt's package cache", "", `du -xsh /var/cache/apt/archives`, `apt-get clean`)
	for _, c := range cs {
		if strings.HasPrefix(c.Title, "Clean up") && (len(c.Steps) != 2 || c.Steps[0].Label != "Size now") {
			t.Errorf("%s: want size first, then the action: %+v", c.Title, c.Steps)
		}
	}
}

func TestMemoryCapGuards(t *testing.T) {
	for _, cap := range []int{0, 3, 8} {
		for _, tg := range []remoteTarget{tpUnit, tpCtr} {
			for _, c := range groupCmds(tg, selSpan{}, cap, 0) {
				if strings.HasPrefix(c.Title, "Memory") && c.Refused == "" {
					t.Errorf("cap %d GiB built for %s", cap, c.Title)
				}
			}
		}
	}
	// The cap must sit above the current use.
	for _, tg := range []remoteTarget{tpUnit, tpCtr} {
		for _, c := range groupCmds(tg, selSpan{}, 1, 1<<30) {
			if strings.HasPrefix(c.Title, "Memory") && c.Refused == "" {
				t.Errorf("1 GiB cap built at 1 GiB use for %s", c.Title)
			}
		}
	}
}

func TestTargetsForMapsLeaf(t *testing.T) {
	cgs := []serverCgroup{
		{ID: "docker-" + testCID + ".scope", Name: "web", Kind: "container"},
		{ID: "job-x.service", Name: "job-x", Kind: "service"},
		{ID: "twin.service", Name: "twin", Kind: "service"},
		{ID: "docker-" + strings.Repeat("e", 64) + ".scope", Name: "twin", Kind: "container"},
		{ID: "docker-abc123" + strings.Repeat("0", 58) + ".scope", Name: "app-abc123", Kind: "container"},
	}
	row := procRow{PID: 4242, Start: 99, Comm: "worker"}
	cases := []struct {
		group string
		want  remoteTarget
		cg    int // index into cgs of the matched cgroup; -1: none
		why   string
	}{
		{"web", remoteTarget{Kind: tContainer, CID: testCID}, 0, ""},
		{"job-x", remoteTarget{Kind: tUnit, Unit: "job-x.service"}, 1, ""},
		{"nowhere", remoteTarget{}, -1, "not in a service or container"},
		{"", remoteTarget{}, -1, "not in a service or container"},
		{"twin", remoteTarget{}, -1, "ambiguous: a service and a container share this name"},
		{"app-abc123", remoteTarget{Kind: tContainer, CID: "abc123" + strings.Repeat("0", 58)}, 4, ""},
	}
	for _, c := range cases {
		row.Group = c.group
		proc, group, cg, why := targetsFor(row, cgs)
		if proc != (remoteTarget{Kind: tProc, PID: 4242, Start: 99, Comm: "worker"}) {
			t.Errorf("%q: proc %+v", c.group, proc)
		}
		wantCG := serverCgroup{}
		if c.cg >= 0 {
			wantCG = cgs[c.cg]
		}
		if group != c.want || why != c.why || cg.ID != wantCG.ID || cg.Name != wantCG.Name {
			t.Errorf("%q: group %+v cg %+v why %q, want %+v %+v %q", c.group, group, cg, why, c.want, wantCG, c.why)
		}
	}
}

func TestLockoutTargetsRefused(t *testing.T) {
	dbus := groupCmds(remoteTarget{Kind: tUnit, Unit: "dbus.service"}, selSpan{}, 4, 0)
	if c := cmdByTitle(t, dbus, "Restart"); c.Refused == "" {
		t.Errorf("dbus restart built: %v", stepBash(c))
	}
	for _, u := range []string{"tailscaled", "ssh", "sshd", "docker", "containerd", "dbus", "systemd-journald"} {
		cs := groupCmds(remoteTarget{Kind: tUnit, Unit: u + ".service"}, selSpan{}, 4, 0)
		for _, ti := range []string{"Stop", "Memory soft limit (MemoryHigh)"} {
			if c := cmdByTitle(t, cs, ti); c.Refused == "" {
				t.Errorf("%s: %s built", u, ti)
			}
		}
	}
	// The server's real process names (synthetic PIDs; comm is at most 15 characters). The OOM entries are refused too:
	// their undo writes 0, which would strip the protection these daemons carry.
	ending := []string{"End politely (TERM)", "End forcefully (KILL)", "OOM: kill this first", "OOM: protect partly"}
	for i, comm := range []string{"dockerd", "containerd", "containerd-shim", "dbus-daemon", "dbus-broker",
		"sshd", "sshd-session", "systemd", "systemd-journal", "systemd-logind", "tailscaled", "init"} {
		pcs := procCmds(remoteTarget{Kind: tProc, PID: 5000 + i, Start: 99, Comm: comm}, remoteTarget{})
		for _, ti := range ending {
			if c := cmdByTitle(t, pcs, ti); c.Refused == "" || len(c.Steps) != 0 || c.Undo != nil {
				t.Errorf("process %s: %s built", comm, ti)
			}
		}
	}
	// A process inside a locked unit (docker-proxy in docker.service) is refused by its group, naming the unit.
	dp := procCmds(remoteTarget{Kind: tProc, PID: 4243, Start: 99, Comm: "docker-proxy"}, remoteTarget{Kind: tUnit, Unit: "docker.service"})
	for _, ti := range ending {
		if c := cmdByTitle(t, dp, ti); !strings.Contains(c.Refused, "runs inside docker.service, which Usual Suspects never stops") || len(c.Steps) != 0 {
			t.Errorf("docker-proxy in docker.service: %s refused %q", ti, c.Refused)
		}
	}
	// Unmapped group (cold start, ambiguous name, daybook's fallback leaf name): the row's Group alone still locks it.
	for _, g := range []string{"docker", "docker.service"} {
		lg := lockedGroup(remoteTarget{}, g)
		dp := procCmds(remoteTarget{Kind: tProc, PID: 4243, Start: 99, Comm: "docker-proxy"}, lg)
		for _, ti := range ending {
			if c := cmdByTitle(t, dp, ti); !strings.Contains(c.Refused, "runs inside docker.service") {
				t.Errorf("unmapped group %q: %s refused %q", g, ti, c.Refused)
			}
		}
	}
	if g := lockedGroup(remoteTarget{Kind: tContainer, CID: "abc"}, "docker"); g.Kind != tContainer {
		t.Errorf("a mapped container named docker became %+v", g)
	}
	if g := lockedGroup(remoteTarget{}, "worker"); g.Kind != tNone {
		t.Errorf("an unmapped ordinary group became %+v", g)
	}
	// An ordinary process in a user slice (an ordinary unit) still gets TERM and the OOM entries.
	user := procCmds(remoteTarget{Kind: tProc, PID: 4244, Start: 99, Comm: "worker"}, remoteTarget{Kind: tUnit, Unit: "user@1000.service"})
	for _, ti := range ending {
		if c := cmdByTitle(t, user, ti); c.Refused != "" {
			t.Errorf("worker in user@1000.service: %s refused: %s", ti, c.Refused)
		}
	}
	// An unknown comm fails closed: every entry that acts is refused; only read-only ones are built.
	for _, c := range procCmds(remoteTarget{Kind: tProc, PID: 4245, Start: 99}, remoteTarget{}) {
		if c.Refused == "" && !strings.HasPrefix(c.Changes, readOnly) {
			t.Errorf("empty comm: %s built", c.Title)
		}
	}
	for u, note := range map[string]string{
		"docker": "every container restarts, Jellyfin included", "containerd": "every container restarts, Jellyfin included",
		"tailscaled": "your ssh session and this tab drop for a few seconds", "ssh": "your ssh session and this tab drop for a few seconds",
	} {
		c := cmdByTitle(t, groupCmds(remoteTarget{Kind: tUnit, Unit: u + ".service"}, selSpan{}, 4, 0), "Restart")
		if c.Refused != "" || !strings.Contains(c.Changes, note) {
			t.Errorf("%s restart: refused %q, Changes %q; want built with %q", u, c.Refused, c.Changes, note)
		}
	}
	if c := cmdByTitle(t, groupCmds(remoteTarget{Kind: tUnit, Unit: "systemd-journald.service"}, selSpan{}, 4, 0), "Restart"); c.Refused == "" {
		t.Errorf("systemd-* restart built")
	}
	// Ordinary names are not caught by the prefix match.
	if c := cmdByTitle(t, procCmds(remoteTarget{Kind: tProc, PID: 4242, Start: 99, Comm: "sshfs"}, remoteTarget{}), "End forcefully (KILL)"); c.Refused != "" {
		t.Errorf("sshfs KILL refused: %s", c.Refused)
	}
}

func TestIoniceBySched(t *testing.T) {
	p := identityPrefix(tpProc)
	loop := func(c string) string {
		return p + `ionice -p 4242; for t in /proc/4242/task/*; do ionice ` + c + ` -p ${t##*/}; done`
	}
	undo := loop("-c 0")
	bfq := ioniceCmds(tpProc, "bfq")
	golden(t, bfq, "Disk priority: low", undo, loop("-c 2 -n 7"))
	golden(t, bfq, "Disk priority: idle", undo, loop("-c 3"))

	mq := ioniceCmds(tpProc, "mq-deadline")
	if c := cmdByTitle(t, mq, "Disk priority: low"); c.Refused == "" {
		t.Errorf("mq-deadline low built: %v", stepBash(c))
	}
	golden(t, mq, "Disk priority: idle", undo, loop("-c 3"))

	for _, c := range ioniceCmds(tpProc, "none") {
		if c.Refused != "has no effect on this remote (disk scheduler none)" || len(c.Steps) != 0 {
			t.Errorf("none: %s refused %q, %d steps", c.Title, c.Refused, len(c.Steps))
		}
	}
	if remoteSched != "none" {
		t.Errorf("remoteSched = %q; server-facts.md fact 3 says none", remoteSched)
	}
}

// catalogue is every entry the code can build, with the BFQ disk entries included (built only by parameter).
func catalogue() []remoteCmd {
	var all []remoteCmd
	all = append(all, procCmds(tpProc, remoteTarget{})...)
	all = append(all, ioniceCmds(tpProc, "bfq")...)
	all = append(all, groupCmds(tpUnit, selSpan{}, 2, 0)...)
	all = append(all, groupCmds(tpUnit, selSpan{From: 1, To: 2}, 2, 0)...)
	all = append(all, groupCmds(tpCtr, selSpan{}, 2, 0)...)
	all = append(all, groupCmds(tpCtr, selSpan{From: 1, To: 2}, 2, 0)...)
	all = append(all, groupCmds(remoteTarget{Kind: tUnit, Unit: "docker.service"}, selSpan{}, 2, 0)...)
	return append(all, hostCmds()...)
}

func TestEveryChangeHasUndo(t *testing.T) {
	for _, c := range catalogue() {
		if c.Refused != "" || strings.HasPrefix(c.Changes, "Nothing") {
			continue
		}
		exempt := false
		// End, stop, start and restart have no inverse; cleanups delete; the docker memory limit is likewise exempt.
		// Setting the normal CPU priority is its own undo.
		for _, pre := range []string{"End ", "Stop", "Start", "Restart", "Clean up", "Memory hard limit", "CPU priority: set to 0"} {
			exempt = exempt || strings.HasPrefix(c.Title, pre)
		}
		if !exempt && c.Undo == nil {
			t.Errorf("%s: lasting change with no Undo", c.Title)
		}
		if c.Title == "Memory hard limit" && (c.Undo != nil || !strings.Contains(c.Changes, "removed only by recreating the container")) {
			t.Errorf("docker memory: undo %v, Changes %q", c.Undo, c.Changes)
		}
	}
}

func TestEveryWordExplained(t *testing.T) {
	used := map[string]bool{}
	for _, c := range catalogue() {
		if c.Refused == "" && len(c.Words) == 0 {
			t.Errorf("%s: no Words", c.Title)
		}
		for _, k := range c.Words {
			used[k] = true
			w, ok := words[k]
			if !ok || strings.TrimSpace(w.Means) == "" || !strings.HasPrefix(w.Doc, "https://") {
				t.Errorf("%s: word %q not explained (%+v)", c.Title, k, w)
			}
		}
	}
	for k := range words {
		if !used[k] {
			t.Errorf("word %q is used by no catalogue entry", k)
		}
	}
}

// Every built step and undo of a target entry starts with that target's non-empty identity check.
func TestTargetEntriesCarryIdentity(t *testing.T) {
	check := func(tg remoteTarget, cs []remoteCmd) {
		p := identityPrefix(tg)
		if p == "" {
			t.Fatalf("%+v: empty prefix", tg)
		}
		for _, c := range cs {
			if c.Refused != "" {
				continue
			}
			ss := c.Steps
			if c.Undo != nil {
				ss = append(ss, *c.Undo)
			}
			for _, s := range ss {
				if !strings.HasPrefix(s.Bash, p) {
					t.Errorf("%s: step %q lacks the identity prefix", c.Title, s.Bash)
				}
			}
		}
	}
	check(tpProc, procCmds(tpProc, remoteTarget{}))
	check(tpProc, ioniceCmds(tpProc, "bfq"))
	check(tpUnit, groupCmds(tpUnit, selSpan{}, 2, 0))
	check(tpCtr, groupCmds(tpCtr, selSpan{}, 2, 0))
}

// Invalid or wrong-kind targets are refused whole, so the always-refusing prefix never reaches the screen.
func TestInvalidTargetsRefused(t *testing.T) {
	bad := []struct {
		name string
		cs   []remoteCmd
	}{
		{"proc no kind", procCmds(remoteTarget{PID: 4242, Start: 99, Comm: "worker"}, remoteTarget{})},
		{"proc pid 1", procCmds(remoteTarget{Kind: tProc, PID: 1, Start: 99, Comm: "worker"}, remoteTarget{})},
		{"proc start 0", procCmds(remoteTarget{Kind: tProc, PID: 4242, Comm: "worker"}, remoteTarget{})},
		{"proc given a unit", procCmds(tpUnit, remoteTarget{})},
		{"group no kind", groupCmds(remoteTarget{Unit: "job-x.service"}, selSpan{}, 2, 0)},
		{"group given a proc", groupCmds(tpProc, selSpan{}, 2, 0)},
		{"unit bad", groupCmds(remoteTarget{Kind: tUnit, Unit: "a b.service"}, selSpan{}, 2, 0)},
		{"cid bad", groupCmds(remoteTarget{Kind: tContainer, CID: "abc"}, selSpan{}, 2, 0)},
	}
	for _, b := range bad {
		if len(b.cs) == 0 {
			t.Errorf("%s: no entry at all (want a refused one)", b.name)
		}
		for _, c := range b.cs {
			if c.Refused == "" || len(c.Steps) != 0 || c.Undo != nil {
				t.Errorf("%s: %s built: %+v", b.name, c.Title, c)
			}
		}
	}
}

func TestCatalogueNoSingleQuote(t *testing.T) {
	for _, c := range catalogue() {
		ss := c.Steps
		if c.Undo != nil {
			ss = append(ss, *c.Undo)
		}
		for _, s := range ss {
			if strings.ContainsAny(s.Bash, "'\r\n") {
				t.Errorf("%s: step contains a single quote or a line break: %q", c.Title, s.Bash)
			}
		}
	}
	// A hostile comm never reaches a command.
	for _, c := range procCmds(remoteTarget{Kind: tProc, PID: 4242, Start: 99, Comm: "it's"}, remoteTarget{}) {
		for _, s := range c.Steps {
			if strings.Contains(s.Bash, "'") {
				t.Errorf("hostile name leaked: %s", s.Bash)
			}
		}
	}
}

const userWhy = "in a login session, not a service or container"

func noDocker(t *testing.T, name string, cmds []remoteCmd) {
	t.Helper()
	for _, c := range cmds {
		for _, s := range c.Steps {
			if strings.Contains(s.Bash, "docker") {
				t.Errorf("%s: %s builds a docker command: %s", name, c.Title, s.Bash)
			}
		}
	}
}

func TestTargetsForUserGroup(t *testing.T) {
	cgs := []serverCgroup{{Kind: "user", ID: "user-1000.slice", Name: "alice (user)"}}
	row := procRow{PID: 4242, Start: 99, Comm: "bash", Group: "alice (user)"}
	proc, group, _, why := targetsFor(row, cgs)
	if group.Kind != tNone || why != userWhy {
		t.Fatalf("group %+v why %q", group, why)
	}
	if got := groupCmds(group, selSpan{}, 4, 0); len(got) != 1 || got[0].Refused == "" {
		t.Errorf("groupCmds not refusedAll: %+v", got)
	}
	var got, want []string
	for _, c := range procCmds(proc, lockedGroup(group, row.Group)) {
		got = append(got, c.Title+"|"+c.Refused)
	}
	for _, c := range procCmds(proc, remoteTarget{}) {
		want = append(want, c.Title+"|"+c.Refused)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("procCmds differ from a groupless process:\n%v\n%v", got, want)
	}
}

func TestTargetsForUserClashesWithContainer(t *testing.T) {
	cgs := []serverCgroup{
		{Kind: "container", ID: "docker-" + testCID + ".scope", Name: "alice (user)"},
		{Kind: "user", ID: "user-1000.slice", Name: "alice (user)"},
	}
	row := procRow{PID: 4242, Start: 99, Comm: "bash", Group: "alice (user)"}
	proc, group, _, why := targetsFor(row, cgs)
	if group.Kind != tNone || why != userWhy {
		t.Fatalf("group %+v why %q", group, why)
	}
	noDocker(t, "proc", procCmds(proc, lockedGroup(group, row.Group)))
	noDocker(t, "group", groupCmds(group, selSpan{}, 4, 0))
}

func TestTargetsForUserKindNeverService(t *testing.T) {
	cgs := []serverCgroup{{Kind: "user", ID: "user@1000.service", Name: "x"}}
	if _, group, _, _ := targetsFor(procRow{Group: "x"}, cgs); group.Kind != tNone {
		t.Errorf("group %+v", group)
	}
}

func TestTargetsForUserNameOnlyContainer(t *testing.T) {
	cgs := []serverCgroup{{Kind: "container", ID: "docker-" + testCID + ".scope", Name: "alice (user)"}}
	proc, group, _, why := targetsFor(procRow{PID: 4242, Start: 99, Comm: "bash", Group: "alice (user)"}, cgs)
	if group.Kind != tNone || why != userWhy {
		t.Fatalf("group %+v why %q", group, why)
	}
	noDocker(t, "proc", procCmds(proc, group))
	noDocker(t, "group", groupCmds(group, selSpan{}, 4, 0))
}

func TestTargetsForClashSuffixedUserGroup(t *testing.T) {
	cgs := []serverCgroup{{Kind: "container", ID: "docker-" + testCID + ".scope", Name: "alice (user)-1001"}}
	proc, group, _, why := targetsFor(procRow{PID: 4242, Start: 99, Comm: "bash", Group: "alice (user)-1001"}, cgs)
	if group.Kind != tNone || why != userWhy {
		t.Fatalf("group %+v why %q", group, why)
	}
	noDocker(t, "proc", procCmds(proc, group))
	noDocker(t, "group", groupCmds(group, selSpan{}, 4, 0))
}

func TestTargetsForUserLookalikeContainerStaysContainer(t *testing.T) {
	cgs := []serverCgroup{{Kind: "container", ID: "docker-" + testCID + ".scope", Name: "alice (user)x"}}
	_, group, _, _ := targetsFor(procRow{PID: 4242, Start: 99, Comm: "bash", Group: "alice (user)x"}, cgs)
	if group.Kind == tNone {
		t.Errorf("lookalike container lost its target: %+v", group)
	}
}
