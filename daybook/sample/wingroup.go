package sample

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Job is one scheduled job from jobs.psd1.
type Job struct {
	Name, Exe string
	Args      []string
	KillMatch *regexp.Regexp // case-insensitive, as PowerShell's -match
}

const jobsMax = 1 << 20

var (
	reJobField = regexp.MustCompile(`^\s*(Name|Exe|KillMatch)\s*=\s*'((?:[^']|'')*)'`)
	reJobArgs  = regexp.MustCompile(`^\s*Args\s*=\s*@\(`)
)

// ParseJobs reads the subset of jobs.psd1 the grouping needs. Jobs that parse are returned even when
// the error (a KillMatch that doesn't compile, which is dropped) is not nil.
// shortcut: a job is a line holding only "@{" up to a line holding only "}", with one-line 'strings';
// a multi-line nested table or string in a job would confuse it. Upgrade if jobs.psd1 starts using them.
func ParseJobs(src []byte) ([]Job, error) {
	if len(src) > jobsMax {
		return nil, fmt.Errorf("jobs file over %d bytes", jobsMax)
	}
	var jobs []Job
	var errs []error
	var cur *Job
	lines := strings.Split(string(src), "\n")
	for i := 0; i < len(lines); i++ {
		ln := strings.TrimRight(lines[i], "\r")
		switch t := strings.TrimSpace(ln); {
		case t == "@{": // the file's own outer table starts one too, replaced by the first job
			cur = &Job{}
		case t == "}":
			if cur != nil && cur.Name != "" {
				jobs = append(jobs, *cur)
			}
			cur = nil
		case cur == nil:
		case reJobArgs.MatchString(ln):
			cur.Args, i = parseArgs(lines, i, ln[reJobArgs.FindStringIndex(ln)[1]:])
		default:
			m := reJobField.FindStringSubmatch(ln)
			if m == nil {
				continue
			}
			v := strings.ReplaceAll(m[2], "''", "'")
			switch m[1] {
			case "Name":
				cur.Name = v
			case "Exe":
				cur.Exe = v
			default:
				re, err := regexp.Compile("(?i)" + v)
				if err != nil {
					errs = append(errs, fmt.Errorf("job %q: KillMatch dropped: %w", cur.Name, err))
				} else {
					cur.KillMatch = re
				}
			}
		}
	}
	return jobs, errors.Join(errs...)
}

// parseArgs collects the 'quoted' items of an @( ... ) that starts at lines[i] after "@(" and may span lines.
func parseArgs(lines []string, i int, rest string) ([]string, int) {
	var args []string
	var cur strings.Builder
	inQ := false
	for ; i < len(lines); i++ {
		s := lines[i]
		if rest != "" {
			s, rest = rest, ""
		}
		for k := 0; k < len(s); k++ {
			switch c := s[k]; {
			case inQ && c == '\'' && k+1 < len(s) && s[k+1] == '\'':
				cur.WriteByte('\'')
				k++
			case inQ && c == '\'':
				inQ = false
				args = append(args, cur.String())
				cur.Reset()
			case inQ:
				cur.WriteByte(c)
			case c == '\'':
				inQ = true
			case c == '#':
				k = len(s)
			case c == ')':
				return args, i
			}
		}
	}
	return args, len(lines) - 1
}

const (
	svcEvery  = 60 * time.Second
	jobsEvery = 10 * time.Second
	cacheMax  = 16384
)

// Grouper names the group of a process: Windows service, scheduled job, unattributed interpreter or app.
// Not safe for concurrent use (one scan at a time, on the scan worker).
type Grouper struct {
	JobsFile   string
	JobWrapper string                           // file name of a job wrapper script; "" = no wrapper match
	Services   func() (map[int][]string, error) // pid -> service names, refreshed every 60 s
	Report     func(error)                      // optional; each distinct problem once, until it clears
	now        func() time.Time                 // tests

	jobs          []Job
	jobsMod       time.Time
	jobsSize      int64
	jobsAt, svcAt time.Time
	svc           map[int][]string
	problems      map[string]string // source -> last reported text
	gen           uint64            // bumped when services or jobs change
	cache         map[winKey]ownGroup
	wrapRe        *regexp.Regexp // built from JobWrapper on first use
}

// ownGroup is what a process's own PID, command line and image decide, without its parents. kind "": nothing.
type ownGroup struct {
	group, kind string
	gen         uint64
	known       bool // computed with an exe path or command line
}

var interpreters = map[string]bool{"pwsh": true, "powershell": true, "python": true, "pythonw": true, "conhost": true,
	"cmd": true, "wscript": true, "cscript": true}

