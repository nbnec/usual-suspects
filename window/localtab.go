// Local tab: daybook's charts in seven views (Overview, GPU, CPU, Memory, Waiting, Disk, Processes) on the remote tab's machinery: one time axis, hover,
// pin, drag and the side panel shared by all views; the per-core heat strip is the only drawing of its own.
package main

import (
	"cmp"
	"fmt"
	"image"
	"image/color"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
	"gioui.org/widget"

	"usualsuspects/ui/chart"
	"usualsuspects/ui/theme"
)

const (
	lvOverview = iota
	lvGPU
	lvCPU
	lvMem
	lvWait
	lvDisk
	lvProcs
	lvEvents   // both hosts: the events in range, in place of the charts and the side panel
	lvCommands // the remote's only: past this computer's eight, never in viewNames
)

var viewNames = [8]string{"Overview", "GPU", "CPU", "Memory", "Waiting", "Disk", "Processes", "Events"}

// viewQuestions: what each view helps to answer, shown in the side panel (Events: beside its filter); "" for none.
var viewQuestions = [lvCommands + 1]string{
	lvGPU:    "What used the GPU?",
	lvCPU:    "What used the CPU?",
	lvMem:    "Who holds the memory?",
	lvWait:   "What is waiting, and on what?",
	lvDisk:   "Who is reading or writing, and how much room is left?",
	lvProcs:  "Which program, to the second?",
	lvEvents: "What happened around the spike?",
}

// Chart slots per view: each view numbers its charts from 0 and ends with the events lane in chEvents, so no slot is
// shared within a view and none reaches nCharts.
const (
	ovCPU = iota
	ovSpeed
	ovMem
	ovIO
	ovLatency
	ovGPU
	ovNet
	ovEvents = chEvents
)

const (
	gpuNvLoad = iota
	gpuNvMem
	gpuNvTemp
	gpuNvClock
	gpuNvEnc
	gpuNvThrottle
	gpuIntel
	gpuEvents = chEvents
)

const (
	cpuHeat = iota
	cpuSpeedHeat
	cpuGroups
	cpuPerf
	cpuDPC
	cpuFaults
	cpuCtx
	cpuEvents = chEvents
)

const (
	memGroups = iota
	memRAM
	memCommit
)

const (
	waitQueues = iota
	waitLatency
	waitFaults
)

const (
	dvFree = iota
	dvKnown
	dvRead
	dvWritten
	dvLatency
)

// viewSlots: every chart view's slots in draw order, each after the temperature strip. The Processes view's table is no
// chart; the Events view (lvEvents) draws none.
var viewSlots = [lvEvents][]int{
	{chTemp, ovCPU, ovSpeed, ovMem, ovIO, ovLatency, ovGPU, ovNet, ovEvents},
	{chTemp, gpuNvLoad, gpuNvMem, gpuNvTemp, gpuNvClock, gpuNvEnc, gpuNvThrottle, gpuIntel, gpuEvents},
	{chTemp, cpuHeat, cpuSpeedHeat, cpuGroups, cpuPerf, cpuDPC, cpuFaults, cpuCtx, cpuEvents},
	{chTemp, memGroups, memRAM, memCommit, chEvents},
	{chTemp, waitQueues, waitLatency, waitFaults, chEvents},
	{chTemp, dvFree, dvKnown, dvRead, dvWritten, dvLatency, chEvents},
	{chTemp, chEvents},
}

// The NVIDIA temperature line is Series[3]: a status colour would read as an alert on plain data.
const nvTempSeries = 3

// baseMHz is the collector's base-clock reading (win.cpu.mhz, the nominal clock): per-core perf 100 % is this speed.
// A newest frame or point without it (a non-ok frame, a gap at the range's end) falls back to the newest reading in
// the range: the clock is nominal, so an older reading is as good.
func baseMHz(d *serverData) (float64, bool) {
	if v, ok := d.newest("win.cpu.mhz"); ok && v > 0 && !math.IsInf(v, 1) {
		return v, true
	}
	if c := d.Series["win.cpu.mhz"]; c != nil {
		for i := len(c.Mean) - 1; i >= 0; i-- {
			if v := c.Mean[i]; v > 0 && !math.IsInf(v, 1) {
				return v, true
			}
		}
	}
	return 0, false
}

func cpuSpeedTitle(d *serverData) string {
	if b, ok := baseMHz(d); ok {
		return fmt.Sprintf("CPU speed (%% of base %.0f MHz; below 100 throttled) and run queue", b)
	}
	return "CPU speed (% of base clock; below 100 throttled) and run queue"
}

