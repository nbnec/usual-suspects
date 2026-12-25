package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

type sink struct {
	mu    sync.Mutex
	files map[string][]byte
	fail  bool
}

func (s *sink) write(path string, b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("disk full")
	}
	if s.files == nil {
		s.files = map[string][]byte{}
	}
	s.files[filepath.Base(path)] = b
	return nil
}

func (s *sink) count() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.files) }

var t0 = time.Date(2026, 11, 13, 14, 0, 0, 0, time.Local)

func critFlag() redFlag {
	return redFlag{ID: "disk.D", Host: tabLocal, Level: flagCrit, Since: t0.Unix(), What: "disk D: 4 % free",
		Act: "This computer > Disk view: what is filling D:"}
}

func TestAlertFileContract(t *testing.T) {
	f := critFlag()
	f.What = strings.Repeat("long text ", 12)
	name, b := alertFile("mypc", f, "crit", t0, "15:04")
	if !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(name) {
		t.Errorf("name %q", name)
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil || len(m) != 7 {
		t.Fatalf("%v: %v", err, m)
	}
	for _, k := range []string{"id", "ts", "source", "severity", "state", "title", "detail"} {
		if m[k] == "" {
			t.Errorf("key %s missing", k)
		}
	}
	if len([]rune(m["title"])) > 80 || !strings.HasPrefix(m["title"], "mypc monitoring: ") || !strings.Contains(m["detail"], "\n\n") {
		t.Errorf("title %q detail %q", m["title"], m["detail"])
	}
	if m["source"] != alertSource() || m["severity"] != "crit" || m["state"] != "usualsuspects-disk-D-crit" || !strings.HasSuffix(m["ts"], "Z") {
		t.Errorf("%v", m)
	}
	_, b = alertFile("mypc", critFlag(), "clear", t0, "15:04")
	json.Unmarshal(b, &m)
	if m["severity"] != "info" || !strings.HasPrefix(m["title"], "mypc monitoring: recovered — ") || !strings.HasSuffix(m["detail"], "No action needed.") {
		t.Errorf("clear: %v", m)
	}
	g := critFlag()
	g.ID = "job.Büro app"
	if n, _ := alertFile("mypc", g, "warn", t0, "15:04"); !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(n) {
		t.Errorf("odd group name gives %q", n)
	}
}

// The id prefix and source are this machine's name, lower case, reduced to [a-z0-9.-]; never a built-in host.
func TestAlertSourceFromHostname(t *testing.T) {
	old := hostnameFn
	t.Cleanup(func() { hostnameFn = old })
	hostnameFn = func() (string, error) { return "Desk_PC 7.Lan", nil }
	_, b := alertFile("mypc", critFlag(), "crit", t0, "15:04")
	var m map[string]string
	json.Unmarshal(b, &m)
	if m["source"] != "deskpc7.lan" || !strings.HasPrefix(m["id"], "deskpc7.lan-usualsuspects-disk-D-crit-") {
		t.Fatalf("source %q id %q", m["source"], m["id"])
	}
	hostnameFn = func() (string, error) { return "", errors.New("no name") }
	if s := alertSource(); s == "" || !regexp.MustCompile(`^[a-z0-9.-]+$`).MatchString(s) {
		t.Fatalf("no hostname: source %q", s)
	}
}

// Critical goes to the alert folder by default; "telegram" is read as the old name of "folder".
func TestNotifyFolderChannel(t *testing.T) {
	if c := notifyChannel(flagSettings{}, critFlag()); c != "folder" {
		t.Fatalf("default for Critical %q", c)
	}
	got, notes := validFlagSettings(flagSettings{Notify: map[string]string{"commit": "telegram", "disk": "folder"}})
	if len(notes) != 0 || got.Notify["commit"] != "folder" || got.Notify["disk"] != "folder" {
		t.Fatalf("%v, notes %v", got.Notify, notes)
	}
}

func TestNotifierEdgeOnly(t *testing.T) {
	s := &sink{}
	n := newNotifier("x", s.write)
	for i := range 3600 {
		n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(time.Duration(i)*time.Second), "15:04", false)
	}
	n.wait()
	if s.count() != 1 {
		t.Fatalf("%d files after a steady Critical", s.count())
	}
	for i := range 300 { // gone long enough
		n.update(tabLocal, nil, flagSettings{}, t0.Add(time.Hour+time.Duration(i)*time.Second), "15:04", false)
	}
	n.wait()
	if s.count() != 2 {
		t.Fatalf("%d files after the clear", s.count())
	}
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(time.Hour+5*time.Minute), "15:04", false) // raised again: past the hour
	n.wait()
	if s.count() != 3 {
		t.Errorf("%d files after a raise past 60 min", s.count())
	}
}

