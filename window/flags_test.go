package main

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// flagRig feeds one frame a second to a flagEval, the way the window will: the newest 90 frames and the second as now.
type flagRig struct {
	t      *testing.T
	e      *flagEval
	s      flagSettings
	local  bool
	state  string
	frames []serverFrame
	t0     int64
	skip   int64 // added to every later frame time: a gap in the stream
}

func newFlagRig(t *testing.T, local bool) *flagRig {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	return &flagRig{t: t, e: newFlagEval(jobRunsPath()), local: local, state: "live", t0: 1_800_000_000}
}

// base is a healthy frame: commit at 50 %, internet up, a remote with 100 GB free on /.
func (r *flagRig) base(i int) serverFrame {
	f := serverFrame{Seq: uint64(i + 1), T: r.t0 + int64(i) + r.skip}
	f.Host.NCPU = 8
	f.Host.Mem.Used, f.Host.Mem.Available = 10<<30, 20<<30
	if r.local {
		conn := uint32(0x40)
		f.Win = &serverWin{SatState: "ok", OnAC: true, CommitUsed: 50 << 30, CommitLimit: 100 << 30, Connectivity: &conn}
	} else {
		f.Host.RootFree, f.Host.RootTotal = 100e9, 200e9
	}
	return f
}

// step adds one frame shaped by mod and returns the flags at that second.
func (r *flagRig) step(mod func(f *serverFrame, sec int)) []redFlag {
	i := len(r.frames)
	f := r.base(i)
	if mod != nil {
		mod(&f, i)
	}
	r.frames = append(r.frames, f)
	v := ServerView{Frames: r.frames[max(0, len(r.frames)-90):], State: r.state, AgeSec: 1}
	if r.local {
		return r.e.local(v, f.T, r.s)
	}
	return r.e.remote(v, f.T, r.s)
}

// run steps secs times; first maps a flag id to the first second it showed up, and last is the final second's flags.
func (r *flagRig) run(secs int, mod func(f *serverFrame, sec int)) (first map[string]int, last []redFlag) {
	first = map[string]int{}
	for range secs {
		last = r.step(mod)
		for _, f := range last {
			if _, ok := first[f.ID]; !ok {
				first[f.ID] = len(r.frames) - 1
			}
		}
	}
	return first, last
}

func findFlag(fl []redFlag, id string) *redFlag {
	for i := range fl {
		if fl[i].ID == id {
			return &fl[i]
		}
	}
	return nil
}

func commitPct(p float64) func(f *serverFrame, sec int) {
	return func(f *serverFrame, sec int) { f.Win.CommitUsed = uint64(p * float64(f.Win.CommitLimit) / 100) }
}

