// The top op: rank what used the machine over a range, from the frames of one or more range requests.
package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"daybook/sample"
)

const (
	chunkSec   = 3600            // the most one range request covers (stream sinceMax)
	chunkGap   = 2 * time.Second // the stream's limit between ranges, from the previous end
	historySec = 7 * 86400       // the per-second history the stream serves
	staleSec   = 10              // a process list older than this is reported
	// Procs holds only each second's top N, so idle programs that hold memory are missing from per-program sums.
	lowerBound = "memory and io count only the processes recorded in each second (its top N); -per group adds idle processes (per second, its top 25 groups and every job; the rest in other)"
)

type topOpts struct {
	from, to int64
	n        int
	by, per  string
	json     bool
}

// topArgs checks top's flags: either last (ending at the last complete second) or from and to.
func topArgs(last, fromS, toS, by, per string, n int, now int64) (topOpts, error) {
	o := topOpts{n: n, by: by, per: per}
	switch {
	case by != "cpu" && by != "mem" && by != "io":
		return o, usageErr("-by must be cpu, mem or io")
	case per != "program" && per != "group":
		return o, usageErr("-per must be program or group")
	case n < 0:
		return o, usageErr("-n must be 0 (all) or more")
	case (last != "") == (fromS != "" || toS != ""):
		return o, usageErr("top needs -last D, or -from T -to T")
	}
	if last != "" {
		d, err := time.ParseDuration(last)
		if err != nil || d < 2*time.Second {
			return o, usageErr("-last wants a duration of 2s or more, such as 10m or 36h")
		}
		o.to = now - 1
		o.from = o.to - int64(d/time.Second) + 1
	} else {
		var err error
		if o.from, err = parseTime(fromS); err != nil {
			return o, usageErr("-from: " + err.Error())
		}
		if o.to, err = parseTime(toS); err != nil {
			return o, usageErr("-to: " + err.Error())
		}
		if o.to <= o.from {
			return o, usageErr("-to must be after -from")
		}
	}
	if o.from < now-historySec {
		return o, usageErr("the range starts before the 7-day per-second history")
	}
	return o, nil
}

// rangeReqs splits [from, to] into consecutive requests of at most chunkSec seconds; the last may hold one more, as the
// server allows to-from = chunkSec, so none is left with a single second (which it refuses).
func rangeReqs(from, to int64) (reqs []string) {
	for ; to-from > chunkSec; from += chunkSec {
		reqs = append(reqs, rangeReq(from, from+chunkSec-1))
	}
	return append(reqs, rangeReq(from, to))
}

func rangeReq(from, to int64) string {
	return fmt.Sprintf(`{"kind":"range","id":1,"from":%d,"to":%d}`, from, to)
}

type procID struct {
	pid   int
	start uint64
}

type use struct{ cpu, rss, io float64 }

type program struct {
	sum, peak use
	ids       map[procID]bool
	groups    map[string]int
}

// group is one group's totals; kind and name identify it, as slim frames drop the ID.
type group struct {
	kind, name string
	sum, peak  use
}

func (s *use) add(u use)   { *s = use{s.cpu + u.cpu, s.rss + u.rss, s.io + u.io} }
func (s *use) raise(u use) { *s = use{max(s.cpu, u.cpu), max(s.rss, u.rss), max(s.io, u.io)} }

// topAgg folds frames as they arrive, one weight per frame, so memory grows with programs and not with the range.
type topAgg struct {
	progs                    map[string]*program
	groups                   map[string]*group
	groupFrames              int // frames that carried group totals
	frames, cpuFrames, stale int
	gaps                     int
	longestGap, lastT        int64
	cpuSum, cpuPeak, other   float64
	ncpu                     int
	commitFrames             int
	commitSum, commitPeak    float64
	commitLimit              uint64
}

func (a *topAgg) gap(t int64) {
	if missing := t - a.lastT - 1; missing > 0 {
		a.gaps, a.longestGap = a.gaps+1, max(a.longestGap, missing)
	}
}

