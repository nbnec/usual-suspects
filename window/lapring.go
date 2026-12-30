// The local ring: an hour of whole local frames held ~155 MiB of live heap, so the local client keeps each
// frame reduced to what the tab reads: its series points, its Top lists, the per-process GPU kinds, and the header
// fields (Self, Probes, Events, Media and a slim Win with the states and memory totals). The remote client keeps whole
// frames.
package main

import (
	"math/bits"
	"slices"
	"strings"
)

// lapPre is a frame's pre-extracted content: the frameSeries values (plus the net.<name>.total and proc.unlisted/<group>.cpu points), first value per
// name as the builder keeps it. Bit id of set marks a value for ServerView.Names[id]; vals hold them by ascending id (a
// bitmap over the name table is ~200 B where a list of ids was 4 KB).
type lapPre struct {
	set   []uint64
	vals  []float64
	top   map[string][]serverTopEntry // frameTop; read-only, shared with the builder's points
	kinds [][3]uint32                 // procKinds as Names ids: group/comm, adapter key, engine type
	rows  []lapRow                    // every process of the frame; none: a second without a process scan
}

type lapRow struct { // 40 B: live, 55 rows a second is about 7.9 MB an hour; the test fixture's 100 rows, 13.7 MiB
	start             uint64
	name, user        uint32 // Names ids: group/comm, user
	pid               uint32
	rssKiB            uint32
	cpu, io, iow, gpu float32
}

// lapKind is the engine type a group/comm used most on one adapter in this frame.
type lapKind struct{ name, key, kind string }

// lapCompactor owns the series name table and the interned strings of one local client; guarded by the client's mu.
// shortcut: the name table and string pool only grow (a few thousand names a week); reset them with the ring if a
// month-long session ever shows them in the heap.
type lapCompactor struct {
	ids   map[string]uint32
	names []string
	strs  map[string]string
	seen  []uint32  // per id: the stamp of the last frame that put it
	val   []float64 // per id: its value in the frame being reduced
	setW  []uint64  // the frame's bitmap, cleared after each frame
	stamp uint32
}

func newLapCompactor() *lapCompactor {
	return &lapCompactor{ids: map[string]uint32{}, strs: map[string]string{}}
}

func (c *lapCompactor) intern(s string) string {
	if v, ok := c.strs[s]; ok {
		return v
	}
	c.strs[s] = s
	return s
}

// id is name's index in the table, added when new; the bitmap covers it from then on.
func (c *lapCompactor) id(name string) uint32 {
	if id, ok := c.ids[name]; ok {
		return id
	}
	id := uint32(len(c.names))
	c.ids[name] = id
	c.names = append(c.names, name)
	c.seen, c.val = append(c.seen, 0), append(c.val, 0)
	if w := int(id/64) + 1; w > len(c.setW) {
		c.setW = append(c.setW, 0)
	}
	return id
}