var throttleLabels = map[string]string{"idle": "idle", "app_clocks": "app clocks", "sw_power_cap": "software power cap",
	"hw_slowdown": "hardware slowdown", "sync_boost": "sync boost", "sw_thermal": "software thermal", "hw_thermal": "hardware thermal",
	"power_brake": "power brake", "display_clocks": "display clocks"}

// lapChart is one chart of a view: flexed by weight, or fixed at h when weight is 0. low marks the view's lowest-priority
// chart, which collapses to its title row when the flexed plots would fall under 60 dp.
type lapChart struct {
	slot   int
	weight float32
	h      int
	low    bool
	draw   layout.Widget
}

func (u *ui) localCharts(gtx layout.Context) layout.Dimensions {
	s := u.sv
	var cs []lapChart
	switch s.lview {
	case lvGPU:
		cs = u.gpuView(gtx)
	case lvCPU:
		cs = u.cpuView()
	case lvMem:
		cs = u.memView()
	case lvWait:
		cs = u.waitView()
	case lvDisk:
		cs = u.diskView()
	case lvProcs:
		cs = []lapChart{{weight: 1, draw: u.procTable}}
	default:
		cs = u.overview()
	}
	cs = append([]lapChart{{slot: chTemp, h: withText(gtx, 20, 15), draw: u.tempStrip}}, cs...)
	cs = append(cs, lapChart{slot: chEvents, h: eventLaneH(gtx), draw: u.eventLane})
	fixed, wsum, wmin, low := 0, float32(0), float32(math.MaxFloat32), -1
	for i, c := range cs {
		if c.weight == 0 {
			fixed += c.h
			continue
		}
		wsum, wmin = wsum+c.weight, min(wmin, c.weight)
		if c.low {
			low = i
		}
	}
	legendH := withText(gtx, 15+4+3, 15)
	if avail := gtx.Constraints.Max.Y - fixed; low >= 0 && int(float32(avail)*wmin/wsum)-legendH < gtx.Dp(60) {
		cs[low].weight, cs[low].h = 0, withText(gtx, 18, 15)
	}
	ch := make([]layout.FlexChild, 0, len(cs))
	for _, c := range cs {
		if c.weight == 0 {
			ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = c.h, c.h
				return c.draw(gtx)
			}))
			continue
		}
		ch = append(ch, layout.Flexed(c.weight, c.draw))
	}
	d := layout.Flex{Axis: layout.Vertical}.Layout(gtx, ch...)
	if s.lview != lvProcs { // the side panel, a Rigid beside these charts, is already laid out
		u.chartNames(u.cur, gtx)
	}
	return d
}

func (u *ui) overview() []lapChart {
	s := u.sv
	gpu := []lineSpec{}
	keys := gpuKeys(s.data)
	cols := distinctColours(prefixed("gpu.", keys, ""))
	for i, k := range keys {
		gpu = append(gpu, lineSpec{name: "gpu." + k + ".util", label: k, col: cols[i], scale: 1})
	}
	gpu = append(gpu, lineSpec{name: "gpu.nvidia.temp", label: "nvidia °C", col: u.tok.Overlay, scale: 1})
	if st := latestGPUState(s.shown); st != "" {
		gpu = append(gpu, lineSpec{label: "GPU " + st, col: u.tok.Crit})
	}
	return []lapChart{
		{slot: ovCPU, weight: 16, draw: func(gtx layout.Context) layout.Dimensions { return u.cpuStack(gtx, ovCPU) }},
		{slot: ovSpeed, weight: 9, draw: func(gtx layout.Context) layout.Dimensions { return u.cpuSpeed(gtx, ovSpeed) }},
		{slot: ovMem, weight: 13, draw: func(gtx layout.Context) layout.Dimensions {
			return u.memStack(gtx, ovMem)
		}},
		{slot: ovIO, weight: 11, draw: func(gtx layout.Context) layout.Dimensions {
			return u.stackChart(gtx, ovIO, "I/O by process (reads + writes)", "proc.io", 1/1e6, "MB/s", nil)
		}},
		{slot: ovLatency, weight: 9, draw: func(gtx layout.Context) layout.Dimensions {
			// Hard faults (hundreds to thousands per second) would flatten the ms lines; named here, drawn in the CPU view
			return u.lineChart(gtx, ovLatency, "Disk latency (ms) and queue", "", 0, 5, []lineSpec{
				{name: "win.disk.read_ms", label: "read", col: u.tok.Series[1], scale: 1, band: true},
				{name: "win.disk.write_ms", label: "write", col: u.tok.Series[4], scale: 1},
				{name: "win.disk.queue", label: "queue", col: u.tok.Series[2], scale: 1},
				{name: "win.hard_faults", label: "hard faults/s (CPU view)", col: u.tok.Series[6], scale: 1, legendOnly: true}}, nil)
		}},
		{slot: ovGPU, weight: 11, draw: func(gtx layout.Context) layout.Dimensions {
			return u.stackChart(gtx, ovGPU, "GPU by process (% of its busiest engine)", "proc.gpu", 1, "% · °C", gpu)
		}},
		{slot: ovNet, weight: 9, draw: func(gtx layout.Context) layout.Dimensions {
			return u.stackChart(gtx, ovNet, "Network by program (up + down)", "net.total", 8/1e6, "Mbit/s",
				[]lineSpec{{label: "sampled from constable: 1 of every 8 quarter-seconds", col: u.tok.Text2}})
		}},
	}
}