func (a *topAgg) add(frame json.RawMessage) error {
	var f sample.Frame
	if err := json.Unmarshal(frame, &f); err != nil {
		return fmt.Errorf("top: bad frame: %w", err)
	}
	a.gap(f.T)
	a.frames, a.lastT = a.frames+1, f.T
	if f.T-f.Self.ScanT > staleSec {
		a.stale++
	}
	if f.Host.CPU != (sample.CPUPct{}) { // all zero: no reading, not a busy machine
		cores := (100 - f.Host.CPU.Idle) / 100 * float64(f.Host.NCPU)
		a.cpuFrames, a.cpuSum, a.cpuPeak = a.cpuFrames+1, a.cpuSum+cores, max(a.cpuPeak, cores)
		a.ncpu = max(a.ncpu, f.Host.NCPU)
	}
	a.other += f.Other.CPU / 100
	if w := f.Win; w != nil && w.CommitLimit > 0 {
		a.commitFrames++
		a.commitSum, a.commitPeak = a.commitSum+float64(w.CommitUsed), max(a.commitPeak, float64(w.CommitUsed))
		a.commitLimit = w.CommitLimit
	}
	if len(f.Cgroups) > 0 {
		a.groupFrames++
	}
	for _, c := range f.Cgroups { // one entry per group in a frame
		id := c.Kind + "/" + c.Name
		g := a.groups[id]
		if g == nil {
			g = &group{kind: c.Kind, name: c.Name}
			a.groups[id] = g
		}
		u := use{c.CPU / 100, float64(c.MemAnon), c.IORead + c.IOWrite}
		g.sum.add(u)
		g.peak.raise(u)
	}
	now := map[string]use{}
	for _, p := range f.Procs {
		name := strings.TrimSuffix(strings.ToLower(p.Comm), ".exe")
		g := a.progs[name]
		if g == nil {
			g = &program{ids: map[procID]bool{}, groups: map[string]int{}}
			a.progs[name] = g
		}
		g.ids[procID{p.PID, p.Start}] = true
		g.groups[p.Group]++
		u := now[name]
		now[name] = use{u.cpu + p.CPU/100, u.rss + float64(p.RSS), u.io + p.IO}
	}
	for name, u := range now {
		g := a.progs[name]
		g.sum.add(u)
		g.peak.raise(u)
	}
	return nil
}

type topHead struct {
	From        int64   `json:"from"`
	To          int64   `json:"to"`
	Seconds     int64   `json:"seconds"`
	Frames      int     `json:"frames"`
	Gaps        int     `json:"gaps"`
	LongestGap  int64   `json:"longestGap"`
	StaleFrames int     `json:"staleFrames"`
	NCPU        int     `json:"ncpu"`
	CPUAvg      float64 `json:"machineCpuAvg"` // cores
	CPUPeak     float64 `json:"machineCpuPeak"`
	CommitAvg   uint64  `json:"commitAvg,omitzero"` // Windows only, as the two below
	CommitPeak  uint64  `json:"commitPeak,omitzero"`
	CommitLimit uint64  `json:"commitLimit,omitzero"`
	OtherCPU    float64 `json:"otherCpuAvg"`            // cores below each frame's top N
	Note        string  `json:"note,omitzero"`          // -per program: what the sums leave out
	NoGroups    int     `json:"noGroupFrames,omitzero"` // -per group: frames counted as zero
}

// topRow is a program (-per program) or a group with its kind (-per group). Memory is the private working set.
type topRow struct {
	Program string  `json:"program,omitzero"`
	Group   string  `json:"group"`
	Kind    string  `json:"kind,omitzero"`
	CPUAvg  float64 `json:"cpuAvg"` // cores
	CPUPeak float64 `json:"cpuPeak"`
	MemAvg  uint64  `json:"avgPrivWsBytes"`
	MemPeak uint64  `json:"peakPrivWsBytes"`
	IOAvg   uint64  `json:"ioAvg"` // B/s
	Procs   int     `json:"procs,omitzero"`
}

func row(n float64, sum, peak use) topRow {
	return topRow{CPUAvg: sum.cpu / n, CPUPeak: peak.cpu, MemAvg: uint64(sum.rss / n), MemPeak: uint64(peak.rss), IOAvg: uint64(sum.io / n)}
}

