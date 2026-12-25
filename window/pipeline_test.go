package main

// Characterization tests for the media-upload pipeline code (queue, upload status, status-panel text). They pin what moved into
// pipeline.go and pipelineview.go; every fixture is synthetic.

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// pipeDirs points base and queueDir at a temp folder for one test and restores them afterwards.
func pipeDirs(t *testing.T) string {
	t.Helper()
	oldBase, oldQueue := base, queueDir
	t.Cleanup(func() { base, queueDir = oldBase, oldQueue })
	base = t.TempDir()
	queueDir = filepath.Join(base, "queue")
	return base
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadQueueOrderAndGB(t *testing.T) {
	pipeDirs(t)
	writeFile(t, filepath.Join(queueDir, "20261113-1210-waiting-job.ps1"), "# header\r\n# QUEUE-GB: 3\r\n")
	writeFile(t, filepath.Join(queueDir, "running", "20261113-1200-active-job.ps1"), "\ufeff# QUEUE-GB: 12.5\r\nwork\r\n")
	writeFile(t, filepath.Join(queueDir, "plain.ps1"), "no size here\r\n")
	writeFile(t, filepath.Join(queueDir, "notes.txt"), "not a job")
	got := readQueue(queueDir)
	want := []queueJob{
		{Name: "active-job", GB: 12.5, Running: true},
		{Name: "waiting-job", GB: 3},
		{Name: "plain", GB: -1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("readQueue = %+v\nwant %+v", got, want)
	}
}

func TestJobPhaseHints(t *testing.T) {
	pipeDirs(t)
	cases := []struct{ out, want string }{
		{"PHASE verify\r\n", "verify"},
		{"info\r\nstart S02 (12 files)\r\n", "upload S02"},
		{"remuxed and checked\r\n", "remux"},
		{"bonus uploaded 3 files\r\n", "extras"},
		{"box-remux started on the server\r\n", "box1 remux"},
		{"nothing known here\r\n", ""},
		{"\ufeffPHASE first\r\nPHASE second\r\ntrailing noise\r\n", "second"}, // the newest line wins
	}
	for i, c := range cases {
		job := "job" + string(rune('a'+i))
		writeFile(t, filepath.Join(queueDir, "done", job+".out.txt"), c.out)
		if got := jobPhase(queueDir, job); got != c.want {
			t.Errorf("%q: jobPhase = %q, want %q", c.out, got, c.want)
		}
	}
	if got := jobPhase(queueDir, "no-such-job"); got != "" {
		t.Errorf("missing output file: %q", got)
	}
}

func TestCurrentUploadSkipsFinished(t *testing.T) {
	b := pipeDirs(t)
	now := time.Now()
	finished := filepath.Join(b, "newest.status")
	writeFile(t, finished, "START 2026-11-13T11:00:00 bytes=999 dest=/srv/media/movies/Done Film.mkv\r\nEXIT 0\r\n")
	refused := filepath.Join(b, "refused.status")
	writeFile(t, refused, "START 2026-11-13T10:30:00 bytes=998 dest=/srv/media/movies/Refused Film.mkv\r\nREFUSED no space\r\n")
	live := filepath.Join(b, "live.status")
	writeFile(t, live, "\ufeffSTART 2026-11-13T10:00:00 bytes=2048 dest=/srv/media/music/Some Artist/2026 - Some Album\r\nprogress\r\n")
	os.Chtimes(finished, now, now)
	os.Chtimes(refused, now.Add(-time.Minute), now.Add(-time.Minute))
	os.Chtimes(live, now.Add(-2*time.Minute), now.Add(-2*time.Minute))
	c := currentUpload(base)
	if c == nil {
		t.Fatal("no current upload found")
	}
	if c.Name != "Some Artist – 2026 - Some Album" || c.Started != "2026-11-13T10:00:00" || c.Bytes != 2048 {
		t.Fatalf("currentUpload = %+v", *c)
	}
	os.Remove(live)
	if c := currentUpload(base); c != nil {
		t.Fatalf("only finished uploads left, got %+v", *c)
	}
}

func TestPipelineLinesFixed(t *testing.T) {
	barMem.src, barMem.done = "", 0
	t.Cleanup(func() { barMem.src, barMem.done = "", 0 })
	cur := func() *struct {
		Name, Started string
		Bytes         float64
	} {
		return &struct {
			Name, Started string
			Bytes         float64
		}{"Some Film (2020) [tmdbid-1].mkv", "2026-11-13T10:00:00", 10 << 30}
	}
	// Uploading by rclone, controller down, the server unreachable, collector late.
	p := pipeline{Cur: cur(), RcOK: true, RcSent: 5 << 30, Disks: map[string]uint64{"D:": 100 << 30, "E:": 50 << 30},
		Health: map[string]any{"late": 3.0}}
	got := pipelineLines(p, 2e6, 0, "15:04")
	want := []string{
		"Some Film (2020)",
		"50.0 %   5.4 GB / 10.7 GB",
		"16.0 Mbit/s · ETA 44m44s · started 10:00",
		"direct rclone upload (progress from rclone's own counter)",
		"no bw-state.json: the bandwidth controller is not running",
		"box1 state: not read yet (bandwidth controller)",
		"D: 107.4 GB free   E: 53.7 GB free",
		"collector: 3 late events in the last minute",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("lines =\n%q\nwant\n%q", got, want)
	}
	// Idle, controller and the server healthy.
	p = pipeline{BW: map[string]any{"rate": "4M", "backlog_gb": 12.4, "reason": "normal"},
		Disks: map[string]uint64{}}
	p.BW["remote_at"], p.BW["stage_bytes"], p.BW["remux"], p.BW["var_tmp_free"] = time.Now().Add(-7*time.Second).Format("2006-01-02T15:04:05"), 0.0, "", 1073741824.0
	got = pipelineLines(p, 0, 0, "15:04")
	got[3] = reAge.ReplaceAllString(got[3], "N s old") // the age moves with the clock
	want = []string{
		"(none)",
		"uploads 4M (upload backlog 12 GB) · normal",
		"box-remux running: none   /var/tmp free 1.1 GB",
		"box1 state from the bandwidth controller, N s old",
		"D: 0.0 GB free   E: 0.0 GB free",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("idle lines =\n%q\nwant\n%q", got, want)
	}
	// rsync upload: the staged size on the server plus what was sent since; the bar never moves back.
	p = pipeline{Cur: cur(), Via: map[string]any{"stage": "rsync", "source": "src-1", "route": "box", "rate_kbps": 900.0, "reason": "wifi", "restarts": 1.0},
		BW: map[string]any{"stage_bytes": 2147483648.0, "stage_src": "src-1"}, RemSent: 100, Disks: map[string]uint64{}}
	got = pipelineLines(p, 0, 100+1<<30, "15:04")
	if got[1] != "30.0 %   3.2 GB / 10.7 GB" || got[2] != "0.0 Mbit/s · ETA -- · started 10:00" ||
		got[3] != "straight to the box, rsync at 900 KiB/s (wifi), restarts 1" {
		t.Fatalf("rsync lines: %q", got[:4])
	}
	if got = pipelineLines(p, 0, 100, "15:04"); got[1] != "30.0 %   3.2 GB / 10.7 GB" {
		t.Fatalf("bar moved back: %q", got[1])
	}
}

func TestNoPipelineFiles(t *testing.T) {
	oldBase, oldQueue := base, queueDir
	t.Cleanup(func() { base, queueDir = oldBase, oldQueue })
	base, queueDir = "", ""
	if q := readQueue(queueDir); len(q) != 0 {
		t.Fatalf("readQueue = %+v", q)
	}
	if c := currentUpload(base); c != nil {
		t.Fatalf("currentUpload = %+v", *c)
	}
	if m := readJSON(filepath.Join(base, "bw-state.json")); m != nil {
		t.Fatalf("readJSON = %v", m)
	}
}

var reAge = regexp.MustCompile(`\d+ s old`)

func TestPipelineLinesFromBWState(t *testing.T) {
	at := func(age time.Duration) string { return time.Now().Add(-age).Format("2006-01-02T15:04:05") }
	p := pipeline{BW: map[string]any{"remote_at": at(30 * time.Second), "remux": "box-remux-a.service ", "var_tmp_free": 2147483648.0, "stage_bytes": 0.0}}
	l := pipelineLines(p, 0, 0, "15:04")
	if l[2] != "box-remux running: box-remux-a.service   /var/tmp free 2.1 GB" || reAge.ReplaceAllString(l[3], "N s old") != "box1 state from the bandwidth controller, N s old" {
		t.Fatalf("lines = %q", l)
	}
	if !remoteFresh(p) {
		t.Fatal("30 s old must be fresh")
	}
	p.BW["remote_at"] = at(121 * time.Second)
	if remoteFresh(p) {
		t.Fatal("121 s old must be stale")
	}
	p.BW = map[string]any{"rate": "7M"}
	if l = pipelineLines(p, 0, 0, "15:04"); l[2] != "box1 state: not read yet (bandwidth controller)" {
		t.Fatalf("missing keys: %q", l)
	}
}

// The admin ssh (adminSSH, remoteSSH, the admin_user and admin_key settings) is copy text only: it may appear in the
// settings, the command model and its view, never in a file that starts a process.
func TestNoRootSSHInWindow(t *testing.T) {
	allowed := map[string]bool{"remotesettings.go": true, "remotecmd.go": true, "remoteview.go": true}
	fs, _ := filepath.Glob("*.go")
	scanned := 0
	for _, f := range fs {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		s := string(b)
		for _, name := range []string{"adminSSH", "remoteSSH", "AdminUser", "AdminKey"} {
			if strings.Contains(s, name) && !allowed[f] {
				t.Errorf("%s uses %s outside the copy-text files", f, name)
			}
		}
		if allowed[f] && strings.Contains(s, "exec.Command") {
			t.Errorf("%s holds admin ssh text and starts a process", f)
		}
	}
	if scanned == 0 { // a run from another folder would otherwise pass on nothing
		t.Fatal("no window source file scanned")
	}
}
