// Local notifications: an edge-triggered alert file per raise and per recovery, dropped into the
// folder in settings.AlertsDir (empty: off). The contract: one file <id>.json per alert, written as <id>.json.tmp and
// renamed, plain text, seven JSON keys: id (<source>-<state>-<unix>), ts (ISO-8601 UTC, Z), source (this machine's
// name, lower case, reduced to [a-z0-9.-]; usualsuspects if it has none), severity (crit, warn, or info for a recovery),
// state (usualsuspects-<flag id, dots as dashes>-<warn|crit|clear|test>), title (at most 80 characters) and detail (what was
// measured, a blank line, what to do; a recovery ends "No action needed."). A taken name gets -2, -3 before .json.
// Any pusher that reads such a folder can deliver them.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	notifyReraise    = 60 * time.Minute  // at most one raise per flag per this long (an escalation is exempt)
	notifyClearAfter = 200 * time.Second // a flag must stay gone this long: a sleep-resume empties the list for 120 s, then re-raises after 60 s
	notifyRetry      = 60 * time.Second  // after a failed write
	notifyTitleMax   = 80                // a program that reads the alert folder may cut longer titles
)

var badNameChar = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// hostnameFn is os.Hostname; tests replace it.
var hostnameFn = os.Hostname

var badSourceChar = regexp.MustCompile(`[^a-z0-9.-]`)

// alertSource is the alert id prefix and source: this machine's name in lower case, reduced to [a-z0-9.-]; "usualsuspects" when
// the name is unknown.
func alertSource() string {
	h, _ := hostnameFn()
	if s := badSourceChar.ReplaceAllString(strings.ToLower(h), ""); s != "" {
		return s
	}
	return AlertSource
}

// machineName is this computer in an alert's title: the alert_name setting, else the Windows computer name.
func machineName(set string) string {
	if set != "" {
		return set
	}
	if h, _ := hostnameFn(); h != "" {
		return h
	}
	return tabLabel(tabLocal)
}

// alertFile builds one alert for machine (machineName). kind is "warn", "crit", "clear" or "test"; the name matches ^[A-Za-z0-9._-]+$.
// It reads only the flag's own fields (names and numbers), never a command line.
func alertFile(machine string, f redFlag, kind string, now time.Time, tf string) (name string, body []byte) {
	state := badNameChar.ReplaceAllString(AlertSource+"-"+strings.ReplaceAll(f.ID, ".", "-")+"-"+kind, "-")
	src := alertSource()
	id := fmt.Sprintf("%s-%s-%d", src, state, now.Unix())
	sev, title := "warn", machine+" monitoring: "+f.What
	switch kind {
	case "crit":
		sev = "crit"
	case "clear":
		sev, title = "info", machine+" monitoring: recovered — "+f.What
	}
	if r := []rune(title); len(r) > notifyTitleMax {
		title = string(r[:notifyTitleMax])
	}
	detail := f.What
	if f.HasThr {
		detail += fmt.Sprintf(", threshold %g", f.Threshold)
	}
	if f.Since > 0 {
		detail += ", since " + time.Unix(f.Since, 0).Format(tf)
	}
	act := f.Act
	if kind == "clear" {
		act = "No action needed."
	}
	body, _ = json.Marshal(struct {
		ID       string `json:"id"`
		TS       string `json:"ts"`
		Source   string `json:"source"`
		Severity string `json:"severity"`
		State    string `json:"state"`
		Title    string `json:"title"`
		Detail   string `json:"detail"`
	}{id, now.UTC().Format("2006-01-02T15:04:05.000Z"), src, sev, state, title, detail + "\n\n" + act})
	return id + ".json", body
}