func TestFlagCommit(t *testing.T) {
	for _, c := range []struct {
		pct  float64
		want flagLevel // flagNone: no flag
	}{{79, flagNone}, {85, flagWarn}, {95, flagCrit}} {
		r := newFlagRig(t, true)
		first, last := r.run(100, commitPct(c.pct))
		f := findFlag(last, "commit")
		if c.want == flagNone {
			if f != nil {
				t.Errorf("%v %%: flag %+v", c.pct, *f)
			}
			continue
		}
		if f == nil || f.Level != c.want || f.Host != tabLocal || f.What == "" || f.Act == "" {
			t.Errorf("%v %%: %+v", c.pct, f)
			continue
		}
		if first["commit"] != 60 { // held 60 s on live frames: second 59 is the 59th second of the condition
			t.Errorf("%v %%: first raised at second %d, want 60", c.pct, first["commit"])
		}
		if f.Since != r.t0+60 {
			t.Errorf("Since = %d, want %d", f.Since-r.t0, 60)
		}
		if strings.Contains(f.What, "/") && strings.ContainsAny(f.What, `\`) {
			t.Errorf("what: %q", f.What)
		}
	}
}

func TestFlagHysteresis(t *testing.T) {
	r := newFlagRig(t, true)
	r.run(70, commitPct(81))
	if _, last := r.run(30, commitPct(79.5)); findFlag(last, "commit") == nil || findFlag(last, "commit").Level != flagWarn {
		t.Fatalf("81 -> 79.5 must keep the Warning: %+v", last)
	}
	if _, last := r.run(1, commitPct(77.9)); findFlag(last, "commit") != nil {
		t.Fatalf("below 78 must clear: %+v", last)
	}
	// a Critical steps down to Warning at once (88 is under crit-2), without a new hold
	r = newFlagRig(t, true)
	r.run(70, commitPct(95))
	if _, last := r.run(1, commitPct(85)); findFlag(last, "commit").Level != flagWarn {
		t.Fatalf("95 -> 85: %+v", last)
	}
}

func TestFlagHardfaults(t *testing.T) {
	r := newFlagRig(t, true)
	pressure := func(f *serverFrame, sec int) {
		f.Win.HardFaults = 500
		f.Host.Mem.Used, f.Host.Mem.Available = 29<<30, 1<<30 // 3 % available
	}
	if first, last := r.run(120, pressure); first["hardfaults"] == 0 || findFlag(last, "hardfaults") == nil || findFlag(last, "hardfaults").Level != flagWarn {
		t.Fatalf("pressure: first %v, %+v", first, last)
	}
	r = newFlagRig(t, true)
	if _, last := r.run(120, func(f *serverFrame, sec int) { f.Win.HardFaults = 500 }); findFlag(last, "hardfaults") != nil {
		t.Fatalf("plenty of RAM: %+v", last)
	}
}

func TestFlagDisk(t *testing.T) {
	drives := func(dFree uint64) func(f *serverFrame, sec int) {
		return func(f *serverFrame, sec int) {
			f.Win.Drives = []serverDrive{{Root: `C:\`, Free: 50e9, Total: 100e9}, {Root: `D:\`, Free: dFree, Total: 100e9}, {Root: `E:\`, State: "unavailable: x"}}
		}
	}
	for _, c := range []struct {
		free uint64
		want flagLevel
	}{{11e9, flagNone}, {8e9, flagWarn}, {4e9, flagCrit}} {
		r := newFlagRig(t, true)
		_, last := r.run(100, drives(c.free))
		f := findFlag(last, "disk.D")
		if (f == nil) != (c.want == flagNone) || (f != nil && f.Level != c.want) || findFlag(last, "disk.C") != nil || findFlag(last, "disk.E") != nil {
			t.Errorf("D: %d GB free: %+v", c.free/1e9, last)
		}
	}
	r := newFlagRig(t, true)
	r.s = flagSettings{Warn: map[string]float64{"disk": 20}}
	if _, last := r.run(100, drives(15e9)); findFlag(last, "disk.D") == nil {
		t.Errorf("warn override 20 %%: %+v", last)
	}
	r = newFlagRig(t, true)
	r.s = flagSettings{Off: []string{"disk"}}
	if _, last := r.run(100, drives(1e9)); len(last) != 0 {
		t.Errorf("off: %+v", last)
	}
}

func TestFlagCollector(t *testing.T) {
	for _, local := range []bool{true, false} {
		r := newFlagRig(t, local)
		r.state = "unreachable since 12:00"
		host := map[bool]string{true: tabLocal, false: tabRemote}[local]
		first, last := r.run(700, nil)
		if first["collector"] != 61 { // not live for 61 s: "> 60 s"
			t.Errorf("%s: first at %d, want 61", host, first["collector"])
		}
		if f := findFlag(last, "collector"); f == nil || f.Level != flagCrit || f.Host != host || len(last) != 1 {
			t.Errorf("%s after 700 s: %+v", host, last)
		}
		r.state = "live"
		if _, last := r.run(1, nil); len(last) != 0 {
			t.Errorf("%s live again: %+v", host, last)
		}
	}
	// A stream that is still connecting or backfilling is not down
	for _, st := range []string{"connecting", "backfilling 40 min", "stopped"} {
		if last := newFlagRig(t, true).runWith(st, 300); len(last) != 0 {
			t.Errorf("%q: %+v", st, last)
		}
	}
	for _, st := range []string{"collector down since 12:00", "collector unreachable since 12:00 (x)", "no key: x"} {
		if f := findFlag(newFlagRig(t, true).runWith(st, 62), "collector"); f == nil || f.Level != flagWarn {
			t.Errorf("%q: %+v", st, f)
		}
	}
}

func (r *flagRig) runWith(state string, secs int) []redFlag {
	r.state = state
	_, last := r.run(secs, nil)
	return last
}

func TestFlagThrottleCPU(t *testing.T) {
	r := newFlagRig(t, true)
	_, last := r.run(100, func(f *serverFrame, sec int) {
		f.Win.Zones = []serverZone{{Name: `\_TZ.TZ00`, TempC: 90, PassivePct: 60}}
	})
	if f := findFlag(last, "throttle.cpu"); f == nil || f.Level != flagWarn {
		t.Errorf("passive 60: %+v", last)
	}
	r = newFlagRig(t, true)
	_, last = r.run(100, func(f *serverFrame, sec int) {
		f.Win.Zones = []serverZone{{Name: `\_TZ.TZ00`, TempC: 50, PassivePct: 100}}
	})
	if len(last) != 0 {
		t.Errorf("passive 100: %+v", last)
	}
}

func gpuThrottle(mask uint64) func(f *serverFrame, sec int) {
	return func(f *serverFrame, sec int) {
		st := 2
		x := 50.0
		f.Win.GPU = []serverGPU{{Key: "nvidia", Name: "Some GPU", LUID: "0x0_0x1", TempC: &x, PState: &st, Throttle: mask}}
	}
}

func TestGPUBenignOnly(t *testing.T) {
	r := newFlagRig(t, true)
	if _, last := r.run(100, gpuThrottle(0x101)); len(last) != 0 {
		t.Fatalf("idle + display_clocks must not flag: %+v", last)
	}
	r = newFlagRig(t, true)
	_, last := r.run(100, gpuThrottle(0x101|0x4)) // plus sw_power_cap
	if f := findFlag(last, "throttle.gpu"); f == nil || f.Level != flagWarn || !strings.Contains(f.What, "sw_power_cap") || strings.Contains(f.What, "idle") {
		t.Fatalf("%+v", last)
	}
}

// jobFrames starts the group "Sample Group" at the first second.
func jobStart(f *serverFrame, sec int) {
	if sec == 0 {
		f.Events = []serverEvent{{T: f.T, Kind: "task-start", Text: "Sample Group"}}
	}
}

func TestFlagJob(t *testing.T) {
	r := newFlagRig(t, true)
	r.e.runs["Sample Group"] = []int64{100, 100, 100}
	first, last := r.run(500, jobStart)
	if first["job.Sample Group"] != 301+60 { // over 5 min and over 3x the median, then held 60 s
		t.Errorf("first at %d, want 361: %+v", first["job.Sample Group"], last)
	}
	if f := findFlag(last, "job.Sample Group"); f == nil || f.Level != flagWarn || strings.Contains(f.What, "task-start") {
		t.Errorf("%+v", last)
	}
	// only two runs known: no judgement
	r = newFlagRig(t, true)
	r.e.runs["Sample Group"] = []int64{10, 10}
	if _, last := r.run(500, jobStart); len(last) != 0 {
		t.Errorf("2 runs: %+v", last)
	}
	// within 3x the median
	r = newFlagRig(t, true)
	r.e.runs["Sample Group"] = []int64{200, 200, 200}
	if _, last := r.run(500, jobStart); len(last) != 0 {
		t.Errorf("500 s of 3 x 200: %+v", last)
	}
	// a stop ends it
	r = newFlagRig(t, true)
	r.e.runs["Sample Group"] = []int64{10, 10, 10}
	r.run(400, jobStart)
	if _, last := r.run(1, func(f *serverFrame, sec int) {
		f.Events = []serverEvent{{T: f.T, Kind: "task-stop", Text: "Sample Group"}}
	}); len(last) != 0 {
		t.Errorf("after stop: %+v", last)
	}
}

func TestJobFlagsSuppressedOffline(t *testing.T) {
	r := newFlagRig(t, true)
	r.e.runs["Sample Group"] = []int64{30, 30, 30}
	_, last := r.run(700, func(f *serverFrame, sec int) {
		jobStart(f, sec)
		off := uint32(0)
		f.Win.Connectivity = &off
	})
	if len(last) != 1 || last[0].ID != "offline" || last[0].Level != flagInfo {
		t.Fatalf("a job at 10x its median while offline: %+v", last)
	}
}

func TestFlagsHoldAfterResume(t *testing.T) {
	r := newFlagRig(t, true)
	const at = 10
	var shown []int
	for sec := range 260 {
		last := r.step(func(f *serverFrame, s int) {
			commitPct(95)(f, s)
			if s == at {
				f.Events = []serverEvent{{T: f.T, Kind: "sleep-resume", Text: "resumed"}}
			}
		})
		if len(last) != 0 {
			shown = append(shown, sec)
		}
	}
	if len(shown) == 0 || shown[0] < at+120 {
		t.Fatalf("flags at seconds %v, none allowed before %d", shown[:min(3, len(shown))], at+120)
	}
	if shown[0] != at+120+60 { // quiet for 120 s, then the hold
		t.Errorf("first flag at %d, want %d", shown[0], at+180)
	}
}

func TestNoStorageNoStorageFlag(t *testing.T) {
	r := newFlagRig(t, false)
	if _, last := r.run(100, nil); len(last) != 0 {
		t.Fatalf("a host without storage: %+v", last)
	}
	r = newFlagRig(t, false)
	_, last := r.run(100, func(f *serverFrame, sec int) { f.Probes.MountTotal, f.Probes.MountFree = 1000e9, 80e9 })
	if f := findFlag(last, "mount"); f == nil || f.Level != flagWarn || findFlag(last, "space") != nil || len(last) != 1 {
		t.Fatalf("mount 8 %% free: %+v", last)
	}
	if a := findFlag(last, "mount").Act; !strings.HasSuffix(a, " > Charts view: Remote storage, its free space over time") {
		t.Errorf("mount's action %q", a)
	}
	r = newFlagRig(t, false)
	_, last = r.run(100, func(f *serverFrame, sec int) { f.Probes.SpaceTotal = 1000e9 }) // free 0 is left out of the series
	if f := findFlag(last, "space"); f == nil || f.Level != flagCrit {
		t.Fatalf("space full: %+v", last)
	}
}

func TestFlagServerRoot(t *testing.T) {
	for _, c := range []struct {
		free uint64
		want flagLevel
	}{{20e9, flagNone}, {7e9, flagWarn}, {3e9, flagCrit}} {
		r := newFlagRig(t, false)
		_, last := r.run(100, func(f *serverFrame, sec int) { f.Host.RootFree = c.free })
		f := findFlag(last, "root")
		if (f == nil) != (c.want == flagNone) || (f != nil && (f.Level != c.want || f.Host != tabRemote)) {
			t.Errorf("%d GB: %+v", c.free/1e9, last)
		}
	}
}

// Unknown free space neither raises a low-disk flag nor clears one within a minute.
func TestDiskFlagCarriedThroughUnknown(t *testing.T) {
	drive := func(free, total uint64) func(*serverFrame, int) {
		return func(f *serverFrame, _ int) {
			d := serverDrive{Root: `D:\`, Free: free, Total: total}
			if total == 0 {
				d.State = "pending"
			}
			f.Win.Drives = []serverDrive{d}
		}
	}
	root := func(free, total uint64) func(*serverFrame, int) {
		return func(f *serverFrame, _ int) { f.Host.RootFree, f.Host.RootTotal = free, total }
	}
	for _, c := range []struct {
		id    string
		local bool
		mod   func(free, total uint64) func(*serverFrame, int)
	}{{"disk.D", true, drive}, {"root", false, root}} {
		r := newFlagRig(t, c.local)
		if _, last := r.run(100, c.mod(0, 0)); findFlag(last, c.id) != nil {
			t.Errorf("%s: raised on an unknown reading: %+v", c.id, last)
		}
		if _, last := r.run(100, c.mod(3e9, 100e9)); findFlag(last, c.id) == nil {
			t.Fatalf("%s: not raised at 3 GB", c.id)
		}
		if _, last := r.run(flagCarry, c.mod(0, 0)); findFlag(last, c.id) == nil {
			t.Errorf("%s: cleared within %d s of an unknown reading", c.id, flagCarry)
		}
		if _, last := r.run(1, c.mod(0, 0)); findFlag(last, c.id) != nil {
			t.Errorf("%s: still up after %d s", c.id, flagCarry+1)
		}
		r.run(100, c.mod(3e9, 100e9))
		now := r.frames[len(r.frames)-1].T
		if again := r.e.settle(tabLocal, nil, now, r.s); findFlag(again, c.id) == nil {
			t.Errorf("%s: a second look within the second, or a collector restart, cleared it", c.id)
		}
		if _, last := r.run(1, c.mod(90e9, 100e9)); findFlag(last, c.id) != nil {
			t.Errorf("%s: a good reading did not clear it", c.id)
		}
	}
}

// The local client hands the flags compacted frames: the same verdicts must come out of the series.
func TestFlagsOnCompactedFrames(t *testing.T) {
	r := newFlagRig(t, true)
	c := newLapCompactor()
	var v ServerView
	var last []redFlag
	for i := range 100 {
		f := realLapFrame(i, 10)
		f.T = r.t0 + int64(i)
		f.Win.CommitUsed = 38 << 30 // 95 % of 40 GiB
		v.Frames = append(v.Frames, c.compact(f))
		v.Names, v.State = c.names, "live"
		last = r.e.local(ServerView{Frames: v.Frames[max(0, len(v.Frames)-90):], Names: v.Names, State: "live"}, f.T, r.s)
	}
	if f := findFlag(last, "commit"); f == nil || f.Level != flagCrit {
		t.Fatalf("%+v", last)
	}
}

// This computer's collector-down flag carries the command that starts the task (PowerShell 7, elevated); the remote's names
// the view to look at.
func TestCollectorDownActs(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	v := ServerView{State: "collector stopped"}
	e := newFlagEval("")
	e.local(v, 1000, flagSettings{})
	f := findFlag(e.local(v, 1062, flagSettings{}), "collector")
	if f == nil || !strings.Contains(f.Act, localStartCmd) || !strings.Contains(f.Act, "Start-ScheduledTask") ||
		!strings.Contains(f.Act, "PowerShell 7, run as administrator") {
		t.Fatalf("local collector flag %+v", f)
	}
	e = newFlagEval("")
	e.remote(v, 1000, flagSettings{})
	if f := findFlag(e.remote(v, 1062, flagSettings{}), "collector"); f == nil || !strings.Contains(f.Act, remoteCfg.label()+"'s tab shows") {
		t.Fatalf("remote collector flag %+v", f)
	}
}

// An evaluator with no path (the remote's) never writes a job-runs file.
func TestFlagEvalNoPathNoFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", dir)
	e := newFlagEval("")
	e.runs["Sample Group"], e.dirty = []int64{60, 70, 80}, true
	errf, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = errf
	e.save(100)
	os.Stderr = old
	b, _ := os.ReadFile(errf.Name())
	errf.Close()
	if m, _ := filepath.Glob(filepath.Join(dir, "*", "*")); len(m) != 0 || e.dirty || len(b) != 0 {
		t.Fatalf("files %v, dirty %v, stderr %q", m, e.dirty, b)
	}
}

func TestFlagSettingsValidation(t *testing.T) {
	in := flagSettings{
		Off:    []string{"disk", "bogus"},
		Warn:   map[string]float64{"commit": 85, "hardfaults": 5, "disk": -1, "root": math.NaN(), "mount": 150, "job": 4, "collector": 30},
		Crit:   map[string]float64{"commit": 70, "disk": 3, "job": 5, "nope": 1, "space": math.Inf(1), "root": 4},
		Notify: map[string]string{"commit": "telegram", "disk": "sms", "x": "none"},
		Quiet:  "25:00-07:00",
	}
	got, notes := validFlagSettings(in)
	if len(got.Off) != 1 || got.Off[0] != "disk" {
		t.Errorf("off %v", got.Off)
	}
	if len(got.Warn) != 2 || got.Warn["job"] != 4 || got.Warn["collector"] != 30 {
		t.Errorf("warn %v", got.Warn)
	}
	if len(got.Crit) != 2 || got.Crit["disk"] != 3 || got.Crit["root"] != 4 { // commit 85 / 70 contradict: both reset
		t.Errorf("crit %v", got.Crit)
	}
	if len(got.Notify) != 1 || got.Notify["commit"] != "folder" || got.Quiet != "" { // "telegram": the old name of "folder"
		t.Errorf("notify %v quiet %q", got.Notify, got.Quiet)
	}
	// off bogus; warn hardfaults, disk -1, root NaN, mount 150; crit commit contradiction (one note), job, nope, space inf;
	// notify disk, x; quiet
	if len(notes) != 12 {
		t.Errorf("%d notes:\n%s", len(notes), strings.Join(notes, "\n"))
	}
	// a lower-is-worse pair is judged the other way round: disk warn 3 under crit 5 contradicts
	_, notes = validFlagSettings(flagSettings{Warn: map[string]float64{"disk": 3}})
	if len(notes) != 1 {
		t.Errorf("disk warn 3: %v", notes)
	}
	if ok, notes := validFlagSettings(flagSettings{Warn: map[string]float64{"disk": 15}, Crit: map[string]float64{"disk": 7}, Quiet: "23:00-07:00"}); len(notes) != 0 || ok.Quiet != "23:00-07:00" || ok.Warn["disk"] != 15 {
		t.Errorf("valid: %+v %v", ok, notes)
	}
}

func TestFlagSettingsLoad(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	os.MkdirAll(settingsPath()[:strings.LastIndex(settingsPath(), `\`)], 0o755)
	os.WriteFile(settingsPath(), []byte(`{"flags":{"warn":{"commit":-1,"disk":12},"off":["offline"]}}`), 0o644)
	errf, _ := os.CreateTemp(t.TempDir(), "stderr")
	old := os.Stderr
	os.Stderr = errf
	s := loadSettings()
	os.Stderr = old
	b, _ := os.ReadFile(errf.Name())
	errf.Close()
	if s.Flags.Warn["disk"] != 12 || len(s.Flags.Warn) != 1 || len(s.Flags.Off) != 1 || strings.Count(string(b), "\n") != 1 {
		t.Fatalf("%+v; stderr %q", s.Flags, b)
	}
}

func TestJobRunsPersist(t *testing.T) {
	r := newFlagRig(t, true)
	// 25 runs of 2 s each, then a quiet minute so the save (at most once a minute) happens after the last
	r.run(25*4+70, func(f *serverFrame, sec int) {
		switch {
		case sec < 100 && sec%4 == 0:
			f.Events = []serverEvent{{T: f.T, Kind: "task-start", Text: "Sample Group"}}
		case sec < 100 && sec%4 == 2:
			f.Events = []serverEvent{{T: f.T, Kind: "task-stop", Text: "Sample Group"}}
		}
	})
	e2 := newFlagEval(jobRunsPath())
	if got := e2.runs["Sample Group"]; len(got) != 20 || got[0] != 2 || got[19] != 2 {
		t.Fatalf("reloaded %v", got)
	}
	// a corrupt file starts empty, with one note
	os.WriteFile(jobRunsPath(), []byte(`{"Sample Group": [1,2`), 0o644)
	errf, _ := os.CreateTemp(t.TempDir(), "stderr")
	old := os.Stderr
	os.Stderr = errf
	e3 := newFlagEval(jobRunsPath())
	os.Stderr = old
	b, _ := os.ReadFile(errf.Name())
	errf.Close()
	if len(e3.runs) != 0 || strings.Count(string(b), "\n") != 1 || !strings.HasPrefix(string(b), "flags:") {
		t.Fatalf("runs %v, stderr %q", e3.runs, b)
	}
}

func TestFlagRunsNotLearnedOffline(t *testing.T) {
	r := newFlagRig(t, true)
	r.run(100, func(f *serverFrame, sec int) {
		off := uint32(0)
		f.Win.Connectivity = &off
		if sec == 10 {
			f.Events = []serverEvent{{T: f.T, Kind: "task-start", Text: "Sample Group"}}
		}
		if sec == 20 {
			f.Events = []serverEvent{{T: f.T, Kind: "task-stop", Text: "Sample Group"}}
		}
	})
	if len(r.e.runs["Sample Group"]) != 0 {
		t.Fatalf("%v", r.e.runs)
	}
}

// BenchmarkFlagEvalSecond: one second's evaluation (one new frame) on a 90-frame tail of the realistic local frame.
// Gate: at most 2 ms and 1 MiB a call.
func BenchmarkFlagEvalSecond(b *testing.B) {
	b.Setenv("LOCALAPPDATA", b.TempDir())
	c := newLapCompactor()
	const win = 2000
	frames := make([]serverFrame, win)
	for i := range frames {
		frames[i] = c.compact(realLapFrame(i%600, 60))
		frames[i].T = 1_800_000_000 + int64(i)
		frames[i].Events = nil
	}
	e := newFlagEval(jobRunsPath())
	var s flagSettings
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		k := i % (win - 90)
		if i > 0 && k == 0 { // wrap: shift the clock so frames stay newer than the builder's
			for j := range frames {
				frames[j].T += win
			}
		}
		e.local(ServerView{Frames: frames[k : k+90], Names: c.names, State: "live"}, frames[k+89].T, s)
	}
}

func TestFlagHardfaultsIndependentOfCommit(t *testing.T) {
	pressure := func(f *serverFrame, sec int) {
		commitPct(85)(f, sec)
		f.Win.HardFaults = 500
		f.Host.Mem.Used, f.Host.Mem.Available = 29<<30, 1<<30
	}
	for name, s := range map[string]flagSettings{
		"commit off":     {Off: []string{"commit"}},
		"commit raised":  {Warn: map[string]float64{"commit": 95}},
		"commit default": {},
		"commit at crit": {Crit: map[string]float64{"commit": 85}},
	} {
		r := newFlagRig(t, true)
		r.s = s
		_, last := r.run(130, pressure)
		if f := findFlag(last, "hardfaults"); f == nil || f.Level != flagWarn || !strings.Contains(f.What, "hard faults") {
			t.Errorf("%s: %+v", name, last)
		}
	}
}

// memStatus judges a 60 s mean: its commit note must never come out as a hardfaults flag.
func TestFlagHardfaultsNeverCommitLabel(t *testing.T) {
	r := newFlagRig(t, true)
	for sec := range 130 {
		last := r.step(func(f *serverFrame, s int) {
			if s < 100 || s%2 == 0 {
				commitPct(85)(f, s)
			} else {
				commitPct(70)(f, s)
			}
		})
		if f := findFlag(last, "hardfaults"); f != nil {
			t.Fatalf("second %d: %+v", sec, f)
		}
	}
}

// Usage flags raise at >= the threshold; free-space flags raise at <= it.
func TestFlagBoundaries(t *testing.T) {
	drive := func(free uint64) func(*serverFrame, int) {
		return func(f *serverFrame, sec int) { f.Win.Drives = []serverDrive{{Root: "D:\\", Free: free, Total: 100e9}} }
	}
	for _, c := range []struct {
		name  string
		local bool
		id    string
		mod   func(*serverFrame, int)
		want  flagLevel
	}{
		{"commit 80.0", true, "commit", commitPct(80), flagWarn},
		{"commit 90.0", true, "commit", commitPct(90), flagCrit},
		{"disk 10 %", true, "disk.D", drive(10e9), flagWarn},
		{"disk 5 %", true, "disk.D", drive(5e9), flagCrit},
		{"root 10 GB", false, "root", func(f *serverFrame, s int) { f.Host.RootFree = 10e9 }, flagWarn},
		{"root 5 GB", false, "root", func(f *serverFrame, s int) { f.Host.RootFree = 5e9 }, flagCrit},
	} {
		r := newFlagRig(t, c.local)
		_, last := r.run(100, c.mod)
		if f := findFlag(last, c.id); f == nil || f.Level != c.want {
			t.Errorf("%s: %+v", c.name, last)
		}
	}
	r := newFlagRig(t, true)
	r.run(70, commitPct(81))
	if _, last := r.run(30, commitPct(78)); findFlag(last, "commit") == nil {
		t.Errorf("78.0 must keep the Warning: %+v", last)
	}
}

func TestFlagDiskLetterCase(t *testing.T) {
	got, notes := validFlagSettings(flagSettings{Warn: map[string]float64{"disk.d": 20}, Crit: map[string]float64{"disk.d": 4}, Off: []string{"disk.e"}, Notify: map[string]string{"disk.f": "none"}})
	if len(notes) != 0 || got.Warn["disk.D"] != 20 || got.Crit["disk.D"] != 4 || len(got.Off) != 1 || got.Off[0] != "disk.E" || got.Notify["disk.F"] != "none" {
		t.Fatalf("%+v %v", got, notes)
	}
	r := newFlagRig(t, true)
	r.s = got
	_, last := r.run(100, func(f *serverFrame, sec int) { f.Win.Drives = []serverDrive{{Root: "D:\\", Free: 15e9, Total: 100e9}} })
	if findFlag(last, "disk.D") == nil {
		t.Fatalf("disk.d override not applied: %+v", last)
	}
}

func TestFlagStaleOpenRuns(t *testing.T) {
	const g = "Sample Group"
	seed := func(r *flagRig) { r.e.runs[g] = []int64{100, 100, 100} }
	stop := func(f *serverFrame, sec int) { f.Events = []serverEvent{{T: f.T, Kind: "task-stop", Text: g}} }
	// a sleep-resume or a collector restart drops the open run: no flag after it, and its stop teaches nothing
	for _, kind := range []string{"sleep-resume", "collector-start"} {
		r := newFlagRig(t, true)
		seed(r)
		r.run(20, jobStart)
		r.step(func(f *serverFrame, sec int) { f.Events = []serverEvent{{T: f.T, Kind: kind, Text: "x"}} })
		_, last := r.run(600, nil)
		if findFlag(last, "job."+g) != nil {
			t.Errorf("%s: %+v", kind, last)
		}
		r.step(stop)
		if got := r.e.runs[g]; len(got) != 3 {
			t.Errorf("%s: learned %v", kind, got)
		}
	}
	// a start for an open group replaces the start without learning the old run
	r := newFlagRig(t, true)
	seed(r)
	r.run(400, jobStart)
	r.step(func(f *serverFrame, sec int) { f.Events = []serverEvent{{T: f.T, Kind: "task-start", Text: g}} })
	if _, last := r.run(50, nil); findFlag(last, "job."+g) != nil {
		t.Errorf("restart: %+v", last)
	}
	r.step(stop)
	if got := r.e.runs[g]; len(got) != 4 || got[3] > 60 {
		t.Errorf("restart learned %v", got)
	}
	// a run older than max(24 h, 20x median) is dropped, not flagged and not learned
	r = newFlagRig(t, true)
	seed(r)
	r.run(10, jobStart)
	r.skip = 90000
	_, last := r.run(200, nil)
	if findFlag(last, "job."+g) != nil {
		t.Errorf("25 h run: %+v", last)
	}
	r.step(stop)
	if got := r.e.runs[g]; len(got) != 3 {
		t.Errorf("25 h run learned %v", got)
	}
}

func TestFlagOutageJobs(t *testing.T) {
	r := newFlagRig(t, true)
	groups := []string{"Group A", "Group B", "Group C"}
	for _, g := range groups {
		r.e.runs[g] = []int64{30, 30, 30}
	}
	offline := func(f *serverFrame, sec int) {
		off := uint32(0)
		f.Win.Connectivity = &off
	}
	events := func(kind string) func(*serverFrame, int) {
		return func(f *serverFrame, sec int) {
			for _, g := range groups {
				f.Events = append(f.Events, serverEvent{T: f.T, Kind: kind, Text: g})
			}
		}
	}
	r.run(100, func(f *serverFrame, sec int) {
		if sec == 0 {
			events("task-start")(f, sec)
		}
	})
	for sec := range 600 { // the outage
		for _, f := range r.step(offline) {
			if f.ID != "offline" {
				t.Fatalf("outage second %d: %+v", sec, f)
			}
		}
	}
	for sec := range 300 { // the five minutes after
		for _, f := range r.step(nil) {
			if strings.HasPrefix(f.ID, "job.") {
				t.Fatalf("after the outage, second %d: %+v", sec, f)
			}
		}
	}
	r.step(events("task-stop"))
	for _, g := range groups {
		if len(r.e.runs[g]) != 3 {
			t.Errorf("%s learned %v", g, r.e.runs[g])
		}
	}
}

// Two flagEvals fed 300 frames each stay within a budget of 2 MiB for its own additions.
func TestFlagEvalHeap(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	mk := func() ([]serverFrame, []string) {
		c := newLapCompactor()
		fs := make([]serverFrame, 300)
		for i := range fs {
			fs[i] = c.compact(realLapFrame(i, 60))
		}
		return fs, c.names
	}
	f1, n1 := mk()
	f2, n2 := mk()
	runtime.GC()
	runtime.GC() // the second finishes sweeping the first, so HeapAlloc holds live data only
	var a, z runtime.MemStats
	runtime.ReadMemStats(&a)
	e1, e2 := newFlagEval(jobRunsPath()), newFlagEval(jobRunsPath())
	for i := 89; i < 300; i++ {
		e1.local(ServerView{Frames: f1[i-89 : i+1], Names: n1, State: "live"}, f1[i].T, flagSettings{})
		e2.remote(ServerView{Frames: f2[i-89 : i+1], Names: n2, State: "live"}, f2[i].T, flagSettings{})
	}
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&z)
	runtime.KeepAlive(f1) // the frames stay live across the measurement: only the evaluators are counted
	runtime.KeepAlive(f2)
	runtime.KeepAlive(e1)
	runtime.KeepAlive(e2)
	mib := float64(int64(z.HeapAlloc)-int64(a.HeapAlloc)) / (1 << 20)
	t.Logf("two flagEvals, 300 frames: %.2f MiB live", mib)
	if mib >= 2 {
		t.Fatalf("%.2f MiB, want < 2", mib)
	}
}

// outageFrames: offline from second 50 up to (not including) second 70.
func outageMod(f *serverFrame, sec int) {
	if sec >= 50 && sec < 70 {
		off := uint32(0)
		f.Win.Connectivity = &off
	}
}

// A rebuild replays old offline frames: they must not mark a run that started after the internet came back.
func TestFlagRebuildKeepsLaterRunOnline(t *testing.T) {
	const g = "Sample Group"
	r := newFlagRig(t, true)
	r.e.runs[g] = []int64{100, 100, 100}
	r.run(80, func(f *serverFrame, sec int) {
		outageMod(f, sec)
		if sec == 80-1 {
			f.Events = []serverEvent{{T: f.T, Kind: "task-start", Text: g}}
		}
	})
	r.run(300, outageMod) // two or more rebuilds (past 120 points, again 120 later)
	if o := r.e.open[g]; o.offline {
		t.Fatal("the run started 10 s after the outage and was marked offline by a replay")
	}
	if want := r.t0 + 69; r.e.offlineAt != want {
		t.Errorf("offlineAt = %d, want %d (a replay must not move it)", r.e.offlineAt-r.t0, want-r.t0)
	}
	r.step(func(f *serverFrame, sec int) { f.Events = []serverEvent{{T: f.T, Kind: "task-stop", Text: g}} })
	if got := r.e.runs[g]; len(got) != 4 {
		t.Errorf("run not learned: %v", got)
	}
}

// A run that is not offline-marked still gets no job flag for 120 s after the internet returns.
func TestFlagJobPausedAfterOutage(t *testing.T) {
	const g = "Sample Group"
	r := newFlagRig(t, true)
	r.e.runs[g] = []int64{30, 30, 30}
	r.run(100, outageMod) // the outage ends at second 69
	r.e.open[g] = openRun{start: r.t0 - 1000}
	shown := -1
	for sec := range 200 {
		if findFlag(r.step(nil), "job."+g) != nil {
			shown = sec
			break
		}
	}
	// the last offline frame is second 69; the pause runs to 69+120 = 189; frame 100+sec is the current second
	if shown < 0 || 100+shown < 69+120+60 {
		t.Fatalf("job flag at second %d, none allowed before %d", 100+shown, 69+120+60)
	}
}