// result closes the range [o.from, o.to] and ranks the programs or groups; a.frames must not be 0.
func (a *topAgg) result(o topOpts) (topHead, []topRow) {
	a.gap(o.to + 1) // the missing tail; the first frame counted a missing head
	n := float64(a.frames)
	h := topHead{From: o.from, To: o.to, Seconds: o.to - o.from + 1, Frames: a.frames, Gaps: a.gaps,
		LongestGap: a.longestGap, StaleFrames: a.stale, NCPU: a.ncpu, CPUPeak: a.cpuPeak, OtherCPU: a.other / n}
	if a.cpuFrames > 0 {
		h.CPUAvg = a.cpuSum / float64(a.cpuFrames)
	}
	if a.commitFrames > 0 {
		h.CommitAvg = uint64(a.commitSum / float64(a.commitFrames))
		h.CommitPeak, h.CommitLimit = uint64(a.commitPeak), a.commitLimit
	}
	var rows []topRow
	progs := a.progs
	if o.per == "group" {
		progs, h.NoGroups = nil, a.frames-a.groupFrames
		for _, g := range a.groups {
			r := row(n, g.sum, g.peak)
			r.Group, r.Kind = g.name, g.kind
			if g.kind == "app" && g.name == "other" { // capGroups' fold
				r.Group = "other (the rest)"
			}
			rows = append(rows, r)
		}
	} else {
		h.Note = lowerBound
	}
	for name, g := range progs {
		group, most := "", 0
		for k, c := range g.groups {
			if c > most || c == most && k < group {
				group, most = k, c
			}
		}
		r := row(n, g.sum, g.peak)
		r.Program, r.Group, r.Procs = name, group, len(g.ids)
		rows = append(rows, r)
	}
	key := func(r topRow) float64 {
		switch o.by {
		case "mem":
			return float64(r.MemAvg)
		case "io":
			return float64(r.IOAvg)
		}
		return r.CPUAvg
	}
	slices.SortFunc(rows, func(x, y topRow) int {
		return cmp.Or(cmp.Compare(key(y), key(x)), cmp.Compare(x.Program, y.Program), cmp.Compare(x.Group, y.Group), cmp.Compare(x.Kind, y.Kind))
	})
	if o.n > 0 {
		rows = rows[:min(o.n, len(rows))]
	}
	return h, rows
}

// human is a byte count in 1024 steps.
func human(b uint64) string {
	v, unit := float64(b), 0
	for ; v >= 1024 && unit < 4; unit++ {
		v /= 1024
	}
	if unit == 0 {
		return fmt.Sprintf("%d B", b)
	}
	return fmt.Sprintf("%.1f %s", v, []string{"KB", "MB", "GB", "TB"}[unit-1])
}

func printTop(w io.Writer, o topOpts, h topHead, rows []topRow) {
	if o.json {
		enc := json.NewEncoder(w)
		enc.Encode(h)
		for _, r := range rows {
			enc.Encode(r)
		}
		return
	}
	const layout = "2006-01-02 15:04:05"
	from, to := time.Unix(h.From, 0), time.Unix(h.To, 0)
	fmt.Fprintf(w, "%s to %s %s (%s to %s UTC) (%s)\n", from.Format(layout), to.Format(layout), to.Format("-07:00"),
		from.UTC().Format(layout), to.UTC().Format(layout), time.Duration(h.Seconds)*time.Second)
	fmt.Fprintf(w, "%d frames of %d s, %d gaps (longest %d s), %d with a process list older than %d s\n",
		h.Frames, h.Seconds, h.Gaps, h.LongestGap, h.StaleFrames, staleSec)
	fmt.Fprintf(w, "CPU avg %.2f peak %.2f of %d cores; ", h.CPUAvg, h.CPUPeak, h.NCPU)
	if h.CommitLimit > 0 {
		fmt.Fprintf(w, "commit avg %s peak %s of %s; ", human(h.CommitAvg), human(h.CommitPeak), human(h.CommitLimit))
	}
	fmt.Fprintf(w, "other (below each second's top N) %.2f cores\n", h.OtherCPU)
	if h.Note != "" {
		fmt.Fprintln(w, h.Note)
	}
	if h.NoGroups > 0 {
		fmt.Fprintf(w, "%d frames had no group totals (counted as zero)\n", h.NoGroups)
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	names, procs := "program\tgroup", "\tprocs"
	if o.per == "group" {
		names, procs = "group\tkind", ""
	}
	fmt.Fprintf(tw, "%s\tavg cores\tpeak cores\tavg ws\tpeak ws\tio%s\n", names, procs)
	for _, r := range rows {
		first, second, count := r.Program, r.Group, fmt.Sprintf("\t%d", r.Procs)
		if o.per == "group" {
			first, second, count = r.Group, r.Kind, ""
		}
		fmt.Fprintf(tw, "%s\t%s\t%.2f\t%.2f\t%s\t%s\t%s/s%s\n",
			first, second, r.CPUAvg, r.CPUPeak, human(r.MemAvg), human(r.MemPeak), human(r.IOAvg), count)
	}
	tw.Flush()
}