// memStack: memory by group or process, with the host's used memory as the line it should add up to.
func (u *ui) memStack(gtx layout.Context, idx int) layout.Dimensions {
	gib, mu := u.memUnit()
	lines := []lineSpec{{name: "host.mem.used", label: "host used", col: u.tok.Overlay, scale: gib}}
	if u.sv.byProc {
		return u.stackChart(gtx, idx, "Memory by process (working set)", "proc.rss", gib, mu, lines)
	}
	return u.stackChart(gtx, idx, "Memory by group (private working set)", "cg.mem_anon", gib, mu, lines)
}

func (u *ui) cpuStack(gtx layout.Context, idx int) layout.Dimensions {
	busy := []lineSpec{{name: "host.cpu.busy_core", label: "host busy", col: u.tok.Overlay, scale: 1}}
	if u.sv.byProc {
		return u.stackChart(gtx, idx, "CPU by process", "proc.cpu", 1, "% of one core", busy)
	}
	return u.stackChart(gtx, idx, "CPU by group", "cg.cpu", 1, "% of one core", busy)
}

func (u *ui) cpuSpeed(gtx layout.Context, idx int) layout.Dimensions {
	return u.lineChart(gtx, idx, cpuSpeedTitle(u.sv.data), "", 0, 110, []lineSpec{
		{name: "win.cpu.perf_pct", label: "speed", col: u.tok.Series[1], scale: 1},
		{name: "win.run_queue", label: "run queue (threads)", col: u.tok.Series[3], scale: 1}}, nil)
}

func (u *ui) cpuView() []lapChart {
	s := u.sv
	return []lapChart{
		{slot: cpuHeat, weight: 14, draw: func(gtx layout.Context) layout.Dimensions {
			return u.heatStrip(gtx, cpuHeat, "Load per logical processor", coreNames(s.data, "util"), 0, 100, "%")
		}},
		{slot: cpuSpeedHeat, weight: 10, draw: func(gtx layout.Context) layout.Dimensions {
			lo, hi, unit := 35.0, 200.0, "%" // % of base; with a base the same span in MHz, so both colour alike
			if b, ok := baseMHz(s.data); ok {
				lo, hi, unit = b*lo/100, b*hi/100, "MHz"
			}
			return u.heatStrip(gtx, cpuSpeedHeat, "Effective speed per logical processor", coreNames(s.data, "perf"), lo, hi, unit)
		}},
		{slot: cpuGroups, weight: 12, draw: func(gtx layout.Context) layout.Dimensions { return u.cpuStack(gtx, cpuGroups) }},
		{slot: cpuPerf, weight: 8, draw: func(gtx layout.Context) layout.Dimensions { return u.cpuSpeed(gtx, cpuPerf) }},
		{slot: cpuDPC, weight: 8, draw: func(gtx layout.Context) layout.Dimensions {
			return u.lineChart(gtx, cpuDPC, "Interrupt and DPC (driver) time", "% of all CPUs", 0, 1, []lineSpec{
				{name: "win.cpu.dpc", label: "DPC", col: u.tok.Series[1], scale: 1},
				{name: "win.cpu.interrupt", label: "interrupt", col: u.tok.Series[3], scale: 1}}, nil)
		}},
		{slot: cpuFaults, weight: 7, draw: func(gtx layout.Context) layout.Dimensions {
			return u.lineChart(gtx, cpuFaults, "Hard faults (page reads/s)", "/s", 0, 10, []lineSpec{
				{name: "win.hard_faults", label: "hard faults", col: u.tok.Series[6], scale: 1, band: true}}, nil)
		}},
		{slot: cpuCtx, weight: 7, low: true, draw: func(gtx layout.Context) layout.Dimensions {
			return u.lineChart(gtx, cpuCtx, "Context switches", "/s", 0, 1000, []lineSpec{
				{name: "win.ctx_switches", label: "switches", col: u.tok.Series[2], scale: 1}}, nil)
		}},
	}
}

