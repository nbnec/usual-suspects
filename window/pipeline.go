// The media-upload pipeline's data side, read only when settings name a pipeline folder (settings.PipelineDir): the upload
// queue and its status files, the bandwidth controller's state and the server's staging size, plus an add-on's own (pipeaddon.go).
// Without a folder none of it runs and nothing under media-upload is touched.
package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// base is the pipeline folder (settings.PipelineDir); empty means the pipeline is off. queueDir follows it (setPipelineDir).
// They are written under pipeMu. The poll copies them under it at the start of a pass, reads without it, and takes it
// again only to check its stop and store (an add-on's writes do the same): after a change no new pass starts and no
// sample or write from the old folder lands, and the UI goroutine never waits on a file read.
var (
	base     string
	queueDir string
	pipeMu   sync.Mutex
)

// setPipelineDir points base and queueDir at dir; "" switches them off (no path under the working directory).
func (s *store) setPipelineDir(dir string) {
	base, queueDir = dir, ""
	if dir != "" {
		queueDir = filepath.Join(dir, "queue")
	}
}

// runSlowFn starts the slow poll; tests replace it to count starts.
var runSlowFn = func(s *store, stop <-chan struct{}) { s.runSlow(stop) }

// startPipeline stops the running poll, if any, and drops its sample; with a folder it points the pipeline paths at it
// and starts a new poll, without one nothing under media-upload is read. Called at start and from the UI goroutine.
func (s *store) startPipeline(dir string) {
	pipeMu.Lock()
	if s.pipeStop != nil {
		close(s.pipeStop)
		s.pipeStop = nil
	}
	s.setPipelineDir(dir)
	s.mu.Lock()
	s.pipe = pipeline{}
	s.mu.Unlock()
	pipeMu.Unlock()
	if dir != "" {
		s.pipeStop = make(chan struct{})
		go runSlowFn(s, s.pipeStop)
	}
}

func stopped(stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

type queueJob struct {
	Name    string
	GB      float64 // -1 when unknown
	Running bool
	Phase   string // running job only: short step name (see jobPhase)
}

// pipeline is the slow-changing state shown in the bottom strip.
type pipeline struct {
	BW     map[string]any
	Via    map[string]any
	Health map[string]any // constable-health.json: filled from store.health when the panel is drawn
	Queue  []queueJob
	QLog   []string
	Cur    *struct {
		Name, Started string
		Bytes         float64
	}
	Disks   map[string]uint64
	RemSent float64 // store.mediaSent when bw-state.json's remote_at last changed: progress = stage_bytes + bytes sent since
	RcSent  float64 // bytes the running rclone has sent (its core/stats), for uploads without upload-current.json
	RcOK    bool
	Extra   any // the add-on's state for this cycle (pipeaddon.go); nil without one
}

func readJSON(path string) map[string]any {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	b = []byte(strings.TrimPrefix(string(b), "\ufeff"))
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

// rcloneSent asks the running rclone (remote control on 127.0.0.1:5572, credentials kept by the upload script in
// %LOCALAPPDATA%\media-upload\rclone-rc.json) how many bytes it has sent since it started. rclone uploads of large
// items write no upload-current.json, so without this the progress bar stayed at 0 %. ok=false when none runs.
func rcloneSent(cl *http.Client) (sent float64, ok bool) {
	c := readJSON(filepath.Join(os.Getenv("LOCALAPPDATA"), `media-upload\rclone-rc.json`))
	addr, _ := c["addr"].(string)
	user, _ := c["user"].(string)
	pass, _ := c["pass"].(string)
	if addr == "" || pass == "" {
		return 0, false
	}
	req, err := http.NewRequest("POST", addr+"/core/stats", strings.NewReader("{}"))
	if err != nil {
		return 0, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass)))
	r, err := cl.Do(req)
	if err != nil {
		return 0, false
	}
	defer r.Body.Close()
	var st struct {
		Bytes float64 `json:"bytes"`
	}
	if r.StatusCode != 200 || json.NewDecoder(r.Body).Decode(&st) != nil {
		return 0, false
	}
	return st.Bytes, true
}

var reQueueGB = regexp.MustCompile(`^#\s*QUEUE-GB:\s*([\d.]+)`)

// jobPhase: a short name for the step a running job is in, from the job's live output
// queue\done\<job>.out.txt. The scripts print "PHASE <word>" lines; older jobs and scripts are read from lines they already print.
var phaseHints = []struct {
	re   *regexp.Regexp
	name string
}{
	{regexp.MustCompile(`^PHASE (.{1,20})$`), ""},
	{regexp.MustCompile(`start (S\d+) \(`), "upload "},
	{regexp.MustCompile(`^remuxed and checked`), "remux"},
	{regexp.MustCompile(`^bonus uploaded`), "extras"},
	{regexp.MustCompile(`^box-remux started`), "{server} remux"}, // the server's remux job, as the upload script logs it
}

func jobPhase(queueDir, job string) string {
	for _, l := range reverse(tail(filepath.Join(queueDir, "done", job+".out.txt"), 40)) {
		l = strings.TrimSpace(strings.TrimPrefix(l, "\ufeff"))
		for _, h := range phaseHints {
			if m := h.re.FindStringSubmatch(l); m != nil {
				if len(m) > 1 {
					return h.name + m[1]
				}
				return strings.ReplaceAll(h.name, "{server}", remoteCfg.label())
			}
		}
	}
	return ""
}

