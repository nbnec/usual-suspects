package sample

import (
	"daybook/mask"
	"encoding/binary"
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"
)

// SYSTEM_PROCESS_INFORMATION and SYSTEM_THREAD_INFORMATION offsets, 64-bit layout
// (checked against x/sys in TestSnapshotLayoutMatchesXSys).
const (
	spiSize        = 256
	stiSize        = 80
	offNext        = 0
	offThreads     = 4
	offPrivWS      = 8
	offHardFaults  = 16
	offCreate      = 32
	offUser        = 40
	offKernel      = 48
	offImageLen    = 56 // UNICODE_STRING: Length (bytes), MaximumLength, pad, Buffer
	offImageBuf    = 64
	offPID         = 80
	offPPID        = 88
	offReadXfer    = 232
	offWriteXfer   = 240
	offThreadState = 68
	threadReady    = 1

	maxOpensPerScan = 50
)

// RawProc is one process from a SystemProcessInformation snapshot. Times are 100 ns, Create a FILETIME.
type RawProc struct {
	PID, PPID             int
	Create                int64
	Image                 string
	CPU100ns              uint64
	PrivateWS             uint64
	HardFaults            uint32
	ReadBytes, WriteBytes uint64
}

var errSnapshot = errors.New("process snapshot: malformed")

// ParseProcSnapshot walks a SystemProcessInformation buffer and counts Ready threads (the run queue).
func ParseProcSnapshot(buf []byte) ([]RawProc, int, error) {
	if len(buf) < spiSize {
		return nil, 0, errSnapshot
	}
	le := binary.LittleEndian
	base := uint64(uintptr(unsafe.Pointer(&buf[0]))) // image names are absolute pointers into buf
	out := make([]RawProc, 0, len(buf)/2048)
	ready := 0
	for off := 0; ; {
		if off > len(buf)-spiSize {
			return nil, 0, errSnapshot
		}
		e := buf[off:]
		n := int(le.Uint32(e[offThreads:]))
		threads := e[spiSize:]
		if n > len(threads)/stiSize {
			return nil, 0, errSnapshot
		}
		for i := range n {
			if le.Uint32(threads[i*stiSize+offThreadState:]) == threadReady {
				ready++
			}
		}
		r := RawProc{
			PID:        int(le.Uint64(e[offPID:])),
			PPID:       int(le.Uint64(e[offPPID:])),
			Create:     int64(le.Uint64(e[offCreate:])),
			CPU100ns:   le.Uint64(e[offUser:]) + le.Uint64(e[offKernel:]),
			PrivateWS:  le.Uint64(e[offPrivWS:]),
			HardFaults: le.Uint32(e[offHardFaults:]),
			ReadBytes:  le.Uint64(e[offReadXfer:]),
			WriteBytes: le.Uint64(e[offWriteXfer:]),
		}
		if l := uint64(le.Uint16(e[offImageLen:])) &^ 1; l > 0 {
			p := le.Uint64(e[offImageBuf:])
			if p < base || p-base > uint64(len(buf)) || l > uint64(len(buf))-(p-base) {
				return nil, 0, errSnapshot
			}
			s := buf[p-base : p-base+l]
			u := make([]uint16, l/2)
			for i := range u {
				u[i] = le.Uint16(s[2*i:])
			}
			r.Image = string(utf16.Decode(u))
		}
		out = append(out, r)
		next := int(le.Uint32(e[offNext:]))
		if next == 0 {
			return out, ready, nil
		}
		if next < spiSize+n*stiSize {
			return nil, 0, errSnapshot
		}
		off += next
	}
}

// ProcID is one process identity from the full scan, for events built outside the top N.
type ProcID struct {
	PID    int
	Create int64
	Image  string
	Group  string
}

// WinShared is the only path between the Windows deps. Copy-on-set: nothing published is ever mutated,
// and getters hand out copies.
type WinShared struct {
	mu              sync.Mutex
	runQueue        float64
	groups          []Cgroup
	newIDs, goneIDs []ProcID
	failed          bool // the last scan failed
	gpu             map[int][]ProcGPU
	gpuAt           time.Time // when gpu was set: an old map is not live (PDH stuck)
	cores           []float64
	compressed      *uint64 // private working set of "Memory Compression"; nil: not in the last snapshot
	pfErr           string
	scans           uint64            // SetScan calls
	exe             map[winKey]string // full image path per identity, kept while the process lives
	svc             map[int][]string  // pid -> service names, from the group sampler's refresh
}

