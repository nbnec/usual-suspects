package store

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"daybook/sample"
)

const topN = 20

// Bucket is one rolled-up interval [T, T+Step). Tier-0 frames are returned as buckets with Step 1.
type Bucket struct {
	T             int64                 `json:"t"`
	Step          int64                 `json:"step"`
	Series        map[string]Agg        `json:"series"`
	Top           map[string][]TopEntry `json:"top,omitempty"`
	Sessions      []sample.Session      `json:"sessions,omitempty"`
	SessionCounts map[string]int        `json:"sessionCounts,omitempty"` // "app/user" -> sessions, after 90 days
	Events        []sample.Event        `json:"events,omitempty"`
}

type Agg struct {
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Sum   float64 `json:"sum"`
	Count int     `json:"count"`
}

type TopEntry struct {
	Name  string  `json:"name"` // "<group>/<comm>"
	Group string  `json:"group"`
	Sum   float64 `json:"sum"`
}

// acc builds one bucket from frames.
type acc struct {
	b    Bucket
	top  map[string]map[string]*TopEntry // resource -> name -> running sum
	seen map[sample.Session]bool
	seq  uint64 // highest Seq added, for the record header
}

func newAcc(t, step int64) *acc {
	return &acc{
		b:    Bucket{T: t, Step: step, Series: map[string]Agg{}},
		top:  map[string]map[string]*TopEntry{"cpu": {}, "rss": {}, "io": {}, "io_write": {}, "gpu": {}, "gpumem": {}}, // empty ones are not stored
		seen: map[sample.Session]bool{},
	}
}

func (a *acc) put(name string, v float64) {
	g, ok := a.b.Series[name]
	if !ok {
		g = Agg{Min: v, Max: v}
	}
	g.Min, g.Max, g.Sum, g.Count = min(g.Min, v), max(g.Max, v), g.Sum+v, g.Count+1
	a.b.Series[name] = g
}

func (a *acc) putPtr(name string, v *float64) {
	if v != nil {
		a.put(name, *v)
	}
}

