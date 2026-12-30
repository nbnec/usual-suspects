// Red flags: Warning and Critical lines computed as pure functions over the frames the
// window already holds. No drawing and no notifications live here.
//
// One flagEval per host: it owns a small dataBuilder over the newest frames, the hold timers and (local) the job runs.
// Local frames are compacted by the ring, so every value is read as a series from the builder, never from Win fields.
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

type flagLevel int

const (
	flagNone flagLevel = -1 // internal: no flag
	flagInfo flagLevel = 0
	flagWarn flagLevel = 1
	flagCrit flagLevel = 2
)

const (
	flagHoldSec    = 60  // a condition must hold this long on live frames before it raises
	flagCarry      = 60  // a low-disk flag stays up this long while the free space is unknown
	flagResumeSec  = 120 // no flag this long after a sleep-resume event
	flagMaxFrames  = 120 // the builder is rebuilt from the tail past this many points (300 held 6.5 MiB for two hosts; budget 2 MiB)
	flagMaxRuns    = 20  // job durations kept per group
	flagJobMinRuns = 3
	flagJobMinSec  = 300
	flagSaveEvery  = 60
	flagOnlineSec  = 120 // job flags stay paused this long after the internet returns
)

type redFlag struct {
	ID, Host  string // e.g. "commit", "disk.D", "job.<group>", "mount"; Host tabLocal | tabRemote
	Level     flagLevel
	Since     int64   // unix s the current level began
	Threshold float64 // the threshold of Level that applied (settings overrides included); valid when HasThr
	HasThr    bool
	What      string // "commit 91 % of limit (RAM + page file)"
	Act       string // the view or command to act on it
}

type flagSettings struct {
	Off    []string           `json:"off,omitempty"`
	Warn   map[string]float64 `json:"warn,omitempty"` // id or id prefix ("disk") -> threshold
	Crit   map[string]float64 `json:"crit,omitempty"`
	Notify map[string]string  `json:"notify,omitempty"` // id -> "folder" (the alert folder; "telegram", its old name, still works) | "none"
	Quiet  string             `json:"quiet,omitempty"`  // "23:00-07:00" local; Critical is still sent
}

type flagState struct {
	lv    flagLevel
	since int64
}

type flagRaw struct { // one second's verdict for an id, before the hold and level bookkeeping
	id, what, act string
	lv            flagLevel
	nohold        bool
}

// openRun is a task run with a start and no stop yet; offline: a frame during it had no internet, so it is never learned
// or flagged.
type openRun struct {
	start   int64
	offline bool
}

type flagEval struct {
	b         *dataBuilder
	state     map[string]flagState // raised flags
	cand      map[string]flagState // a higher level waiting out its hold
	space     map[string]spaceRead // the last verdict on each disk's free space
	seenEv    map[serverEvent]bool
	open      map[string]openRun // task group -> the run in progress
	done      int64              // newest frame time whose events and connectivity were handled
	offlineAt int64              // newest frame time with no internet; 0: none seen
	runs      map[string][]int64 // task group -> durations of finished runs, oldest first
	resume    int64              // newest sleep-resume event
	notLive   int64              // since when the stream is not live; 0: live
	path      string
	dirty     bool
	lastSave  int64
}

func jobRunsPath() string { return filepath.Join(os.Getenv("LOCALAPPDATA"), LocalDir, "jobruns.json") }

// newFlagEval loads the learned job runs from path; a corrupt file starts empty, with one stderr note. An empty path keeps
// the runs in memory only (the remote's evaluator: one jobruns.json belongs to this computer).
func newFlagEval(path string) *flagEval {
	e := &flagEval{state: map[string]flagState{}, cand: map[string]flagState{}, space: map[string]spaceRead{}, seenEv: map[serverEvent]bool{},
		open: map[string]openRun{}, runs: map[string][]int64{}, path: path}
	if path == "" {
		return e
	}
	b, err := os.ReadFile(e.path)
	if err != nil {
		return e
	}
	if err := json.Unmarshal(b, &e.runs); err != nil || e.runs == nil {
		fmt.Fprintf(os.Stderr, "flags: %s unreadable (%v); starting with no learned job runs\n", e.path, err)
		e.runs = map[string][]int64{}
	}
	for g, r := range e.runs {
		e.runs[g] = r[max(0, len(r)-flagMaxRuns):]
	}
	return e
}

