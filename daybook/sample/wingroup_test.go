package sample

import (
	"daybook/mask"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func fixtureJobs(t *testing.T) []Job {
	t.Helper()
	src, err := os.ReadFile("testdata/jobs.psd1")
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := ParseJobs(src)
	if err != nil {
		t.Fatalf("jobs fixture: %v", err)
	}
	return jobs
}

func jobNamed(t *testing.T, jobs []Job, name string) Job {
	t.Helper()
	for _, j := range jobs {
		if j.Name == name {
			return j
		}
	}
	t.Fatalf("no job %q", name)
	return Job{}
}

// jobLine is the command line a job's own process has.
func jobLine(j Job) string { return `"` + j.Exe + `" "` + strings.Join(j.Args, `" "`) + `"` }

func TestParseJobsFile(t *testing.T) {
	src, _ := os.ReadFile("testdata/jobs.psd1")
	var want []string
	for _, m := range regexp.MustCompile(`(?m)^\s+Name\s*=\s*'([^']*)'`).FindAllSubmatch(src, -1) {
		want = append(want, string(m[1]))
	}
	jobs := fixtureJobs(t)
	var got []string
	for _, j := range jobs {
		got = append(got, j.Name)
	}
	if len(want) < 5 || !slices.Equal(got, want) {
		t.Fatalf("names\n got %q\nwant %q", got, want)
	}
	c := jobNamed(t, jobs, "report-weekly")
	if len(c.Args) != 9 || c.Args[0] != `C:\Jobs\report\build_report.py` ||
		c.Args[4] != "--control" || c.Args[7] != "ab12cd00:data.csv" || c.Args[8] != "--notice" {
		t.Fatalf("multi-line Args: %q", c.Args)
	}
	if c.Exe != `C:\Python312\python.exe` {
		t.Fatalf("Exe %q", c.Exe)
	}
	if jobNamed(t, jobs, "tray-agent").KillMatch == nil {
		t.Fatal("tray-agent KillMatch not compiled")
	}
	for _, j := range jobs {
		if j.Exe == "" {
			t.Errorf("%s has no Exe", j.Name)
		}
	}
}

func TestParseJobsSyntax(t *testing.T) {
	src := "@{\r\n Jobs = @(\r\n  @{\r\n   Name = 'a''b'\r\n   Exe = 'x.exe'\r\n   Args = @('one', 'two' # c\r\n     'it''s', 'three')\r\n   KillMatch = '(unclosed'\r\n  }\r\n  @{\r\n   Name = 'solo'\r\n   Args = @('p')\r\n  }\r\n )\r\n Retired = @(\r\n  @{ Name = 'inline' }\r\n )\r\n}\r\n"
	jobs, err := ParseJobs([]byte(src))
	if err == nil || !strings.Contains(err.Error(), "KillMatch") {
		t.Fatalf("a bad KillMatch must be reported: %v", err)
	}
	if len(jobs) != 2 || jobs[0].Name != "a'b" || jobs[0].KillMatch != nil ||
		!slices.Equal(jobs[0].Args, []string{"one", "two", "it's", "three"}) || jobs[1].Name != "solo" {
		t.Fatalf("jobs %+v", jobs)
	}
	if _, err := ParseJobs(make([]byte, 1<<20+1)); err == nil {
		t.Fatal("input over 1 MiB accepted")
	}
}

func TestKillMatchCaseInsensitive(t *testing.T) {
	re := jobNamed(t, fixtureJobs(t), "tray-agent").KillMatch
	if !re.MatchString(`"D:\X\.VENV\SCRIPTS\PYTHONW.EXE" "D:\X\AGENT\AGENT.PY"`) {
		t.Fatal("upper-case command line does not match (PowerShell -match is case-insensitive)")
	}
}

func TestKillMatchNeverMatchesOtherJobs(t *testing.T) {
	jobs := fixtureJobs(t)
	for _, a := range jobs {
		for _, b := range jobs {
			if a.Name != b.Name && a.KillMatch != nil && a.KillMatch.MatchString(jobLine(b)) {
				t.Errorf("KillMatch of %q matches the command line of %q", a.Name, b.Name)
			}
		}
		if a.KillMatch != nil && !a.KillMatch.MatchString(jobLine(a)) {
			t.Errorf("KillMatch of %q does not match its own command line %s", a.Name, jobLine(a))
		}
	}
}

type fakeClockG struct{ t time.Time }

func (c *fakeClockG) now() time.Time { return c.t }

// newGrouper reads the testdata jobs file and sees the given PID -> services.
func newGrouper(svc map[int][]string) *Grouper {
	return &Grouper{JobsFile: "testdata/jobs.psd1", Services: func() (map[int][]string, error) { return svc, nil }}
}

func noParent(int) (RawProc, bool) { return RawProc{}, false }

func TestWrappedJobByInvokeName(t *testing.T) {
	g := newGrouper(nil)
	g.JobWrapper = "Run-Job.ps1"
	cmd := `"C:\Program Files\PowerShell\7\pwsh.exe" -NoProfile -NonInteractive -WindowStyle Hidden -ExecutionPolicy Bypass -File "C:\Jobs\wrapper\Run-Job.ps1" -Name "nightly-report"`
	grp, kind := g.GroupOf(RawProc{PID: 10, Create: 5, Image: "pwsh.exe"}, `C:\Program Files\PowerShell\7\pwsh.exe`, cmd, noParent)
	if grp != "nightly-report" || kind != "task" {
		t.Fatalf("got %q %q", grp, kind)
	}
	// Upper case, and a job name that is not in the file.
	grp, kind = g.GroupOf(RawProc{PID: 11, Create: 5}, "", strings.ToUpper(cmd[:60])+`-FILE "X\RUN-JOB.PS1" -NAME "Other Job"`, noParent)
	if grp != "Other Job" || kind != "task" {
		t.Fatalf("got %q %q", grp, kind)
	}
}

func TestWrapperOffByDefault(t *testing.T) {
	g := newGrouper(nil)
	cmd := `pwsh -File "C:\Jobs\wrapper\Run-Job.ps1" -Name "nightly-report"`
	if grp, _ := g.GroupOf(RawProc{PID: 10, Create: 5, Image: "pwsh.exe"}, "", cmd, noParent); grp == "nightly-report" {
		t.Fatalf("grouped by name with JobWrapper empty: %q", grp)
	}
}

func TestPythonJobByScriptArg(t *testing.T) {
	g := newGrouper(nil)
	cmd := `"C:\Jobs\backup app\.venv\Scripts\python.exe" "C:\Jobs\backup app\scripts\nightly_copy.py" pull`
	grp, kind := g.GroupOf(RawProc{PID: 10, Create: 5, Image: "python.exe"}, "", cmd, noParent)
	if grp != "backup-nightly" || kind != "task" {
		t.Fatalf("got %q %q", grp, kind)
	}
}

func TestSvchostMultiServiceName(t *testing.T) {
	g := newGrouper(map[int][]string{
		1000: {"Zeta", "Alpha", "Mid"},
		2000: {"E", "D", "C", "B", "A"},
		3000: {"Dnscache"},
	})
	for _, c := range []struct {
		pid  int
		want string
	}{{1000, "Alpha+Mid+Zeta"}, {2000, "A+B+C+2"}, {3000, "Dnscache"}} {
		grp, kind := g.GroupOf(RawProc{PID: c.pid, Create: 1, Image: "svchost.exe"}, `C:\Windows\System32\svchost.exe`, "svchost.exe -k x", noParent)
		if grp != c.want || kind != "winsvc" {
			t.Errorf("pid %d: got %q %q want %q winsvc", c.pid, grp, kind, c.want)
		}
	}
}

func chain(procs ...RawProc) func(int) (RawProc, bool) {
	return func(pid int) (RawProc, bool) {
		for _, p := range procs {
			if p.PID == pid {
				return p, true
			}
		}
		return RawProc{}, false
	}
}

func TestRcloneChildOfUploadQueueIsTask(t *testing.T) {
	g := newGrouper(nil)
	pw := RawProc{PID: 10, PPID: 1, Create: 100, Image: "pwsh.exe"}
	cmd := `"C:\Program Files\PowerShell\7\pwsh.exe" -NoProfile -File C:\Jobs\photo-sync\sync-queue.ps1 -Service`
	if grp, kind := g.GroupOf(pw, "", cmd, noParent); grp != "photo-sync" || kind != "task" {
		t.Fatalf("queue itself: %q %q", grp, kind)
	}
	rc := RawProc{PID: 20, PPID: 10, Create: 200, Image: "rclone.exe"}
	grp, kind := g.GroupOf(rc, `C:\Tools\rclone.exe`, "rclone copy a b", chain(pw, rc))
	if grp != "photo-sync" || kind != "task" {
		t.Fatalf("rclone child: %q %q", grp, kind)
	}
	// A grandchild inherits too.
	gc := RawProc{PID: 30, PPID: 20, Create: 300, Image: "conhost.exe"}
	if grp, _ := g.GroupOf(gc, "", "", chain(pw, rc, gc)); grp != "photo-sync" {
		t.Fatalf("grandchild: %q", grp)
	}
}

func TestParentCreatedAfterChildIsNotParent(t *testing.T) {
	g := newGrouper(nil)
	pw := RawProc{PID: 10, PPID: 1, Create: 500, Image: "pwsh.exe"} // PID 10 was reused after the real parent exited
	g.GroupOf(pw, "", `pwsh -File X\sync-queue.ps1`, noParent)
	rc := RawProc{PID: 20, PPID: 10, Create: 200, Image: "rclone.exe"}
	grp, kind := g.GroupOf(rc, `C:\Tools\rclone.exe`, "rclone copy", chain(pw, rc))
	if grp != "rclone" || kind != "app" {
		t.Fatalf("got %q %q", grp, kind)
	}
}

func TestParentWalkStopsAt32Hops(t *testing.T) {
	g := newGrouper(nil)
	root := RawProc{PID: 100, PPID: 1, Create: 1, Image: "pwsh.exe"}
	g.GroupOf(root, "", `pwsh -File X\sync-queue.ps1`, noParent)
	procs := []RawProc{root}
	for i := 1; i <= 40; i++ {
		procs = append(procs, RawProc{PID: 100 + i, PPID: 99 + i, Create: int64(1 + i), Image: "x.exe"})
	}
	if grp, _ := g.GroupOf(procs[10], "", "", chain(procs...)); grp != "photo-sync" {
		t.Fatalf("10 hops: %q", grp)
	}
	if grp, kind := g.GroupOf(procs[40], "", "", chain(procs...)); kind != "app" {
		t.Fatalf("40 hops should not reach the root: %q %q", grp, kind)
	}
}

func TestUnmatchedPwshIsUnattributed(t *testing.T) {
	g := newGrouper(nil)
	for _, img := range []string{"pwsh.exe", "powershell.exe", "python.exe", "pythonw.exe", "conhost.exe", "cmd.exe", "wscript.exe", "cscript.exe"} {
		grp, kind := g.GroupOf(RawProc{PID: 10, Create: 1, Image: img}, `C:\x\`+strings.ToUpper(img), "x -c foo", noParent)
		if grp != "unattributed" || kind != "unattributed" {
			t.Errorf("%s: %q %q", img, grp, kind)
		}
	}
	// Not opened: the image name from the snapshot decides.
	if grp, kind := g.GroupOf(RawProc{PID: 11, Create: 1, Image: "pwsh.exe"}, "", "", noParent); grp != "unattributed" || kind != "unattributed" {
		t.Errorf("unopened: %q %q", grp, kind)
	}
}

func TestAppGroupedByExe(t *testing.T) {
	g := newGrouper(nil)
	grp, kind := g.GroupOf(RawProc{PID: 10, Create: 1, Image: "firefox.exe"}, `C:\Program Files\Mozilla Firefox\Firefox.exe`, "firefox -new-tab", noParent)
	if grp != "firefox" || kind != "app" {
		t.Fatalf("got %q %q", grp, kind)
	}
	grp, _ = g.GroupOf(RawProc{PID: 11, Create: 1, Image: "Code.exe"}, "", "", noParent)
	if grp != "code" {
		t.Fatalf("unopened: %q", grp)
	}
}

func TestGroupInvalidatedWhenCmdlineBecomesKnown(t *testing.T) {
	g := newGrouper(nil)
	g.JobWrapper = "Run-Job.ps1"
	p := RawProc{PID: 10, Create: 1, Image: "pwsh.exe"}
	if grp, _ := g.GroupOf(p, "", "", noParent); grp != "unattributed" {
		t.Fatalf("before open: %q", grp)
	}
	grp, kind := g.GroupOf(p, "", `pwsh -File "X\Run-Job.ps1" -Name "nightly-report"`, noParent)
	if grp != "nightly-report" || kind != "task" {
		t.Fatalf("after open: %q %q", grp, kind)
	}
}

func TestJobsFileMissingThenAppears(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "jobs.psd1")
	var reports []string
	clk := &fakeClockG{t: time.Unix(1_700_000_000, 0)}
	g := &Grouper{JobsFile: file, Report: func(err error) { reports = append(reports, err.Error()) }, now: clk.now}
	p := RawProc{PID: 10, Create: 1, Image: "python.exe"}
	cmd := `python "C:\scripts\nightly.py"`
	for range 3 {
		if grp, kind := g.GroupOf(p, "", cmd, noParent); kind != "unattributed" {
			t.Fatalf("no file: %q %q", grp, kind)
		}
		clk.t = clk.t.Add(15 * time.Second)
	}
	if len(reports) != 1 {
		t.Fatalf("the missing file must be reported once, got %q", reports)
	}
	os.WriteFile(file, []byte("@{\n Jobs = @(\n  @{\n   Name = 'nightly'\n   Exe = 'python.exe'\n   Args = @('C:\\scripts\\nightly.py')\n  }\n )\n}\n"), 0o644)
	clk.t = clk.t.Add(15 * time.Second)
	if grp, kind := g.GroupOf(p, "", cmd, noParent); grp != "nightly" || kind != "task" {
		t.Fatalf("file appeared: %q %q", grp, kind)
	}
	os.Remove(file)
	clk.t = clk.t.Add(15 * time.Second)
	if _, kind := g.GroupOf(p, "", cmd, noParent); kind != "unattributed" {
		t.Fatalf("file removed again: %q", kind)
	}
	if len(reports) != 2 {
		t.Fatalf("reports %q", reports)
	}
}

func TestServicesRefreshEvery60s(t *testing.T) {
	calls := 0
	svc := map[int][]string{5: {"One"}}
	clk := &fakeClockG{t: time.Unix(1_700_000_000, 0)}
	g := &Grouper{Services: func() (map[int][]string, error) { calls++; return svc, nil }, now: clk.now}
	p := RawProc{PID: 5, Create: 1, Image: "svchost.exe"}
	for range 4 {
		g.GroupOf(p, "", "", noParent)
		clk.t = clk.t.Add(20 * time.Second)
	}
	if calls != 2 { // at 0 s and at 60 s
		t.Fatalf("%d refreshes in 60 s", calls)
	}
	svc = map[int][]string{5: {"Two"}}
	clk.t = clk.t.Add(60 * time.Second)
	if grp, _ := g.GroupOf(p, "", "", noParent); grp != "Two" {
		t.Fatalf("services change not picked up: %q", grp)
	}
}

// scanned runs one scan of the fake processes with Open results from cmds.
func groupSampler(t *testing.T, g *Grouper, n int, procs ...fakeProc) (*fakeWin, *WinProcSampler) {
	t.Helper()
	f, p := newFakeWin(n, procs...)
	p.GroupOf = g.GroupOf
	f.openFn = func(pid int) (string, string, string, error) {
		for _, fp := range f.procs {
			if fp.pid == pid {
				return `C:\Apps\` + fp.image, fp.image + " --run", "u", nil
			}
		}
		return "", "", "", errors.New("gone")
	}
	return f, p
}

func TestGroupAggregation(t *testing.T) {
	f, p := groupSampler(t, newGrouper(nil), 5,
		fakeProc{pid: 10, create: 1, image: "a.exe", user: 0, privWS: 100},
		fakeProc{pid: 11, create: 2, image: "a.exe", user: 0, privWS: 50},
		fakeProc{pid: 20, create: 3, image: "b.exe", privWS: 7})
	f.scan(t, p, t0, 0)
	f.procs[0].user, f.procs[0].read, f.procs[0].write = 1e7, 4000, 2000
	f.procs[1].user, f.procs[1].read = 1e7, 1000
	_, _, _, _ = f.scan(t, p, t0.Add(2*time.Second), 2e7)
	_, groups, _, _ := p.Shared.Scan()
	var a *Cgroup
	for i := range groups {
		if groups[i].Name == "a" {
			a = &groups[i]
		}
	}
	if len(groups) != 2 || a == nil {
		t.Fatalf("groups %+v", groups)
	}
	near(t, "a CPU", a.CPU, 100)
	near(t, "a IORead", a.IORead, 2500)
	near(t, "a IOWrite", a.IOWrite, 1000)
	if a.MemAnon != 150 || a.Kind != "app" || a.ID == "" || groups[0].ID == groups[1].ID {
		t.Fatalf("a %+v", a)
	}
}

func TestIdleRcloneOutsideTopNStillEmitsUpload(t *testing.T) {
	g := newGrouper(nil)
	f, p := groupSampler(t, g, 1, // top N = 1
		fakeProc{pid: 10, create: 1, image: "busy.exe"})
	feed := &GroupFeed{Shared: p.Shared}
	f.scan(t, p, t0, 0)
	f.procs[0].user = 1e7
	f.procs = append(f.procs, fakeProc{pid: 30, ppid: 10, create: 5, image: "rclone.exe"}) // idle: zero CPU, zero IO
	top, _, full, _ := f.scan(t, p, t0.Add(2*time.Second), 1e7)
	if len(top) != 1 || len(full) != 2 {
		t.Fatalf("rclone must be outside the top N: %d of %d", len(top), len(full))
	}
	fr := Frame{T: 42}
	feed.Extra(t0, &fr)
	if len(fr.Events) != 1 || fr.Events[0] != (Event{T: 42, Kind: "upload-start", Text: "rclone"}) {
		t.Fatalf("events %+v", fr.Events)
	}
	f.procs = f.procs[:1]
	f.scan(t, p, t0.Add(4*time.Second), 2e7)
	fr = Frame{T: 44}
	feed.Extra(t0, &fr)
	if len(fr.Events) != 0 { // the span stays open for uploadIdle
		t.Fatalf("events %+v", fr.Events)
	}
	fr = Frame{T: 104}
	feed.Extra(t0.Add(uploadIdle), &fr)
	if len(fr.Events) != 1 || fr.Events[0] != (Event{T: 104, Kind: "upload-stop", Text: "rclone"}) {
		t.Fatalf("events %+v", fr.Events)
	}
}

func TestTaskAndUploadEvents(t *testing.T) {
	sh := &WinShared{}
	feed := &GroupFeed{Shared: sh}
	sh.SetScan(0, []Cgroup{{ID: "task/q", Name: "q", Kind: "task"}}, nil, nil)
	var fr Frame
	feed.Extra(t0, &fr)
	if len(fr.Events) != 0 {
		t.Fatalf("baseline has events %+v", fr.Events)
	}
	// rsync starts in group "q"; a late Open regroups it before it stops: the stop names the group recorded at start.
	sh.SetScan(0, nil, []ProcID{{PID: 5, Create: 9, Image: "RSYNC.exe", Group: "q"}, {PID: 6, Create: 9, Image: "notepad.exe", Group: "notepad"}}, nil)
	feed.Extra(t0, &fr)
	sh.SetScan(0, nil, nil, []ProcID{{PID: 5, Create: 9, Image: "rsync.exe", Group: "rsync"}, {PID: 6, Create: 9, Image: "notepad.exe"}, {PID: 77, Create: 1, Image: "rclone.exe", Group: "old"}})
	feed.Extra(t0, &fr)
	feed.Extra(t0.Add(uploadIdle), &fr) // the span closes uploadIdle after its last process ended
	want := []Event{{Kind: "upload-start", Text: "q"}, {Kind: "upload-stop", Text: "q"}}
	if !slices.Equal(fr.Events, want) { // an rclone that was running before the baseline has no start, so no stop
		t.Fatalf("events %+v", fr.Events)
	}
}

type uploadRun struct {
	pid        int
	group      string
	start, end int // seconds after t0
}

// simulateUploads scans every 2 s (runs appear and vanish at scans), runs Extra every second for secs seconds, and
// returns the events with T = the second.
func simulateUploads(runs []uploadRun, secs int) []Event {
	sh := &WinShared{}
	feed := &GroupFeed{Shared: sh}
	id := func(r uploadRun) ProcID {
		return ProcID{PID: r.pid, Create: fileTime(t0.Add(time.Duration(r.start) * time.Second)), Image: "rclone.exe", Group: r.group}
	}
	var evs []Event
	for sec := 0; sec <= secs; sec++ {
		if sec%2 == 0 {
			var nw, gone []ProcID
			for _, r := range runs {
				if r.start == sec {
					nw = append(nw, id(r))
				}
				if r.end == sec {
					gone = append(gone, id(r))
				}
			}
			sh.SetScan(0, nil, nw, gone)
		}
		fr := Frame{T: int64(sec)}
		feed.Extra(t0.Add(time.Duration(sec)*time.Second), &fr)
		evs = append(evs, fr.Events...)
	}
	return evs
}

// Runs shorter than 10 s make no events; qualifying runs make one span per group, closed 60 s after
// the group's last qualifying run ended.
func TestUploadSpans(t *testing.T) {
	for _, c := range []struct {
		name string
		runs []uploadRun
		want []Event
	}{
		{"4 s run", []uploadRun{{1, "q", 0, 4}}, nil},
		{"30 s run", []uploadRun{{1, "q", 0, 30}}, []Event{{T: 10, Kind: "upload-start", Text: "q"}, {T: 90, Kind: "upload-stop", Text: "q"}}},
		{"three 15 s runs 20 s apart", []uploadRun{{1, "q", 0, 16}, {2, "q", 36, 52}, {3, "q", 72, 88}},
			[]Event{{T: 10, Kind: "upload-start", Text: "q"}, {T: 148, Kind: "upload-stop", Text: "q"}}},
		{"two runs 90 s apart", []uploadRun{{1, "q", 0, 16}, {2, "q", 106, 122}},
			[]Event{{T: 10, Kind: "upload-start", Text: "q"}, {T: 76, Kind: "upload-stop", Text: "q"},
				{T: 116, Kind: "upload-start", Text: "q"}, {T: 182, Kind: "upload-stop", Text: "q"}}},
		{"two groups overlapping", []uploadRun{{1, "a", 0, 30}, {2, "b", 20, 50}},
			[]Event{{T: 10, Kind: "upload-start", Text: "a"}, {T: 30, Kind: "upload-start", Text: "b"},
				{T: 90, Kind: "upload-stop", Text: "a"}, {T: 110, Kind: "upload-stop", Text: "b"}}},
	} {
		if evs := simulateUploads(c.runs, 200); !slices.Equal(evs, c.want) {
			t.Errorf("%s: events %+v, want %+v", c.name, evs, c.want)
		}
	}
}

func TestFeedCgroupsSkipsFailedScan(t *testing.T) {
	sh := &WinShared{}
	feed := &GroupFeed{Shared: sh}
	if _, err := feed.Cgroups(t0); !errors.Is(err, ErrSkip) {
		t.Fatalf("before any scan: %v", err)
	}
	sh.SetScan(1, []Cgroup{{ID: "app/a", Name: "a", Kind: "app"}}, nil, nil)
	for range 2 { // a scan tick and a tick between scans
		if g, err := feed.Cgroups(t0); err != nil || len(g) != 1 {
			t.Fatalf("%v %v", g, err)
		}
	}
	sh.SetScanFailed()
	if _, err := feed.Cgroups(t0); !errors.Is(err, ErrSkip) {
		t.Fatalf("after a failed scan: %v", err)
	}
	sh.SetScan(1, []Cgroup{{ID: "app/a", Name: "a", Kind: "app"}}, nil, nil)
	if g, err := feed.Cgroups(t0); err != nil || len(g) != 1 {
		t.Fatalf("recovered: %v %v", g, err)
	}
}

func TestSamplerFailureMarksSharedFailed(t *testing.T) {
	_, p := newFakeWin(3, fakeProc{pid: 10, create: 1, image: "a.exe"})
	p.Snap = func([]byte) ([]byte, error) { return nil, errors.New("boom") }
	if _, _, _, _, err := p.Sample(t0, 0); err == nil {
		t.Fatal("no error")
	}
	if !p.Shared.ScanFailed() {
		t.Fatal("failure not recorded")
	}
}

func TestGroupsCappedWithOther(t *testing.T) {
	var all []Proc
	var kinds []string
	var cpu, mem, io float64
	add := func(name, kind string, c float64, m uint64, r, w float64) {
		all = append(all, Proc{Group: name, CPU: c, RSS: m, IORead: r, IOWrite: w})
		kinds = append(kinds, kind)
		cpu, mem, io = cpu+c, mem+float64(m), io+r+w
	}
	for i := range 120 {
		add(fmt.Sprintf("app%03d", i), "app", float64(i)*0.1, uint64(i*1000), float64(i%7), float64(i%11))
	}
	for i := range 3 {
		add(fmt.Sprintf("job%d", i), "task", 0, 0, 0, 0) // idle tasks must still be kept
	}
	out := aggregateGroups(all, kinds)
	var gc, gm, gio float64
	tasks, others := 0, 0
	for _, c := range out {
		gc, gm, gio = gc+c.CPU, gm+float64(c.MemAnon), gio+c.IORead+c.IOWrite
		switch {
		case c.Kind == "task":
			tasks++
		case c.ID == "other":
			others++
			if c.Kind != "app" || c.Name != "other" {
				t.Fatalf("other %+v", c)
			}
		}
	}
	if tasks != 3 || others != 1 || len(out) > 3+75+1 || len(out) < 3+25+1 {
		t.Fatalf("tasks %d other %d total %d", tasks, others, len(out))
	}
	near(t, "cpu", gc, cpu)
	near(t, "mem", gm/1e6, mem/1e6)
	near(t, "io", gio, io)
	small := aggregateGroups(all[1:10], kinds[1:10])
	for _, c := range small {
		if c.ID == "other" {
			t.Fatal("other without folding")
		}
	}
}

func TestGroupingUnchangedByMasking(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.psd1")
	src := "@{\n Jobs = @(\n  @{\n   Name = 'Sample Job'\n   Exe = 'pwsh.exe'\n   Args = @('" + `C:\x\job.ps1` + "')\n  }\n )\n}\n"
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &Grouper{JobsFile: file, JobWrapper: "Run-Job.ps1", Services: func() (map[int][]string, error) { return nil, nil }}
	cmd := mask.Ingest(`pwsh -File C:\x\Run-Job.ps1 -Name "Sample Job"`, maxCmdline)
	grp, kind := g.GroupOf(RawProc{PID: 10, Create: 5, Image: "pwsh.exe"}, "", cmd, noParent)
	if grp != "Sample Job" || kind != "task" {
		t.Fatalf("got %q %q from %q", grp, kind, cmd)
	}
}
