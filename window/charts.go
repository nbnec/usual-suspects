// Remote tab data: one adapter over the backfill buckets and the live frames, so every chart reads (t, min, max, mean) per
// series and Top per point; stacking with stable colours, contributor rankings, and the hour-of-day "normal" band.
package main

import (
	"cmp"
	"hash/fnv"
	"image/color"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"usualsuspects/ui/theme"
)

// darkTok is the palette in use, for code with no ui to reach u.tok through (ColourFor): the dark one, or a contrast
// theme's while High Contrast is on (setTheme). The UI goroutine reads and writes it.
var darkTok = theme.Dark()

func withAlpha(c color.NRGBA, a uint8) color.NRGBA { c.A = a; return c }

// ColourFor gives a name the same colour on every chart and every run: the flag-event kinds take the status roles,
// "other" the dim violet Other, and every other name one of the 8 series (never a status colour; status never colours data).
func ColourFor(name string) color.NRGBA {
	switch name {
	case "other":
		return darkTok.Other
	case "flag-warning":
		return darkTok.Warn
	case "flag-critical":
		return darkTok.Crit
	case "flag-clear":
		return darkTok.Text3
	}
	h := fnv.New32a()
	h.Write([]byte(name))
	s := h.Sum32()
	s ^= s >> 15 // FNV-1a's low bits alone repeat for similar names
	return darkTok.Series[s%uint32(len(darkTok.Series))]
}

// distinctColours gives the layers of one chart, in drawn order, ColourFor(name); a layer whose colour an earlier one
// already took gets the next unused series colour after it (wrapping), so six layers never share a colour while one is
// free. Deterministic for a given order; a name keeps its colour across charts unless it collides.
func distinctColours(names []string) []color.NRGBA {
	out := make([]color.NRGBA, len(names))
	used := map[color.NRGBA]bool{}
	for i, n := range names {
		c := ColourFor(n)
		if at := slices.Index(darkTok.Series[:], c); used[c] && at >= 0 {
			for k := 1; k < len(darkTok.Series); k++ {
				if next := darkTok.Series[(at+k)%len(darkTok.Series)]; !used[next] {
					c = next
					break
				}
			}
		}
		used[c], out[i] = true, c
	}
	return out
}

// avoidColours returns layers with any layer whose colour is one of reserved (the colours of the lines drawn over the
// stack) moved to the next series colour that no other layer and no reserved colour uses. A pure function of its
// inputs, so the colours are the same on every frame; layers is not modified.
func avoidColours(layers []Layer, reserved []color.NRGBA) []Layer {
	clash := func(c color.NRGBA) bool { return slices.Contains(reserved, c) }
	used := map[color.NRGBA]bool{}
	for _, c := range reserved {
		used[c] = true
	}
	moved := false
	for _, l := range layers {
		if clash(l.Colour) {
			moved = true
		} else {
			used[l.Colour] = true
		}
	}
	if !moved {
		return layers
	}
	out := slices.Clone(layers)
	for i, l := range out {
		at := slices.Index(darkTok.Series[:], l.Colour)
		if !clash(l.Colour) || at < 0 {
			continue
		}
		for k := 1; k < len(darkTok.Series); k++ {
			if next := darkTok.Series[(at+k)%len(darkTok.Series)]; !used[next] {
				out[i].Colour, used[next] = next, true
				break
			}
		}
	}
	return out
}

// seriesCol is aligned to serverData.Ts; NaN = no value. Min and Max stay nil while every point has min == max == mean
// (frames), which keeps an hour of 1-s local series at a third of the memory.
type seriesCol struct{ Min, Max, Mean []float64 }

// bounds are the per-point min and max.
func (c *seriesCol) bounds() (lo, hi []float64) {
	if c.Min == nil {
		return c.Mean, c.Mean
	}
	return c.Min, c.Max
}

// col is a series' column. proc.<g>/<c>.io_read is not stored: it is .io (read and write) minus .io_write. Its min is the
// mean, and its max is the least the peak can have been: the two maxima of a bucket need not share a second.
func (d *serverData) col(name string) *seriesCol {
	p, ok := strings.CutSuffix(name, ".io_read")
	if !ok || !strings.HasPrefix(name, "proc.") {
		return d.Series[name]
	}
	all, wr := d.Series[p+".io"], d.Series[p+".io_write"]
	if all == nil || wr == nil {
		return nil
	}
	_, allHi := all.bounds()
	_, wrHi := wr.bounds()
	c := &seriesCol{Mean: make([]float64, len(all.Mean)), Max: make([]float64, len(all.Mean))}
	for i := range c.Mean {
		c.Mean[i] = max(all.Mean[i]-wr.Mean[i], 0) // the two are rounded apart
		c.Max[i] = max(allHi[i]-wrHi[i], c.Mean[i])
	}
	c.Min = c.Mean
	return c
}

type sessionSpan struct {
	serverSession
	End int64
}

// serverData is buckets followed by the frames newer than the last bucket, as aligned columns.
type serverData struct {
	Ts       []int64
	Step     []int64
	N        []float64 // frames per point, to turn Top sums into averages
	Scanned  []float64 // seconds of the point with a process scan: the divisor of Top sums
	Shed     []float64 // share of the point's seconds whose process scan was shed to every 10 s (self.shed)
	Held     []bool    // the point's process rates are the last scan's, held until the next scan rewrites them (per-second points only)
	Series   map[string]*seriesCol
	Top      []map[string][]serverTopEntry
	Sessions []sessionSpan
	Events   []serverEvent
	Rolled   bool               // live frames were merged into step-sized points (a view with buckets)
	Now      map[string]float64 // the newest frame's values while rolling; nil otherwise (see newest)
}

