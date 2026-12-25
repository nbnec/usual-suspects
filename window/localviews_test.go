package main

import (
	"image"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

const gibF = 1 << 30

// memData is serverData with one point per second from t=1000 and one frame per point.
func memData(series map[string][]float64) *serverData {
	d := &serverData{Series: map[string]*seriesCol{}}
	for name, m := range series {
		d.Series[name] = &seriesCol{Mean: m}
		for len(d.Ts) < len(m) {
			d.Ts, d.N = append(d.Ts, 1000+int64(len(d.Ts))), append(d.N, 1)
		}
	}
	return d
}

func rep(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func bandOf(t *testing.T, bs []band, name string) band {
	t.Helper()
	for _, b := range bs {
		if b.name == name {
			return b
		}
	}
	t.Fatalf("no band %q in %v", name, bs)
	return band{}
}

func TestRamBands(t *testing.T) {
	nan := math.NaN()
	d := memData(map[string][]float64{
		"host.mem.used":      {20 * gibF, 20 * gibF},
		"win.mem.modified":   {1 * gibF, 1 * gibF},
		"win.mem.compressed": {2 * gibF, 2 * gibF},
		"win.mem.standby":    {8 * gibF, 8 * gibF},
		"win.mem.free":       {3 * gibF, nan},
	})
	bs := ramBands(d)
	if got := bandOf(t, bs, "ram.inuse").mean[0]; got != 17*gibF {
		t.Errorf("in use %v GiB, want 17", got/gibF)
	}
	sum := 0.0
	for _, b := range bs {
		sum += b.mean[0]
	}
	if sum != 31*gibF {
		t.Errorf("bands sum to %v GiB, want 31", sum/gibF)
	}
	if v := bandOf(t, bs, "ram.inuse").mean[1]; !math.IsNaN(v) {
		t.Errorf("in use at a point without free = %v, want NaN", v)
	}
}

func TestRamBandsNoCompressed(t *testing.T) {
	d := memData(map[string][]float64{
		"host.mem.used": {20 * gibF}, "win.mem.modified": {1 * gibF}, "win.mem.standby": {8 * gibF}, "win.mem.free": {3 * gibF},
	})
	bs := ramBands(d)
	if len(bs) != 4 {
		t.Fatalf("%d bands, want 4 (no compressed)", len(bs))
	}
	if got := bandOf(t, bs, "ram.inuse").mean[0]; got != 19*gibF {
		t.Errorf("in use %v GiB, want 19", got/gibF)
	}
}

func TestMemStatus(t *testing.T) {
	const n = 120 // an old spike in the first 60 s must not count
	mk := func(commit, faults, availPct float64) *serverData {
		return memData(map[string][]float64{
			"win.commit.used": rep(commit*100*gibF, n), "win.commit.limit": rep(100*gibF, n),
			"win.hard_faults": rep(faults, n), "host.mem.used": rep((100-availPct)*gibF, n), "host.mem.available": rep(availPct*gibF, n),
			"win.mem.standby": rep(40*gibF, n),
		})
	}
	for _, c := range []struct {
		name string
		d    *serverData
		want memLevel
	}{
		{"0.79", mk(0.79, 0, 50), memOK},
		{"0.80", mk(0.80, 0, 50), memWarn},
		{"0.90", mk(0.90, 0, 50), memCrit},
		{"huge standby, 0.5", mk(0.5, 0, 50), memOK},
		{"faults 500/s, 5 % available", mk(0.5, 500, 5), memWarn},
		{"faults 500/s, 30 % available", mk(0.5, 500, 30), memOK},
		{"faults 50/s, 5 % available", mk(0.5, 50, 5), memOK},
	} {
		if got, why := memStatus(c.d); got != c.want || (got != memOK) != (why != "") {
			t.Errorf("%s: level %d reason %q, want level %d", c.name, got, why, c.want)
		}
	}
	short := memData(map[string][]float64{"win.commit.used": rep(50*gibF, 10), "win.commit.limit": rep(100*gibF, 10),
		"win.hard_faults": rep(500, 10), "host.mem.used": rep(95*gibF, 10), "host.mem.available": rep(5*gibF, 10)})
	if got, why := memStatus(short); got != memOK {
		t.Errorf("faults in 10 s of data warn: %d %q", got, why)
	}
	old := mk(0.5, 0, 50)
	copy(old.Series["win.commit.used"].Mean[:30], rep(95*gibF, 30))
	if got, _ := memStatus(old); got != memOK {
		t.Errorf("an old spike gives level %d", got)
	}
	if got, _ := memStatus(&serverData{}); got != memOK {
		t.Errorf("no data gives level %d", got)
	}
}

func TestCpuThrottled(t *testing.T) {
	nan := math.NaN()
	for _, c := range []struct {
		name      string
		series    map[string][]float64
		throttled bool
		known     bool
	}{
		{"passive 100", map[string][]float64{`thermal.\_TZ.TZ00.passive`: {100, 100}}, false, true},
		{"passive 80", map[string][]float64{`thermal.\_TZ.TZ00.passive`: {100, 80}}, true, true},
		{"reason3", map[string][]float64{`thermal.\_TZ.TZ00.passive`: {100, 100}, `thermal.\_TZ.TZ00.reason3`: {nan, 1}}, true, true},
		{"reason only at an older point", map[string][]float64{`thermal.\_TZ.TZ00.passive`: {100, 100}, `thermal.\_TZ.TZ00.reason3`: {1, nan}}, false, true},
		{"temp is not a limit", map[string][]float64{`thermal.\_TZ.TZ00.temp`: {20, 20}}, false, false},
		{"passive gone at the newest point", map[string][]float64{`thermal.\_TZ.TZ00.passive`: {80, nan}}, false, false},
		{"no thermal series", map[string][]float64{"win.run_queue": {1, 1}}, false, false},
	} {
		if th, kn := cpuThrottled(memData(c.series)); th != c.throttled || kn != c.known {
			t.Errorf("%s: throttled %v known %v, want %v %v", c.name, th, kn, c.throttled, c.known)
		}
	}
}

// localAt draws view of the golden frames after mod and returns the tab.
func localAt(t *testing.T, view int, mod func(f *serverFrame, i int)) *srvTab {
	t.Helper()
	v := lapView(t, 120, mod)
	if n := len(v.Frames); n > 0 {
		v.Latest = v.Frames[n-1].Win
	}
	u, s := lapUI(t, v, view)
	drawFrames(u, 2)
	return s
}

func TestTempItems(t *testing.T) {
	s := localAt(t, lvOverview, func(f *serverFrame, i int) { f.Win.BatteryTempC, f.Win.Zones = nil, nil })
	join := func() string {
		var out []string
		for _, it := range tempItems(s) {
			out = append(out, it.text)
		}
		return strings.Join(out, " | ")
	}
	got := join()
	for _, want := range []string{"battery n/a", "no CPU temp", "CPU throttling: –", "SSD "} {
		if !strings.Contains(got, want) {
			t.Errorf("items %q lack %q", got, want)
		}
	}
	if strings.Contains(got, "implicit") {
		t.Errorf("items %q mention an implicit CPU temperature", got)
	}
	temp := 31.5
	s = localAt(t, lvOverview, func(f *serverFrame, i int) { f.Win.BatteryTempC = &temp })
	if got := join(); !strings.Contains(got, "battery 32 °C") && !strings.Contains(got, "battery 31 °C") {
		t.Errorf("items %q lack the battery reading", got)
	}
	if lg := legendOf(s, chTemp); !strings.Contains(lg, "no CPU temp") || !strings.Contains(lg, "ⓘ") {
		t.Errorf("strip legend %q", lg)
	}
	if r := modeRect(t, s, chTemp, "help:temp"); r.Empty() {
		t.Error("empty ⓘ rectangle")
	}
}

func TestKnownRowStates(t *testing.T) {
	now := time.Now().Unix()
	s := localAt(t, lvDisk, func(f *serverFrame, i int) {
		f.Win.Known = []serverKnown{{Name: "temp.users", State: "partial: 19069 entries so far"},
			{Name: "temp.windows", Bytes: 1 << 30, Since: now - 300}, {Name: "pagefile.c", Bytes: 2 << 30}}
	})
	leg := legendOf(s, dvKnown)
	for _, want := range []string{"temp.users partial · copy: PowerShell 7, not elevated, own folder only", "temp.windows (walked 5m0"} {
		if !strings.Contains(leg, want) {
			t.Errorf("Known files legend %q lacks %q", leg, want)
		}
	}
	var cmd string
	for _, l := range s.legend[dvKnown] {
		if c, ok := strings.CutPrefix(l.action, "copy:"); ok {
			cmd = c
		}
	}
	if cmd != `(Get-ChildItem -LiteralPath $env:TEMP -Recurse -Force -File -ErrorAction SilentlyContinue | Measure-Object Length -Sum).Sum` {
		t.Errorf("copy command %q", cmd)
	}
	rows := knownRows(s.shown.Latest)
	if len(rows) != 3 || rows[0].name != "pagefile.c" || rows[0].cmd != `Get-Item -Force 'C:\pagefile.sys' | Select-Object Length` {
		t.Fatalf("rows %+v", rows)
	}
	if r := rows[1]; r.name != "temp.users" || r.admin || r.state == "" {
		t.Errorf("temp.users row %+v: want its state and no elevation", r)
	}
	if r := rows[2]; r.name != "temp.windows" || !r.admin || !strings.Contains(r.cmd, `C:\Windows\Temp`) {
		t.Errorf("temp.windows row %+v: want the elevated Windows\\Temp check", r)
	}
	rows[2].state = "unavailable: access denied"
	if n := rows[2].note().label; !strings.Contains(n, "copy: elevated PowerShell 7") || strings.Contains(n, "not elevated") {
		t.Errorf("elevated check note %q", n)
	}
	if c, _ := knownCmd("pagefile.1"); c != "" {
		t.Errorf("a non-letter drive got the command %q", c)
	}
	if knownRows(nil) != nil {
		t.Error("no frame: rows")
	}
}

// The new charts show their contents; the Written chart reads proc.io_write, the Read chart the rest of proc.io.
func TestMemoryWaitingDiskLegends(t *testing.T) {
	mod := func(f *serverFrame, i int) {
		f.Procs = append(f.Procs, serverProc{PID: 7, Comm: "w.exe", Group: "w", IO: 7e6, IOWrite: 2e6})
		f.Win.Drives = []serverDrive{{Root: `C:\`, Free: 100 << 30, Total: 400 << 30}}
	}
	for _, c := range []struct {
		view, slot int
		want       []string
	}{
		{lvMem, memRAM, []string{"RAM now", "In use", "Cache, reusable", "Free", "ⓘ"}},
		{lvMem, memCommit, []string{"Promised memory", "commit", "limit: RAM + page file", "page file used", "ⓘ"}},
		{lvWait, waitQueues, []string{"Waiting: queues", "run queue", "disk queue", "ⓘ"}},
		{lvWait, waitLatency, []string{"Waiting: disk latency", "read", "write", "ⓘ"}},
		{lvWait, waitFaults, []string{"Waiting: hard faults", "hard faults", "ⓘ"}},
		{lvDisk, dvFree, []string{"Free space by drive", "C: free", "C: of 429 GB", "ⓘ"}},
		{lvDisk, dvRead, []string{"Read by process", "w.exe 5.00", "MB/s"}},
		{lvDisk, dvWritten, []string{"Written by process", "w.exe 2.00", "MB/s"}},
	} {
		lg := legendOf(localAt(t, c.view, mod), c.slot)
		for _, w := range c.want {
			if !strings.Contains(lg, w) {
				t.Errorf("view %d slot %d legend %q lacks %q", c.view, c.slot, lg, w)
			}
		}
	}
	peak := 0.0 // the outline over the Read stack
	for _, c := range localAt(t, lvDisk, mod).env("proc.w/w.exe.io_read") {
		if c.N > 0 {
			peak = max(peak, c.Max)
		}
	}
	if peak != 5e6 {
		t.Errorf("read peak %v, want 5e6", peak)
	}
	commitAt := func(pct uint64) string {
		return legendOf(localAt(t, lvMem, func(f *serverFrame, i int) { f.Win.CommitUsed = f.Win.CommitLimit * pct / 100 }), memCommit)
	}
	if lg := commitAt(85); !strings.Contains(lg, "▲ near its limit") {
		t.Errorf("commit at 85 %%: legend %q", lg)
	}
	if lg := commitAt(50); strings.Contains(lg, "▲") {
		t.Errorf("commit at 50 %%: legend %q", lg)
	}
	s := localAt(t, lvMem, func(f *serverFrame, i int) {
		f.Win.CommitUsed, f.Win.HardFaults, f.Host.Mem.Available = f.Win.CommitLimit/2, 500, f.Host.Mem.Used/20
	})
	if lg := legendOf(s, memCommit); !strings.Contains(lg, "▲ memory pressure") || strings.Contains(lg, "near its limit") {
		t.Errorf("hard faults with little RAM: legend %q", lg)
	}
}

// Every point of the RAM stack is flat at the total or a gap in all bands; a missing compressed counts as 0.
func TestRamBandsGaps(t *testing.T) {
	nan := math.NaN()
	g := float64(gibF)
	d := memData(map[string][]float64{
		"host.mem.used":      {20 * g, 20 * g, 20 * g, 20 * g, nan},
		"win.mem.modified":   {1 * g, 1 * g, 1 * g, nan, 1 * g},
		"win.mem.compressed": {2 * g, nan, 2 * g, 2 * g, 2 * g},
		"win.mem.standby":    {8 * g, 8 * g, nan, 8 * g, 8 * g},
		"win.mem.free":       {3 * g, 3 * g, 3 * g, 3 * g, 3 * g},
	})
	bs := ramBands(d)
	for i := range d.Ts {
		sum, nans := 0.0, 0
		for _, b := range bs {
			if math.IsNaN(b.mean[i]) {
				nans++
			}
			sum += b.mean[i]
		}
		switch {
		case nans == len(bs): // a gap
		case nans == 0 && sum == 31*g:
		default:
			t.Errorf("point %d: %d NaN bands, sum %v GiB: want flat at 31 or all NaN", i, nans, sum/g)
		}
	}
	if bs[2].mean[1] != 0 {
		t.Errorf("a missing compressed is %v, want 0", bs[2].mean[1])
	}
}

// A RAM band is not an entity: sticking it dims no stack, in this view or another.
func TestRamBandIsNotAnEntity(t *testing.T) {
	u, s := lapUI(t, lapView(t, 120, nil), lvMem)
	drawFrames(u, 2)
	var r image.Rectangle
	for _, l := range s.legend[memRAM] {
		if l.name == "ram.inuse" {
			r = l.r
		}
	}
	if r.Empty() {
		t.Fatal("no In use legend entry")
	}
	click(s, memRAM, r)
	drawFrames(u, 2)
	if s.sticky != "ram.inuse" {
		t.Fatalf("sticky %q", s.sticky)
	}
	if len(drawnOf(s, memGroups).alpha) == 0 {
		t.Fatal("Memory by group drew no layers")
	}
	for _, a := range drawnOf(s, memGroups).alpha {
		if a != 255 {
			t.Fatalf("Memory by group has a dimmed layer (alpha %d) after sticking a RAM band", a)
		}
	}
	if a := drawnOf(s, memRAM).alpha; len(a) == 0 || a[0] != 255 {
		t.Errorf("the stuck band itself: alpha %v", a)
	}
}

// With no cursor the strip reads the newest point: a reading days old is not shown as current.
func TestTempItemsStaleReading(t *testing.T) {
	s := localAt(t, lvOverview, func(f *serverFrame, i int) {
		for k := range f.Win.GPU {
			v := 62.0
			f.Win.GPU[k].TempC = &v
			if i >= 60 {
				f.Win.GPU[k].TempC = nil
			}
		}
		if i >= 60 {
			f.Win.Disks = nil
		}
	})
	var out []string
	for _, it := range tempItems(s) {
		out = append(out, it.text)
	}
	got := strings.Join(out, " | ")
	if !strings.Contains(got, "GPU n/a") || !strings.Contains(got, "SSD n/a") {
		t.Errorf("items %q: want GPU n/a and SSD n/a", got)
	}
}

// Four state notes fit the legend row at 1920 wide: each copy entry is drawn whole.
func TestKnownNotesFit(t *testing.T) {
	s := localAt(t, lvDisk, func(f *serverFrame, i int) {
		f.Win.Known = []serverKnown{{Name: "temp.users", State: "partial: 19069 entries so far"}, {Name: "temp.windows", State: "unavailable: access denied"},
			{Name: "temp.systemtemp", State: "unavailable: access denied"}, {Name: "shadow", State: "unavailable: access denied"}}
	})
	n := 0
	for _, l := range s.legend[dvKnown] {
		if strings.HasPrefix(l.action, "copy:") {
			n++
			if l.r.Empty() || l.r.Max.X >= s.axis.X1 {
				t.Errorf("copy entry %v does not fit the chart (plot ends at %d)", l.r, s.axis.X1)
			}
		}
	}
	if n != 4 {
		t.Errorf("%d copy entries, want 4: %q", n, legendOf(s, dvKnown))
	}
}

// No status colour on plain data: the commit limit and the NVIDIA temperature are neither Warn nor Crit in any view.
func TestNoStatusColoursOnData(t *testing.T) {
	keys := []string{"limit: RAM", "nvidia °C", "temperature"}
	seen := map[string]bool{}
	for view := range viewSlots {
		for _, d := range localAt(t, view, nil).drawn {
			for i, txt := range d.legend {
				for _, key := range keys {
					if !strings.Contains(txt, key) {
						continue
					}
					seen[key] = true
					if c := d.cols[i]; c == darkTok.Warn || c == darkTok.Crit {
						t.Errorf("view %d: %q is drawn in a status colour", view, txt)
					}
				}
			}
		}
	}
	for _, key := range keys {
		if !seen[key] {
			t.Errorf("no legend entry with %q in any view", key)
		}
	}
	waits := 0
	for _, d := range localAt(t, lvWait, nil).drawn {
		for i, txt := range d.legend {
			if strings.Contains(txt, "run queue") || strings.Contains(txt, "hard faults") {
				waits++
				if c := d.cols[i]; c == darkTok.Warn || c == darkTok.Crit {
					t.Errorf("Waiting: %q is drawn in a status colour", txt)
				}
			}
		}
	}
	if waits < 2 {
		t.Errorf("%d Waiting entries checked, want at least 2", waits)
	}
}

// Every view lays out with no data and with demo data, and draws each of its slots once.
func TestNewViewsEmpty(t *testing.T) {
	if len(viewSlots) != 7 || len(viewNames) != 8 {
		t.Fatal("want 7 chart views of 8")
	}
	now := time.Now().Unix()
	for view, slots := range viewSlots {
		for name, v := range map[string]ServerView{"empty": {}, "demo": localDemoView(now, 3600, 1), "demo 7 d": localDemoView(now, 7*86400, 600)} {
			u, s := lapUI(t, v, view)
			s.hoverX, s.hoverY, s.hoverChart = 900, 20, slots[len(slots)-2]
			drawFrames(u, 2)
			var got []int
			for _, d := range s.drawn {
				got = append(got, d.idx)
			}
			slices.Sort(got)
			if !slices.Equal(got, slices.Sorted(slices.Values(slots))) {
				t.Errorf("view %d %s: drew slots %v, want %v", view, name, got, slots)
			}
		}
	}
}

func onBattery(from int) func(f *serverFrame, i int) {
	return func(f *serverFrame, i int) {
		f.Win.OnAC = i < from
		f.Win.Battery = &serverBattery{CapacityMWh: ptr(49600.0), FullMWh: ptr(100000.0), RateMW: ptr(-39800.0)}
	}
}

func ptr(v float64) *float64 { return &v }

// Every chart of every view shades the on-battery span; AC, or the setting off, shades nothing.
func TestBatteryShadedOnEveryChart(t *testing.T) {
	for _, c := range []struct {
		name string
		mod  func(f *serverFrame, i int)
		off  bool
		want bool
	}{{"battery", onBattery(60), false, true}, {"ac", onBattery(1000), false, false}, {"setting off", onBattery(60), true, false}} {
		for _, view := range []int{lvOverview, lvGPU, lvCPU, lvMem, lvWait, lvDisk} {
			v := lapView(t, 120, c.mod)
			v.Latest = v.Frames[len(v.Frames)-1].Win
			u, s := lapUI(t, v, view)
			if c.off {
				f := false
				u.settings.PowerView = &f
			}
			drawFrames(u, 2)
			if len(s.drawn) == 0 {
				t.Fatal("nothing drawn")
			}
			if got := strings.Contains(legendOf(s, chEvents), "shaded = on battery"); got != c.want {
				t.Errorf("%s view %d: legend note %v, want %v (%q)", c.name, view, got, c.want, legendOf(s, chEvents))
			}
			for _, d := range s.drawn {
				if d.idx == chTemp { // the strip is a legend row with no plot
					continue
				}
				if got := d.shaded > 0; got != c.want {
					t.Errorf("%s view %d chart %d: shaded %d, want shading %v", c.name, view, d.idx, d.shaded, c.want)
				}
			}
		}
	}
}

func TestBatteryLine(t *testing.T) {
	line := func(mod func(f *serverFrame, i int)) string {
		var out []string
		for _, it := range tempItems(localAt(t, lvOverview, mod)) {
			out = append(out, it.text)
		}
		return strings.Join(out, " | ")
	}
	got := line(onBattery(60))
	for _, want := range []string{"on battery 50 %", "39.8 W", "about 1 h 14 min left"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
	if got := line(func(f *serverFrame, i int) { onBattery(60)(f, i); f.Win.Battery.RateMW = ptr(0) }); !strings.Contains(got, "on battery 50 %") || strings.Contains(got, "left") || strings.Contains(got, " W") {
		t.Errorf("rate 0: %q", got)
	}
	if got := line(func(f *serverFrame, i int) { onBattery(60)(f, i); f.Win.Battery.RateMW = nil }); !strings.Contains(got, "on battery |") {
		t.Errorf("no rate: %q", got)
	}
	if got := line(onBattery(1000)); strings.Contains(got, "on battery") {
		t.Errorf("on AC: %q", got)
	}
}

func TestEventFilter(t *testing.T) {
	v := lapView(t, 120, func(f *serverFrame, i int) {
		if i == 100 {
			f.Events = []serverEvent{{T: f.T, Kind: "task-start", Text: "Sample Bot"}, {T: f.T, Kind: "task-stop", Text: "Sample Bot"}, {T: f.T, Kind: "reboot", Text: "boot"}}
		}
	})
	u, s := lapUI(t, v, lvOverview)
	drawFrames(u, 2)
	side := func() string { return strings.Join(s.sideLines, "\n") }
	if got := side(); strings.Contains(got, "task-start") || !strings.Contains(got, "reboot") || !strings.Contains(got, "1 of 3 events · task events hidden · all events →") {
		t.Fatalf("filtered:\n%s", got)
	}
}

// The server has no power source: no shading, no legend note.
func TestServerTabNoPowerShading(t *testing.T) {
	u, s := remoteViewUI(t, remoteFrames(120, nil), lvOverview)
	drawFrames(u, 2)
	if len(s.drawn) == 0 {
		t.Fatal("nothing drawn")
	}
	for _, d := range s.drawn {
		if d.shaded != 0 || strings.Contains(strings.Join(d.legend, "|"), "on battery") {
			t.Errorf("chart %d: shaded %d, legend %q", d.idx, d.shaded, d.legend)
		}
	}
}

func TestBatteryItemLimits(t *testing.T) {
	item := func(c, f, r float64) string {
		return batteryItem(func(n string) (float64, bool) {
			return map[string]float64{"battery.capacity_mwh": c, "battery.full_mwh": f, "battery.rate_mw": r}[n], true
		}).text
	}
	if got := item(120000, 100000, -39800); !strings.Contains(got, " 100 %") {
		t.Errorf("percent above 100: %q", got)
	}
	if got := item(50000, 100000, -100); strings.Contains(got, "left") {
		t.Errorf("500 h left must not show: %q", got)
	}
}

// memStatus is the commit part first, then the pressure part; the flag engine calls the parts separately.
func TestMemStatusParts(t *testing.T) {
	const n = 120
	d := memData(map[string][]float64{
		"win.commit.used": rep(85*gibF, n), "win.commit.limit": rep(100*gibF, n),
		"win.hard_faults": rep(500, n), "host.mem.used": rep(95*gibF, n), "host.mem.available": rep(5*gibF, n),
	})
	if lv, why := memCommitPart(d); lv != memWarn || !strings.Contains(why, "commit") {
		t.Errorf("commit part: %v %q", lv, why)
	}
	if lv, why := memPressurePart(d); lv != memWarn || !strings.Contains(why, "hard faults") {
		t.Errorf("pressure part: %v %q", lv, why)
	}
	if _, why := memStatus(d); !strings.Contains(why, "commit") {
		t.Errorf("memStatus must keep commit first: %q", why)
	}
	delete(d.Series, "win.commit.used")
	if lv, _ := memCommitPart(d); lv != memOK {
		t.Errorf("no commit data: %v", lv)
	}
	if _, why := memStatus(d); !strings.Contains(why, "hard faults") {
		t.Errorf("memStatus falls through to pressure: %q", why)
	}
}

// The side panel is headed by the view's question and the span hint until something is selected; the Events view, which
// has no side panel, shows its question beside the filter.
func TestViewQuestions(t *testing.T) {
	const hint = "Select a span to test a hunch against the record."
	if want := [lvCommands + 1]string{lvGPU: "What used the GPU?", lvCPU: "What used the CPU?", lvMem: "Who holds the memory?",
		lvWait: "What is waiting, and on what?", lvDisk: "Who is reading or writing, and how much room is left?",
		lvProcs: "Which program, to the second?", lvEvents: "What happened around the spike?"}; viewQuestions != want {
		t.Errorf("questions %q", viewQuestions)
	}
	var seen []string
	textSink = func(s string) { seen = append(seen, s) }
	t.Cleanup(func() { textSink = nil })
	check := func(host string, u *ui, s *srvTab) {
		t.Helper()
		seen = nil
		drawFrames(u, 2)
		got := s.sideLines
		if s.lview == lvEvents {
			got = seen
		} else if !slices.Contains(got, hint) {
			t.Errorf("%s view %d: no span hint in %q", host, s.lview, got)
		}
		for v, q := range viewQuestions {
			if q != "" && slices.Contains(got, q) != (v == s.lview) {
				t.Errorf("%s view %d: question %q shown: %v", host, s.lview, q, v != s.lview)
			}
		}
	}
	for view, name := range viewNames {
		if (viewQuestions[view] == "") != (view == lvOverview) {
			t.Errorf("%s: question %q", name, viewQuestions[view])
		}
		u, s := lapUI(t, lapView(t, 60, nil), view)
		check("local", u, s)
	}
	for _, w := range remoteViews {
		u, s := remoteViewUI(t, remoteFrames(60, func(*serverFrame) {}), w.v)
		check("remote", u, s)
	}
	v := lapView(t, 60, nil)
	u, s := lapUI(t, v, lvDisk)
	drawFrames(u, 1)
	s.selA, s.selB = v.Frames[10].T, v.Frames[20].T
	drawFrames(u, 1)
	if slices.Contains(s.sideLines, hint) || slices.Contains(s.sideLines, viewQuestions[lvDisk]) {
		t.Errorf("a selected span keeps the question or the hint: %q", s.sideLines)
	}
}
