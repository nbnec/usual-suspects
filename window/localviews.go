// Local tab: the Memory, Waiting and Disk views and the temperature strip.
package main

import (
	"fmt"
	"image"
	"math"
	"slices"
	"strconv"
	"strings"

	"gioui.org/layout"
)

// ramBands are the stack of "RAM now": in use = host.mem.used - modified - compressed, then modified, compressed when its
// series exists, standby and free. Together they are the total RAM (used + available). A point missing used, modified,
// standby or free is NaN in every band (a gap); a missing compressed counts as 0 (its series goes nil on a failed scan).
func ramBands(d *serverData) []band {
	get := func(n string) []float64 {
		m := make([]float64, len(d.Ts))
		for i := range m {
			m[i] = math.NaN()
		}
		if c := d.Series[n]; c != nil {
			copy(m, c.Mean)
		}
		return m
	}
	used, mod, stby, free := get("host.mem.used"), get("win.mem.modified"), get("win.mem.standby"), get("win.mem.free")
	var comp []float64
	if d.Series["win.mem.compressed"] != nil {
		comp = get("win.mem.compressed")
	}
	inUse := make([]float64, len(d.Ts))
	for i := range inUse {
		if math.IsNaN(used[i] + mod[i] + stby[i] + free[i]) { // a part is missing: no honest stack here, so a gap
			inUse[i], mod[i], stby[i], free[i] = math.NaN(), math.NaN(), math.NaN(), math.NaN()
			if comp != nil {
				comp[i] = math.NaN()
			}
			continue
		}
		if comp != nil && math.IsNaN(comp[i]) { // the compression process went missing for a scan: none held
			comp[i] = 0
		}
		inUse[i] = used[i] - mod[i]
		if comp != nil {
			inUse[i] -= comp[i]
		}
	}
	bands := []band{
		{name: "ram.inuse", label: "In use", col: darkTok.Series[1], mean: inUse},
		{name: "ram.modified", label: "Being written out", col: darkTok.Series[0], mean: mod},
	}
	if comp != nil {
		bands = append(bands, band{name: "ram.compressed", label: "Compressed", col: darkTok.Series[7], mean: comp})
	}
	return append(bands,
		band{name: "ram.standby", label: "Cache, reusable", col: darkTok.Series[2], mean: stby},
		band{name: "ram.free", label: "Free", col: darkTok.Other, mean: free})
}

type memLevel int

const (
	memOK memLevel = iota
	memWarn
	memCrit
)

// memStatus judges the newest 60 s of data: commit at 80 % of its limit is a warning, 90 % critical; or hard faults above
// 100/s over at least 30 s of the window with under 10 % of the RAM available, a warning. A large standby (cache) never
// counts: it is reusable at once. The string is the chart's note.
func memStatus(d *serverData) (memLevel, string) {
	if lv, why := memCommitPart(d); lv != memOK {
		return lv, why
	}
	return memPressurePart(d)
}

// memSpan is the newest 60 s: [from, to).
func memSpan(d *serverData) (from, to int64, ok bool) {
	if len(d.Ts) == 0 {
		return 0, 0, false
	}
	to = d.Ts[len(d.Ts)-1] + 1
	return to - 60, to, true
}

// memCommitPart is memStatus's commit part: 80 % of the limit warns, 90 % is critical (60 s mean).
func memCommitPart(d *serverData) (memLevel, string) {
	from, to, ok := memSpan(d)
	if !ok {
		return memOK, ""
	}
	if used, ok := spanMean(d, "win.commit.used", from, to); ok {
		if lim, ok := spanMean(d, "win.commit.limit", from, to); ok && lim > 0 {
			r := fmt.Sprintf("▲ near its limit (commit %.0f %% of the limit)", 100*used/lim)
			switch {
			case used*10 >= lim*9:
				return memCrit, r
			case used*10 >= lim*8:
				return memWarn, r
			}
		}
	}
	return memOK, ""
}

// memPressurePart is memStatus's pressure part: hard faults above 100/s over at least 30 s with under 10 % of the RAM available.
func memPressurePart(d *serverData) (memLevel, string) {
	from, to, ok := memSpan(d)
	if !ok {
		return memOK, ""
	}
	faults, ok1 := spanMean(d, "win.hard_faults", from, to)
	avail, ok2 := spanMean(d, "host.mem.available", from, to)
	used, ok3 := spanMean(d, "host.mem.used", from, to)
	frames := 0.0
	for i, t := range d.Ts {
		if t >= from && t < to {
			frames += d.N[i]
		}
	}
	if ok1 && ok2 && ok3 && frames >= 30 && faults > 100 && avail*10 < used+avail {
		return memWarn, fmt.Sprintf("▲ memory pressure (%.0f hard faults/s, %.0f %% of RAM available)", faults, 100*avail/(used+avail))
	}
	return memOK, ""
}