// newest is a series' reading at the newest second: the newest frame's while rolling, else the newest point's.
func (d *serverData) newest(name string) (float64, bool) {
	if d.Now != nil {
		v, ok := d.Now[name]
		return v, ok && !math.IsNaN(v)
	}
	c, n := d.Series[name], len(d.Ts)
	if c == nil || n == 0 || len(c.Mean) < n {
		return 0, false
	}
	return c.Mean[n-1], !math.IsNaN(c.Mean[n-1])
}

// reported: any named series has a finite, non-zero point in the data held, which can reach past the left edge of the
// range shown: a row with only older data stays (empty) until the next rebuild, never the other way round.
// shortcut: a peer with exactly zero traffic for the whole range reads as absent; a per-probe "on" flag in the frame would fix it (a frame change, after the release rules).
func (d *serverData) reported(names ...string) bool {
	for _, n := range names {
		if c := d.Series[n]; c != nil && slices.ContainsFunc(c.Mean, func(v float64) bool { return v != 0 && !math.IsNaN(v) && !math.IsInf(v, 0) }) {
			return true
		}
	}
	return false
}

// frameSeries names a frame's values exactly like daybook's rollup (store/rollup.go acc.add and winSeries; both sides
// test against daybook/store/testdata/series-golden.json and series-golden-win.json); proc series only when procs is set.
// scanSeries has a value on the seconds with a process scan.
const scanSeries = "host.procs.other.cpu"

func frameSeries(f *serverFrame, procs bool, put func(string, float64)) {
	h := &f.Host
	put("host.cpu.user", h.CPU.User)
	put("host.cpu.system", h.CPU.System)
	put("host.cpu.iowait", h.CPU.IOWait)
	put("host.cpu.steal", h.CPU.Steal)
	if c := h.CPU; h.NCPU > 0 && c.User+c.System+c.IOWait+c.Steal+c.Idle > 0 { // all zero: a gap frame
		put("host.cpu.busy_core", (100-c.Idle-c.IOWait)*float64(h.NCPU))
	}
	for i, c := range h.Cores { // iowait and steal stay per-second only, like the rollup
		put("cpu.core"+strconv.Itoa(i)+".util", c.User+c.System)
	}
	put("host.mem.used", float64(h.Mem.Used))
	put("host.mem.cache", float64(h.Mem.Cache))
	put("host.mem.available", float64(h.Mem.Available))
	put("host.swap.used", float64(h.Mem.SwapUsed))
	put("host.psi.cpu.some", h.PSI.CPUSome)
	put("host.psi.mem.some", h.PSI.MemSome)
	put("host.psi.mem.full", h.PSI.MemFull)
	put("host.psi.io.some", h.PSI.IOSome)
	put("host.psi.io.full", h.PSI.IOFull)
	if h.RootTotal != 0 { // 0: not read, which is not the same as full
		put("host.root.free", float64(h.RootFree))
	}
	for _, c := range f.Cgroups {
		p := "cg." + c.Kind + "/" + c.Name + "."
		put(p+"cpu", c.CPU)
		put(p+"mem_anon", float64(c.MemAnon))
		put(p+"io_read", c.IORead)
		put(p+"io_write", c.IOWrite)
		if winKind(c.Kind) {
			continue
		}
		put(p+"mem_file", float64(c.MemFile))
		put(p+"throttled", c.ThrottledPct)
		put(p+"psi_cpu_some", c.PSI.CPUSome)
		put(p+"psi_mem_some", c.PSI.MemSome)
		put(p+"psi_io_some", c.PSI.IOSome)
	}
	if procs {
		type pv struct {
			cpu, rss, io, iow, gpu float64
			gpus                   map[string][2]float64 // adapter key -> load, memory
		}
		sum := map[string]*pv{}
		for _, p := range f.Procs {
			n := p.Group + "/" + p.Comm
			if sum[n] == nil {
				sum[n] = &pv{}
			}
			v := sum[n]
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
			}
		}
		for n, v := range sum {
			put("proc."+n+".cpu", v.cpu)
			put("proc."+n+".rss", v.rss)
			if f.Win == nil {
				continue
			}
			put("proc."+n+".io", v.io)
			put("proc."+n+".io_write", v.iow)
			put("proc."+n+".gpu", v.gpu)
			for k, x := range v.gpus {
				if x[0] != 0 {
					put("proc."+n+".gpu."+k, x[0])
				}
				if x[1] != 0 {
					put("proc."+n+".gpumem."+k, x[1])
				}
			}
		}
	}
	if len(f.Procs) > 0 || f.Other.Count > 0 { // a shed tick has no process scan
		put(scanSeries, f.Other.CPU)
		put("host.procs.other.rss", float64(f.Other.RSS))
	}
	if r := f.Recon; r != nil {
		put("recon.raw_pct", r.Raw)
		put("recon.host_pct", r.Host)
	}
	pr := &f.Probes
	for _, p := range []struct {
		n string
		v *float64
	}{{"probe.internet_ms", pr.InternetMs}, {"probe.watcher_ms", pr.WatcherMs}, {"probe.mount_ms", pr.MountMs}} {
		if p.v != nil {
			put(p.n, *p.v)
		}
	}
	put("probe.watcher_rx", pr.WatcherRx)
	put("probe.watcher_tx", pr.WatcherTx)
	for _, b := range []struct {
		n string
		v uint64
	}{{"probe.mount_free", pr.MountFree}, {"probe.mount_total", pr.MountTotal}, {"probe.space_free", pr.SpaceFree}, {"probe.space_total", pr.SpaceTotal}} {
		if b.v != 0 {
			put(b.n, float64(b.v))
		}
	}
	put("self.cpu", f.Self.CPU)
	put("self.rss", float64(f.Self.RSS))
	put("self.tick_ms", f.Self.TickMs)
	put("self.shed", boolSeries(f.Self.Shed))
	for _, p := range []struct {
		n string
		v *float64
	}{{"self.tick_cpu_ms", f.Self.TickCPUMs}, {"self.scan_ms", f.Self.ScanMs}} {
		if p.v != nil {
			put(p.n, *p.v)
		}
	}
	if f.Win != nil {
		winSeries(f.Win, put)
	}
}