func (g *Grouper) problem(src string, err error) {
	if g.problems == nil {
		g.problems = map[string]string{}
	}
	text := ""
	if err != nil {
		text = err.Error()
	}
	if text != g.problems[src] && err != nil && g.Report != nil {
		g.Report(err)
	}
	g.problems[src] = text
}

func (g *Grouper) refresh() {
	now := time.Now()
	if g.now != nil {
		now = g.now()
	}
	if g.Services != nil && (g.svcAt.IsZero() || now.Sub(g.svcAt) >= svcEvery) {
		g.svcAt = now
		m, err := g.Services()
		if err == nil && !reflect.DeepEqual(m, g.svc) {
			g.svc = m
			g.gen++
		}
		if err != nil {
			err = fmt.Errorf("services: %w", err)
		}
		g.problem("services", err)
	}
	if g.JobsFile != "" && (g.jobsAt.IsZero() || now.Sub(g.jobsAt) >= jobsEvery) {
		g.jobsAt = now
		g.problem("jobs", g.loadJobs())
	}
}

// loadJobs re-reads the jobs file when its mtime or size changed. A missing file means no jobs.
func (g *Grouper) loadJobs() error {
	st, err := os.Stat(g.JobsFile)
	if err != nil {
		if g.jobs != nil || !g.jobsMod.IsZero() {
			g.jobs, g.jobsMod, g.gen = nil, time.Time{}, g.gen+1
		}
		return fmt.Errorf("jobs file: %w", err)
	}
	if st.ModTime().Equal(g.jobsMod) && st.Size() == g.jobsSize {
		return nil
	}
	f, err := os.Open(g.JobsFile)
	if err != nil {
		return fmt.Errorf("jobs file: %w", err)
	}
	defer f.Close()
	src, err := io.ReadAll(io.LimitReader(f, jobsMax+1))
	if err != nil {
		return fmt.Errorf("jobs file: %w", err)
	}
	jobs, perr := ParseJobs(src)
	g.jobs, g.jobsMod, g.jobsSize, g.gen = jobs, st.ModTime(), st.Size(), g.gen+1
	if perr != nil {
		perr = fmt.Errorf("jobs file: %w", perr)
	}
	return perr
}

func svcGroup(names []string) string {
	n := append([]string(nil), names...)
	sort.Strings(n)
	if len(n) > 3 {
		return strings.Join(n[:3], "+") + "+" + strconv.Itoa(len(n)-3)
	}
	return strings.Join(n, "+")
}

// matchOwn applies rules 1 to 3 (service host, wrapped job, job by KillMatch or script path).
func (g *Grouper) matchOwn(p RawProc, cmdline string) (group, kind string) {
	if names := g.svc[p.PID]; len(names) > 0 { // shortcut: a PID reused within the 60-s refresh is mislabelled until it
		return svcGroup(names), "winsvc"
	}
	if cmdline == "" {
		return "", ""
	}
	if g.JobWrapper != "" {
		if g.wrapRe == nil { // the wrapper passes the job name as -Name
			g.wrapRe = regexp.MustCompile(`(?i)` + regexp.QuoteMeta(g.JobWrapper) + `.*?-Name\s+"([^"]+)"`)
		}
		if m := g.wrapRe.FindStringSubmatch(cmdline); m != nil {
			return m[1], "task"
		}
	}
	low := strings.ToLower(cmdline)
	for _, j := range g.jobs {
		if j.KillMatch != nil && j.KillMatch.MatchString(cmdline) {
			return j.Name, "task"
		}
		for _, a := range j.Args {
			if la := strings.ToLower(a); (strings.HasSuffix(la, ".ps1") || strings.HasSuffix(la, ".py")) && strings.Contains(low, la) {
				return j.Name, "task"
			}
		}
	}
	return "", ""
}

func (g *Grouper) own(p RawProc, exe, cmdline string) ownGroup {
	k := winKey{p.PID, p.Create}
	known := exe != "" || cmdline != ""
	if e, ok := g.cache[k]; ok && e.gen == g.gen && (e.known || !known) {
		return e
	}
	e := ownGroup{gen: g.gen, known: known}
	e.group, e.kind = g.matchOwn(p, cmdline)
	if g.cache == nil || len(g.cache) >= cacheMax { // a reset costs one recompute of every live process
		g.cache = map[winKey]ownGroup{}
	}
	g.cache[k] = e
	return e
}

