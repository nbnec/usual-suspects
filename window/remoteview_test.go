package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
)

// Synthetic: a service and a container named like the demo's groups, with made-up IDs.
const cidJelly = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func remoteCgroups(memAnon uint64) []serverCgroup {
	return []serverCgroup{
		{ID: "daybook.service", Name: "daybook", Kind: "service", MemAnon: memAnon},
		{ID: "docker-" + cidJelly + ".scope", Name: "jellyfin", Kind: "container", MemAnon: memAnon},
	}
}

// remoteLive is the remote's Processes view on demo rows, the frames carrying the cgroups above.
func remoteLive(t *testing.T, memAnon uint64) (*ui, *srvTab) {
	t.Helper()
	u, s := remoteViewUI(t, remoteFrames(120, func(f *serverFrame) { f.Cgroups = remoteCgroups(memAnon) }), lvProcs)
	t.Cleanup(s.proc.stopPoll)
	return u, s
}

// selectTech waits for the list and selects the row whose technical name is comm.
func selectTech(t *testing.T, u *ui, s *srvTab, comm string) procRowView {
	t.Helper()
	for i := 0; i < 200; i++ {
		for _, v := range s.proc.views {
			if v.Tech == comm {
				s.proc.sel = v.ID
				drawFrames(u, 2)
				return v
			}
		}
		drawFrames(u, 1)
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %s row", comm)
	return procRowView{}
}

func shownHas(s *srvTab, sub string) bool {
	return slices.ContainsFunc(s.cmds.shown, func(x string) bool { return strings.Contains(x, sub) })
}

func TestSrvDetailsShowsCommands(t *testing.T) {
	u, s := remoteLive(t, 30<<20)
	v := selectTech(t, u, s, "daybook")
	if !slices.Contains(s.proc.det.drawn, "Command line: not sent by box1; run the command below") {
		t.Fatalf("drawn %q", s.proc.det.drawn)
	}
	proc := remoteTarget{Kind: tProc, PID: v.ID.PID, Start: v.ID.Start, Comm: "daybook"}
	first := procCmds(proc, remoteTarget{Kind: tUnit, Unit: "daybook.service"})[0].Steps[0].Bash
	for _, want := range []string{"Process daybook: Command line", "Runs as root on box1; no sudo needed.", "PowerShell 7 (not elevated):",
		psLine(first), "On box1 (bash):", first, "Service daybook: Status", "Service daybook: Memory soft limit (MemoryHigh)"} {
		if !slices.Contains(s.cmds.shown, want) {
			t.Errorf("not shown: %q", want)
		}
	}
	// A refused entry: its title, then only its reason.
	i := slices.Index(s.cmds.shown, "Process daybook: Disk priority: low")
	if i < 0 || s.cmds.shown[i+1] != "◆ has no effect on this remote (disk scheduler none)" || s.cmds.shown[i+2] != "Process daybook: Disk priority: idle" {
		t.Fatalf("refused entry shown as %q", s.cmds.shown[max(i, 0):min(max(i, 0)+3, len(s.cmds.shown))])
	}
	// Words: collapsed, then open on a click, with the identity sentence and each word's link.
	if shownHas(s, words["tr"].Means) {
		t.Fatal("the word list is open before a click")
	}
	s.cmds.btn("0/words").Click()
	drawFrames(u, 2)
	for _, want := range []string{"First checks that the target is still the one you selected, and stops if not.",
		"tr: " + words["tr"].Means, words["tr"].Doc, "echo: " + words["echo"].Means} {
		if !slices.Contains(s.cmds.shown, want) {
			t.Errorf("open word list lacks %q", want)
		}
	}
}

func TestCopyIsWhatIsShown(t *testing.T) {
	u, s := remoteLive(t, 30<<20)
	selectTech(t, u, s, "daybook")
	s.cmds.btn("0/words").Click()
	drawFrames(u, 2)
	for _, k := range []string{"0/s0/ps", "0/s0/sh", "0/w0", "3/s0/ps", "3/u/ps", "3/u/sh"} {
		if k == "3/s0/ps" { // scroll the list to entry 3: shown has one string per list row
			s.cmds.list.Position.First, s.cmds.list.Position.Offset = slices.Index(s.cmds.shown, "Process daybook: CPU priority: set to 10 (lower)"), 0
			drawFrames(u, 1)
		}
		txt, ok := copied(u, s.cmds.btn(k).Click)
		if !ok || txt == "" {
			t.Fatalf("%s: nothing copied", k)
		}
		if strings.ContainsAny(txt, "\r\n") {
			t.Fatalf("%s: copied text has a line break: %q", k, txt)
		}
		if !slices.Contains(s.cmds.shown, txt) {
			t.Fatalf("%s: copied %q is not a shown line", k, txt)
		}
	}
	if txt, _ := copied(u, s.cmds.btn("3/u/ps").Click); !strings.HasPrefix(txt, remoteSSH()+" '") || !strings.Contains(txt, "renice --priority 0") {
		t.Fatalf("the undo's PowerShell line is %q", txt)
	}
	s.cmds.list.Position.First = 0
	drawFrames(u, 1)
	for _, k := range []string{"0/s0/ps", "0/s0/sh"} { // a command names a process: private, never through Gio
		var r input.Router
		takePrivate()
		s.cmds.btn(k).Click()
		drawRouted(u, &r)
		if _, b, ok := r.WriteClipboard(); ok {
			t.Fatalf("%s went through Gio: %q", k, b)
		}
		for i := 0; i < 200 && u.cp.res != nil; i++ {
			time.Sleep(5 * time.Millisecond)
			drawFrames(u, 1)
		}
		if txt, ok := takePrivate(); !ok || !slices.Contains(s.cmds.shown, txt) {
			t.Fatalf("%s: private copy %q (%v)", k, txt, ok)
		}
	}
	if txt, _ := copied(u, s.cmds.btn("0/w0").Click); txt != words["tr"].Doc {
		t.Fatalf("the link copied is %q", txt)
	}
}

func TestLogsUseSelection(t *testing.T) {
	u, s := remoteLive(t, 30<<20)
	now := time.Now().Unix()
	s.selA, s.selB = now-100, now-40
	drawFrames(u, 1)
	s.proc.srcBtn[0].Click() // back to [Now], the selection kept
	drawFrames(u, 1)
	if s.proc.ranged {
		t.Fatal("still in [This range]")
	}
	selectTech(t, u, s, "daybook")
	if want := fmt.Sprintf("journalctl -u daybook.service --since @%d --until @%d --no-pager", s.selA, s.selB); !shownHas(s, want) {
		t.Fatalf("no %q in %q", want, s.cmds.shown)
	}
	selectTech(t, u, s, "jellyfin")
	if want := fmt.Sprintf("docker logs --since %d --until %d %s", s.selA, s.selB, cidJelly); !shownHas(s, want) {
		t.Fatalf("no %q in %q", want, s.cmds.shown)
	}
	if !slices.Contains(s.cmds.shown, "Container jellyfin: Logs") {
		t.Fatal("the container's entries are not titled by it")
	}
}

func TestCommandsViewServerOnly(t *testing.T) {
	u, s := remoteViewUI(t, remoteFrames(5, nil), lvOverview)
	drawFrames(u, 1)
	s.viewDD.items[2].Click() // remoteViews: Charts, Processes, Commands, Events
	drawFrames(u, 2)
	if s.lview != lvCommands {
		t.Fatalf("remote: view %d after [Commands]", s.lview)
	}
	if !slices.Contains(s.cmds.shown, "Usage per service") || !shownHas(s, "systemd-cgtop") || len(s.drawn) != 0 {
		t.Fatalf("Commands view: shown %q, charts %d", s.cmds.shown, len(s.drawn))
	}
	if p := s.pointerText("remote"); !strings.Contains(p, "Commands") {
		t.Fatalf("pointer %q", p)
	}
	if slices.Contains(viewNames[:], "Commands") || len(viewNames) != 8 {
		t.Fatalf("this computer's views: %q", viewNames)
	}
	lu, ls := lapUI(t, ServerView{}, lvOverview)
	drawFrames(lu, 1)
	if len(ls.viewDD.items) != len(viewNames) { // this computer's View offers no Commands
		t.Fatalf("local: %d views offered", len(ls.viewDD.items))
	}
}

func TestRangeModeNoCommands(t *testing.T) {
	u, s := remoteLive(t, 30<<20)
	v := selectTech(t, u, s, "daybook")
	if !shownHas(s, "PowerShell 7") {
		t.Fatal("no commands in [Now]")
	}
	for i := range s.demo.Frames { // the process in every frame, so [This range] has it as one row
		s.demo.Frames[i].Procs = []serverProc{{PID: v.ID.PID, Start: v.ID.Start, Comm: "daybook", Group: "daybook", CPU: 1}}
	}
	now := time.Now().Unix()
	s.selA, s.selB = now-100, now-40
	drawFrames(u, 3)
	if !s.proc.ranged {
		t.Fatal("not in [This range]")
	}
	if !slices.ContainsFunc(s.proc.views, func(r procRowView) bool { return r.ID == v.ID && r.Count == 1 }) || s.proc.sel != v.ID {
		t.Fatal("the span has no single daybook row selected")
	}
	if len(s.cmds.shown) != 0 {
		t.Fatalf("[This range] shows commands: %q", s.cmds.shown)
	}
	if !slices.Contains(s.proc.det.drawn, "Commands: in [Now] only; a range row is a mean, not a live process.") {
		t.Fatalf("drawn %q", s.proc.det.drawn)
	}
}

// A tick whose cgroup read was skipped streams no Cgroups: the group comes from the newest frame that has them.
func TestCgroupsFromNewestFrameWithThem(t *testing.T) {
	u, s := remoteLive(t, 30<<20)
	s.demo.Frames[len(s.demo.Frames)-1].Cgroups = nil
	selectTech(t, u, s, "daybook")
	if !slices.Contains(s.cmds.shown, "Service daybook: Status") || slices.Contains(s.proc.det.drawn, "Service or container: not in a service or container") {
		t.Fatalf("a skipped tick lost the group: drawn %q", s.proc.det.drawn)
	}
}

// The UI offers only the caps above current use, and defaults to the smallest.
func TestMemCapAboveUse(t *testing.T) {
	u, s := remoteLive(t, 3<<29) // 1.5 GiB
	selectTech(t, u, s, "daybook")
	if !shownHas(s, "MemoryHigh=2G") || shownHas(s, "MemoryHigh=1G") {
		t.Fatalf("caps %q", s.cmds.shown)
	}
	if !slices.Contains(s.proc.det.drawn, "Memory cap (uses about 1.5 GiB now): 2 GiB, 4 GiB") {
		t.Fatalf("drawn %q", s.proc.det.drawn)
	}
	s.cmds.capBtn[2].Click()
	drawFrames(u, 2)
	if !shownHas(s, "MemoryHigh=4G") {
		t.Fatal("the 4 GiB choice is not used")
	}
}