func (u *ui) gpuView(gtx layout.Context) []lapChart {
	s := u.sv
	gb, mu := u.memUnit()
	load := func(gtx layout.Context, idx int, key, name string, lines []lineSpec) layout.Dimensions {
		if s.gpuByProc {
			return u.stackChartX(gtx, idx, name+" load by process", "proc.gpu."+key, 1, "%", lines, s.gpuKindNote(key))
		}
		return u.stackChart(gtx, idx, name+" load by engine type", "gpu."+key+".engine.", 1, "%", lines)
	}
	nvMem := []lineSpec{{name: "gpu.nvidia.ded_mem", label: "adapter dedicated in use", col: u.tok.Overlay, scale: gb}}
	if t := gpuMemTotal(s.shown, "nvidia"); t > 0 {
		nvMem = append(nvMem, lineSpec{label: fmt.Sprintf("of %.1f %s", float64(t)*gb, mu), col: u.tok.Text2})
	}
	nvMem = append(nvMem, lineSpec{name: "gpu.nvidia.shared_mem", label: "adapter shared", col: u.tok.Series[3], scale: gb},
		lineSpec{label: "· per process, allocations held (shared ones count for every holder, so they don't add up):", col: u.tok.Text2})
	thNames, _ := throttleRows(s.data)
	return []lapChart{
		{slot: gpuNvLoad, weight: 12, draw: func(gtx layout.Context) layout.Dimensions {
			return load(gtx, gpuNvLoad, "nvidia", "NVIDIA", []lineSpec{{name: "gpu.nvidia.util", label: "load", col: u.tok.Overlay, scale: 1}})
		}},
		{slot: gpuNvMem, weight: 10, draw: func(gtx layout.Context) layout.Dimensions {
			const fam = "proc.gpumem.nvidia"
			return u.stackChartRes(gtx, gpuNvMem, "NVIDIA memory", s.stack(fam, u.layers()), gb, mu, nvMem,
				stackOpt{family: fam, overlap: true})
		}},
		{slot: gpuNvTemp, weight: 8, draw: func(gtx layout.Context) layout.Dimensions {
			return u.nvLineChart(gtx, gpuNvTemp, "NVIDIA temperature (°C) and power (W)", "", 0, 60, []lineSpec{
				{name: "gpu.nvidia.temp", label: "temperature", col: u.tok.Series[nvTempSeries], scale: 1},
				{name: "gpu.nvidia.power_w", label: "power", col: u.tok.Series[1], scale: 1},
				{name: "gpu.nvidia.power_limit_w", label: "power limit", col: u.tok.Overlay, scale: 1}}, nil)
		}},
		{slot: gpuNvClock, weight: 9, draw: func(gtx layout.Context) layout.Dimensions {
			pst := "–"
			if v, ok := s.valueAt(s.env("gpu.nvidia.pstate"), s.cursorX()); ok {
				pst = fmt.Sprintf("P%.0f", v)
			}
			return u.nvLineChart(gtx, gpuNvClock, "NVIDIA clocks", "MHz", 0, 1000, []lineSpec{
				{name: "gpu.nvidia.clock_mhz", label: "graphics", col: u.tok.Series[1], scale: 1},
				{name: "gpu.nvidia.mem_clock_mhz", label: "memory", col: u.tok.Series[4], scale: 1},
				{name: "gpu.nvidia.video_clock_mhz", label: "video", col: u.tok.Series[2], scale: 1},
				{name: "gpu.nvidia.max_clock_mhz", label: "max graphics", col: u.tok.Overlay, scale: 1},
				{label: "┄ P-state " + pst + " (step line: P0 top, P12 bottom)", col: u.tok.Series[3]}}, u.pstateLine)
		}},
		{slot: gpuNvEnc, weight: 8, draw: func(gtx layout.Context) layout.Dimensions {
			return u.nvLineChart(gtx, gpuNvEnc, "NVIDIA encoder, decoder, memory controller", "%", 0, 10, []lineSpec{
				{name: "gpu.nvidia.enc", label: "encoder", col: u.tok.Series[4], scale: 1},
				{name: "gpu.nvidia.dec", label: "decoder", col: u.tok.Series[2], scale: 1},
				{name: "gpu.nvidia.mem_ctl", label: "memory controller", col: u.tok.Series[3], scale: 1}}, nil)
		}},
		{slot: gpuNvThrottle, h: withText(gtx, 15+4+3, 15) + max(len(thNames), 1)*gtx.Sp(12), draw: func(gtx layout.Context) layout.Dimensions {
			if !s.anyData("gpu.nvidia.throttle.idle") {
				return u.idleChart(gtx, gpuNvThrottle, "Throttle reasons (NVIDIA)")
			}
			return u.heatStrip(gtx, gpuNvThrottle, "Throttle reasons (NVIDIA)", thNames, 0, 1, "of the time")
		}},
		{slot: gpuIntel, weight: 12, low: true, draw: func(gtx layout.Context) layout.Dimensions {
			return load(gtx, gpuIntel, "intel", "Intel", []lineSpec{
				{name: "gpu.intel.util", label: "load", col: u.tok.Overlay, scale: 1},
				{name: "gpu.intel.shared_mem", label: "shared memory " + mu, col: u.tok.Series[3], scale: gb, legendOnly: true},
				{name: "gpu.intel.ded_mem", label: "dedicated memory " + mu, col: u.tok.Overlay, scale: gb, legendOnly: true}})
		}},
	}
}