func (a *acc) add(f *sample.Frame) {
	a.seq = max(a.seq, f.Seq)
	h := f.Host
	a.put("host.cpu.user", h.CPU.User)
	a.put("host.cpu.system", h.CPU.System)
	a.put("host.cpu.iowait", h.CPU.IOWait)
	a.put("host.cpu.steal", h.CPU.Steal)
	if c := h.CPU; h.NCPU > 0 && c.User+c.System+c.IOWait+c.Steal+c.Idle > 0 { // all zero: a gap frame
		a.put("host.cpu.busy_core", (100-c.Idle-c.IOWait)*float64(h.NCPU)) // % of one core, like the stacks
	}
	for i, c := range h.Cores { // iowait and steal stay per-second only: minute buckets stay small
		a.put("cpu.core"+strconv.Itoa(i)+".util", c.User+c.System)
	}
	a.put("host.mem.used", float64(h.Mem.Used))
	a.put("host.mem.cache", float64(h.Mem.Cache))
	a.put("host.mem.available", float64(h.Mem.Available))
	a.put("host.swap.used", float64(h.Mem.SwapUsed))
	a.put("host.psi.cpu.some", h.PSI.CPUSome)
	a.put("host.psi.mem.some", h.PSI.MemSome)
	a.put("host.psi.mem.full", h.PSI.MemFull)
	a.put("host.psi.io.some", h.PSI.IOSome)
	a.put("host.psi.io.full", h.PSI.IOFull)
	if h.RootTotal != 0 { // 0: not read, which is not the same as full
		a.put("host.root.free", float64(h.RootFree))
	}

	for _, c := range f.Cgroups {
		p := "cg." + c.Kind + "/" + c.Name + "."
		a.put(p+"cpu", c.CPU)
		a.put(p+"mem_anon", float64(c.MemAnon))
		if !c.NoIO { // no io.stat: a zero series would read as measured idle
			a.put(p+"io_read", c.IORead)
			a.put(p+"io_write", c.IOWrite)
		}
		if WinKind(c.Kind) {
			continue
		}
		a.put(p+"mem_file", float64(c.MemFile))
		a.put(p+"throttled", c.ThrottledPct)
		a.put(p+"psi_cpu_some", c.PSI.CPUSome)
		a.put(p+"psi_mem_some", c.PSI.MemSome)
		a.put(p+"psi_io_some", c.PSI.IOSome)
	}

	// Several processes with one name (workers) are one series point per frame.
	type pv struct {
		group                          string
		cpu, rss, io, iow, gpu, gpumem float64
		gpus                           map[string][2]float64 // adapter key -> load, memory
	}
	byName := map[string]*pv{}
	var order []string
	for _, p := range f.Procs {
		n := p.Group + "/" + p.Comm
		v := byName[n]
		if v == nil {
			v = &pv{group: p.Group}
			byName[n] = v
			order = append(order, n)
		}
		v.cpu += p.CPU
		v.rss += float64(p.RSS)
		v.io += p.IO
		v.iow += p.IOWrite
		v.gpu += p.GPU
		for _, g := range p.GPUs {
			if v.gpus == nil {
				v.gpus = map[string][2]float64{}
			}
			x := v.gpus[g.Key]
			v.gpus[g.Key] = [2]float64{x[0] + g.Util, x[1] + float64(g.Mem)}
			v.gpumem += float64(g.Mem)
		}
	}
	for _, n := range order {
		v := byName[n]
		a.put("proc."+n+".cpu", v.cpu)
		a.put("proc."+n+".rss", v.rss)
		a.topAdd("cpu", n, v.group, v.cpu)
		a.topAdd("rss", n, v.group, v.rss)
		if f.Win == nil { // Linux: no I/O or GPU per process
			continue
		}
		a.put("proc."+n+".io", v.io)
		a.put("proc."+n+".io_write", v.iow)
		a.put("proc."+n+".gpu", v.gpu)
		for k, x := range v.gpus {
			if x[0] != 0 {
				a.put("proc."+n+".gpu."+k, x[0])
			}
			if x[1] != 0 {
				a.put("proc."+n+".gpumem."+k, x[1])
			}
		}
		a.topAdd("io", n, v.group, v.io)
		a.topAdd("io_write", n, v.group, v.iow)
		a.topAdd("gpu", n, v.group, v.gpu)
		if v.gpumem != 0 { // like merge, which sees only the gpumem series that exist
			a.topAdd("gpumem", n, v.group, v.gpumem)
		}
	}

	if len(f.Procs) > 0 || f.Other.Count > 0 { // a shed tick has no process scan
		a.put("host.procs.other.cpu", f.Other.CPU)
		a.put("host.procs.other.rss", float64(f.Other.RSS))
	}
	if r := f.Recon; r != nil {
		a.put("recon.raw_pct", r.Raw)
		a.put("recon.host_pct", r.Host)
	}

	pr := f.Probes
	a.putPtr("probe.internet_ms", pr.InternetMs)
	a.putPtr("probe.watcher_ms", pr.WatcherMs)
	a.putPtr("probe.mount_ms", pr.MountMs)
	a.put("probe.watcher_rx", pr.WatcherRx)
	a.put("probe.watcher_tx", pr.WatcherTx)
	for _, b := range []struct {
		n string
		v uint64
	}{{"probe.mount_free", pr.MountFree}, {"probe.mount_total", pr.MountTotal}, {"probe.space_free", pr.SpaceFree}, {"probe.space_total", pr.SpaceTotal}} {
		if b.v != 0 { // 0: not measured yet
			a.put(b.n, float64(b.v))
		}
	}

	a.put("self.cpu", f.Self.CPU)
	a.put("self.rss", float64(f.Self.RSS))
	a.put("self.tick_ms", f.Self.TickMs)
	a.put("self.shed", boolSeries(f.Self.Shed)) // its mean is the share of the bucket's frames whose process scan was shed to every 10 s
	a.putPtr("self.tick_cpu_ms", f.Self.TickCPUMs)
	a.putPtr("self.scan_ms", f.Self.ScanMs)
	if f.Win != nil {
		winSeries(f.Win, a.put)
	}

	a.addSessions(f.Media)
	a.b.Events = append(a.b.Events, f.Events...)
}

