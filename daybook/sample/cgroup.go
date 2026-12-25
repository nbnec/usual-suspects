package sample

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CgroupSampler reads per-unit stats from <Root>/system.slice (one level
// deep) and per-user slices from <Root>/user.slice. Not safe for concurrent use.
type CgroupSampler struct {
	Root      string     // "/sys/fs/cgroup"
	ProcRoot  string     // "/proc" when empty
	NamesFile string     // optional JSON {64-hex id: name}, re-read on mtime change
	Users     *UserNames // shared uid cache; nil makes its own

	rd       HostSampler // reused for its buffered read and readPSI
	state    map[string]*cgState
	names    map[string]cgName // leaf -> display name, rebuilt every Sample
	fileMod  time.Time
	fileName map[string]string

	usersDirty bool // passwd changed and the user slices are not yet re-resolved; survives an early return
}

type cgName struct{ name, kind string }

type cgState struct {
	base     string // resolved name before uniqueness suffixing
	cached   bool   // false while base is the id12 fallback: retry next tick
	suffixed bool   // sticky "-<hex6>" once a collision was lost
	ioOK     bool   // the previous read had io.stat
	prev     cgPrev
	have     bool
	at       time.Time
	psiAt    [3]time.Time // time of the last good read of each pressure file
}

type cgPrev struct {
	usage, periods, throttled, rbytes, wbytes uint64
	psi                                       [3][2]uint64 // cpu, mem, io; some, full
}

// initComms are container init shims that say nothing about the workload.
var initComms = map[string]bool{"tini": true, "dumb-init": true, "docker-init": true, "s6-svscan": true, "s6-supervise": true, "sh": true, "bash": true}

// NameOf returns the display name the last Sample resolved for a cgroup leaf.
func (c *CgroupSampler) NameOf(leaf string) (name, kind string, ok bool) {
	n, ok := c.names[leaf]
	return n.name, n.kind, ok
}

func (c *CgroupSampler) Sample(now time.Time) ([]Cgroup, error) {
	if c.Users == nil {
		c.Users = &UserNames{}
	}
	c.usersDirty = c.Users.Changed() || c.usersDirty // first, before any early return: ProcSampler shares the cache
	dir := filepath.Join(c.Root, "system.slice")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	udir := filepath.Join(c.Root, "user.slice")
	uents, uerr := os.ReadDir(udir)
	if os.IsNotExist(uerr) {
		uerr = nil
	}
	c.loadNamesFile()
	type item struct {
		dir, leaf, kind string
		st              *cgState
		g               Cgroup
	}
	seen := map[string]*cgState{}
	var items []*item
	type ent struct {
		dir string
		e   os.DirEntry
	}
	var all []ent
	for _, e := range ents {
		all = append(all, ent{dir, e})
	}
	for _, e := range uents {
		all = append(all, ent{udir, e})
	}
	for _, x := range all {
		dir, e := x.dir, x.e
		leaf := e.Name()
		var kind string
		switch {
		case !e.IsDir():
			continue
		case dir == udir:
			if !isUserSlice(leaf) {
				continue
			}
			kind = "user"
		case strings.HasPrefix(leaf, "docker-") && strings.HasSuffix(leaf, ".scope"):
			kind = "container"
		case strings.HasSuffix(leaf, ".service"):
			kind = "service"
		default:
			continue
		}
		st := c.state[leaf]
		if st == nil {
			st = &cgState{}
		}
		if c.usersDirty && kind == "user" {
			st.cached = false
		}
		if !st.cached {
			base, ok := c.resolve(dir, leaf, kind)
			if base != st.base {
				st.suffixed = false
			}
			st.base, st.cached = base, ok
		}
		g, ok := c.read(filepath.Join(dir, leaf), st, now)
		if !ok {
			continue // vanished mid-read: drop for this tick
		}
		seen[leaf] = st
		items = append(items, &item{dir, leaf, kind, st, g})
	}
	c.usersDirty = false
	// ReadDir is sorted by leaf, so the first holder of a name is the smaller leaf.
	holder := map[[2]string]bool{}
	for _, it := range items {
		k := [2]string{it.kind, it.st.base}
		if !it.st.suffixed {
			if holder[k] {
				it.st.suffixed = true
			} else {
				holder[k] = true
			}
		}
	}
	names := map[string]cgName{}
	out := make([]Cgroup, 0, len(items))
	for _, it := range items {
		name := it.st.base
		if it.st.suffixed {
			id := strings.TrimPrefix(it.leaf, "docker-")
			if it.kind == "user" {
				id = strings.TrimSuffix(strings.TrimPrefix(it.leaf, "user-"), ".slice")
			} else if len(id) > 6 {
				id = id[:6]
			}
			name += "-" + id
		}
		it.g.ID, it.g.Name, it.g.Kind = it.leaf, name, it.kind
		names[it.leaf] = cgName{name, it.kind}
		out = append(out, it.g)
	}
	c.state, c.names = seen, names
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out, uerr // a user.slice error rides along with the groups
}

// loadNamesFile re-reads NamesFile when its mtime changed; a missing or
// invalid file just means no names. A change invalidates all cached names.
func (c *CgroupSampler) loadNamesFile() {
	if c.NamesFile == "" {
		return
	}
	var mod time.Time
	if fi, err := os.Stat(c.NamesFile); err == nil {
		mod = fi.ModTime()
	}
	if mod.Equal(c.fileMod) {
		return
	}
	c.fileMod, c.fileName = mod, nil
	if b, err := os.ReadFile(c.NamesFile); err == nil {
		var m map[string]string
		if json.Unmarshal(b, &m) == nil {
			c.fileName = m
		}
	}
	for _, st := range c.state {
		st.cached = false
	}
}

// isUserSlice reports whether leaf is user-<digits>.slice.
func isUserSlice(leaf string) bool {
	uid, ok := strings.CutSuffix(strings.TrimPrefix(leaf, "user-"), ".slice")
	if !ok || uid == "" || !strings.HasPrefix(leaf, "user-") {
		return false
	}
	for _, r := range uid {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// resolve returns the base name; ok is false for the id12 fallback.
func (c *CgroupSampler) resolve(dir, leaf, kind string) (string, bool) {
	if kind == "user" { // ok is always true: Users owns the retry when passwd changes
		n, _ := c.Users.Name(strings.TrimSuffix(strings.TrimPrefix(leaf, "user-"), ".slice"))
		return n + " (user)", true
	}
	if kind == "service" {
		return strings.TrimSuffix(leaf, ".service"), true
	}
	id := strings.TrimSuffix(strings.TrimPrefix(leaf, "docker-"), ".scope")
	if n := c.fileName[id]; n != "" {
		return n, true
	}
	c.rd.Root = filepath.Join(dir, leaf)
	if b, err := c.rd.read("cgroup.procs"); err == nil {
		var pids []int
		for _, f := range bytes.Fields(b) {
			if p, err := strconv.Atoi(string(f)); err == nil {
				pids = append(pids, p)
			}
		}
		sort.Ints(pids)
		procRoot := c.ProcRoot
		if procRoot == "" {
			procRoot = "/proc"
		}
		first := ""
		for _, p := range pids {
			cb, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(p), "comm"))
			n := strings.TrimSpace(string(cb))
			if err != nil || n == "" {
				continue
			}
			if !initComms[n] {
				return n, true
			}
			if first == "" {
				first = n
			}
		}
		if first != "" {
			return first, true
		}
	}
	if len(id) > 12 {
		id = id[:12]
	}
	return id, false
}

// read samples one cgroup; ok is false if a required file is unreadable.
func (c *CgroupSampler) read(dir string, st *cgState, now time.Time) (g Cgroup, ok bool) {
	c.rd.Root = dir
	var cur cgPrev
	b, err := c.rd.read("cpu.stat")
	if err != nil {
		return g, false
	}
	kv(b, map[string]*uint64{"usage_usec": &cur.usage, "nr_periods": &cur.periods, "nr_throttled": &cur.throttled})
	if b, err = c.rd.read("memory.stat"); err != nil {
		return g, false
	}
	kv(b, map[string]*uint64{"anon": &g.MemAnon, "file": &g.MemFile})
	// shortcut: a missing io.stat (user slices, or io controller off) keeps the previous IO totals and the next IO delta waits a tick; upgrade if io.stat ever flaps often.
	hasIO := true
	if b, err = c.rd.read("io.stat"); os.IsNotExist(err) {
		hasIO, g.NoIO, b = false, true, nil
		cur.rbytes, cur.wbytes = st.prev.rbytes, st.prev.wbytes
	} else if err != nil {
		return g, false
	}
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		f := bytes.Fields(line)
		if len(f) < 2 {
			continue
		}
		var r, w uint64
		kv(bytes.Join(f[1:], []byte("\n")), map[string]*uint64{"rbytes": &r, "wbytes": &w})
		cur.rbytes += r
		cur.wbytes += w
	}

	// PSI is best effort like the host's: missing or unparsable stays zero.
	p := &g.PSI
	dst := [3]struct{ avg, us [2]*float64 }{
		{[2]*float64{&p.CPUSome}, [2]*float64{&p.CPUSomeUs}},
		{[2]*float64{&p.MemSome, &p.MemFull}, [2]*float64{&p.MemSomeUs, &p.MemFullUs}},
		{[2]*float64{&p.IOSome, &p.IOFull}, [2]*float64{&p.IOSomeUs, &p.IOFullUs}},
	}
	var psiOK [3]bool
	for i, f := range [3]string{"cpu.pressure", "memory.pressure", "io.pressure"} {
		var avg [2]float64
		avg, cur.psi[i], psiOK[i] = c.rd.readPSI(f)
		if !psiOK[i] {
			cur.psi[i] = st.prev.psi[i] // keep the last good total, never delta against zero
			continue
		}
		for k, d := range dst[i].avg {
			if d != nil {
				*d = avg[k]
			}
		}
	}

	prev, had, at, prevIO := st.prev, st.have, st.at, st.ioOK
	psiAt := st.psiAt
	st.prev, st.have, st.at, st.ioOK = cur, true, now, hasIO
	for i := range psiOK {
		if psiOK[i] {
			st.psiAt[i] = now
		}
	}
	secs := now.Sub(at).Seconds()
	if !had || secs <= 0 {
		return g, true
	}
	if cur.usage >= prev.usage { // counters going backwards are gaps
		g.CPU = float64(cur.usage-prev.usage) / (secs * 1e6) * 100
	}
	if cur.periods > prev.periods && cur.throttled >= prev.throttled {
		g.ThrottledPct = float64(cur.throttled-prev.throttled) / float64(cur.periods-prev.periods) * 100
	}
	if hasIO && prevIO && cur.rbytes >= prev.rbytes {
		g.IORead = float64(cur.rbytes-prev.rbytes) / secs
	}
	if hasIO && prevIO && cur.wbytes >= prev.wbytes {
		g.IOWrite = float64(cur.wbytes-prev.wbytes) / secs
	}
	for i := range dst {
		psecs := now.Sub(psiAt[i]).Seconds()
		if !psiOK[i] || psiAt[i].IsZero() || psecs <= 0 {
			continue
		}
		for k, d := range dst[i].us {
			if d != nil && cur.psi[i][k] >= prev.psi[i][k] {
				*d = float64(cur.psi[i][k]-prev.psi[i][k]) / psecs
			}
		}
	}
	return g, true
}

// kv fills dst from "key value" lines (cpu.stat, memory.stat) and
// "key=value" fields (io.stat).
func kv(b []byte, dst map[string]*uint64) {
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		k, v, ok := bytes.Cut(line, []byte(" "))
		if !ok {
			k, v, ok = bytes.Cut(line, []byte("="))
		}
		if p := dst[string(k)]; ok && p != nil {
			if n, err := strconv.ParseUint(string(bytes.TrimSpace(v)), 10, 64); err == nil {
				*p = n
			}
		}
	}
}