// nvLineChart is lineChart for NVML's fields, which exist only while NVML is polled: none in view reads "idle, not polled".
func (u *ui) nvLineChart(gtx layout.Context, idx int, title, unitTxt string, ymin, ymaxFloor float64, specs []lineSpec,
	under func(gtx layout.Context, r image.Rectangle)) layout.Dimensions {
	var names []string
	for _, sp := range specs {
		if sp.name != "" {
			names = append(names, sp.name)
		}
	}
	if !u.sv.anyData(names...) {
		return u.idleChart(gtx, idx, title)
	}
	return u.lineChart(gtx, idx, title, unitTxt, ymin, ymaxFloor, specs, under)
}

func (u *ui) idleChart(gtx layout.Context, idx int, title string) layout.Dimensions {
	return u.srvChart(gtx, idx, []legendEntry{{text: title, col: u.tok.Text1}, {text: "idle, not polled", col: u.tok.Text2}},
		func(gtx layout.Context, r image.Rectangle) { u.grid(gtx, r, false) })
}

// anyData: one of the series has a point on the axis.
func (s *srvTab) anyData(names ...string) bool {
	for _, n := range names {
		if slices.ContainsFunc(s.env(n), func(c chart.Column) bool { return c.N > 0 }) {
			return true
		}
	}
	return false
}

// pstateLine draws the P-state as a step line over the plot's full height (P0 at the top).
func (u *ui) pstateLine(gtx layout.Context, r image.Rectangle) {
	s := u.sv
	cols := s.env("gpu.nvidia.pstate")
	xs, ys := make([]float32, len(cols)), make([]float32, len(cols))
	for k, c := range cols {
		xs[k], ys[k] = s.axis.BinX(k), float32(math.NaN())
		if c.N > 0 {
			ys[k] = float32(r.Min.Y+2) + float32(math.Round(c.Mean))/12*float32(r.Dy()-4)
		}
	}
	chart.PolylineStraight(gtx.Ops, xs, ys, 0, withAlpha(u.tok.Series[3], 150), color.NRGBA{}, 1, s.gapPx())
}

// gpuKindNote is the engine type each process used on adapter key in the frame under the cursor (the newest frame when
// none is hovered): " (3d)". Rolled-up ranges carry no kind, so outside the frames it adds nothing.
func (s *srvTab) gpuKindNote(key string) func(string) string {
	fs := s.shown.Frames
	if len(fs) == 0 {
		return nil
	}
	t := fs[len(fs)-1].T
	if cx := s.cursorX(); cx >= 0 {
		t = s.axis.T(s.axis.X0 + cx)
	}
	i := min(sort.Search(len(fs), func(i int) bool { return fs[i].T >= t }), len(fs)-1)
	if abs(int(fs[i].T-t)) > 60 {
		return nil
	}
	kinds := frameKinds(&fs[i], key, s.shown.Names)
	return func(layer string) string {
		if k := kinds[layer]; k != "" {
			return " (" + k + ")"
		}
		return ""
	}
}

// gpuMemTotal is the adapter's memory size from the newest frame that reports it (NVML: NVIDIA only).
func gpuMemTotal(v ServerView, key string) uint64 {
	for _, f := range slices.Backward(v.Frames) {
		if f.Win == nil {
			continue
		}
		for _, g := range f.Win.GPU {
			if g.Key == key && g.MemTotal > 0 {
				return g.MemTotal
			}
		}
	}
	return 0
}

// gpuStateNone is daybook's sample.Win.GPUState on a machine with no NVIDIA driver.
const gpuStateNone = "nvidia: none"

// latestGPUState is the newest frame's GPU problem ("" when ok or unknown).
func latestGPUState(v ServerView) string {
	if n := len(v.Frames); n > 0 && v.Frames[n-1].Win != nil {
		if g := v.Frames[n-1].Win.GPUState; g != "ok" && g != gpuStateNone { // the header says "no NVIDIA GPU"
			return g
		}
	}
	return ""
}