func (a *acc) addSessions(ss []sample.Session) {
	for _, s := range ss {
		k := sample.Session{App: s.App, User: s.User, Title: s.Title, Start: s.Start, Key: s.Key}
		if !a.seen[k] {
			a.seen[k] = true
			a.b.Sessions = append(a.b.Sessions, s)
		}
	}
}

// merge adds a closed bucket as if its frames were added again. Top sums come from the proc series,
// which a bucket keeps for every name, so the result matches adding the frames, not merging top 20s.
func (a *acc) merge(b *Bucket) {
	groups := map[string]string{}
	for _, l := range b.Top {
		for _, e := range l {
			groups[e.Name] = e.Group
		}
	}
	for k, g := range b.Series {
		if o, ok := a.b.Series[k]; ok {
			a.b.Series[k] = Agg{Min: min(o.Min, g.Min), Max: max(o.Max, g.Max), Sum: o.Sum + g.Sum, Count: o.Count + g.Count}
		} else {
			a.b.Series[k] = g
		}
		rest, ok := strings.CutPrefix(k, "proc.")
		if !ok {
			continue
		}
		group := func(n string) string {
			grp, ok := groups[n]
			if !ok { // outside the bucket's top 20: groups hold no '/', comms may
				grp, _, _ = strings.Cut(n, "/")
			}
			return grp
		}
		for _, res := range []string{"cpu", "rss", "io", "io_write", "gpu"} {
			if n, ok := strings.CutSuffix(rest, "."+res); ok {
				a.topAdd(res, n, group(n), g.Sum)
			}
		}
		if i := strings.LastIndex(rest, ".gpumem."); i >= 0 { // gpumem ranks by the sum over adapters
			a.topAdd("gpumem", rest[:i], group(rest[:i]), g.Sum)
		}
	}
	a.addSessions(b.Sessions)
	a.b.Events = append(a.b.Events, b.Events...)
}

func (a *acc) topAdd(res, name, group string, v float64) {
	e := a.top[res][name]
	if e == nil {
		e = &TopEntry{Name: name, Group: group}
		a.top[res][name] = e
	}
	e.Sum += v
}

// bucket returns the finished bucket with the top N per resource by Sum.
// The copy shares nothing with a, so Query can hand it out while the writer keeps adding.
func (a *acc) bucket() Bucket {
	b := a.b
	b.Series = maps.Clone(b.Series)
	b.Sessions = slices.Clone(b.Sessions)
	b.Events = slices.Clone(b.Events)
	b.Top = map[string][]TopEntry{}
	for res, m := range a.top {
		l := make([]TopEntry, 0, len(m))
		for _, e := range m {
			l = append(l, *e)
		}
		slices.SortFunc(l, func(x, y TopEntry) int { return cmp.Or(cmp.Compare(y.Sum, x.Sum), cmp.Compare(x.Name, y.Name)) })
		if len(l) > 0 {
			b.Top[res] = l[:min(len(l), topN)]
		}
	}
	return b
}

// WinKind: the Windows group kinds (window's winKind, charts.go). Their cgroup-only fields (mem_file, throttled,
// psi_*) are always 0 and not stored, nor sent in slim frames.
func WinKind(k string) bool { return k == "winsvc" || k == "task" || k == "app" || k == "unattributed" }

// throttleReasons are NVML's throttle-reason bits from 0x1 up. Each is its own 0/1 series, because the Max of a
// bitmask loses bits: Max is then "set at any time in the bucket" and Sum/Count the fraction of time.
var throttleReasons = [...]string{"idle", "app_clocks", "sw_power_cap", "hw_slowdown", "sync_boost", "sw_thermal", "hw_thermal", "power_brake", "display_clocks"}