const gpuMaxAge = 5 * time.Second

// SetScan publishes a scan. New and gone IDs add to those not yet handed out, so a missed Scan loses none.
func (s *WinShared) SetScan(runQueue float64, groups []Cgroup, newIDs, goneIDs []ProcID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runQueue, s.groups = runQueue, slices.Clone(groups)
	s.failed = false
	s.scans++
	s.newIDs = append(s.newIDs, newIDs...) // nil after Scan, so a fresh array
	s.goneIDs = append(s.goneIDs, goneIDs...)
}

// Scan returns the latest scan; new and gone IDs are handed out once.
func (s *WinShared) Scan() (float64, []Cgroup, []ProcID, []ProcID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, g := s.newIDs, s.goneIDs
	s.newIDs, s.goneIDs = nil, nil
	return s.runQueue, slices.Clone(s.groups), n, g
}

// Scans counts published scans, so a reader can tell a scan tick from a tick between scans.
func (s *WinShared) Scans() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scans
}

// SetScanFailed marks the last scan as failed until the next SetScan.
func (s *WinShared) SetScanFailed() {
	s.mu.Lock()
	s.failed = true
	s.mu.Unlock()
}

func (s *WinShared) ScanFailed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

func (s *WinShared) SetGPUByPID(m map[int][]ProcGPU) {
	m = cloneGPU(m)
	s.mu.Lock()
	s.gpu, s.gpuAt = m, time.Now()
	s.mu.Unlock()
}

// GPUByPID returns the per-process GPU map, or nil when it was set more than 5 s ago.
func (s *WinShared) GPUByPID() map[int][]ProcGPU {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.gpuAt) > gpuMaxAge {
		return nil
	}
	return cloneGPU(s.gpu)
}

// RunQueue returns the latest scan's run queue without taking its new and gone identities (Scan does).
func (s *WinShared) RunQueue() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runQueue
}

// SetCompressed publishes the compression store's size; nil when the snapshot had no such process.
func (s *WinShared) SetCompressed(c *uint64) {
	s.mu.Lock()
	s.compressed = c
	s.mu.Unlock()
}

func (s *WinShared) Compressed() *uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.compressed == nil {
		return nil
	}
	v := *s.compressed
	return &v
}

// SetCores publishes per-logical-CPU load %, in index order; nil when there is no rate this tick.
func (s *WinShared) SetCores(c []float64) {
	c = slices.Clone(c)
	s.mu.Lock()
	s.cores = c
	s.mu.Unlock()
}

func (s *WinShared) Cores() []float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.cores)
}

func cloneGPU(m map[int][]ProcGPU) map[int][]ProcGPU {
	if m == nil {
		return nil
	}
	c := maps.Clone(m)
	for k, v := range c {
		c[k] = slices.Clone(v)
	}
	return c
}

// sidCache maps a SID string to DOMAIN\user, failures too (shown as the SID), so each user is looked up once.
type sidCache map[string]string

func (c sidCache) user(sid string, look func() (string, error)) string {
	if u, ok := c[sid]; ok {
		return u
	}
	u, err := look()
	if err != nil {
		u = sid
	}
	c[sid] = u
	return u
}

// cpuTimes is one SYSTEM_PROCESSOR_PERFORMANCE_INFORMATION row in 100 ns; Kernel includes Idle.
type cpuTimes struct{ Idle, Kernel, User uint64 }

func busyOf(c cpuTimes) uint64 { return sub(c.Kernel, c.Idle) + c.User }

// hostCPU turns two per-CPU readings into host CPU % and per-CPU load %. ok is false on the first
// reading, a CPU-count change or any counter going backwards (a gap).
func hostCPU(prev, cur []cpuTimes) (pct CPUPct, cores []float64, ok bool) {
	if len(prev) == 0 || len(prev) != len(cur) {
		return pct, nil, false
	}
	var idle, kernel, user float64
	cores = make([]float64, len(cur))
	for i, c := range cur {
		p := prev[i]
		if c.Idle < p.Idle || c.Kernel < p.Kernel || c.User < p.User {
			return CPUPct{}, nil, false
		}
		di, dk, du := float64(c.Idle-p.Idle), float64(c.Kernel-p.Kernel), float64(c.User-p.User)
		if t := dk + du; t > 0 {
			cores[i] = max(t-di, 0) / t * 100
		}
		idle, kernel, user = idle+di, kernel+dk, user+du
	}
	total := kernel + user
	if total == 0 {
		return CPUPct{}, nil, false
	}
	return CPUPct{User: user / total * 100, System: max(kernel-idle, 0) / total * 100, Idle: idle / total * 100}, cores, true
}