// gpuKeys are the adapters with a load series: nvidia, intel, then unnamed ones.
func gpuKeys(d *serverData) []string {
	var ks []string
	for n := range d.Series {
		rest, ok := strings.CutPrefix(n, "gpu.")
		if k, ok2 := strings.CutSuffix(rest, ".util"); ok && ok2 && !strings.Contains(k, ".") {
			ks = append(ks, k)
		}
	}
	rank := func(k string) int { return cmp.Or(map[string]int{"nvidia": 1, "intel": 2}[k], 3) }
	slices.SortFunc(ks, func(a, b string) int { return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a, b)) })
	return ks
}

// throttleRows are the NVIDIA throttle reasons set anywhere in d, in bit order, with their labels.
func throttleRows(d *serverData) (names, labels []string) {
	for _, r := range throttleReasons {
		n := "gpu.nvidia.throttle." + r
		if c := d.Series[n]; c != nil && slices.ContainsFunc(c.Mean, func(v float64) bool { return v > 0 }) {
			names, labels = append(names, n), append(labels, throttleLabels[r])
		}
	}
	return names, labels
}

// coreNames are cpu.core<N>.<field> for N from 0 to the highest core in d; a core without data keeps its row.
func coreNames(d *serverData, field string) []string {
	n := 0
	for name := range d.Series {
		rest, ok := strings.CutPrefix(name, "cpu.core")
		if !ok {
			continue
		}
		num, f, _ := strings.Cut(rest, ".")
		if k, err := strconv.Atoi(num); err == nil && f == field {
			n = max(n, k+1)
		}
	}
	out := make([]string, n)
	for k := range out {
		out[k] = "cpu.core" + strconv.Itoa(k) + "." + field
	}
	return out
}

// heatScale: per-core perf is % of the base clock; the speed strip shows MHz when the base is known (base > 0), else %.
func heatScale(name string, base float64) float64 {
	if base > 0 && strings.HasPrefix(name, "cpu.core") && strings.HasSuffix(name, ".perf") {
		return base / 100
	}
	return 1
}

func heatRowLabel(name string) string {
	if r, ok := strings.CutPrefix(name, "gpu.nvidia.throttle."); ok {
		return throttleLabels[r]
	}
	if r, ok := strings.CutPrefix(name, "cpu.core"); ok {
		n, _, _ := strings.Cut(r, ".")
		return n
	}
	return name
}

// heatFocus is the focus a heat row sets: its whole core ("cpu.core3."), so the load and speed strips light the same core; a
// throttle row is its own series.
func heatFocus(name string) string {
	if r, ok := strings.CutPrefix(name, "cpu.core"); ok {
		n, _, _ := strings.Cut(r, ".")
		return "cpu.core" + n + "."
	}
	return name
}

// heatCells is each row's colour level per pixel column from the series' Envelope mean: 0 = no data (blank), else 1..
// heatLevels from lo to hi. Points closer than the gap threshold are joined; a wider hole stays blank. A throttle row is
// blank where its reason was not set.
func heatCells(s *srvTab, names []string, lo, hi float64) [][]uint8 {
	gap := int(s.gapPx())
	base, _ := baseMHz(s.data)
	out := make([][]uint8, len(names))
	for i, n := range names {
		cols, sc, blank0 := s.env(n), heatScale(n, base), strings.Contains(n, ".throttle.")
		row := make([]uint8, len(cols))
		last := -1
		for x, c := range cols {
			if c.N == 0 {
				continue
			}
			if last >= 0 && x-last > 1 && x-last <= gap {
				for k := last + 1; k < x; k++ {
					row[k] = row[last]
				}
			}
			last = x
			v := c.Mean * sc
			if blank0 && v <= 0 {
				continue
			}
			f := math.Max(0, math.Min(1, (v-lo)/(hi-lo)))
			row[x] = 1 + uint8(f*(chart.HeatLevels-1)+0.5)
		}
		out[i] = row
	}
	return out
}