func lastVal(d *serverData, name string) (float64, bool) {
	c, n := d.Series[name], len(d.Ts)
	if c == nil || n == 0 || len(c.Mean) < n || math.IsNaN(c.Mean[n-1]) {
		return 0, false
	}
	return c.Mean[n-1], true
}

// feed brings the builder up to v's frames and learns from their events; the builder is rebuilt from the tail when it
// grows past flagMaxFrames (one frame is ~35 us, so a rebuild of 90 is ~3 ms every 30 s).
func (e *flagEval) feed(v ServerView, now int64) *serverData {
	if e.b == nil || len(e.b.d.Ts) > flagMaxFrames {
		e.b = newDataBuilder(false)
		e.b.want = 128
	}
	b := e.b
	b.names = v.Names
	i := sort.Search(len(v.Frames), func(i int) bool { return v.Frames[i].T > b.lastF })
	for ; i < len(v.Frames); i++ {
		f := &v.Frames[i]
		b.addFrame(f)
		if f.T <= e.done { // a rebuild replays the tail: events and offline frames were already handled
			continue
		}
		e.done = f.T
		for _, ev := range f.Events {
			if !e.seenEv[ev] {
				e.seenEv[ev] = true
				e.event(b.d, ev)
			}
		}
		if x, ok := lastVal(b.d, "win.net.internet"); ok && x == 0 {
			e.offlineAt = f.T
			for g, r := range e.open {
				r.offline = true
				e.open[g] = r
			}
		}
	}
	if n := len(v.Frames); n > 0 && len(e.seenEv) > 256 { // frames older than the tail cannot come back
		for ev := range e.seenEv {
			if ev.T < v.Frames[n-1].T-200 {
				delete(e.seenEv, ev)
			}
		}
	}
	if e.dirty && now-e.lastSave >= flagSaveEvery {
		e.save(now)
	}
	return b.d
}

// jobCap is how long a run may stay open: a start whose stop was missed (a collector restart, a gap longer than the
// tail, a sleep) must not live forever or be learned as a huge run.
func (e *flagEval) jobCap(g string) int64 {
	if r := e.runs[g]; len(r) >= flagJobMinRuns {
		return max(86400, 20*jobMedian(r))
	}
	return 86400
}

func (e *flagEval) event(d *serverData, ev serverEvent) {
	switch ev.Kind {
	case "sleep-resume", "collector-start": // a run across either lost its stop, or will: drop them without learning
		if ev.Kind == "sleep-resume" {
			e.resume = max(e.resume, ev.T)
		}
		clear(e.open)
	case "task-start": // a start for an open group replaces the old one; the old run is not learned
		e.open[ev.Text] = openRun{start: ev.T}
	case "task-stop":
		r, ok := e.open[ev.Text]
		delete(e.open, ev.Text)
		net, known := lastVal(d, "win.net.internet")
		if ok && !r.offline && ev.T > r.start && ev.T-r.start <= e.jobCap(ev.Text) && (!known || net != 0) {
			l := append(e.runs[ev.Text], ev.T-r.start)
			e.runs[ev.Text], e.dirty = l[max(0, len(l)-flagMaxRuns):], true
		}
	}
}

func (e *flagEval) save(now int64) {
	if settingsReadOnly || e.path == "" { // a -shot run shares the live window's file; no path: not kept
		e.dirty = false
		return
	}
	b, err := json.Marshal(e.runs)
	if err == nil {
		err = writeAtomic(e.path, b)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "flags: %s not saved (%v)\n", e.path, err)
	}
	e.dirty, e.lastSave = false, now // a failed save is retried a minute later, not every second
}

// flagThrSpec: how an id's threshold reads, with its default values. lowerWorse: the flag is "below this";
// max is the largest sensible value; crit: the id has a Critical level; hyst is the clearing margin.
type flagThrSpec struct {
	lowerWorse bool
	max        float64
	crit       bool
	warn, cr   float64
	hyst       float64
}

var flagThr = map[string]flagThrSpec{
	"commit":    {false, 100, true, 80, 90, 2},
	"disk":      {true, 100, true, 10, 5, 2},
	"mount":     {true, 100, true, 10, 5, 2},
	"space":     {true, 100, true, 10, 5, 2},
	"root":      {true, 10000, true, 10, 5, 1},    // GB free
	"collector": {false, 86400, true, 60, 600, 0}, // seconds not live
	"job":       {false, 1000, false, 3, 0, 0},    // times the median
}