func TestNotifierReraiseWithinHour(t *testing.T) {
	s := &sink{}
	n := newNotifier("x", s.write)
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0, "15:04", false)
	for i := 1; i <= 300; i++ {
		n.update(tabLocal, nil, flagSettings{}, t0.Add(time.Duration(i)*time.Second), "15:04", false)
	}
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(10*time.Minute), "15:04", false)
	n.wait()
	if s.count() != 2 { // raise + clear; the re-raise 10 min later is held
		t.Errorf("%d files", s.count())
	}
}

func TestNotifierWriteFailure(t *testing.T) {
	s := &sink{fail: true}
	block := make(chan struct{})
	n := newNotifier("x", func(p string, b []byte) error { <-block; return s.write(p, b) })
	done := make(chan struct{})
	go func() { n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0, "15:04", false); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("update blocked on a slow write")
	}
	close(block)
	n.wait()
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(30*time.Second), "15:04", false) // too soon
	n.wait()
	s.mu.Lock()
	s.fail = false
	s.mu.Unlock()
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(59*time.Second), "15:04", false)
	n.wait()
	if s.count() != 0 {
		t.Fatalf("retried before 60 s")
	}
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(61*time.Second), "15:04", false)
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0.Add(62*time.Second), "15:04", false)
	n.wait()
	if s.count() != 1 {
		t.Errorf("%d files, want 1 without duplicates", s.count())
	}
}

func TestQuietHoursHoldWarningsOnly(t *testing.T) {
	s := &sink{}
	n := newNotifier("x", s.write)
	set := flagSettings{Quiet: "23:00-07:00", Notify: map[string]string{"commit": "folder"}}
	night := time.Date(2026, 11, 13, 3, 0, 0, 0, time.Local)
	w := redFlag{ID: "commit", Level: flagWarn, What: "commit 85 % of limit", Act: "x"}
	n.update(tabLocal, []redFlag{w, critFlag()}, set, night, "15:04", false)
	n.wait()
	if s.count() != 1 { // the Critical only
		t.Fatalf("%d files at night", s.count())
	}
	n.update(tabLocal, []redFlag{w, critFlag()}, set, night.Add(5*time.Hour), "15:04", false) // 08:00: the held Warning goes out
	n.wait()
	if s.count() != 2 {
		t.Errorf("%d files after quiet hours", s.count())
	}
}

func TestNotifierWarningDefaultsToNone(t *testing.T) {
	s := &sink{}
	n := newNotifier("x", s.write)
	n.update(tabLocal, []redFlag{{ID: "commit", Level: flagWarn, What: "w"}}, flagSettings{}, t0, "15:04", false)
	n.update(tabRemote, []redFlag{critFlag()}, flagSettings{}, t0, "15:04", false)
	n.wait()
	if s.count() != 0 {
		t.Errorf("%d files", s.count())
	}
}

// The flag carries the group name only; the fixture process's command line never reaches an alert body.
func TestNoCommandLineInAlert(t *testing.T) {
	const secret = `--password=hunter2 C:\Users\example\secret.exe`
	fixture := struct{ Name, Cmdline string }{"exampleapp.exe", secret}
	f := redFlag{ID: "job.exampleapp", Level: flagWarn, Since: t0.Unix(), What: "job exampleapp running 40 min, 4.0x its median of 10 min",
		Act: "This computer > Processes view: the group exampleapp"}
	for _, k := range []string{"warn", "clear"} {
		_, b := alertFile("mypc", f, k, t0, "15:04")
		if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "secret.exe") || strings.Contains(strings.ToLower(string(b)), "cmdline") || strings.Contains(string(b), fixture.Name) {
			t.Errorf("%s body carries process text: %s", k, b)
		}
	}
}

func TestAlertsOffByDefault(t *testing.T) {
	s := &sink{}
	n := newNotifier("", s.write)
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0, "15:04", false)
	n.wait()
	if s.count() != 0 {
		t.Error("a file without alerts_dir")
	}
	if (&settings{}).AlertsDir != "" {
		t.Error("alerts_dir has a default")
	}
}