// heatStrip draws one row per series (colour = value from lo to hi) on the shared axis; hovering a row shows its value at
// the cursor in the legend.
func (u *ui) heatStrip(gtx layout.Context, idx int, title string, names []string, lo, hi float64, unitTxt string) layout.Dimensions {
	s := u.sv
	n := len(names)
	top, bottom := gtx.Sp(15)+gtx.Dp(4), gtx.Constraints.Max.Y-gtx.Dp(3) // srvChart's plot rectangle
	legend := []legendEntry{{text: title, col: u.tok.Text1}}
	switch {
	case n == 0:
		legend = append(legend, legendEntry{text: "none set in this range", col: u.tok.Text2})
	case s.hoverX >= 0 && s.hoverChart == idx && s.hoverY >= top && s.hoverY < bottom:
		name := names[min((s.hoverY-top)*n/max(bottom-top, 1), n-1)]
		val := "–"
		if v, ok := s.valueAt(s.env(name), s.cursorX()); ok {
			base, _ := baseMHz(s.data)
			val = fmtVal(v * heatScale(name, base))
		}
		lbl := heatRowLabel(name)
		if strings.HasPrefix(name, "cpu.core") {
			lbl = "logical processor " + lbl
		}
		legend = append(legend, legendEntry{text: fmt.Sprintf("%s: %s %s", lbl, val, unitTxt), col: u.tok.Text1})
	default:
		ends := [2]string{"dark", "red"}
		if u.lightGround() {
			ends = [2]string{"light", "dark"}
		}
		legend = append(legend, legendEntry{text: fmt.Sprintf("colour: %g (%s) to %g (%s) %s · hover a row for its value", lo, ends[0], hi, ends[1], unitTxt), col: u.tok.Text2})
	}
	return u.srvChart(gtx, idx, legend, func(gtx layout.Context, r image.Rectangle) {
		u.grid(gtx, r, false)
		if n == 0 {
			return
		}
		a := s.axis
		s.hit[idx], s.hitKind[idx] = func(x, y int) string {
			if !image.Pt(x, y).In(r) {
				return ""
			}
			return heatFocus(names[min((y-r.Min.Y)*n/r.Dy(), n-1)])
		}, focusCore
		focus, fk := s.focusBoth()
		dim := make([]bool, n) // a hovered core dims the other rows of both strips; a focus on no row here leaves them
		for _, nm := range names {
			if fk == focusCore && focusMatch(nm, focus, kindCore, fk) {
				for k, o := range names {
					dim[k] = !focusMatch(o, focus, kindCore, fk)
				}
				break
			}
		}
		rowPx := float32(r.Dy()) / float32(n)
		step := 1
		for float32(step)*rowPx < float32(gtx.Sp(11)) && step < n {
			step *= 2
		}
		for i, row := range heatCells(s, names, lo, hi) {
			y0, y1 := r.Min.Y+int(float32(i)*rowPx), r.Min.Y+int(float32(i+1)*rowPx)
			if rowPx >= 4 {
				y1-- // a 1-px seam between rows
			}
			for x := 0; x < len(row); {
				e := x + 1
				for e < len(row) && row[e] == row[x] {
					e++
				}
				if row[x] > 0 {
					chart.FillRect(gtx.Ops, image.Rect(a.X0+x, y0, a.X0+e, y1), u.heatColour(row[x]))
				}
				x = e
			}
			if dim[i] {
				chart.FillRect(gtx.Ops, image.Rect(r.Min.X, y0, r.Max.X, y1), withAlpha(u.tok.Bg, 150))
			}
			if i%step != 0 {
				continue
			}
			lbl := heatRowLabel(names[i])
			g2 := gtx
			if len(lbl) <= 3 { // core numbers sit in the axis margin, reason names inside the plot
				u.gutterLabel(gtx, r.Min.X-gtx.Dp(6), y0, max(y1-y0, gtx.Sp(11)), lbl, u.tok.Text2, 9)
				continue
			}
			cl := clip.Rect(image.Rect(r.Min.X, y0, r.Max.X, y1)).Push(gtx.Ops)
			m := op.Record(gtx.Ops)
			g2.Constraints = layout.Constraints{Max: image.Pt(r.Dx(), max(y1-y0, gtx.Sp(11)))}
			d := label(u.th, g2, lbl, u.tok.Text1, 9)
			c := m.Stop()
			chart.FillRect(gtx.Ops, image.Rect(r.Min.X, y0, r.Min.X+d.Size.X+gtx.Dp(6), y1), u.tok.Backing)
			st := op.Offset(image.Pt(r.Min.X+gtx.Dp(3), y0-gtx.Dp(1))).Push(gtx.Ops)
			c.Add(gtx.Ops)
			st.Pop()
			cl.Pop()
		}
	})
}

// spanMean is a series' frame-weighted mean over the points in [from, to).
func spanMean(d *serverData, name string, from, to int64) (float64, bool) {
	c := d.Series[name]
	if c == nil {
		return 0, false
	}
	sum, n := 0.0, 0.0
	for i, t := range d.Ts {
		if t >= from && t < to && !math.IsNaN(c.Mean[i]) {
			sum, n = sum+c.Mean[i]*d.N[i], n+d.N[i]
		}
	}
	return sum / n, n > 0
}

// unattributedLine: the CPU no group claims, as a share of host busy, over [from, to).
func unattributedLine(d *serverData, from, to int64) string {
	un, ok1 := spanMean(d, "cg.unattributed/unattributed.cpu", from, to)
	busy, ok2 := spanMean(d, "host.cpu.busy_core", from, to)
	if !ok1 || !ok2 || busy <= 0 {
		return "unattributed: –"
	}
	return fmt.Sprintf("unattributed: %.2f %% of host CPU (%s %% of one core)", 100*un/busy, fmtVal(un))
}