// cpuThrottled reads the thermal zones at the newest point: a passive limit below 100 or a throttle reason set. known is
// false when no zone has a value there. Zone names carry dots (\_TZ.TZ00), so the series are matched on their suffix.
func cpuThrottled(d *serverData) (throttled, known bool) {
	for name := range d.Series {
		rest, ok := strings.CutPrefix(name, "thermal.")
		i := strings.LastIndexByte(rest, '.')
		if !ok || i < 0 {
			continue
		}
		v, has := d.newest(name)
		if !has {
			continue
		}
		last := rest[i+1:]
		if num, isReason := strings.CutPrefix(last, "reason"); isReason {
			if _, err := strconv.Atoi(num); err == nil {
				known, throttled = true, throttled || v > 0
			}
		} else if last == "passive" {
			known, throttled = true, throttled || v < 100
		}
	}
	return throttled, known
}

// batteryItem: capacity, discharge power and time left, read at the same point as the strip; the rate decides how much shows.
func batteryItem(point func(string) (float64, bool)) hdrItem {
	rate, hasRate := point("battery.rate_mw")
	if !hasRate {
		return hdrItem{"▲ on battery", darkTok.Warn}
	}
	text := "▲ on battery"
	capMWh, okC := point("battery.capacity_mwh")
	if full, okF := point("battery.full_mwh"); okC && okF && full > 0 {
		text += fmt.Sprintf(" %.0f %%", min(100*capMWh/full, 100))
	}
	if rate < 0 { // rate 0 or positive: no draw to divide by
		text += fmt.Sprintf(" · %.1f W", -rate/1000)
		if m := int(capMWh / -rate * 60); okC && m < 99*60 { // beyond 99 h the rate is noise
			if m >= 60 {
				text += fmt.Sprintf(" · about %d h %d min left", m/60, m%60)
			} else {
				text += fmt.Sprintf(" · about %d min left", m)
			}
		}
	}
	return hdrItem{text, darkTok.Warn}
}

// tempItems are the temperature strip's items, read at the cursor or at the newest point.
func tempItems(s *srvTab) []hdrItem {
	cx := s.cursorX()
	point := func(series string) (v float64, ok bool) {
		if cx >= 0 {
			return s.valueAt(s.env(series), cx)
		}
		return s.data.newest(series) // the newest second: an old reading is not "now"
	}
	reading := func(label, series string) hdrItem {
		if v, ok := point(series); ok {
			return hdrItem{fmt.Sprintf("%s %.0f °C", label, v), darkTok.Text1}
		}
		return hdrItem{label + " n/a", darkTok.Text2}
	}
	disks := []string{"temp.disk0"}
	if ds := seriesWithPrefix(s.data, "temp.disk"); len(ds) > 0 {
		disks = ds
	}
	var items []hdrItem
	if ac, ok := point("win.on_ac"); ok && ac < 0.5 && s.cfg.powerView() {
		items = append(items, batteryItem(point))
	}
	items = append(items, reading("GPU", "gpu.nvidia.temp"))
	for _, n := range disks {
		label := "SSD"
		if len(disks) > 1 {
			label += " " + strings.TrimPrefix(n, "temp.disk")
		}
		items = append(items, reading(label, n))
	}
	items = append(items, reading("battery", "temp.battery"), hdrItem{"no CPU temp", darkTok.Text2})
	switch th, known := cpuThrottled(s.data); {
	case !known:
		return append(items, hdrItem{"CPU throttling: –", darkTok.Text2})
	case th:
		return append(items, hdrItem{"▲ CPU throttling: yes", darkTok.Warn})
	}
	return append(items, hdrItem{"CPU throttling: none", darkTok.Text1})
}

