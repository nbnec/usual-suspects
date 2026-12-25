package sample

import (
	"bytes"
	"daybook/mask"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	clkTck     = 100 // USER_HZ on Linux
	pageSize   = 4096
	maxCmdline = 512
)

// ProcSampler reads per-process CPU and RSS from procfs at Root ("/proc").
// Not safe for concurrent use.
type ProcSampler struct {
	Root string
	N    int // top N by CPU plus top N by RSS are reported, the rest go to ProcOther
	// NameOf maps a system.slice cgroup leaf or user-<uid>.slice to its display name (CgroupSampler.NameOf).
	NameOf func(leaf string) (name, kind string, ok bool)
	// Users resolves uids to names (shared with CgroupSampler). When nil it makes its own cache, which nothing
	// refreshes when /etc/passwd changes.
	Users *UserNames

	rd       HostSampler // reused for its buffered read
	procs    map[procKey]*procState
	prevBusy uint64
	prevAt   time.Time
	maxStart uint64 // highest start time seen up to the previous scan (jiffies since boot)
	have     bool
	last     []Proc // full scaled list of the latest Sample, for the flight recorder
}

// Reconcile compares the raw per-process sum with host busy CPU (% of one core).
type Reconcile struct {
	RawSumPct, HostPct, Scale float64
}

type procKey struct {
	pid   int
	start uint64
}

type procState struct {
	comm, cmdline string
	user          string // effective uid's name; shortcut: a uid change without exec keeps the first user, upgrade by re-reading status on a timer if this misleads
	unit          string // system.slice unit or user-<uid>.slice, named through NameOf every tick
	fallback      string // group when unit is empty or unnamed
	ppid          int
	self, kids    uint64 // utime+stime, cutime+cstime
}

func (p *ProcSampler) Sample(now time.Time, hostBusyTicks uint64) ([]Proc, ProcOther, Reconcile, error) {
	rec := Reconcile{Scale: 1}
	ents, err := os.ReadDir(p.Root)
	if err != nil {
		return nil, ProcOther{}, rec, err
	}
	p.rd.Root = p.Root
	type item struct {
		key   procKey
		st    *procState
		prev  *procState // nil for a new identity
		rss   uint64
		ticks float64
	}
	items := make([]item, 0, len(ents))
	cur := make(map[procKey]*procState, len(ents))
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		it, ok := p.readProc(e.Name())
		if !ok {
			continue // vanished mid-read
		}
		key := procKey{pid, it.start}
		st := &procState{ppid: it.ppid, self: it.self, kids: it.kids}
		prev := p.procs[key]
		st.comm = it.comm
		if prev != nil {
			st.cmdline, st.unit, st.fallback, st.user = prev.cmdline, prev.unit, prev.fallback, prev.user
		} else if st.unit, st.fallback, ok = p.readCgroup(e.Name()); !ok {
			continue
		}
		if prev == nil || prev.comm != it.comm { // new identity or exec
			st.user = p.readUser(e.Name())
			if st.cmdline, ok = p.readCmdline(e.Name(), it.comm); !ok {
				continue
			}
		}
		cur[key] = st
		items = append(items, item{key: key, st: st, prev: prev, rss: it.rss * pageSize})
	}

	// Exited processes: their last-seen totals were already counted, so that
	// part of the reaper's cutime+cstime growth is not new CPU. A chain that
	// exited within one tick (G -> P -> C) lands on the first live ancestor.
	// shortcut: a child reparented to a subreaper and reaped within one tick is
	// counted twice, and a parent ignoring SIGCHLD never gains cutime (undercount);
	// a process exiting between ReadDir and its stat read is likewise misattributed.
	// All are rare at 1 s and bounded by Scale; upgrade only if Reconcile drifts.
	live := make(map[int]bool, len(cur))
	for k := range cur {
		live[k.pid] = true
	}
	gone := map[int]*procState{}
	for k, st := range p.procs {
		if cur[k] == nil {
			gone[k.pid] = st
		}
	}
	credit := map[int]uint64{}
	for _, st := range gone {
		anc := st.ppid
		for hop := 0; hop < 32; hop++ { // cycle guard
			if live[anc] {
				credit[anc] += st.self + st.kids
				break
			}
			g := gone[anc]
			if g == nil {
				break
			}
			anc = g.ppid
		}
	}

	secs := now.Sub(p.prevAt).Seconds()
	valid := p.have && secs > 0
	var rawTicks float64
	if valid {
		for i := range items {
			it := &items[i]
			prev := it.prev
			if prev == nil {
				if it.key.start < p.maxStart { // older than the previous scan: it missed one (a failed read), so no delta
					continue
				}
				prev = &procState{} // started after the previous scan, so all its ticks are in this interval (as winproc.go)
			}
			var d uint64
			if it.st.self >= prev.self { // backwards is a gap
				d = it.st.self - prev.self
			}
			if it.st.kids >= prev.kids {
				d += sub(it.st.kids-prev.kids, credit[it.key.pid])
			}
			it.ticks = float64(d)
			rawTicks += it.ticks
		}
		rec.RawSumPct = rawTicks / clkTck / secs * 100
		// Scale is uncapped by design: irq/softirq ticks belong to no process.
		if hostBusyTicks > p.prevBusy { // zero or backwards: no host reference, Scale 1
			rec.HostPct = float64(hostBusyTicks-p.prevBusy) / clkTck / secs * 100
			if rec.RawSumPct > 0 {
				rec.Scale = rec.HostPct / rec.RawSumPct
			}
		}
	}
	p.procs, p.prevBusy, p.prevAt, p.have = cur, hostBusyTicks, now, true
	for k := range cur { // a running max: start times only grow, and a newest process that misses a scan must not lower it
		p.maxStart = max(p.maxStart, k.start)
	}

	all := make([]Proc, len(items))
	for i, it := range items {
		var cpu float64
		if valid {
			cpu = it.ticks / clkTck / secs * 100 * rec.Scale
		}
		all[i] = Proc{PID: it.key.pid, Start: it.key.start, Comm: it.st.comm, Cmdline: it.st.cmdline,
			Group: p.group(it.st), User: it.st.user, CPU: cpu, RSS: it.rss}
	}
	p.last = all
	keep := make([]bool, len(all))
	idx := make([]int, len(all))
	for i := range idx {
		idx[i] = i
	}
	for _, less := range []func(a, b Proc) bool{
		func(a, b Proc) bool { return a.CPU > b.CPU },
		func(a, b Proc) bool { return a.RSS > b.RSS },
	} {
		sort.Slice(idx, func(i, j int) bool {
			a, b := all[idx[i]], all[idx[j]]
			if less(a, b) || less(b, a) {
				return less(a, b)
			}
			return a.PID < b.PID
		})
		for _, i := range idx[:min(max(p.N, 0), len(idx))] {
			keep[i] = true
		}
	}
	var out []Proc
	var other ProcOther
	for i, pr := range all {
		if keep[i] {
			out = append(out, pr)
			continue
		}
		other.CPU += pr.CPU
		other.RSS += pr.RSS
		other.Count++
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CPU != out[j].CPU {
			return out[i].CPU > out[j].CPU
		}
		return out[i].PID < out[j].PID
	})
	return out, other, rec, nil
}