func sideTitle(res string, local bool) string {
	switch res {
	case "rss":
		if local {
			return "Memory (working set)"
		}
		return "Memory (RSS)"
	case "io":
		return "I/O (reads + writes)"
	case "io_write":
		return "Written in this span"
	case "gpu":
		return "GPU (% of its busiest engine)"
	case "net":
		return "Network (Mbit/s, sampled 1 in 8)"
	}
	return "CPU (% of one core)"
}

// sideValue formats a mean over the span; secs turns io_write's B/s into the bytes written in the span.
func sideValue(res string, v, secs float64) string {
	switch res {
	case "io_write":
		b := v * secs
		if math.Abs(b) >= 1e9 { // a Rose delta can be negative
			return fmt.Sprintf("%.2f GB", b/1e9)
		}
		return fmt.Sprintf("%.1f MB", b/1e6)
	case "rss":
		return fmt.Sprintf("%.0f MB", v/(1<<20))
	case "io":
		return fmt.Sprintf("%.2f MB/s", v/1e6)
	case "gpu":
		return fmt.Sprintf("%.1f %%", v)
	case "net":
		return fmt.Sprintf("%.2f Mbit/s", v*8/1e6)
	}
	return fmt.Sprintf("%.1f", v)
}

// truncRow lays items out left to right over at most two lines; the item reaching the edge of the last line ends in "…"
// and the rest are left out.
func (u *ui) truncRow(gtx layout.Context, items []hdrItem) layout.Dimensions {
	w, pad := gtx.Constraints.Max.X, gtx.Dp(4)
	x, y, lineH, lines := pad, 0, 0, 1
	for _, it := range items {
		if w-x < gtx.Dp(24) {
			if lines == 2 {
				break
			}
			x, y, lineH, lines = pad, y+lineH, 0, lines+1
		}
		g2 := gtx
		g2.Constraints = layout.Constraints{Max: image.Pt(w-x, gtx.Constraints.Max.Y)}
		m := op.Record(gtx.Ops)
		d := label(u.th, g2, it.text, it.col, bodySp)
		c := m.Stop()
		if lines == 1 && x > pad && natural(u, gtx, it) > w-x { // too long for the rest of line 1: start line 2
			x, y, lineH, lines = pad, y+lineH, 0, 2
			it.text = strings.TrimPrefix(it.text, "   ·   ")
			g2.Constraints.Max.X = w - x
			m = op.Record(gtx.Ops)
			d = label(u.th, g2, it.text, it.col, bodySp)
			c = m.Stop()
		}
		st := op.Offset(image.Pt(x, y)).Push(gtx.Ops)
		c.Add(gtx.Ops)
		st.Pop()
		x, lineH = x+d.Size.X, max(lineH, d.Size.Y)
	}
	return layout.Dimensions{Size: image.Pt(w, y+lineH)}
}

// natural is a header item's untruncated width.
func natural(u *ui, gtx layout.Context, it hdrItem) int {
	g2 := gtx
	g2.Constraints = layout.Constraints{Max: image.Pt(1<<20, gtx.Constraints.Max.Y)}
	m := op.Record(gtx.Ops)
	d := label(u.th, g2, it.text, it.col, bodySp)
	m.Stop()
	return d.Size.X
}

// hdrBtn is a button in a header row; on (a toggle's or an option's state) fills it Violet. The caller reads its clicks.
func (u *ui) hdrBtn(c *widget.Clickable, txt string, on bool) layout.FlexChild {
	return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		return layout.Inset{Right: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return u.btnFace(gtx, c, txt, u.onFill(on))
		})
	})
}

// hdrTxt is a control row's caption beside its buttons, in the Interface face and size.
func (u *ui) hdrTxt(t string, col color.NRGBA) layout.FlexChild {
	return layout.Rigid(func(gtx layout.Context) layout.Dimensions { return label(u.mth, gtx, t, col, u.isp(bodySp)) })
}

// hdrVal is hdrTxt for data read in a control row (a process's fields and status, a server heading): the Text face.
func (u *ui) hdrVal(t string, col color.NRGBA) layout.FlexChild {
	return layout.Rigid(func(gtx layout.Context) layout.Dimensions { return label(u.th, gtx, t, col, bodySp) })
}

// lightGround: the window's colour is light (a light contrast theme).
func (u *ui) lightGround() bool {
	return theme.Contrast(u.tok.Bg, color.NRGBA{A: 255}) > theme.Contrast(u.tok.Bg, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
}

// heatColour is a heat cell's colour: the higher the level, the more it stands out from the ground, a light one too.
func (u *ui) heatColour(level uint8) color.NRGBA {
	if u.lightGround() {
		level = chart.HeatLevels + 1 - level
	}
	return chart.HeatColour(level)
}