// GroupOf is WinProcSampler.GroupOf. Results of a process's own information are cached per identity
// (PID + creation time) until its exe or command line first becomes known, or services or jobs change;
// the parent walk is repeated every scan because a parent may be classified later than its child.
func (g *Grouper) GroupOf(p RawProc, exe, cmdline string, parent func(int) (RawProc, bool)) (group, kind string) {
	g.refresh()
	if e := g.own(p, exe, cmdline); e.kind != "" {
		return e.group, e.kind
	}
	child := p
	for range 32 {
		pp, ok := parent(child.PPID)
		if !ok || pp.PID == child.PID || pp.Create > child.Create { // a PID reused after the child started
			break
		}
		if e, ok := g.cache[winKey{pp.PID, pp.Create}]; ok && e.gen == g.gen && e.kind == "task" {
			return e.group, "task"
		}
		child = pp
	}
	name := p.Image
	if exe != "" {
		name = exe[strings.LastIndexAny(exe, `\/`)+1:]
	}
	name = strings.TrimSuffix(strings.ToLower(name), ".exe")
	if interpreters[name] {
		return "unattributed", "unattributed"
	}
	if name == "" {
		name = "unknown"
	}
	return name, "app"
}

// GroupFeed hands the Windows runner its group list and upload events from WinShared's scans.
// Tick goroutine only.
type GroupFeed struct {
	Shared *WinShared

	newIDs, goneIDs []ProcID
	young           []ProcID             // upload processes seen to start, not yet uploadMinAge old
	uploads         map[winKey]string    // qualifying upload processes: the group recorded when they qualified
	spans           map[string]time.Time // open upload spans: group -> when its last qualifying process ended (zero: one runs)
	scans           uint64               // WinShared.Scans at the last Extra
}

const (
	uploadMinAge = 10 * time.Second // shorter rclone/rsync runs (listings, checks) do not count
	uploadIdle   = 60 * time.Second // a span closes after this long without a qualifying process in its group
)

// fileTime converts t to a FILETIME (100 ns since 1601), the unit of ProcID.Create.
func fileTime(t time.Time) int64 { return t.UnixNano()/100 + 116444736000000000 }

func (f *GroupFeed) pull() []Cgroup {
	_, groups, n, gone := f.Shared.Scan()
	f.newIDs, f.goneIDs = append(f.newIDs, n...), append(f.goneIDs, gone...)
	return groups
}

// Cgroups is deps.cgroups (with groupsAfterProcs). Between scans it returns the last good scan's groups;
// before any scan, or after a failed one, ErrSkip.
func (f *GroupFeed) Cgroups(time.Time) ([]Cgroup, error) {
	groups := f.pull()
	if f.Shared.ScanFailed() || len(groups) == 0 {
		return nil, ErrSkip
	}
	return groups, nil
}

func isUploader(image string) bool {
	switch strings.ToLower(image) {
	case "rclone.exe", "rsync.exe":
		return true
	}
	return false
}

// Extra is a deps.extra filler: one upload span per group from the full scan's new and gone identities. A process
// qualifies at the first scan where it is at least uploadMinAge old; the first one opens the group's span
// (upload-start), later ones extend it, and upload-stop fires uploadIdle after the group's last one ended.
func (f *GroupFeed) Extra(now time.Time, fr *Frame) {
	f.pull()
	if f.uploads == nil {
		f.uploads, f.spans = map[winKey]string{}, map[string]time.Time{}
	}
	for _, id := range f.newIDs {
		if isUploader(id.Image) {
			f.young = append(f.young, id)
		}
	}
	for _, id := range f.goneIDs {
		k := winKey{id.PID, id.Create}
		f.young = slices.DeleteFunc(f.young, func(y ProcID) bool { return winKey{y.PID, y.Create} == k })
		if grp, ok := f.uploads[k]; ok {
			delete(f.uploads, k)
			if !slices.Contains(slices.Collect(maps.Values(f.uploads)), grp) {
				f.spans[grp] = now
			}
		}
	}
	f.newIDs, f.goneIDs = nil, nil
	if n := f.Shared.Scans(); n != f.scans { // ages are judged at scans only: between them a process may be gone unseen
		f.scans = n
		f.young = slices.DeleteFunc(f.young, func(id ProcID) bool {
			if fileTime(now)-id.Create < int64(uploadMinAge/100) {
				return false
			}
			f.uploads[winKey{id.PID, id.Create}] = id.Group
			if _, open := f.spans[id.Group]; !open {
				fr.Events = append(fr.Events, Event{T: fr.T, Kind: "upload-start", Text: id.Group})
			}
			f.spans[id.Group] = time.Time{}
			return true
		})
	}
	for _, grp := range slices.Sorted(maps.Keys(f.spans)) {
		if end := f.spans[grp]; !end.IsZero() && now.Sub(end) >= uploadIdle {
			delete(f.spans, grp)
			fr.Events = append(fr.Events, Event{T: fr.T, Kind: "upload-stop", Text: grp})
		}
	}
}