// winKind: the Windows group kinds, whose cgroup-only fields (mem_file, throttled, psi_*) daybook does not store.
func winKind(k string) bool { return k == "winsvc" || k == "task" || k == "app" || k == "unattributed" }

// throttleReasons are NVML's throttle-reason bits from 0x1 up, one 0/1 series each (daybook store/rollup.go).
var throttleReasons = [...]string{"idle", "app_clocks", "sw_power_cap", "hw_slowdown", "sync_boost", "sw_thermal", "hw_thermal", "power_brake", "display_clocks"}

// winSeries mirrors daybook's store/rollup.go winSeries.
func winSeries(w *serverWin, put func(string, float64)) {
	if w.SatState == "ok" { // a frame with no PDH state (collector start, sleep resume) has OnAC false: not "on battery"
		put("win.on_ac", boolSeries(w.OnAC))
	}
	if w.Connectivity != nil { // nil: no reading; 0 is a reading. Outside the ok block: not a PDH value
		put("win.net.internet", boolSeries(connInternet(*w.Connectivity)))
		put("win.net.local", boolSeries(connLocal(*w.Connectivity)))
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
	// The state is not ".up": net.*.up is constable's upload series. A reader matches the "net.if." prefix and the last segment.
	for _, a := range w.Adapters {
		p := "net.if." + a.Name + "."
		put(p+"rx", a.Rx)
		put(p+"tx", a.Tx)
		put(p+"state", boolSeries(a.Up))
	}
}

// NLM_CONNECTIVITY bits, as daybook's sample.ConnInternet and ConnLocal read them (TestConnectivityBitsMirror).
func connInternet(f uint32) bool { return f&(0x40|0x400) != 0 }
func connLocal(f uint32) bool    { return f&(0x10|0x20|0x40|0x100|0x200|0x400) != 0 }

func boolSeries(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// idleUnnamed: an adapter without a name (gpu-<4hex>) has no series while all its values are 0.
func idleUnnamed(g *serverGPU) bool {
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

// frameTop is a frame's per-process Top, like a bucket's (summed per group/comm, largest first). Local frames also
// rank io, gpu and gpumem (the sum over adapters; names without GPU memory are left out, as daybook does).
func frameTop(f *serverFrame) map[string][]serverTopEntry {
	top := map[string][]serverTopEntry{}
	res := []string{"cpu", "rss"}
	if f.Win != nil {
		res = append(res, "io", "io_write", "gpu", "gpumem")
	}
	names := make([]string, len(f.Procs))
	for i, p := range f.Procs {
		names[i] = p.Group + "/" + p.Comm
	}
	for _, r := range res {
		idx := map[string]int{}
		l := make([]serverTopEntry, 0, len(f.Procs)) // exact: an hour of frames keeps 3600 of these
		for i := range f.Procs {
			p := &f.Procs[i]
			n := names[i]
			v := procValue(p, r)
			if j, ok := idx[n]; ok {
				l[j].Sum += v
			} else {
				idx[n] = len(l)
				l = append(l, serverTopEntry{Name: n, Group: p.Group, Sum: v})
			}
		}
		if r == "gpumem" || r == "io_write" { // like daybook: no entry for a name with none
			l = slices.DeleteFunc(l, func(e serverTopEntry) bool { return e.Sum == 0 })
		}
		slices.SortFunc(l, func(x, y serverTopEntry) int { return cmp.Or(cmp.Compare(y.Sum, x.Sum), cmp.Compare(x.Name, y.Name)) })
		top[r] = l[:min(len(l), 20)]
	}
	return top
}

func procValue(p *serverProc, res string) float64 {
	switch res {
	case "rss":
		return float64(p.RSS)
	case "io":
		return p.IO
	case "io_write":
		return p.IOWrite
	case "gpu":
		return p.GPU
	case "gpumem":
		var m uint64
		for _, g := range p.GPUs {
			m += g.Mem
		}
		return float64(m)
	}
	return p.CPU
}

// dataBuilder grows a serverData point by point: a backfill is added whole, live frames are appended as they arrive (a
// full rebuild of an hour of frames costs ~125 ms, one frame ~35 µs).
type dataBuilder struct {
	d       *serverData
	procs   bool
	sess    map[serverSession]*sessionSpan
	evSeen  map[serverEvent]bool
	end     int64    // frames before this are covered by the buckets
	lastB   int64    // the last bucket's start; MinInt64 when none
	nb      int      // points that are buckets
	lastF   int64    // newest frame added
	bver    int      // ServerView.BucketVer the buckets came from
	names   []string // ServerView.Names: what reduced local frames' ids mean
	want    int      // points the view holds plus a minute of live frames: the series' capacity
	changed bool
	roll    int64                     // > 0: the live frames merge into points of this many seconds (the newest bucket's step)
	only    map[string]bool           // when set, only these series are kept
	acc     map[string]*accum         // the open rolled point's per-series sums
	framing bool                      // inside addFrame while rolling
	merge   bool                      // the frame being added merges into the last point
	topIdx  map[string]map[string]int // resource -> name -> index in the open point's Top
	split   []splitCol                // the unlisted-CPU series (unlisted.go), for weighSplit
	rates   []*seriesCol              // the rate series' columns (rateProcSeries), for backdate
	scanT   int64                     // the newest Self.ScanT seen: a frame whose ScanT passes it brings a fresh scan
}

// accum is a series' running min, max and sum over the frames of the open rolled point; f is the last frame it took.
type accum struct {
	pt             int
	f              int64
	sum, n, lo, hi float64
}

func newDataBuilder(procs bool) *dataBuilder {
	return &dataBuilder{d: &serverData{Series: map[string]*seriesCol{}}, procs: procs, sess: map[serverSession]*sessionSpan{},
		evSeen: map[serverEvent]bool{}, end: math.MinInt64, lastB: math.MinInt64, lastF: math.MinInt64}
}

// put sets series name at the newest point, creating it NaN-padded when new; the same name twice keeps the first.
func (b *dataBuilder) put(name string, lo, hi, mean float64) {
	i := len(b.d.Ts) - 1
	c := b.d.Series[name]
	if c == nil {
		c = &seriesCol{Mean: b.column(i)}
		for k := range i {
			c.Mean[k] = math.NaN()
		}
		b.d.Series[name] = c
		if rateProcSeries(name) {
			b.rates = append(b.rates, c)
		}
		if strings.HasPrefix(name, "proc."+unlistedPre) {
			b.split = append(b.split, splitCol{name, c})
		}
	}
	if len(c.Mean) > i {
		if b.merge {
			b.accum(c, name, i, lo, hi, mean)
		}
		return
	}
	if c.Min == nil && (lo != mean || hi != mean) {
		c.Min, c.Max = append(b.column(0), c.Mean...), append(b.column(0), c.Mean...)
	}
	c.Mean = append(c.Mean, mean)
	if c.Min != nil {
		c.Min, c.Max = append(c.Min, lo), append(c.Max, hi)
	}
	if b.framing {
		b.note(name, i, lo, hi, mean)
		b.d.Now[name] = mean
	}
}

// note starts the open point's running figures for name with its first value.
func (b *dataBuilder) note(name string, i int, lo, hi, mean float64) *accum {
	a := b.acc[name]
	if a == nil {
		a = &accum{}
		b.acc[name] = a
	}
	*a = accum{pt: i, f: b.lastF, sum: mean, n: 1, lo: lo, hi: hi}
	return a
}

// accum folds a merging frame's value into the open point (the first value of a name per frame; Min and Max appear once they differ).
func (b *dataBuilder) accum(c *seriesCol, name string, i int, lo, hi, mean float64) {
	a := b.acc[name]
	switch {
	case a != nil && a.pt == i && a.f == b.lastF:
		return
	case a == nil || a.pt != i: // no earlier frame of this point had it
		a = b.note(name, i, lo, hi, mean)
	default:
		a.f, a.sum, a.n, a.lo, a.hi = b.lastF, a.sum+mean, a.n+1, min(a.lo, lo), max(a.hi, hi)
	}
	b.d.Now[name] = mean
	c.Mean[i] = a.sum / a.n
	if a.lo == a.hi {
		c.Mean[i] = a.lo // identical frames: no rounding
	} else if c.Min == nil {
		c.Min, c.Max = append(b.column(0), c.Mean...), append(b.column(0), c.Mean...)
	}
	if c.Min != nil {
		c.Min[i], c.Max[i] = a.lo, a.hi
	}
}

// column is a slice of length n sized for the points the view holds, so a full build never regrows it.
func (b *dataBuilder) column(n int) []float64 {
	return make([]float64, n, max(n+1, b.want))
}

// pad gives every series a NaN at the newest point if it had no value there.
func (b *dataBuilder) pad() {
	n := len(b.d.Ts)
	for _, c := range b.d.Series {
		if len(c.Mean) < n {
			c.Mean = append(c.Mean, math.NaN())
			if c.Min != nil {
				c.Min, c.Max = append(c.Min, math.NaN()), append(c.Max, math.NaN())
			}
		}
	}
}

func (b *dataBuilder) events(es []serverEvent) {
	for _, e := range es {
		if !b.evSeen[e] {
			b.evSeen[e] = true
			b.d.Events = append(b.d.Events, e)
		}
	}
}

func (b *dataBuilder) session(s serverSession, end int64) {
	k := serverSession{App: s.App, User: s.User, Title: s.Title, Start: s.Start}
	if sp := b.sess[k]; sp != nil {
		sp.End = max(sp.End, end)
		sp.Method, sp.Client = s.Method, s.Client
	} else {
		b.sess[k] = &sessionSpan{s, end}
	}
}

func (b *dataBuilder) addBucket(bk *serverBucket) {
	d := b.d
	n := float64(bk.Series["host.cpu.user"].Count)
	if n == 0 {
		n = float64(max(bk.Step, 1))
	}
	d.Ts, d.Step, d.N, d.Top = append(d.Ts, bk.T), append(d.Step, bk.Step), append(d.N, n), append(d.Top, bk.Top)
	d.Scanned = append(d.Scanned, float64(bk.Series[scanSeries].Count))
	shed := 0.0
	if a := bk.Series["self.shed"]; a.Count > 0 {
		shed = a.Sum / float64(a.Count)
	}
	d.Shed, d.Held = append(d.Shed, shed), append(d.Held, false)
	for name, a := range bk.Series {
		if a.Count == 0 || !b.keep(name) {
			continue
		}
		b.put(name, a.Min, a.Max, a.Sum/float64(a.Count))
		if p, ok := strings.CutSuffix(name, ".up"); ok && strings.HasPrefix(p, "net.") {
			if d := bk.Series[p+".down"]; d.Count > 0 {
				// shortcut: min and max of the sum are bounds (up's min + down's min), exact only when both peak together
				b.put(p+".total", a.Min+d.Min, a.Max+d.Max, a.Sum/float64(a.Count)+d.Sum/float64(d.Count))
			}
		}
	}
	if b.keep("proc." + unlistedPre) {
		unlistedBucket(bk, func(name string, x float64) { b.put(name, x, x, x) })
	}
	b.pad()
	for _, s := range bk.Sessions {
		b.session(s, bk.T+bk.Step)
	}
	b.events(bk.Events)
	b.end, b.lastB, b.nb, b.changed = max(b.end, bk.T+bk.Step), bk.T, b.nb+1, true
}

// keep: process series only with the by-process toggle, except this computer's allow-list (the server never has those names).
func (b *dataBuilder) keep(name string) bool {
	if b.only != nil {
		return b.only[name]
	}
	return b.procs || !strings.HasPrefix(name, "proc.") || localProcSeries(name)
}

// localProcSeries: the process series the local charts stack without the toggle: proc.<g>/<c>.io, .io_write, .gpu, .gpu.<key>
// and .gpumem.<key>. Matched on the trailing segments, so ".gpu" never catches ".gpumem".
func localProcSeries(name string) bool {
	if !strings.HasPrefix(name, "proc.") {
		return false
	}
	if strings.HasSuffix(name, ".io") || strings.HasSuffix(name, ".io_write") || strings.HasSuffix(name, ".gpu") {
		return true
	}
	i := strings.LastIndexByte(name, '.')
	rest := name[:i]
	return i < len(name)-1 && (strings.HasSuffix(rest, ".gpu") || strings.HasSuffix(rest, ".gpumem"))
}

// addFrame appends a frame newer than every point; one the buckets cover is skipped. The in-progress last bucket ends
// where the live frames begin, so no frame is dropped.
func (b *dataBuilder) addFrame(f *serverFrame) {
	if f.T <= b.lastF {
		return
	}
	b.lastF = f.T
	d := b.d
	if b.nb == len(d.Ts) && b.nb > 0 && f.T > b.lastB && f.T < b.end {
		b.end, d.Step[b.nb-1] = f.T, f.T-b.lastB
	}
	if f.T < b.end {
		return
	}
	i := len(d.Ts) - 1
	b.merge = b.roll > 0 && i >= b.nb && f.T-f.T%b.roll == d.Ts[i]-d.Ts[i]%b.roll
	if b.framing = b.roll > 0; b.framing {
		if d.Now == nil {
			d.Now, b.acc = map[string]float64{}, map[string]*accum{}
		}
		clear(d.Now)
	}
	var top map[string][]serverTopEntry
	if f.pre != nil {
		top = f.pre.top
	} else {
		top = frameTop(f)
	}
	d.Rolled = d.Rolled || b.roll > 0
	shed := boolSeries(f.Self.Shed)
	if b.merge {
		d.N[i]++
		d.Step[i] = f.T + 1 - d.Ts[i]
		d.Shed[i] = (math.Round(d.Shed[i]*(d.N[i]-1)) + shed) / d.N[i] // the frames' count, so the share stays exact
		b.mergeTop(i, top)
	} else {
		d.Ts, d.Step, d.N, d.Top = append(d.Ts, f.T), append(d.Step, 1), append(d.N, 1), append(d.Top, top)
		// a copy, or a scan delivered late, holds the last scan's rates on a second the scan does not cover
		d.Shed, d.Held = append(d.Shed, shed), append(d.Held, b.roll == 0 && f.Self.ScanT != 0 && f.T > f.Self.ScanT)
	}
	if f.pre != nil { // a local ring frame: the same points, extracted when it arrived
		b.addPre(f.pre)
	} else {
		frameSeries(f, b.procs || f.Win != nil, func(name string, x float64) {
			if b.keep(name) {
				b.put(name, x, x, x)
			}
		})
		if f.Win != nil {
			for _, n := range f.Win.Net {
				if name := "net." + n.Name + ".total"; b.keep(name) {
					b.put(name, n.Up+n.Down, n.Up+n.Down, n.Up+n.Down)
				}
			}
		}
		if b.keep("proc." + unlistedPre) {
			unlistedSeries(f, func(name string, x float64) { b.put(name, x, x, x) })
		}
	}
	if b.framing {
		b.weighSplit()
	}
	sc := 0.0
	if b.merge {
		if a := b.acc[scanSeries]; a != nil && a.pt == i && a.f == f.T {
			d.Scanned[i]++
		}
	} else {
		if c := d.Series[scanSeries]; c != nil && len(c.Mean) == len(d.Ts) { // put at this point, before pad
			sc = 1
		}
		d.Scanned = append(d.Scanned, sc)
		b.pad()
	}
	if st := f.Self.ScanT; st > b.scanT { // a fresh scan: ScanT advanced (some arrive late, ScanT < T)
		b.scanT = st
		switch {
		case b.roll > 0:
		case f.Self.ScanFromT > 0:
			b.backdate(f.Self.ScanFromT, st)
		default: // a scan with no start (the first, or after a sleep): nothing will rewrite the hold before it
			for j := len(d.Ts) - 2; j >= b.nb && d.Held[j]; j-- {
				d.Held[j] = false
			}
		}
	}
	b.framing, b.merge = false, false
	for _, s := range f.Media {
		b.session(s, f.T+1)
	}
	b.events(f.Events)
	b.changed = true
}

// backdate places a fresh scan's process rates on the seconds they average over: the rate series' points in
// (scanFrom, newest) take the newest point's value (NaN where the scan lacks the series), and Held clears on those up to
// scanT; the seconds after scanT keep the new values as a hold. Levels (rss, gpumem, counts) are point readings at scanT
// and are never back-dated. Only per-second points: a rolled view (b.roll > 0) and the buckets are left as they are, so
// a rolled point or a bucket keeps the skew of the frames it was built from (at most 15 s, scanMaxAge). The ranking
// (d.Top) is not rewritten either: a ranking over a span's edge counts the copies there.
func (b *dataBuilder) backdate(scanFrom, scanT int64) {
	d := b.d
	n := len(d.Ts) - 1
	lo := max(sort.Search(n, func(j int) bool { return d.Ts[j] > scanFrom }), b.nb)
	for _, c := range b.rates {
		v := c.Mean[n]
		for j := lo; j < n; j++ {
			c.Mean[j] = v
			if c.Min != nil {
				c.Min[j], c.Max[j] = v, v
			}
		}
	}
	for j := lo; j < n; j++ {
		d.Held[j] = d.Ts[j] > scanT
	}
}

// rateProcSeries: the series that are rates over a scan's interval, back-dated by backdate: proc.<id>.cpu, .io,
// .io_read (col), .io_write, .gpu, .gpu.<key>, and host.procs.other.cpu (scanSeries). Everything else under proc. is a level.
func rateProcSeries(name string) bool {
	if name == scanSeries {
		return true
	}
	if !strings.HasPrefix(name, "proc.") || strings.HasSuffix(name, ".rss") {
		return false
	}
	for _, s := range []string{".cpu", ".io", ".io_read", ".io_write", ".gpu"} {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	i := strings.LastIndexByte(name, '.')
	return strings.HasSuffix(name[:i], ".gpu") // .gpu.<key>; .gpumem.<key> ends ".gpumem"
}

// mergeTop adds a frame's Top to point i's. The first merge copies the point's Top (a frame's own is shared with the ring);
// the sums are not cut to 20, so they approximate daybook's top 20 of summed proc series (a name outside every frame's top 20 is lost).
func (b *dataBuilder) mergeTop(i int, top map[string][]serverTopEntry) {
	d := b.d
	if d.N[i] == 2 {
		own := make(map[string][]serverTopEntry, len(d.Top[i]))
		b.topIdx = make(map[string]map[string]int, len(d.Top[i]))
		for r, l := range d.Top[i] {
			own[r], b.topIdx[r] = slices.Clone(l), make(map[string]int, len(l))
			for j, e := range l {
				b.topIdx[r][e.Name] = j
			}
		}
		d.Top[i] = own
	}
	for r, l := range top {
		if b.topIdx[r] == nil {
			b.topIdx[r] = map[string]int{}
		}
		for _, e := range l {
			if j, ok := b.topIdx[r][e.Name]; ok {
				d.Top[i][r][j].Sum += e.Sum
			} else {
				b.topIdx[r][e.Name], d.Top[i][r] = len(d.Top[i][r]), append(d.Top[i][r], e)
			}
		}
	}
}

// finish refreshes the sorted sessions and events and returns the data (shared with the builder: read-only).
func (b *dataBuilder) finish() *serverData {
	d := b.d
	d.Sessions = d.Sessions[:0]
	for _, s := range b.sess {
		d.Sessions = append(d.Sessions, *s)
	}
	slices.SortFunc(d.Sessions, func(a, b sessionSpan) int { return cmp.Or(cmp.Compare(a.User, b.User), cmp.Compare(a.Start, b.Start)) })
	slices.SortStableFunc(d.Events, func(a, b serverEvent) int { return cmp.Compare(a.T, b.T) })
	b.changed = false
	return d
}

// fresh reports whether b can't be appended to for v: it is nil, or the toggle or the backfill changed, or it holds an hour
// more points than the view.
func (b *dataBuilder) fresh(v ServerView, procs bool) bool {
	return b == nil || b.procs != procs || b.bver != v.BucketVer || len(b.d.Ts) > len(v.Buckets)+len(v.Frames)+3600
}

// update brings b up to v, or returns a fresh builder when it can't append: a new backfill, a toggle change, or a history
// grown an hour past what the view holds.
func (b *dataBuilder) update(v ServerView, procs bool) *dataBuilder {
	if b.fresh(v, procs) {
		b = newDataBuilder(procs)
		last := int64(math.MinInt64) // the frames the builder will keep as points: those after the last bucket
		n := len(v.Buckets)
		if n > 0 {
			last = v.Buckets[n-1].T
		}
		b.bver = v.BucketVer
		past := len(v.Frames) - sort.Search(len(v.Frames), func(i int) bool { return v.Frames[i].T > last }) // frames after the last bucket
		b.want = len(v.Buckets) + past + 60
		if n > 0 && v.Buckets[n-1].Step > 1 {
			b.roll = v.Buckets[n-1].Step
			b.want = len(v.Buckets) + 60
			if past > 0 { // the points the frames roll into
				b.want += int(v.Frames[len(v.Frames)-1].T/b.roll - last/b.roll + 1)
			}
		}
		for i := range v.Buckets {
			b.addBucket(&v.Buckets[i])
		}
	}
	b.names = v.Names
	i := sort.Search(len(v.Frames), func(i int) bool { return v.Frames[i].T > b.lastF })
	for ; i < len(v.Frames); i++ {
		b.addFrame(&v.Frames[i])
	}
	return b
}

// buildData merges a view into columns in one go: buckets first, then the frames after them.
func buildData(v ServerView, procs bool) *serverData {
	return (*dataBuilder)(nil).update(v, procs).finish()
}

// at is the index of the point covering second t, or -1.
func (d *serverData) at(t int64) int {
	i := sort.Search(len(d.Ts), func(i int) bool { return d.Ts[i] > t }) - 1
	if i < 0 || t >= d.Ts[i]+max(d.Step[i], 1) {
		return -1
	}
	return i
}

// Layer is one stacked series: Mean is aligned to serverData.Ts with missing values as 0.
type Layer struct {
	Name   string
	Colour color.NRGBA
	Mean   []float64
}

// StackTopN splits the family resource ("cg.cpu", "cg.mem_anon", "proc.cpu") into the n largest names by total over time and one dim violet
// "other" layer holding the rest; for "proc.cpu" that includes the processes below daybook's top N (host.procs.other.cpu),
// less those named by their group (unlisted.go).
func StackTopN(d *serverData, resource string, n int) (layers []Layer, other Layer) {
	pre, suf := familyParts(resource)
	read := resource == "proc.io_read" // not stored: named by .io_write, computed by col
	if read {
		suf = ".io_write"
	}
	type ranked struct {
		name  string
		total float64
		mean  []float64
	}
	var all []ranked
	for name, c := range d.Series {
		if !strings.HasPrefix(name, pre) || !strings.HasSuffix(name, suf) || len(name) <= len(pre)+len(suf) {
			continue
		}
		if read {
			if c = d.col(strings.TrimSuffix(name, suf) + ".io_read"); c == nil {
				continue
			}
		}
		r := ranked{name: name[len(pre) : len(name)-len(suf)], mean: make([]float64, len(c.Mean))}
		for i, v := range c.Mean {
			r.mean[i] = nz(v)
			r.total += r.mean[i] * float64(max(d.Step[i], 1)) // time-weighted: an hour bucket outweighs a 1-s frame
		}
		all = append(all, r)
	}
	slices.SortFunc(all, func(a, b ranked) int { return cmp.Or(cmp.Compare(b.total, a.total), cmp.Compare(a.name, b.name)) })
	risingSlot(d, all, n, func(r ranked) []float64 { return r.mean })
	other = Layer{Name: "other", Colour: darkTok.Other, Mean: make([]float64, len(d.Ts))}
	if c := d.Series[scanSeries]; c != nil && resource == "proc.cpu" {
		for i, v := range c.Mean {
			other.Mean[i] = nz(v)
		}
		for _, r := range all { // named by group: these are a part of that rest
			if strings.HasPrefix(r.name, unlistedPre) {
				for i, v := range r.mean {
					other.Mean[i] -= v
				}
			}
		}
		for i, v := range other.Mean {
			other.Mean[i] = max(v, 0)
		}
	}
	var names []string
	for k := range min(n, len(all)) {
		names = append(names, all[k].name)
	}
	cols := distinctColours(names)
	for k, r := range all {
		if k < n {
			layers = append(layers, Layer{Name: r.name, Colour: cols[k], Mean: r.mean})
			continue
		}
		for i, v := range r.mean {
			other.Mean[i] += v
		}
	}
	return layers, other
}

// risingSlot gives the last of the n named slots to the name that leads the last tenth of the range, when that is not
// already a named one and it beats the slot's holder there (backlog row 31: a heavy process started recently stayed in
// "other", because the ranking is by total over the whole range). all is sorted by total; the slot count stays n.
func risingSlot[T any](d *serverData, all []T, n int, mean func(T) []float64) {
	if n < 2 || len(all) <= n || len(d.Ts) == 0 {
		return
	}
	last := len(d.Ts) - 1
	end := d.Ts[last] + max(d.Step[last], 1)
	from := end - (end-d.Ts[0])/10
	tail := func(m []float64) (s float64) {
		for i, t := range d.Ts {
			if t >= from {
				s += m[i] * float64(max(d.Step[i], 1))
			}
		}
		return
	}
	best, bestTail := -1, tail(mean(all[n-1]))
	for j := n; j < len(all); j++ {
		if v := tail(mean(all[j])); v > bestTail {
			best, bestTail = j, v
		}
	}
	if best > 0 {
		all[n-1], all[best] = all[best], all[n-1]
	}
}

// familyParts splits a stack family into the prefix and suffix around the layer name: "cg.cpu" is cg.<name>.cpu, and a
// family ending in "." is a prefix: "gpu.nvidia.engine." is gpu.nvidia.engine.<name>.
func familyParts(family string) (pre, suf string) {
	if strings.HasSuffix(family, ".") {
		return family, ""
	}
	pre, suf, _ = strings.Cut(family, ".")
	return pre + ".", "." + suf
}

// Contributor is one process's average over a span (Value), the span before it (Before) and the change.
type Contributor struct {
	Resource, Name, Group string
	Value, Before, Delta  float64
}

// RangeQuery averages Top per resource ("cpu", "rss"; this computer's "io", "io_write", "gpu", "gpumem", and "net" from its
// series) over [from, to), largest first, and says how many seconds of the span had a process scan. A name outside a
// point's top 20 counts as 0 in a scanned second. Process resources divide by those scanned seconds; net comes from constable,
// not the scan, and divides by the frames of the span. No scan in the span: no process rows.
func RangeQuery(d *serverData, from, to int64) ([]Contributor, float64) {
	out, scanned, _ := rangeQuery(d, from, to)
	return out, scanned
}

// rangeQuery is RangeQuery plus the frames the span covered, scan or not.
func rangeQuery(d *serverData, from, to int64) ([]Contributor, float64, float64) {
	sum := map[[2]string]*Contributor{}
	frames, scanned := 0.0, 0.0
	for i, t := range d.Ts {
		if t < from || t >= to {
			continue
		}
		frames += d.N[i]
		scanned += d.Scanned[i]
		for res, l := range d.Top[i] {
			for _, e := range l {
				k := [2]string{res, e.Name}
				if sum[k] == nil {
					sum[k] = &Contributor{Resource: res, Name: e.Name, Group: e.Group}
				}
				sum[k].Value += e.Sum
			}
		}
	}
	for name, c := range d.Series { // network per program has no Top: it ranks from its series
		p, ok := strings.CutPrefix(name, "net.")
		if !ok {
			continue
		}
		if p, ok = strings.CutSuffix(p, ".total"); !ok {
			continue
		}
		v := 0.0
		for i, t := range d.Ts {
			if t >= from && t < to {
				v += nz(c.Mean[i]) * d.N[i]
			}
		}
		if v > 0 {
			sum[[2]string{"net", p}] = &Contributor{Resource: "net", Name: p, Value: v}
		}
	}
	out := make([]Contributor, 0, len(sum))
	for _, c := range sum {
		den := scanned
		if c.Resource == "net" {
			den = frames
		}
		if den > 0 {
			c.Value /= den
			out = append(out, *c)
		}
	}
	slices.SortFunc(out, func(a, b Contributor) int {
		return cmp.Or(cmp.Compare(a.Resource, b.Resource), cmp.Compare(b.Value, a.Value), cmp.Compare(a.Name, b.Name))
	})
	return out, scanned, frames
}

// RoseVersusBefore ranks per resource what rose most in [from, to) against the span of equal length just before it; before
// is the scanned seconds of that span, beforeFrames its frames (0: nothing to compare with), and scanned the scanned
// seconds of [from, to) itself.
func RoseVersusBefore(d *serverData, from, to int64) (out []Contributor, scanned, before, beforeFrames float64) {
	cur, scanned, _ := rangeQuery(d, from, to)
	prev, before, beforeFrames := rangeQuery(d, from-(to-from), from)
	m := map[[2]string]*Contributor{}
	for i := range cur {
		m[[2]string{cur[i].Resource, cur[i].Name}] = &cur[i]
	}
	out = cur
	for _, p := range prev {
		if c := m[[2]string{p.Resource, p.Name}]; c != nil {
			c.Before = p.Value
		} else {
			out = append(out, Contributor{Resource: p.Resource, Name: p.Name, Group: p.Group, Before: p.Value})
		}
	}
	for i := range out {
		out[i].Delta = out[i].Value - out[i].Before
	}
	slices.SortFunc(out, func(a, b Contributor) int {
		return cmp.Or(cmp.Compare(a.Resource, b.Resource), cmp.Compare(b.Delta, a.Delta), cmp.Compare(a.Name, b.Name))
	})
	return out, scanned, before, beforeFrames
}

// hourBand is the 10th..90th percentile of a series per hour of the local day.
type hourBand struct {
	lo, hi [24]float64
	ok     [24]bool
}

const bandMinHours = 72 // the band means little before 3 days of hourly buckets

// normalBands builds bands for names from 1 h buckets; nil (hidden) while fewer than bandMinHours exist.
func normalBands(bs []serverBucket, names []string, loc *time.Location) map[string]*hourBand {
	hours := 0
	for _, b := range bs {
		if b.Step == 3600 {
			hours++
		}
	}
	if hours < bandMinHours {
		return nil
	}
	out := map[string]*hourBand{}
	for _, n := range names {
		var per [24][]float64
		for _, b := range bs {
			if a, ok := b.Series[n]; ok && b.Step == 3600 && a.Count > 0 {
				h := time.Unix(b.T, 0).In(loc).Hour()
				per[h] = append(per[h], a.Sum/float64(a.Count))
			}
		}
		hb := &hourBand{}
		for h, vs := range per {
			if len(vs) < 3 {
				continue
			}
			slices.Sort(vs)
			hb.lo[h], hb.hi[h], hb.ok[h] = quantile(vs, 0.1), quantile(vs, 0.9), true
		}
		out[n] = hb
	}
	return out
}

// quantile of sorted xs, linear between ranks.
func quantile(xs []float64, q float64) float64 {
	p := q * float64(len(xs)-1)
	i := int(p)
	if i+1 >= len(xs) {
		return xs[len(xs)-1]
	}
	return xs[i] + (p-float64(i))*(xs[i+1]-xs[i])
}

// band returns the normal range at second t (false when there is none).
func (b *hourBand) at(t int64, loc *time.Location) (lo, hi float64, ok bool) {
	if b == nil {
		return 0, 0, false
	}
	h := time.Unix(t, 0).In(loc).Hour()
	return b.lo[h], b.hi[h], b.ok[h]
}

// needsRefill: the oldest live frame is newer than the backfill's end, so a hole lies between them (the ring dropped what
// the backfill never had).
func needsRefill(v ServerView) bool {
	n := len(v.Buckets)
	return n > 0 && len(v.Frames) > 0 && v.Frames[0].T > v.Buckets[n-1].T+v.Buckets[n-1].Step
}