func reverse(s []string) []string {
	r := make([]string, len(s))
	for i, v := range s {
		r[len(s)-1-i] = v
	}
	return r
}

func readQueue(queueDir string) []queueJob {
	var out []queueJob
	for _, d := range []struct {
		dir     string
		running bool
	}{{filepath.Join(queueDir, "running"), true}, {queueDir, false}} {
		ents, _ := os.ReadDir(d.dir)
		for _, e := range ents {
			n := e.Name()
			if e.IsDir() || !strings.HasSuffix(n, ".ps1") {
				continue
			}
			j := queueJob{Name: strings.TrimSuffix(n, ".ps1"), GB: -1, Running: d.running}
			if d.running {
				j.Phase = jobPhase(queueDir, strings.TrimSuffix(n, ".ps1"))
			}
			if len(n) > 14 && n[8] == '-' && n[13] == '-' {
				j.Name = strings.TrimSuffix(n[14:], ".ps1")
			}
			if f, err := os.Open(filepath.Join(d.dir, n)); err == nil {
				sc := bufio.NewScanner(f)
				for i := 0; i < 5 && sc.Scan(); i++ {
					if m := reQueueGB.FindStringSubmatch(strings.TrimPrefix(sc.Text(), "\ufeff")); m != nil {
						j.GB, _ = strconv.ParseFloat(m[1], 64)
					}
				}
				f.Close()
			}
			out = append(out, j)
		}
	}
	return out
}

func tail(path string, n int) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimRight(string(b), "\r\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], "\r")
	}
	return lines
}

// currentUpload: the newest movie status file without an EXIT/REFUSED line.
func currentUpload(base string) *struct {
	Name, Started string
	Bytes         float64
} {
	ents, _ := os.ReadDir(base)
	type f struct {
		p string
		t time.Time
	}
	var fs []f
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".status") {
			if inf, err := e.Info(); err == nil {
				fs = append(fs, f{filepath.Join(base, e.Name()), inf.ModTime()})
			}
		}
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i].t.After(fs[j].t) })
	for i := 0; i < len(fs) && i < 5; i++ {
		lines := tail(fs[i].p, 50)
		if len(lines) == 0 {
			continue
		}
		first := strings.TrimPrefix(lines[0], "\ufeff")
		done := false
		for _, l := range lines {
			if strings.HasPrefix(l, "EXIT") || strings.HasPrefix(l, "REFUSED") {
				done = true
			}
		}
		if !strings.HasPrefix(first, "START") || done {
			continue
		}
		parts := strings.Fields(first)
		c := &struct {
			Name, Started string
			Bytes         float64
		}{}
		if len(parts) > 1 {
			c.Started = parts[1]
		}
		for _, p := range parts {
			if strings.HasPrefix(p, "bytes=") {
				c.Bytes, _ = strconv.ParseFloat(p[6:], 64)
			}
		}
		if k := strings.Index(first, " dest="); k >= 0 {
			d := first[k+6:]
			c.Name = d[strings.LastIndex(d, "/")+1:]
			// Music pushes: the album folder alone ("2026 - Some Album") hides the artist, so show the
			// whole path under media/music/ ("Some Artist – 2026 - Some Album").
			if m := strings.Index(d, "media/music/"); m >= 0 {
				c.Name = strings.ReplaceAll(d[m+len("media/music/"):], "/", " – ")
			}
		}
		return c
	}
	return nil
}

// pipePaths is one pass's copy of the pipeline paths.
type pipePaths struct{ base, queue string }

// slowFiles reads the pipeline folder's files into p, without pipeMu; tests wrap it to count or slow the reads.
var slowFiles = func(s *store, p *pipeline, pp pipePaths, stop <-chan struct{}) {
	p.BW = readJSON(filepath.Join(pp.base, "bw-state.json"))
	p.Via = readJSON(filepath.Join(pp.base, "upload-current.json"))
	p.Queue = readQueue(pp.queue)
	p.QLog = tail(filepath.Join(pp.queue, "queue.log"), 2)
	p.Cur = currentUpload(pp.base)
}

// runSlow polls the pipeline every 5 s until stop is closed.
func (s *store) runSlow(stop <-chan struct{}) {
	var remSent float64
	var remAt string
	cl := &http.Client{Timeout: 4 * time.Second}
	for {
		var p pipeline
		if addon.Poll != nil {
			addon.Poll(cl, &p)
		}
		pipeMu.Lock()
		if stopped(stop) {
			pipeMu.Unlock()
			return
		}
		pp := pipePaths{base, queueDir}
		pipeMu.Unlock()
		slowFiles(s, &p, pp, stop)
		if addon.Files != nil {
			addon.Files(s, &p, pp.base, stop)
		}
		if p.Cur != nil && p.Via == nil {
			p.RcSent, p.RcOK = rcloneSent(cl)
		}
		p.Disks = map[string]uint64{"D:": diskFree(`D:\`), "E:": diskFree(`E:\`)}
		if at, _ := p.BW["remote_at"].(string); at != remAt { // the controller read the server again: note how much had been sent by then
			s.mu.Lock()
			remSent = s.mediaSent
			s.mu.Unlock()
			remAt = at
		}
		p.RemSent = remSent
		pipeMu.Lock()
		if stopped(stop) { // stopped during the pass: this sample is the old folder's
			pipeMu.Unlock()
			return
		}
		s.mu.Lock()
		s.pipe = p
		s.mu.Unlock()
		pipeMu.Unlock()
		select {
		case <-stop:
			return
		case <-time.After(5 * time.Second):
		}
	}
}