// Last returns a copy of the full scaled process list from the latest Sample.
func (p *ProcSampler) Last() []Proc {
	return slices.Clone(p.last)
}

type statFields struct {
	comm       string
	ppid       int
	self, kids uint64
	start, rss uint64
}

// readProc parses /proc/<pid>/stat. comm may hold spaces and parens, so the
// fixed fields are taken after the last ')'.
func (p *ProcSampler) readProc(name string) (s statFields, ok bool) {
	b, err := p.rd.read(filepath.Join(name, "stat"))
	if err != nil {
		return s, false
	}
	open := bytes.IndexByte(b, '(')
	end := bytes.LastIndexByte(b, ')')
	if open < 0 || end < open {
		return s, false
	}
	f := bytes.Fields(b[end+1:]) // f[0] is field 3 (state)
	if len(f) < 22 {
		return s, false
	}
	var n [6]uint64 // utime stime cutime cstime starttime rss
	for i, fi := range [6]int{14, 15, 16, 17, 22, 24} {
		if n[i], err = strconv.ParseUint(string(f[fi-3]), 10, 64); err != nil {
			return s, false
		}
	}
	if s.ppid, err = strconv.Atoi(string(f[1])); err != nil {
		return s, false
	}
	s.comm = string(b[open+1 : end])
	s.self, s.kids, s.start, s.rss = n[0]+n[1], n[2]+n[3], n[4], n[5]
	return s, true
}

// readCmdline reads the command line; empty (kernel thread) becomes [comm].
func (p *ProcSampler) readCmdline(name, comm string) (string, bool) {
	b, err := p.rd.readMax(filepath.Join(name, "cmdline"), mask.Window) // Ingest drops the rest anyway
	if err != nil {
		return "", false
	}
	// Mask the whole line before the cut, so a value straddling the limit leaves no fragment.
	cmdline := mask.Ingest(strings.ReplaceAll(string(b), "\x00", " "), maxCmdline)
	if cmdline == "" {
		cmdline = "[" + comm + "]"
	}
	return cmdline, true
}

// readUser names the effective uid (second field of Uid:); "" when status is unreadable or has none.
func (p *ProcSampler) readUser(name string) string {
	b, err := p.rd.read(filepath.Join(name, "status"))
	if err != nil {
		return ""
	}
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		if v, ok := bytes.CutPrefix(line, []byte("Uid:")); ok {
			f := bytes.Fields(v)
			if len(f) < 2 {
				return ""
			}
			return p.userName(string(f[1]))
		}
	}
	return ""
}

func (p *ProcSampler) userName(uid string) string {
	if p.Users == nil {
		p.Users = &UserNames{}
	}
	n, _ := p.Users.Name(uid)
	return n
}

var userSliceRe = regexp.MustCompile(`^\d+\.slice$`)

// readCgroup reads the v2 cgroup path once per identity: unit is the
// system.slice unit or user-<uid>.slice (nested cgroups belong to it; the fallback of a user slice is its own
// name), fallback the last element.
func (p *ProcSampler) readCgroup(name string) (unit, fallback string, ok bool) {
	b, err := p.rd.read(filepath.Join(name, "cgroup"))
	if err != nil {
		return "", "", false
	}
	var path string
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		if v, ok := bytes.CutPrefix(line, []byte("0::")); ok {
			path = string(bytes.TrimSpace(v))
			break
		}
	}
	if path == "/" {
		return "", "kernel", true
	}
	if rest, ok := strings.CutPrefix(path, "/system.slice/"); ok {
		unit, _, _ = strings.Cut(rest, "/")
	} else if rest, ok := strings.CutPrefix(path, "/user.slice/user-"); ok {
		// Login sessions and the user manager's services belong to the user's slice, like a unit's nested cgroups.
		if id, _, _ := strings.Cut(rest, "/"); userSliceRe.MatchString(id) {
			unit = "user-" + id
			return unit, unit, true
		}
	}
	return unit, path[strings.LastIndexByte(path, '/')+1:], true
}

// group names the unit every tick, so cgroup renames reach running processes.
func (p *ProcSampler) group(st *procState) string {
	if st.unit != "" && p.NameOf != nil {
		if name, _, ok := p.NameOf(st.unit); ok {
			return name
		}
	}
	return st.fallback
}