func boolSeries(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// winSeries names the Windows host detail; window's frameSeries mirrors it.
func winSeries(w *sample.Win, put func(string, float64)) {
	if w.SatState == "ok" { // a frame with no PDH state (collector start, sleep resume) has OnAC false: not "on battery"
		put("win.on_ac", boolSeries(w.OnAC))
	}
	if w.Connectivity != nil { // nil: no reading; 0 is a reading. Outside the ok block: not a PDH value
		put("win.net.internet", boolSeries(sample.ConnInternet(*w.Connectivity)))
		put("win.net.local", boolSeries(sample.ConnLocal(*w.Connectivity)))
	}
	if w.SatState == "ok" { // a stuck or failed PDH collect leaves zeros, which are not readings
		put("win.disk.read_ms", w.DiskReadMs)
		put("win.disk.write_ms", w.DiskWriteMs)
		put("win.disk.queue", w.DiskQueue)
		put("win.hard_faults", w.HardFaults)
		put("win.commit.used", float64(w.CommitUsed))
		put("win.commit.limit", float64(w.CommitLimit))
		put("win.run_queue", w.RunQueue)
		put("win.cpu.perf_pct", w.CPUPerfPct)
		put("win.cpu.mhz", w.CPUMHz)
		put("win.cpu.dpc", w.DPCPct)
		put("win.cpu.interrupt", w.InterruptPct)
		if w.CtxSwitches != nil {
			put("win.ctx_switches", *w.CtxSwitches)
		}
		// 0 is "counter absent": true zero is unrealistic on live RAM
		for _, m := range []struct {
			name string
			v    uint64
		}{{"win.mem.modified", w.MemModified}, {"win.mem.standby", w.MemStandby}, {"win.mem.free", w.MemFree}} {
			if m.v > 0 {
				put(m.name, float64(m.v))
			}
		}
		if w.MemCompressed != nil {
			put("win.mem.compressed", float64(*w.MemCompressed))
		}
		if len(w.PageFiles) > 0 {
			var total, used, peak uint64
			for _, p := range w.PageFiles {
				total, used, peak = total+p.Total, used+p.Used, peak+p.Peak
			}
			put("win.pagefile.total", float64(total))
			put("win.pagefile.used", float64(used))
			put("win.pagefile.peak", float64(peak))
		}
		for i, c := range w.Cores {
			p := "cpu.core" + strconv.Itoa(i) + "."
			put(p+"util", c.Util)
			put(p+"perf", c.PerfPct)
		}
		for _, z := range w.Zones {
			p := "thermal." + z.Name + "."
			put(p+"temp", z.TempC)
			if z.PassivePct > 0 { // 0 is "counter absent": a running CPU is not limited to nothing
				put(p+"passive", z.PassivePct)
			}
			for b := range 32 {
				if z.Reasons>>b&1 != 0 {
					put(p+"reason"+strconv.Itoa(b), 1)
				}
			}
		}
	}
	// not from PDH, so a stuck collect does not touch them
	for _, d := range w.Disks {
		put("temp.disk"+strconv.Itoa(d.Index), d.TempC)
	}
	if w.BatteryTempC != nil {
		put("temp.battery", *w.BatteryTempC)
	}
	if b := w.Battery; b != nil {
		for _, x := range []struct {
			n string
			v *float64
		}{{"battery.capacity_mwh", b.CapacityMWh}, {"battery.full_mwh", b.FullMWh}, {"battery.rate_mw", b.RateMW}} {
			if x.v != nil {
				put(x.n, *x.v)
			}
		}
	}
	for _, d := range w.Drives {
		if d.State == "" && d.Root != "" {
			p := "win.drive." + strings.ToLower(d.Root[:1]) + "."
			put(p+"free", float64(d.Free))
			put(p+"total", float64(d.Total))
		}
	}
	for _, k := range w.Known {
		if k.State == "" {
			put("win.known."+k.Name, float64(k.Bytes))
		}
	}
	for i := range w.GPU {
		g := &w.GPU[i]
		if idleUnnamed(g) {
			continue
		}
		p := "gpu." + g.Key + "."
		if g.LUID != "" { // no LUID is NVML with no PDH adapter; load and memory come from PDH only, or the series jitter
			put(p+"util", g.Util)
			for ty, v := range g.Engines {
				put(p+"engine."+ty, v)
			}
			put(p+"ded_mem", float64(g.DedicatedUsed))
			put(p+"shared_mem", float64(g.SharedUsed))
		}
		polled := g.PState != nil // NVML's fields are all nil when it was not polled
		for _, x := range []struct {
			n string
			v *float64
		}{{"temp", g.TempC}, {"power_w", g.PowerW}, {"power_limit_w", g.PowerLimitW}, {"clock_mhz", g.ClockMHz}, {"mem_clock_mhz", g.MemClockMHz},
			{"video_clock_mhz", g.VideoClockMHz}, {"max_clock_mhz", g.MaxClockMHz}, {"mem_ctl", g.MemCtlPct}, {"enc", g.EncPct}, {"dec", g.DecPct}} {
			if x.v != nil {
				put(p+x.n, *x.v)
				polled = true
			}
		}
		if g.PState != nil {
			put(p+"pstate", float64(*g.PState))
		}
		if polled {
			for b, r := range throttleReasons {
				put(p+"throttle."+r, float64(g.Throttle>>b&1))
			}
		}
	}
	for _, n := range w.Net {
		put("net."+n.Name+".up", n.Up)
		put("net."+n.Name+".down", n.Down)
	}
	// Adapter names hold spaces, dots and brackets, and the store keeps series names opaque. The state is not ".up": the
	// window reads net.*.up as constable's upload series. A reader matches the "net.if." prefix and the last segment.
	for _, a := range w.Adapters {
		p := "net.if." + a.Name + "."
		put(p+"rx", a.Rx)
		put(p+"tx", a.Tx)
		if a.Up {
			put(p+"state", 1)
		} else {
			put(p+"state", 0)
		}
	}
}

// idleUnnamed: an adapter without a name (gpu-<4hex>) adds no series while all its values are 0.
func idleUnnamed(g *sample.GPU) bool {
	if !strings.HasPrefix(g.Key, "gpu-") || g.Util != 0 || g.DedicatedUsed != 0 || g.SharedUsed != 0 {
		return false
	}
	for _, v := range g.Engines {
		if v != 0 {
			return false
		}
	}
	return true
}

// countSessions drops titles and keeps distinct sessions per "app/user".
func countSessions(b *Bucket) {
	if b.Sessions == nil {
		return
	}
	if b.SessionCounts == nil {
		b.SessionCounts = map[string]int{}
	}
	for _, s := range b.Sessions {
		b.SessionCounts[s.App+"/"+s.User]++
	}
	b.Sessions = nil
}

// quantize rounds values to the precision worth storing: the rest is sampling noise that defeats
// compression. Slices are copied; f's own are shared with the caller.
func quantize(f sample.Frame) sample.Frame {
	h := &f.Host
	h.CPU = sample.CPUPct{User: r1(h.CPU.User), System: r1(h.CPU.System), IOWait: r1(h.CPU.IOWait), Steal: r1(h.CPU.Steal), Idle: r1(h.CPU.Idle)}
	h.Mem = sample.Mem{Used: kib(h.Mem.Used), Cache: kib(h.Mem.Cache), Available: kib(h.Mem.Available), SwapUsed: kib(h.Mem.SwapUsed)}
	h.PSI = qPSI(h.PSI)
	h.Cores = slices.Clone(h.Cores)
	for i := range h.Cores {
		c := &h.Cores[i]
		*c = sample.CoreCPU{User: r1(c.User), System: r1(c.System), IOWait: r1(c.IOWait), Steal: r1(c.Steal)}
	}
	h.RootFree, h.RootTotal = kib(h.RootFree), kib(h.RootTotal)
	f.Cgroups = slices.Clone(f.Cgroups)
	for i := range f.Cgroups {
		c := &f.Cgroups[i]
		c.CPU, c.MemAnon, c.MemFile = r1(c.CPU), kib(c.MemAnon), kib(c.MemFile)
		c.IORead, c.IOWrite = math.Round(c.IORead), math.Round(c.IOWrite)
		c.PSI, c.ThrottledPct = qPSI(c.PSI), r1(c.ThrottledPct)
	}
	f.Procs = slices.Clone(f.Procs)
	for i := range f.Procs {
		p := &f.Procs[i]
		p.CPU, p.RSS, p.IO, p.GPU = r1(p.CPU), kib(p.RSS), math.Round(p.IO), r1(p.GPU)
		p.IOWrite = math.Round(p.IOWrite)
		if p.GPUs != nil {
			p.GPUs = slices.Clone(p.GPUs)
			for j := range p.GPUs {
				p.GPUs[j].Util, p.GPUs[j].Mem = r1(p.GPUs[j].Util), kib(p.GPUs[j].Mem)
			}
		}
	}
	f.Other.CPU, f.Other.RSS = r1(f.Other.CPU), kib(f.Other.RSS)
	p := &f.Probes
	p.InternetMs, p.WatcherMs, p.MountMs = r1p(p.InternetMs), r1p(p.WatcherMs), r1p(p.MountMs)
	p.WatcherRx, p.WatcherTx = math.Round(p.WatcherRx), math.Round(p.WatcherTx)
	p.MountFree, p.MountTotal, p.SpaceFree, p.SpaceTotal = kib(p.MountFree), kib(p.MountTotal), kib(p.SpaceFree), kib(p.SpaceTotal)
	f.Self.CPU, f.Self.RSS, f.Self.TickMs = r1(f.Self.CPU), kib(f.Self.RSS), r1(f.Self.TickMs)
	s := &f.Self
	s.TickCPUMs, s.TickProcCPUMs, s.ScanMs, s.ScanCPUMs, s.GCPauseMs, s.GCCPUMs = r1p(s.TickCPUMs), r1p(s.TickProcCPUMs), r1p(s.ScanMs), r1p(s.ScanCPUMs), r1p(s.GCPauseMs), r1p(s.GCCPUMs)
	s.WakeMs, s.TailMs = r1p(s.WakeMs), r1p(s.TailMs)
	s.Stages = maps.Clone(s.Stages) // shared with the caller (the stream, the flight recorder), like the slices
	for k, v := range s.Stages {
		s.Stages[k] = r1(v)
	}
	if f.Recon != nil {
		f.Recon = &sample.Recon{Raw: r1(f.Recon.Raw), Host: r1(f.Recon.Host)}
	}
	if f.Win != nil {
		f.Win = qWin(*f.Win)
	}
	return f
}

// qWin: ms, % and MHz to 0.1, bytes to KiB, rates per second to integers; the disk queue to 0.01 (it idles below 0.1).
func qWin(w sample.Win) *sample.Win {
	w.DiskReadMs, w.DiskWriteMs, w.DiskQueue, w.HardFaults = r1(w.DiskReadMs), r1(w.DiskWriteMs), math.Round(w.DiskQueue*100)/100, math.Round(w.HardFaults)
	w.CommitUsed, w.CommitLimit, w.RunQueue = kib(w.CommitUsed), kib(w.CommitLimit), r1(w.RunQueue)
	w.MemModified, w.MemStandby, w.MemFree = kib(w.MemModified), kib(w.MemStandby), kib(w.MemFree)
	if w.MemCompressed != nil {
		v := kib(*w.MemCompressed)
		w.MemCompressed = &v
	}
	w.PageFiles = slices.Clone(w.PageFiles)
	for i, p := range w.PageFiles {
		w.PageFiles[i] = sample.PageFile{Name: p.Name, Total: kib(p.Total), Used: kib(p.Used), Peak: kib(p.Peak)}
	}
	w.Drives = slices.Clone(w.Drives)
	for i, d := range w.Drives {
		w.Drives[i].Free, w.Drives[i].Total = kib(d.Free), kib(d.Total)
	}
	w.Known = slices.Clone(w.Known)
	for i, k := range w.Known {
		w.Known[i].Bytes = kib(k.Bytes)
	}
	w.KnownCPUMs = r1(w.KnownCPUMs)
	w.BatteryTempC = r1p(w.BatteryTempC)
	w.Zones = slices.Clone(w.Zones)
	for i, z := range w.Zones {
		w.Zones[i].TempC, w.Zones[i].PassivePct = r1(z.TempC), r1(z.PassivePct)
	}
	w.CPUPerfPct, w.CPUMHz, w.DPCPct, w.InterruptPct = r1(w.CPUPerfPct), r1(w.CPUMHz), r1(w.DPCPct), r1(w.InterruptPct)
	if w.CtxSwitches != nil {
		v := math.Round(*w.CtxSwitches)
		w.CtxSwitches = &v
	}
	w.Cores = slices.Clone(w.Cores)
	for i, c := range w.Cores {
		w.Cores[i] = sample.Core{Util: r1(c.Util), PerfPct: r1(c.PerfPct)}
	}
	w.GPU = slices.Clone(w.GPU)
	for i := range w.GPU {
		g := &w.GPU[i]
		g.Util, g.DedicatedUsed, g.SharedUsed, g.MemTotal = r1(g.Util), kib(g.DedicatedUsed), kib(g.SharedUsed), kib(g.MemTotal)
		if g.Engines != nil {
			g.Engines = maps.Clone(g.Engines)
			for k, v := range g.Engines {
				g.Engines[k] = r1(v)
			}
		}
		g.TempC, g.PowerW, g.PowerLimitW, g.ClockMHz = r1p(g.TempC), r1p(g.PowerW), r1p(g.PowerLimitW), r1p(g.ClockMHz)
		g.MemClockMHz, g.VideoClockMHz, g.MaxClockMHz = r1p(g.MemClockMHz), r1p(g.VideoClockMHz), r1p(g.MaxClockMHz)
		g.MemCtlPct, g.EncPct, g.DecPct = r1p(g.MemCtlPct), r1p(g.EncPct), r1p(g.DecPct)
	}
	w.Net = slices.Clone(w.Net)
	for i := range w.Net {
		w.Net[i].Up, w.Net[i].Down = math.Round(w.Net[i].Up), math.Round(w.Net[i].Down)
	}
	w.Adapters = slices.Clone(w.Adapters)
	for i := range w.Adapters {
		w.Adapters[i].Rx, w.Adapters[i].Tx = math.Round(w.Adapters[i].Rx), math.Round(w.Adapters[i].Tx)
	}
	return &w
}

// qPSI: percentages to 0.1, stall microseconds per second to integers.
func qPSI(p sample.PSI) sample.PSI {
	return sample.PSI{
		CPUSome: r1(p.CPUSome), MemSome: r1(p.MemSome), MemFull: r1(p.MemFull), IOSome: r1(p.IOSome), IOFull: r1(p.IOFull),
		CPUSomeUs: math.Round(p.CPUSomeUs), MemSomeUs: math.Round(p.MemSomeUs), MemFullUs: math.Round(p.MemFullUs),
		IOSomeUs: math.Round(p.IOSomeUs), IOFullUs: math.Round(p.IOFullUs),
	}
}

func r1(v float64) float64 { return math.Round(v*10) / 10 }

func r1p(v *float64) *float64 {
	if v == nil {
		return nil
	}
	x := r1(*v)
	return &x
}

func kib(b uint64) uint64 { return (b + 512) &^ 1023 }