// An alert's title names this computer: the alert_name setting, else the Windows computer name, else "This computer".
func TestMachineName(t *testing.T) {
	old := hostnameFn
	t.Cleanup(func() { hostnameFn = old })
	for _, c := range []struct{ set, host, want string }{{"Desk", "PC-7", "Desk"}, {"", "PC-7", "PC-7"}, {"", "", "This computer"}} {
		hostnameFn = func() (string, error) { return c.host, nil }
		if got := machineName(c.set); got != c.want {
			t.Errorf("machineName(%q) on %q: %q, want %q", c.set, c.host, got, c.want)
		}
	}
}

func TestNotifyTestWritesOneWarning(t *testing.T) {
	dir := t.TempDir()
	if err := notifyTestRun(dir, "mypc", t0); err != nil {
		t.Fatal(err)
	}
	es, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(es) != 1 || !strings.HasSuffix(es[0], ".json") {
		t.Fatalf("%v", es)
	}
	b, _ := os.ReadFile(es[0])
	var m map[string]string
	json.Unmarshal(b, &m)
	if m["severity"] != "warn" || !strings.HasSuffix(m["state"], "-test") {
		t.Errorf("%v", m)
	}
}

func TestAlertShowsConfiguredThreshold(t *testing.T) {
	e := newFlagEval(jobRunsPath())
	s := flagSettings{Warn: map[string]float64{"commit": 95}}
	out := e.settle(tabLocal, []flagRaw{{id: "commit", lv: flagWarn, nohold: true, what: "commit 96 % of limit", act: "x"}}, t0.Unix(), s)
	if len(out) != 1 || !out[0].HasThr || out[0].Threshold != 95 {
		t.Fatalf("%+v", out)
	}
	_, b := alertFile("mypc", out[0], "warn", t0, "15:04")
	var m map[string]string
	json.Unmarshal(b, &m)
	if !strings.Contains(m["detail"], "threshold 95,") || strings.Contains(m["detail"], "threshold 80") {
		t.Errorf("detail %q", m["detail"])
	}
}

func TestNotifierDeEscalationIsNotRecovery(t *testing.T) {
	s := &sink{}
	n := newNotifier("x", s.write)
	w := critFlag()
	w.Level = flagWarn
	step := func(sec int, fs ...redFlag) {
		n.update(tabLocal, fs, flagSettings{}, t0.Add(time.Duration(sec)*time.Second), "15:04", false)
		n.wait()
	}
	step(0, critFlag())
	for i := 1; i <= 400; i++ { // a Warning for 400 s with Warning = none
		step(i, w)
	}
	if s.count() != 1 {
		t.Fatalf("%d files while only a Warning is raised", s.count())
	}
	step(500, critFlag()) // back to Critical within the hour
	if s.count() != 2 {
		t.Fatalf("%d files: the escalation was muted", s.count())
	}
	for i := 501; i <= 800; i++ {
		step(i)
	}
	if s.count() != 3 {
		t.Errorf("%d files, want raise, escalation and one recovery", s.count())
	}
}

func TestNotifierDrain(t *testing.T) {
	block := make(chan struct{})
	n := newNotifier("x", func(string, []byte) error { <-block; return nil })
	n.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, t0, "15:04", false)
	if n.drain(50 * time.Millisecond) {
		t.Error("drain reported done while a write is stuck")
	}
	close(block)
	if !n.drain(time.Second) {
		t.Error("drain did not finish after the write")
	}
}

func TestWriteAlertNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	_, b := alertFile("mypc", critFlag(), "crit", t0, "15:04")
	name, _ := alertFile("mypc", critFlag(), "crit", t0, "15:04")
	for range 3 {
		if err := writeAlert(filepath.Join(dir, name), b); err != nil {
			t.Fatal(err)
		}
	}
	es, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(es) != 3 {
		t.Fatalf("%v", es)
	}
	b2, err := os.ReadFile(filepath.Join(dir, strings.TrimSuffix(name, ".json")+"-3.json"))
	var m map[string]string
	if err != nil || json.Unmarshal(b2, &m) != nil || !strings.HasSuffix(m["id"], "-3") {
		t.Errorf("third file: %v %v", err, m)
	}
}