// compact reduces f to its lapPre; Cgroups, Recon, the bulk of Win and Procs (kept as p.rows) are dropped.
func (c *lapCompactor) compact(f serverFrame) serverFrame {
	c.stamp++
	n, words := 0, 0
	put := func(name string, x float64) {
		id := c.id(name)
		if c.seen[id] == c.stamp { // the builder keeps a name's first value
			return
		}
		c.seen[id], c.val[id] = c.stamp, x
		c.setW[id/64] |= 1 << (id % 64)
		n, words = n+1, max(words, int(id/64)+1)
	}
	frameSeries(&f, true, put) // every process series: the builder's keep() filters per toggle
	if f.Win != nil {
		for _, n := range f.Win.Net {
			put("net."+n.Name+".total", n.Up+n.Down)
		}
	}
	unlistedSeries(&f, put)
	p := &lapPre{set: slices.Clone(c.setW[:words]), vals: make([]float64, 0, n), top: frameTop(&f)}
	clear(c.setW)
	for i, w := range p.set {
		for ; w != 0; w &= w - 1 {
			p.vals = append(p.vals, c.val[i*64+bits.TrailingZeros64(w)])
		}
	}
	for r, l := range p.top {
		l = slices.Clone(l) // frameTop's lists keep the capacity of every process: 5x the entries
		p.top[r] = l
		for i := range l {
			l[i].Name, l[i].Group = c.intern(l[i].Name), c.intern(l[i].Group)
		}
	}
	if ks := procKinds(&f); len(ks) > 0 {
		p.kinds = make([][3]uint32, len(ks))
		for i, k := range ks {
			p.kinds[i] = [3]uint32{c.id(k.name), c.id(k.key), c.id(k.kind)}
		}
	}
	p.rows = make([]lapRow, len(f.Procs))
	for i := range f.Procs {
		q := &f.Procs[i]
		p.rows[i] = lapRow{start: q.Start, name: c.id(q.Group + "/" + q.Comm), user: c.id(q.User), pid: uint32(q.PID), rssKiB: uint32(q.RSS >> 10),
			cpu: float32(q.CPU), io: float32(q.IO), iow: float32(q.IOWrite), gpu: float32(q.GPU)}
	}
	out := f
	out.Cgroups, out.Procs, out.Users, out.Recon, out.pre = nil, nil, nil, nil, p
	out.Self.Limits = c.intern(f.Self.Limits)
	if w := f.Win; w != nil {
		sw := &serverWin{SatState: c.intern(w.SatState), GPUState: c.intern(w.GPUState), OnAC: w.OnAC, NetAt: w.NetAt}
		for _, g := range w.GPU {
			if g.MemTotal > 0 {
				sw.GPU = append(sw.GPU, serverGPU{Key: c.intern(g.Key), MemTotal: g.MemTotal})
			}
		}
		out.Win = sw
	}
	return out
}

// frameRows is the frame's processes: the whole frame's Procs, or the ring's rows expanded (no GPUs, command lines or
// exact RSS below 1 KiB; CPU and the rates are float32).
func frameRows(f *serverFrame, names []string) []serverProc {
	if f.pre == nil {
		return f.Procs
	}
	out := make([]serverProc, len(f.pre.rows))
	for i, r := range f.pre.rows {
		n := names[r.name]
		j := strings.LastIndexByte(n, '/') // a Windows comm has no '/'; a group may
		out[i] = serverProc{PID: int(r.pid), Start: r.start, Group: n[:max(j, 0)], Comm: n[j+1:], User: names[r.user], CPU: float64(r.cpu),
			RSS: uint64(r.rssKiB) << 10, IO: float64(r.io), IOWrite: float64(r.iow), GPU: float64(r.gpu)}
	}
	return out
}

// procKinds: per group/comm and adapter, the engine type of its busiest process there (ties keep the first).
func procKinds(f *serverFrame) []lapKind {
	var out []lapKind
	best := map[[2]string]int{}
	util := []float64{}
	for _, p := range f.Procs {
		n := p.Group + "/" + p.Comm
		for _, g := range p.GPUs {
			if g.Kind == "" {
				continue
			}
			k := [2]string{n, g.Key}
			if i, ok := best[k]; !ok {
				best[k] = len(out)
				out, util = append(out, lapKind{n, g.Key, g.Kind}), append(util, g.Util)
			} else if g.Util > util[i] {
				out[i].kind, util[i] = g.Kind, g.Util
			}
		}
	}
	return out
}

// frameKinds is gpuKindNote's layer -> engine type for adapter key, from the ring's kinds (ids into names) or a whole
// frame's processes.
func frameKinds(f *serverFrame, key string, names []string) map[string]string {
	ks := procKinds(f)
	if f.pre != nil {
		ks = ks[:0]
		for _, k := range f.pre.kinds {
			ks = append(ks, lapKind{names[k[0]], names[k[1]], names[k[2]]})
		}
	}
	m := map[string]string{}
	for _, k := range ks {
		if k.key == key {
			m[k.name] = k.kind
		}
	}
	return m
}

// addPre puts a reduced frame's points, as addFrame would from the whole frame.
func (b *dataBuilder) addPre(p *lapPre) {
	k := 0
	for i, w := range p.set {
		for ; w != 0; w &= w - 1 {
			if n, x := b.names[i*64+bits.TrailingZeros64(w)], p.vals[k]; b.keep(n) {
				b.put(n, x, x, x)
			}
			k++
		}
	}
}