// writeAlert is the real writer: a temp file, then a rename (the consumer reads only *.json).
// It never replaces a file: a taken name gets -2, -3 ... before .json, and the id inside follows (the contract's [-<n>]).
func writeAlert(path string, b []byte) error {
	base := strings.TrimSuffix(path, ".json")
	for k := 2; ; k++ {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			break
		}
		path = fmt.Sprintf("%s-%d.json", base, k)
		if k > 1000 {
			return errors.New("alert name collisions")
		}
	}
	if id := filepath.Base(strings.TrimSuffix(path, ".json")); !bytes.Contains(b, []byte(`"id":"`+id+`"`)) {
		b = idRe.ReplaceAll(b, []byte(`"id":"`+id+`"`))
	}
	if err := os.WriteFile(path+".tmp", b, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

var idRe = regexp.MustCompile(`"id":"[^"]*"`)

type sentRec struct {
	cur    flagLevel // the level the flag has now (it can sit below lv after a de-escalation)
	lv     flagLevel // level last sent as a raise; -1 once cleared
	raised time.Time // when the last raise was sent (survives the clear: the 60 min rule)
	f      redFlag   // the flag as raised, for the recovery text
	gone   time.Time // when it was first missing from the list; zero while listed
}

type notifier struct {
	dir     string // under mu (setDir); each queued write carries the folder it was raised for
	name    string // the alert_name setting; set before the first update
	os      bool   // also show a Windows notification (notifyShow); under mu (setOS)
	started bool   // the output goroutine runs; under mu
	write   func(path string, b []byte) error
	show    func(title, body string) error // notifyShow; tests replace it
	q       chan func()
	wg      sync.WaitGroup
	mu      sync.Mutex
	recs    map[string]sentRec
	retry   map[string]time.Time
}

func newNotifier(dir string, write func(path string, b []byte) error) *notifier {
	n := &notifier{write: write, show: notifyShow, q: make(chan func(), 64), recs: map[string]sentRec{}, retry: map[string]time.Time{}}
	n.setDir(dir)
	return n
}

// setDir points later alerts at dir ("": off). The records stay, so a flag raised into the old folder recovers into the
// new one and is not raised again.
func (n *notifier) setDir(dir string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.dir = dir
	n.start()
}

// setOS turns the Windows notification of later alerts on or off; it shares the records (and so the edges) with the folder.
func (n *notifier) setOS(on bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.os = on
	n.start()
}

// start runs the one output goroutine once an output is first on; the caller holds mu.
func (n *notifier) start() {
	if (n.dir != "" || n.os) && !n.started {
		n.started = true
		go func() {
			for job := range n.q {
				job()
			}
		}()
	}
}

// wait blocks until the queued writes are done (tests).
func (n *notifier) wait() { n.wg.Wait() }

// drain waits up to d for the queued writes (the window's exit); false when some are still unwritten.
func (n *notifier) drain(d time.Duration) bool {
	if n == nil {
		return true
	}
	done := make(chan struct{})
	go func() { n.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func notifyChannel(s flagSettings, f redFlag) string {
	if v, ok := s.Notify[f.ID]; ok {
		return v
	}
	if v, ok := s.Notify[flagBase(f.ID)]; ok {
		return v
	}
	if f.Level == flagCrit {
		return "folder"
	}
	return "none"
}

// inQuiet reports whether t falls in "HH:MM-HH:MM" (local, may wrap midnight); a bad or empty value is never quiet.
func inQuiet(q string, t time.Time) bool {
	var h1, m1, h2, m2 int
	if _, err := fmt.Sscanf(q, "%d:%d-%d:%d", &h1, &m1, &h2, &m2); err != nil {
		return false
	}
	a, b, c := h1*60+m1, h2*60+m2, t.Hour()*60+t.Minute()
	if a <= b {
		return c >= a && c < b
	}
	return c >= a || c < b
}

func kindOf(l flagLevel) string {
	switch l {
	case flagCrit:
		return "crit"
	case flagWarn:
		return "warn"
	}
	return "info"
}

// update takes this computer's raised flags once a second and queues the files that edges call for. It never blocks:
// a write runs on the notifier's goroutine, and a failed one is retried no sooner than 60 s later. stale (flagEval.blind:
// the stream down, or flags held back after a sleep-resume) and the offline flag freeze absence as flagEvents does, so
// an outage sends no false "recovered".
func (n *notifier) update(host string, active []redFlag, s flagSettings, now time.Time, tf string, stale bool) {
	if n == nil || host != tabLocal {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.dir == "" && !n.os {
		return
	}
	quiet := inQuiet(s.Quiet, now)
	live := map[string]bool{}
	offline := false
	for _, f := range active {
		live[f.ID] = true
		offline = offline || f.ID == "offline"
		rec, had := n.recs[f.ID]
		prevCur := rec.cur
		if had { // a listed flag is never gone, whatever its channel
			rec.gone = time.Time{}
			if rec.lv >= 0 {
				rec.cur = f.Level
			}
			n.recs[f.ID] = rec
		}
		if notifyChannel(s, f) != "folder" || now.Before(n.retry[f.ID]) || f.Level == flagWarn && quiet {
			continue // not a notifying level, waiting to retry, or held back
		}
		if had && rec.lv >= 0 {
			if f.Level <= prevCur {
				continue // the raise stands until the flag ends; only a rise above the current level goes out
			}
		} else if had && now.Sub(rec.raised) < notifyReraise {
			continue // raised again within the hour: no second raise
		}
		n.send(f.ID, f, kindOf(f.Level), now, tf, sentRec{lv: f.Level, cur: f.Level, raised: now, f: f}, rec, had)
	}
	for id, rec := range n.recs {
		if rec.lv < 0 || live[id] {
			continue
		}
		if stale || offline && strings.HasPrefix(id, "job.") {
			rec.gone = time.Time{} // absence counts again from the first evaluation that can show the flag
			n.recs[id] = rec
			continue
		}
		if rec.gone.IsZero() {
			rec.gone = now
			n.recs[id] = rec
		}
		if now.Sub(rec.gone) < notifyClearAfter || rec.lv == flagWarn && quiet || now.Before(n.retry[id]) {
			continue
		}
		next := rec
		next.lv = -1
		n.send(id, rec.f, "clear", now, tf, next, rec, true)
	}
}

// send records next at once (so the next second does not repeat it) and queues the write and the Windows notification;
// a failed write restores prev and shows nothing (the retry a minute later shows it, so a broken folder never repeats
// the notification). A failed notification writes one stderr line; it restores prev only when it was the one output (with
// a folder, the folder has the alert).
func (n *notifier) send(id string, f redFlag, kind string, now time.Time, tf string, next sentRec, prev sentRec, had bool) {
	name, body := alertFile(machineName(n.name), f, kind, now, tf)
	n.recs[id] = next
	n.wg.Add(1)
	dir, on, show := n.dir, n.os, n.show // the caller holds mu
	job := func() {
		defer n.wg.Done()
		if dir != "" {
			if err := n.write(dir+string(os.PathSeparator)+name, body); err != nil {
				n.mu.Lock()
				n.undo(id, prev, had, now)
				n.mu.Unlock()
				return
			}
		}
		if !on {
			return
		}
		if err := show("Usual Suspects · This computer flag", osNoteBody(f, kind)); err != nil {
			fmt.Fprintln(os.Stderr, "notify: Windows notification not shown:", err)
			if dir == "" {
				n.mu.Lock()
				n.undo(id, prev, had, now)
				n.mu.Unlock()
			}
		}
	}
	select {
	case n.q <- job:
	default: // the queue is full: undo, try again in a minute
		n.wg.Done()
		n.undo(id, prev, had, now)
	}
}

// undo restores the record from before a send that did not happen; the caller holds mu.
func (n *notifier) undo(id string, prev sentRec, had bool, now time.Time) {
	if had {
		n.recs[id] = prev
	} else {
		delete(n.recs, id)
	}
	n.retry[id] = now.Add(notifyRetry)
}

// osNoteBody is the Windows notification's text: the flag's own line (its level word and What), never its Act or any
// process text.
func osNoteBody(f redFlag, kind string) string {
	if kind == "clear" {
		return "Recovered: " + f.What
	}
	return flagText(f)
}

// notifyTestRun writes one Warning alert straight through alertFile and the writer (the hidden -notify-test flag).
func notifyTestRun(dir, name string, now time.Time) error {
	return notifyTestWith(dir, name, writeAlert, now)
}

func notifyTestWith(dir, name string, write func(string, []byte) error, now time.Time) error {
	file, body := alertFile(machineName(name), redFlag{ID: "test", Host: tabLocal, Level: flagWarn, What: "notification test",
		Act: "No action needed. This is a test of the alert folder."}, "test", now, "15:04")
	return write(dir+string(os.PathSeparator)+file, body)
}