// WinProcSampler turns process snapshots into per-process rates. Not safe for concurrent use.
type WinProcSampler struct {
	N       int                                                                           // top N by CPU, RSS, IO, GPU and GPU memory
	Snap    func([]byte) ([]byte, error)                                                  // fills (or grows) the buffer with a snapshot
	Open    func(pid int) (exe, cmdline, user string, err error)                          // once per identity
	GroupOf func(RawProc, string, string, func(int) (RawProc, bool)) (group, kind string) // every scan
	Shared  *WinShared

	buf      []byte
	prev     map[winKey]winState // the last scan: rate baselines and the identity set
	opened   map[winKey]opened
	prevBusy uint64
	prevAt   time.Time
	have     bool // rate baseline valid
}

type winKey struct {
	pid    int
	create int64
}

type winState struct {
	cpu, read, write uint64
	image, group     string
}

type opened struct{ exe, cmdline, user string }

// aggregateGroups sums the scan per group (CPU, private working set, IO), sorted by ID. Nothing when ungrouped.
func aggregateGroups(all []Proc, kinds []string) []Cgroup {
	idx := map[string]int{}
	var out []Cgroup
	for i, pr := range all {
		if pr.Group == "" {
			continue
		}
		id := kinds[i] + "/" + pr.Group
		j, ok := idx[id]
		if !ok {
			j = len(out)
			idx[id] = j
			out = append(out, Cgroup{ID: id, Name: pr.Group, Kind: kinds[i]})
		}
		c := &out[j]
		c.CPU += pr.CPU
		c.MemAnon += pr.RSS
		c.IORead += pr.IORead
		c.IOWrite += pr.IOWrite
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return capGroups(out)
}

const groupTopN = 25

// capGroups keeps every task group and the union of the top groupTopN other groups by CPU, MemAnon and IO;
// the rest fold into one "other" app group (sums preserved). out is sorted by ID and stays so.
func capGroups(out []Cgroup) []Cgroup {
	keep := make([]bool, len(out))
	var rest []int
	for i, c := range out {
		if c.Kind == "task" {
			keep[i] = true
		} else {
			rest = append(rest, i)
		}
	}
	for _, val := range []func(c Cgroup) float64{
		func(c Cgroup) float64 { return c.CPU },
		func(c Cgroup) float64 { return float64(c.MemAnon) },
		func(c Cgroup) float64 { return c.IORead + c.IOWrite },
	} {
		idx := slices.Clone(rest)
		sort.SliceStable(idx, func(a, b int) bool { return val(out[idx[a]]) > val(out[idx[b]]) })
		for _, i := range idx[:min(groupTopN, len(idx))] {
			if val(out[i]) > 0 {
				keep[i] = true
			}
		}
	}
	var capped []Cgroup
	var other *Cgroup
	for i, c := range out {
		switch {
		case keep[i]:
			capped = append(capped, c)
		case other == nil:
			other = &Cgroup{ID: "other", Name: "other", Kind: "app", CPU: c.CPU, MemAnon: c.MemAnon, IORead: c.IORead, IOWrite: c.IOWrite}
		default:
			other.CPU += c.CPU
			other.MemAnon += c.MemAnon
			other.IORead += c.IORead
			other.IOWrite += c.IOWrite
		}
	}
	if other != nil {
		capped = append(capped, *other)
		sort.Slice(capped, func(a, b int) bool { return capped[a].ID < capped[b].ID })
	}
	return capped
}

// ResetRates drops the rate baselines (after a sleep): the next scan is a first sample.
func (p *WinProcSampler) ResetRates() { p.have = false }

func (p *WinProcSampler) Sample(now time.Time, busy100ns uint64) ([]Proc, ProcOther, []Proc, *Recon, error) {
	top, other, all, rec, err := p.sample(now, busy100ns)
	if err != nil && p.Shared != nil {
		p.Shared.SetScanFailed()
		p.Shared.SetCompressed(nil)
	}
	return top, other, all, rec, err
}

func (p *WinProcSampler) sample(now time.Time, busy100ns uint64) ([]Proc, ProcOther, []Proc, *Recon, error) {
	buf, err := p.Snap(p.buf)
	if err != nil {
		return nil, ProcOther{}, nil, nil, err
	}
	p.buf = buf
	raws, ready, err := ParseProcSnapshot(buf)
	if err != nil {
		return nil, ProcOther{}, nil, nil, err
	}
	var gpu map[int][]ProcGPU
	if p.Shared != nil {
		gpu = p.Shared.GPUByPID()
		var comp *uint64
		for i := range raws {
			if raws[i].Image == "Memory Compression" {
				v := raws[i].PrivateWS // a copy: a pointer into raws would keep it alive
				comp = &v
				break
			}
		}
		p.Shared.SetCompressed(comp)
	}
	if p.opened == nil {
		p.opened = map[winKey]opened{}
	}
	secs := now.Sub(p.prevAt).Seconds()
	valid := p.have && secs > 0

	type item struct {
		key         winKey
		raw         *RawProc
		cpu, rd, wr float64 // raw deltas: 100 ns and bytes
		gpuMem      uint64
	}
	items := make([]item, 0, len(raws))
	byPID := make(map[int]int, len(raws))
	cur := make(map[winKey]winState, len(raws))
	var rawCPU float64
	for i := range raws {
		r := &raws[i]
		if r.PID == 0 { // the Idle process: its CPU time is idle time
			continue
		}
		key := winKey{r.PID, r.Create}
		st := winState{cpu: r.CPU100ns, read: r.ReadBytes, write: r.WriteBytes, image: r.Image}
		it := item{key: key, raw: r}
		if valid {
			// A new identity started after the previous snapshot, so all of its counters are in this interval.
			pv := p.prev[key]
			it.cpu = float64(sub(st.cpu, pv.cpu)) // backwards is a gap
			it.rd, it.wr = float64(sub(st.read, pv.read)), float64(sub(st.write, pv.write))
			rawCPU += it.cpu
		}
		for _, g := range gpu[r.PID] {
			it.gpuMem += g.Mem
		}
		cur[key] = st
		byPID[r.PID] = len(items)
		items = append(items, it)
	}

	scale := 1.0
	var rec *Recon
	if valid {
		raw := rawCPU / 1e7 / secs * 100
		if busy100ns > p.prevBusy { // zero or backwards: no host reference, Scale 1
			host := float64(busy100ns-p.prevBusy) / 1e7 / secs * 100
			if raw > 0 {
				scale = host / raw // uncapped: DPC and interrupt time belong to no process
			}
			rec = &Recon{Raw: raw, Host: host}
		}
	}

	all := make([]Proc, len(items))
	for i, it := range items {
		pr := Proc{PID: it.key.pid, Start: uint64(it.key.create), RSS: it.raw.PrivateWS, GPUs: slices.Clone(gpu[it.key.pid])}
		if valid {
			pr.CPU = it.cpu / 1e7 / secs * 100 * scale
			pr.IORead, pr.IOWrite = it.rd/secs, it.wr/secs
			pr.IO = pr.IORead + pr.IOWrite
		}
		for _, g := range pr.GPUs {
			pr.GPU = max(pr.GPU, g.Util)
		}
		all[i] = pr
	}

	keep := make([]bool, len(all))
	idx := make([]int, len(all))
	for _, val := range []func(i int) float64{
		func(i int) float64 { return all[i].CPU },
		func(i int) float64 { return float64(all[i].RSS) },
		func(i int) float64 { return all[i].IO },
		func(i int) float64 { return all[i].GPU },
		func(i int) float64 { return float64(items[i].gpuMem) },
	} {
		idx = idx[:0]
		for i := range all {
			if val(i) > 0 { // a zero is no reason to keep a process
				idx = append(idx, i)
			}
		}
		sort.Slice(idx, func(a, b int) bool {
			if va, vb := val(idx[a]), val(idx[b]); va != vb {
				return va > vb
			}
			return all[idx[a]].PID < all[idx[b]].PID
		})
		for _, i := range idx[:min(max(p.N, 0), len(idx))] {
			keep[i] = true
		}
	}

	// Open new identities, the top N first, at most maxOpensPerScan; the rest wait for the next scan.
	pending := idx[:0]
	for i, it := range items {
		if _, ok := p.opened[it.key]; !ok {
			pending = append(pending, i)
		}
	}
	sort.SliceStable(pending, func(a, b int) bool { return keep[pending[a]] && !keep[pending[b]] })
	for _, i := range pending[:min(len(pending), maxOpensPerScan)] {
		var o opened
		if exe, cmdline, user, err := p.Open(items[i].key.pid); err == nil {
			o = opened{exe, mask.Ingest(cmdline, maxCmdline), user}
			if p.Shared != nil {
				p.Shared.SetExe(items[i].key.pid, items[i].key.create, exe)
			}
		}
		p.opened[items[i].key] = o // failures too: no retry storm
	}

	parent := func(pid int) (RawProc, bool) {
		if i, ok := byPID[pid]; ok {
			return *items[i].raw, true
		}
		return RawProc{}, false
	}
	kinds := make([]string, len(items))
	var newIDs, goneIDs []ProcID
	for i, it := range items {
		o := p.opened[it.key]
		pr := &all[i]
		pr.Comm, pr.Cmdline, pr.User = o.exe[strings.LastIndexAny(o.exe, `\/`)+1:], o.cmdline, o.user
		if pr.Comm == "" { // not opened (yet), failed, or no image path
			pr.Comm = it.raw.Image
		}
		if p.GroupOf != nil {
			pr.Group, kinds[i] = p.GroupOf(*it.raw, o.exe, o.cmdline, parent)
		}
		st := cur[it.key]
		st.group = pr.Group
		cur[it.key] = st
		if _, ok := p.prev[it.key]; !ok && p.prev != nil { // the first scan is the baseline, not news
			newIDs = append(newIDs, ProcID{PID: it.key.pid, Create: it.key.create, Image: it.raw.Image, Group: pr.Group})
		}
	}
	for k, st := range p.prev {
		if _, ok := cur[k]; !ok {
			goneIDs = append(goneIDs, ProcID{PID: k.pid, Create: k.create, Image: st.image, Group: st.group})
		}
	}
	for k := range p.opened {
		if _, ok := cur[k]; !ok {
			delete(p.opened, k)
			if p.Shared != nil {
				p.Shared.DropExe(k.pid, k.create)
			}
		}
	}
	if p.Shared != nil {
		p.Shared.SetScan(float64(ready), aggregateGroups(all, kinds), newIDs, goneIDs)
	}
	p.prev, p.prevBusy, p.prevAt, p.have = cur, busy100ns, now, true

	var top []Proc
	var other ProcOther
	for i, pr := range all {
		if keep[i] {
			top = append(top, pr)
			continue
		}
		other.CPU += pr.CPU
		other.RSS += pr.RSS
		other.Count++
	}
	sort.Slice(top, func(i, j int) bool {
		if top[i].CPU != top[j].CPU {
			return top[i].CPU > top[j].CPU
		}
		return top[i].PID < top[j].PID
	})
	return top, other, all, rec, nil
}

// SetExe records an opened identity's image path; the procs reply reads it through Detail.
func (s *WinShared) SetExe(pid int, create int64, exe string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exe == nil {
		s.exe = map[winKey]string{}
	}
	s.exe[winKey{pid, create}] = exe
}

// DropExe forgets an identity that left the snapshot.
func (s *WinShared) DropExe(pid int, create int64) {
	s.mu.Lock()
	delete(s.exe, winKey{pid, create})
	s.mu.Unlock()
}

// SetServices publishes the pid -> service names map (every 60 s); the caller does not mutate m afterwards.
func (s *WinShared) SetServices(m map[int][]string) {
	s.mu.Lock()
	s.svc = m
	s.mu.Unlock()
}

// Detail fills Exe and Services for one identity; Desc and Company come from the version cache.
func (s *WinShared) Detail(pid int, start uint64) ProcDetail {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ProcDetail{Exe: s.exe[winKey{pid, int64(start)}], Services: slices.Clone(s.svc[pid])}
}

// SetPageFileErr records why the last page-file read failed ("" when it worked), for WinFiller to report once.
func (s *WinShared) SetPageFileErr(msg string) {
	s.mu.Lock()
	s.pfErr = msg
	s.mu.Unlock()
}

func (s *WinShared) PageFileErr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pfErr
}