func seriesWithPrefix(d *serverData, prefix string) []string {
	var out []string
	for n := range d.Series {
		if strings.HasPrefix(n, prefix) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// driveNames are the drive letters with a free-space series, sorted.
func driveNames(d *serverData) []string {
	var out []string
	for _, n := range seriesWithPrefix(d, "win.drive.") {
		if x, ok := strings.CutSuffix(strings.TrimPrefix(n, "win.drive."), ".free"); ok && !strings.Contains(x, ".") {
			out = append(out, x)
		}
	}
	return out
}

// knownRow is one named size of the newest frame: its state when it has no size, when its walk began, and the check a
// person can run by hand.
type knownRow struct {
	name, state, cmd string
	admin            bool // the check needs an elevated shell
	since            int64
}

func knownRows(w *serverWin) []knownRow {
	if w == nil {
		return nil
	}
	var out []knownRow
	for _, k := range w.Known {
		r := knownRow{name: k.Name, state: k.State, since: k.Since}
		r.cmd, r.admin = knownCmd(k.Name)
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b knownRow) int { return strings.Compare(a.name, b.name) })
	return out
}

// knownCmd is the manual check for a known size ("" for a name it does not list).
func knownCmd(name string) (cmd string, admin bool) {
	dir := func(p string) string {
		return `(Get-ChildItem -LiteralPath ` + p + ` -Recurse -Force -File -ErrorAction SilentlyContinue | Measure-Object Length -Sum).Sum`
	}
	switch name {
	case "hiberfil", "swapfile":
		return `Get-Item -Force 'C:\hiberfil.sys','C:\swapfile.sys' | Select-Object Name,Length`, false
	case "temp.windows":
		return dir(`'C:\Windows\Temp'`), true
	case "temp.systemtemp":
		return dir(`'C:\Windows\SystemTemp'`), true
	case "temp.users":
		return dir(`$env:TEMP`), false
	case "shadow":
		return `& "$env:SystemRoot\System32\vssadmin.exe" list shadowstorage`, true
	}
	if x, ok := strings.CutPrefix(name, "pagefile."); ok && len(x) == 1 && x[0] >= 'a' && x[0] <= 'z' {
		return fmt.Sprintf(`Get-Item -Force '%s:\pagefile.sys' | Select-Object Length`, strings.ToUpper(x)), false
	}
	return "", false
}

// label is the name of a measured row with the age of the walk behind it.
func (k knownRow) label(now int64) string {
	if k.since > 0 && now > k.since {
		return fmt.Sprintf("%s (walked %s ago)", k.name, spanDur(float64(now-k.since)))
	}
	return k.name
}

// note is the legend entry of a row with no size: its state up to the colon ("partial", "unavailable"), and a click copies
// the check. It is short on purpose: four of them must fit one legend row.
func (k knownRow) note() lineSpec {
	state, _, _ := strings.Cut(k.state, ":")
	sp := lineSpec{label: k.name + " " + state, col: darkTok.Text2}
	if k.cmd != "" {
		sp.label += " · copy: PowerShell 7, not elevated"
		if k.admin {
			sp.label = k.name + " " + state + " · copy: elevated PowerShell 7"
		}
		if k.name == "temp.users" {
			sp.label += ", own folder only"
		}
		sp.action = "copy:" + k.cmd
	}
	return sp
}

// tempStrip is the fixed row above the charts: temperatures and throttling, with their ⓘ.
func (u *ui) tempStrip(gtx layout.Context) layout.Dimensions {
	legend := []legendEntry{{text: "Temperatures", col: u.tok.Text1}}
	for _, it := range tempItems(u.sv) {
		legend = append(legend, legendEntry{text: it.text, col: it.col})
	}
	legend = append(legend, legendEntry{text: "ⓘ", col: u.tok.Text2, action: "help:temp"})
	return u.srvChart(gtx, chTemp, legend, func(layout.Context, image.Rectangle) {})
}

func latencySpecs() []lineSpec {
	return []lineSpec{{name: "win.disk.read_ms", label: "read", col: darkTok.Series[1], scale: 1},
		{name: "win.disk.write_ms", label: "write", col: darkTok.Series[4], scale: 1}}
}

func info(id string) lineSpec {
	return lineSpec{label: "ⓘ", col: darkTok.Text2, action: "help:" + id}
}

func (u *ui) memView() []lapChart {
	gib, mu := u.memUnit()
	s := u.sv
	return []lapChart{
		{slot: memGroups, weight: 12, draw: func(gtx layout.Context) layout.Dimensions { return u.memStack(gtx, memGroups) }},
		{slot: memRAM, weight: 12, draw: func(gtx layout.Context) layout.Dimensions {
			st := s.fixedStack("ram", func() []band { return ramBands(s.data) })
			return u.stackChartRes(gtx, memRAM, "RAM now", st, gib, mu, nil, stackOpt{help: "ram", modeKey: u.cur.name + ":ram"})
		}},
		{slot: memCommit, weight: 9, low: true, draw: func(gtx layout.Context) layout.Dimensions {
			specs := []lineSpec{info("commit")}
			if lv, why := memStatus(s.recentData()); lv != memOK {
				col := u.tok.Warn
				if lv == memCrit { // critical keeps one icon: the diamond, not the triangle
					col, why = u.tok.Crit, "◆ "+strings.TrimPrefix(why, "▲ ")
				}
				specs = append(specs, lineSpec{label: why, col: col})
			}
			return u.lineChart(gtx, memCommit, "Promised memory", mu, 0, 8, append(specs,
				lineSpec{name: "win.commit.used", label: "commit", col: u.tok.Series[1], scale: gib},
				lineSpec{name: "win.commit.limit", label: "limit: RAM + page file", col: u.tok.Series[0], scale: gib},
				lineSpec{name: "win.pagefile.used", label: "page file used", col: u.tok.Series[7], scale: gib}), nil)
		}},
	}
}

func (u *ui) waitView() []lapChart {
	chart := func(slot int, weight float32, title, unitTxt string, floor float64, specs ...lineSpec) lapChart {
		return lapChart{slot: slot, weight: weight, draw: func(gtx layout.Context) layout.Dimensions {
			return u.lineChart(gtx, slot, title, unitTxt, 0, floor, append([]lineSpec{info("waiting")}, specs...), nil)
		}}
	}
	return []lapChart{
		chart(waitQueues, 10, "Waiting: queues", "", 5,
			lineSpec{name: "win.run_queue", label: "run queue (threads)", col: u.tok.Series[3], scale: 1},
			lineSpec{name: "win.disk.queue", label: "disk queue", col: u.tok.Series[2], scale: 1}),
		chart(waitLatency, 10, "Waiting: disk latency", "ms", 5, latencySpecs()...),
		chart(waitFaults, 10, "Waiting: hard faults", "/s", 10,
			lineSpec{name: "win.hard_faults", label: "hard faults", col: u.tok.Series[6], scale: 1, band: true}),
	}
}

func (u *ui) diskView() []lapChart {
	const gb = 1e-9 // decimal, like the disk flags
	s := u.sv
	return []lapChart{
		{slot: dvFree, weight: 8, draw: func(gtx layout.Context) layout.Dimensions {
			specs := []lineSpec{info("disk")}
			drives := driveNames(s.data)
			cols := distinctColours(prefixed("win.drive.", drives, "."))
			for i, x := range drives {
				p, up := "win.drive."+x+".", strings.ToUpper(x)+":"
				specs = append(specs, lineSpec{name: p + "free", label: up + " free", col: cols[i], scale: gb})
				if t, ok := s.valueAt(s.env(p+"total"), s.cursorX()); ok {
					specs = append(specs, lineSpec{label: fmt.Sprintf("%s of %.0f GB", up, t*gb), col: u.tok.Text2})
				}
			}
			return u.lineChart(gtx, dvFree, "Free space by drive", "GB", 0, 1, specs, nil)
		}},
		{slot: dvKnown, weight: 8, draw: func(gtx layout.Context) layout.Dimensions {
			rows, now := knownRows(s.shown.Latest), wallNow().Unix()
			var specs []lineSpec
			for _, r := range rows { // the notes first: the legend row cuts off at the edge, and these carry the action
				if r.state != "" {
					specs = append(specs, r.note())
				}
			}
			known := seriesWithPrefix(s.data, "win.known.")
			cols := distinctColours(known)
			for i, n := range known {
				name := strings.TrimPrefix(n, "win.known.")
				label := name
				if i := slices.IndexFunc(rows, func(r knownRow) bool { return r.name == name && r.state == "" }); i >= 0 {
					label = rows[i].label(now)
				}
				specs = append(specs, lineSpec{name: n, label: label, col: cols[i], scale: gb})
			}
			return u.lineChart(gtx, dvKnown, "Known files", "GB", 0, 1, specs, nil)
		}},
		{slot: dvRead, weight: 10, draw: func(gtx layout.Context) layout.Dimensions {
			return u.stackChart(gtx, dvRead, "Read by process", "proc.io_read", 1/1e6, "MB/s", nil)
		}},
		{slot: dvWritten, weight: 10, draw: func(gtx layout.Context) layout.Dimensions {
			return u.stackChart(gtx, dvWritten, "Written by process", "proc.io_write", 1/1e6, "MB/s", nil)
		}},
		{slot: dvLatency, weight: 7, low: true, draw: func(gtx layout.Context) layout.Dimensions {
			return u.lineChart(gtx, dvLatency, "Disk latency", "ms", 0, 5, latencySpecs(), nil)
		}},
	}
}

// prefixed wraps each name as pre+name+suf: the keys ColourFor hashes for a chart's lines.
func prefixed(pre string, names []string, suf string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = pre + n + suf
	}
	return out
}