func TestNotifierFreezesClearWhileStale(t *testing.T) {
	s := &sink{}
	n := newNotifier("x", s.write)
	coll := redFlag{ID: "collector", Host: tabLocal, Level: flagInfo, Since: t0.Unix(), What: "stream not live"}
	step := func(sec int, stale bool, fs ...redFlag) {
		n.update(tabLocal, fs, flagSettings{}, t0.Add(time.Duration(sec)*time.Second), "15:04", stale)
		n.wait()
	}
	step(0, false, critFlag())
	for i := 1; i <= 300; i++ { // the stream is down: only the collector verdict is listed
		step(i, true, coll)
	}
	for i := 301; i <= 400; i++ { // back, the flag still stands
		step(i, false, critFlag())
	}
	if s.count() != 1 {
		t.Fatalf("%d files: an outage sent a clear or a re-raise", s.count())
	}
	for i := 401; i <= 600; i++ { // truly gone, live
		step(i, false)
	}
	if s.count() != 1 {
		t.Fatalf("%d files: cleared before 200 s of live absence", s.count())
	}
	step(601, false)
	if s.count() != 2 {
		t.Errorf("%d files, want the clear after 200 s of live absence", s.count())
	}
}

func TestNotifierFreezesJobClearWhileOffline(t *testing.T) {
	s := &sink{}
	n := newNotifier("x", s.write)
	job := redFlag{ID: "job.backup", Host: tabLocal, Level: flagCrit, Since: t0.Unix(), What: "job backup running long"}
	off := redFlag{ID: "offline", Host: tabLocal, Level: flagInfo, Since: t0.Unix(), What: "no internet"}
	n.update(tabLocal, []redFlag{job}, flagSettings{}, t0, "15:04", false)
	for i := 1; i <= 400; i++ {
		n.update(tabLocal, []redFlag{off}, flagSettings{}, t0.Add(time.Duration(i)*time.Second), "15:04", false)
	}
	n.wait()
	if s.count() != 1 {
		t.Errorf("%d files: a job flag cleared while offline", s.count())
	}
}

// the wiring in flagline.go: local() through a collector outage, with the stale state the window passes
func TestNotifierThroughCollectorOutage(t *testing.T) {
	r := newFlagRig(t, true)
	r.s = flagSettings{Off: []string{"collector"}} // only the commit flag can write a file
	s := &sink{}
	n := newNotifier("x", s.write)
	run := func(state string, secs int) {
		r.state = state
		for range secs {
			out := r.step(commitPct(95))
			n.update(tabLocal, out, r.s, time.Unix(r.t0+int64(len(r.frames)), 0), "15:04", r.e.blind(r.t0+int64(len(r.frames))))
		}
		n.wait()
	}
	run("live", 100)
	if s.count() != 1 {
		t.Fatalf("%d files, want the commit raise", s.count())
	}
	run("unreachable since 12:00", 300)
	run("live", 100)
	if s.count() != 1 {
		t.Errorf("%d files: the outage sent a clear or a re-raise", s.count())
	}
}

// a reconnect that ends in a sleep-resume: the flag is back only after 120 s held back plus its 60-s hold, so a
// reconnect of 20-60 s used to push the absence past 200 s (a false "recovered" in the folder and the events list)
func TestNoClearThroughReconnectAndResume(t *testing.T) {
	for _, gap := range []int{0, 30, 50, 120} {
		r := newFlagRig(t, true)
		r.s = flagSettings{Off: []string{"collector"}} // only the commit flag can write a file
		s := &sink{}
		n := newNotifier("x", s.write)
		seen := map[string]flagSeen{}
		var evs []serverEvent
		now := r.t0
		tick := func(out []redFlag) {
			stale := r.e.blind(now)
			evs = append(evs, flagEvents(seen, out, r.s, now, stale)...)
			n.update(tabLocal, out, r.s, time.Unix(now, 0), "15:04", stale)
			n.wait()
		}
		frame := func(resume bool) {
			out := r.step(func(f *serverFrame, sec int) {
				commitPct(95)(f, sec)
				if resume {
					f.Events = []serverEvent{{T: f.T, Kind: "sleep-resume", Text: "resumed"}}
				}
			})
			now = r.frames[len(r.frames)-1].T
			tick(out)
		}
		noFrames := func(state string, secs int) { // the ring keeps its frames; none arrive
			r.state = state
			for range secs {
				now++
				r.skip++
				tick(r.e.local(ServerView{Frames: r.frames[max(0, len(r.frames)-90):], State: state, AgeSec: 1}, now, r.s))
			}
		}
		r.state = "live"
		for range 100 {
			frame(false)
		}
		noFrames("unreachable since 12:00", 300)
		noFrames("connecting", gap)
		r.state = "live"
		frame(true)
		for range 400 {
			frame(false)
		}
		if s.count() != 1 {
			t.Errorf("reconnect %d s: %d files, want only the raise", gap, s.count())
		}
		if len(evs) != 1 {
			t.Errorf("reconnect %d s: events %+v, want only the raise", gap, evs)
		}
	}
}