// flagBases are the ids a setting may name (before the first dot).
var flagBases = []string{"commit", "hardfaults", "disk", "collector", "throttle", "job", "offline", "mount", "space", "root"}

func flagBase(id string) string { b, _, _ := strings.Cut(id, "."); return b }

// flagPick is the setting for id, or for its base ("disk.D" -> "disk"), or def.
func flagPick(m map[string]float64, id string, def float64) float64 {
	if v, ok := m[id]; ok {
		return v
	}
	if v, ok := m[flagBase(id)]; ok {
		return v
	}
	return def
}

func (s flagSettings) off(id string) bool {
	for _, o := range s.Off {
		if id == o || strings.HasPrefix(id, o+".") {
			return true
		}
	}
	return false
}

// Direction: a usage flag (commit, collector seconds, job multiple) raises at val >= its threshold; a free-space flag
// (disk, mount, space, root) raises at val <= it. Both keep their level until val is hyst past the threshold on the safe side.
// flagLevelOf judges val with hysteresis: a raised level is kept until val is hyst past its threshold on the safe side.
func flagLevelOf(val float64, sp flagThrSpec, warn, crit float64, cur flagLevel) flagLevel {
	past := func(thr float64, stay bool) bool {
		if sp.lowerWorse {
			if stay {
				thr += sp.hyst
			}
			return val <= thr
		}
		if stay {
			thr -= sp.hyst
		}
		return val >= thr
	}
	switch {
	case sp.crit && past(crit, cur == flagCrit):
		return flagCrit
	case past(warn, cur >= flagWarn):
		return flagWarn
	}
	return flagNone
}

// judge levels val for id by the settings' thresholds.
func (e *flagEval) judge(id string, val float64, s flagSettings) flagLevel {
	sp := flagThr[flagBase(id)]
	cur := flagNone
	if st, ok := e.state[id]; ok {
		cur = st.lv
	}
	return flagLevelOf(val, sp, flagPick(s.Warn, id, sp.warn), flagPick(s.Crit, id, sp.cr), cur)
}

type spaceRead struct {
	raw flagRaw
	at  int64
}

// carry keeps a raised low-disk flag up for flagCarry seconds while the free space is unknown: a read that waits, or a
// collector restart, is not a disk with room again.
func (e *flagEval) carry(rs []flagRaw, now int64) []flagRaw {
	for _, r := range rs {
		if b := flagBase(r.id); b == "disk" || b == "root" {
			e.space[r.id] = spaceRead{r, now}
		}
	}
	for id, l := range e.space {
		st, raised := e.state[id]
		switch {
		case slices.ContainsFunc(rs, func(r flagRaw) bool { return r.id == id }):
		case now-l.at > flagCarry:
			delete(e.space, id)
		case raised:
			l.raw.lv = st.lv
			rs = append(rs, l.raw)
		}
	}
	return rs
}

// settle turns the second's verdicts into the raised flags: off ids are dropped, a level above the raised one waits out
// its hold, a lower one applies at once, and an id with no verdict is cleared.
func (e *flagEval) settle(host string, rs []flagRaw, now int64, s flagSettings) []redFlag {
	var out []redFlag
	live := map[string]bool{}
	for _, r := range e.carry(rs, now) {
		if r.lv == flagNone || s.off(r.id) {
			continue
		}
		live[r.id] = true
		st, raised := e.state[r.id]
		switch {
		case raised && r.lv == st.lv:
			delete(e.cand, r.id)
		case raised && r.lv < st.lv:
			st = flagState{r.lv, now}
			delete(e.cand, r.id)
		default:
			c, waiting := e.cand[r.id]
			if !waiting || c.lv != r.lv {
				c = flagState{r.lv, now}
				e.cand[r.id] = c
			}
			if r.nohold || now-c.since >= flagHoldSec {
				st, raised = flagState{r.lv, now}, true
				delete(e.cand, r.id)
			}
		}
		if !raised {
			continue
		}
		e.state[r.id] = st
		out = append(out, redFlag{ID: r.id, Host: host, Level: st.lv, Since: st.since, What: r.what, Act: r.act}.withThreshold(s))
	}
	for id := range e.state {
		if !live[id] {
			delete(e.state, id)
		}
	}
	for id := range e.cand {
		if !live[id] {
			delete(e.cand, id)
		}
	}
	slices.SortFunc(out, func(a, b redFlag) int {
		if a.Level != b.Level {
			return int(b.Level - a.Level)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// withThreshold fills the threshold that applies to the flag's level, from the same settings the evaluator judged by.
func (f redFlag) withThreshold(s flagSettings) redFlag {
	sp, ok := flagThr[flagBase(f.ID)]
	if !ok {
		return f
	}
	switch {
	case f.Level == flagCrit && sp.crit:
		f.Threshold, f.HasThr = flagPick(s.Crit, f.ID, sp.cr), true
	case f.Level == flagWarn:
		f.Threshold, f.HasThr = flagPick(s.Warn, f.ID, sp.warn), true
	}
	return f
}

// blind reports whether the last evaluation could not show a flag the data still holds: the stream is down (only the
// collector verdict is listed) or flags are held back after a sleep-resume. Absence must not count toward a clear then.
func (e *flagEval) blind(now int64) bool {
	return e.notLive != 0 || e.resume > 0 && now < e.resume+flagResumeSec
}

// quiet reports whether flags are held back: for flagResumeSec after a sleep-resume event, and it forgets what was raised.
func (e *flagEval) quiet(now int64) bool {
	if e.resume > 0 && now < e.resume+flagResumeSec {
		clear(e.state)
		clear(e.cand)
		return true
	}
	return false
}

// collector: the stream not live for longer than the thresholds (seconds). down is false while the stream is live.
func (e *flagEval) collector(v ServerView, now int64, s flagSettings, act string) (r flagRaw, down bool) {
	// connecting and backfilling are not down: a backfill from the server can take over a minute
	if !strings.HasPrefix(v.State, "collector ") && !strings.HasPrefix(v.State, "unreachable") && !strings.HasPrefix(v.State, "no key") {
		e.notLive = 0
		return flagRaw{}, false
	}
	if e.notLive == 0 {
		e.notLive = now
	}
	dur := now - e.notLive
	// ">" on whole seconds: dur > t is dur-1 >= t
	return flagRaw{id: "collector", lv: e.judge("collector", float64(dur-1), s), nohold: true, act: act,
		what: fmt.Sprintf("stream not live for %d min %d s (%s)", dur/60, dur%60, v.State)}, true
}

const (
	actMemory = "This computer > Memory view: find who holds the memory, then close it"
	actDisk   = "This computer > Disk view: who is writing; free space on the drive"
)

// local evaluates this computer's flags for v (the newest frames, oldest first) at unix second now. A stream that is not
// live yields only the collector flag: the series would be stale.
func (e *flagEval) local(v ServerView, now int64, s flagSettings) []redFlag {
	d := e.feed(v, now)
	if e.quiet(now) {
		return nil
	}
	var rs []flagRaw
	if c, down := e.collector(v, now, s, "This computer's tab shows the stream state; if it stays down, start the collector task: "+localStartCmd); down {
		return e.settle(tabLocal, append(rs, c), now, s)
	}
	pct := math.NaN()
	if u, ok := lastVal(d, "win.commit.used"); ok {
		if l, ok := lastVal(d, "win.commit.limit"); ok && l > 0 {
			pct = 100 * u / l
		}
	}
	if !math.IsNaN(pct) {
		rs = append(rs, flagRaw{id: "commit", lv: e.judge("commit", pct, s), act: actMemory,
			what: fmt.Sprintf("commit %.0f %% of limit (RAM + page file)", pct)})
	}
	if lv, why := memPressurePart(d); lv != memOK { // the chart note shares this judgement; commit is judged above
		rs = append(rs, flagRaw{id: "hardfaults", lv: flagWarn, act: actMemory, what: strings.TrimPrefix(why, "▲ ")})
	}
	if th, known := cpuThrottled(d); known && th {
		rs = append(rs, flagRaw{id: "throttle.cpu", lv: flagWarn, what: "CPU is throttled (a thermal zone's passive limit or a throttle reason)",
			act: "This computer > CPU view: temperature and clock"})
	}
	var gpuWhy []string
	n := len(d.Ts)
	for name, c := range d.Series {
		switch {
		case strings.HasPrefix(name, "win.drive.") && strings.HasSuffix(name, ".free"):
			p := strings.TrimSuffix(name, "free")
			free, ok1 := lastVal(d, name)
			total, ok2 := lastVal(d, p+"total")
			if ok1 && ok2 && total > 0 {
				l := strings.ToUpper(strings.TrimSuffix(strings.TrimPrefix(p, "win.drive."), "."))
				id := "disk." + l
				rs = append(rs, flagRaw{id: id, lv: e.judge(id, 100*free/total, s), act: actDisk,
					what: fmt.Sprintf("drive %s: %.0f %% free (%.0f GB of %.0f GB)", l, 100*free/total, free/1e9, total/1e9)})
			}
		case strings.HasPrefix(name, "gpu.") && strings.Contains(name, ".throttle.") && len(c.Mean) == n && n > 0:
			i := strings.LastIndex(name, ".throttle.")
			if r := name[i+len(".throttle."):]; r != "idle" && r != "display_clocks" && c.Mean[n-1] > 0 {
				gpuWhy = append(gpuWhy, name[len("gpu."):i]+" "+r)
			}
		}
	}
	if len(gpuWhy) > 0 {
		slices.Sort(gpuWhy)
		rs = append(rs, flagRaw{id: "throttle.gpu", lv: flagWarn, what: "GPU throttled: " + strings.Join(gpuWhy, ", "),
			act: "This computer > GPU view: temperature, power and clock"})
	}
	offline := false
	if x, ok := lastVal(d, "win.net.internet"); ok && x == 0 {
		offline = true
		rs = append(rs, flagRaw{id: "offline", lv: flagInfo, what: "no internet; job flags are paused", act: "Network tab: adapter and router state"})
	}
	if !offline { // a job that waits on the network is not stuck by itself
		for g, o := range e.open {
			r := e.runs[g]
			if now-o.start > e.jobCap(g) {
				delete(e.open, g)
				continue
			}
			if len(r) < flagJobMinRuns || o.offline || now < e.offlineAt+flagOnlineSec {
				continue
			}
			med := jobMedian(r)
			dur, mult := now-o.start, flagPick(s.Warn, "job."+g, flagThr["job"].warn)
			if dur > flagJobMinSec && float64(dur) > mult*float64(med) {
				rs = append(rs, flagRaw{id: "job." + g, lv: flagWarn, act: "This computer > Processes view: the group " + g,
					what: fmt.Sprintf("job %s running %d min, %.1fx its median of %d min", g, dur/60, float64(dur)/float64(med), med/60)})
			}
		}
	}
	return e.settle(tabLocal, rs, now, s)
}

func jobMedian(r []int64) int64 {
	c := slices.Clone(r)
	slices.Sort(c)
	return c[len(c)/2]
}

// remote evaluates the remote's flags the same way.
func (e *flagEval) remote(v ServerView, now int64, s flagSettings) []redFlag {
	d := e.feed(v, now)
	if e.quiet(now) {
		return nil
	}
	var rs []flagRaw
	if c, down := e.collector(v, now, s, remoteCfg.label()+"'s tab shows the stream state; check the collector service on the host"); down {
		return e.settle(tabRemote, append(rs, c), now, s)
	}
	for _, b := range []string{"mount", "space"} {
		what := map[string]string{"mount": "mounted storage", "space": "storage in the space file"}[b]
		total, ok := lastVal(d, "probe."+b+"_total")
		if !ok || total <= 0 { // the host does not report this probe
			continue
		}
		free, _ := lastVal(d, "probe."+b+"_free") // the series is left out when free is 0
		rs = append(rs, flagRaw{id: b, lv: e.judge(b, 100*free/total, s), act: remoteCfg.label() + " > Charts view: Remote storage, its free space over time",
			what: fmt.Sprintf("%s %.0f %% free (%.0f GB of %.0f GB)", what, 100*free/total, free/1e9, total/1e9)})
	}
	if free, ok := lastVal(d, "host.root.free"); ok {
		rs = append(rs, flagRaw{id: "root", lv: e.judge("root", free/1e9, s), act: remoteCfg.label() + " > Commands view: folder sizes and the cleanups",
			what: fmt.Sprintf("root filesystem %.1f GB free", free/1e9)})
	}
	return e.settle(tabRemote, rs, now, s)
}

// validFlagSettings returns a copy with every bad value dropped (it then falls back to the default) and one note per
// dropped value. A warn/crit pair that contradicts each other (warn past crit, counting the default for an unset side)
// drops both overrides of that id with one note.
func validFlagSettings(s flagSettings) (flagSettings, []string) {
	var out flagSettings
	var notes []string
	// a drive letter is upper case in the flag id: "disk.d" means "disk.D"
	norm := func(id string) string {
		if b, rest, ok := strings.Cut(id, "."); ok && b == "disk" {
			return b + "." + strings.ToUpper(rest)
		}
		return id
	}
	s.Off = slices.Clone(s.Off)
	for i, o := range s.Off {
		s.Off[i] = norm(o)
	}
	rekey := func(m map[string]float64) map[string]float64 {
		o := map[string]float64{}
		for k, v := range m {
			o[norm(k)] = v
		}
		return o
	}
	s.Warn, s.Crit = rekey(s.Warn), rekey(s.Crit)
	nt := map[string]string{}
	for k, v := range s.Notify {
		nt[norm(k)] = v
	}
	s.Notify = nt
	known := func(id string) bool { return slices.Contains(flagBases, flagBase(id)) }
	for _, o := range s.Off {
		if known(o) {
			out.Off = append(out.Off, o)
		} else {
			notes = append(notes, fmt.Sprintf("flags.off: unknown id %q dropped", o))
		}
	}
	thr := func(field string, in map[string]float64, isCrit bool) map[string]float64 {
		var m map[string]float64
		for _, id := range sortedKeys(in) {
			v, sp := in[id], flagThr[flagBase(id)]
			switch {
			case !known(id) || sp.max == 0:
				notes = append(notes, fmt.Sprintf("flags.%s: %q has no threshold, dropped", field, id))
			case isCrit && !sp.crit:
				notes = append(notes, fmt.Sprintf("flags.%s: %q has no critical level, dropped", field, id))
			case math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > sp.max:
				notes = append(notes, fmt.Sprintf("flags.%s: %q = %v must be above 0 and at most %v, dropped", field, id, v, sp.max))
			default:
				if m == nil {
					m = map[string]float64{}
				}
				m[id] = v
			}
		}
		return m
	}
	out.Warn, out.Crit = thr("warn", s.Warn, false), thr("crit", s.Crit, true)
	for _, id := range sortedKeys(out.Warn, out.Crit) {
		sp := flagThr[flagBase(id)]
		w, c := flagPick(out.Warn, id, sp.warn), flagPick(out.Crit, id, sp.cr)
		if !sp.crit || (sp.lowerWorse && w > c) || (!sp.lowerWorse && w < c) {
			continue
		}
		notes = append(notes, fmt.Sprintf("flags: %q warn %v and crit %v contradict each other, dropped", id, w, c))
		delete(out.Warn, id)
		delete(out.Crit, id)
	}
	for _, id := range sortedKeys(s.Notify) {
		v := s.Notify[id]
		if v == "telegram" { // the old name, still read
			v = "folder"
		}
		if !known(id) || (v != "folder" && v != "none") {
			notes = append(notes, fmt.Sprintf("flags.notify: %q = %q dropped (want a known id and folder or none)", id, v))
		} else {
			if out.Notify == nil {
				out.Notify = map[string]string{}
			}
			out.Notify[id] = v
		}
	}
	if q := s.Quiet; q != "" {
		var h1, m1, h2, m2 int
		n, err := fmt.Sscanf(q, "%d:%d-%d:%d", &h1, &m1, &h2, &m2)
		if err != nil || n != 4 || q != fmt.Sprintf("%02d:%02d-%02d:%02d", h1, m1, h2, m2) || min(h1, m1, h2, m2) < 0 || h1 > 23 || h2 > 23 || m1 > 59 || m2 > 59 {
			notes = append(notes, fmt.Sprintf("flags.quiet: %q is not HH:MM-HH:MM, dropped", q))
		} else {
			out.Quiet = q
		}
	}
	return out, notes
}

func sortedKeys[V any](ms ...map[string]V) []string {
	var ks []string
	for _, m := range ms {
		for k := range m {
			ks = append(ks, k)
		}
	}
	slices.Sort(ks)
	return slices.Compact(ks)
}
