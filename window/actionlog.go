// The action log: one NDJSON line per local action that ran, at %LOCALAPPDATA%\usualsuspects\actions.log.
// An entry names the target and the result; command lines never enter it (the target is built from the procs reply,
// which carries none).
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

type logEntry struct {
	T      int64  `json:"t"`
	Action string `json:"action"`
	Target string `json:"target"` // "Friendly (Tech) PID n started <time> <path>"
	Result string `json:"result"`
}

// errLogTrim wraps a failure to trim the log after the entry was written: the entry is in the log.
var errLogTrim = errors.New("trimming the log failed")

const logMaxLines = 2000 // a ceiling on top of the day-based retention (pruneLog)

const defaultLogDays = 30

// logMu orders appendLog, trimLog and pruneLog: one rewrite or append at a time, one shared temp file.
var logMu sync.Mutex

var logDays atomic.Int64 // settings.ActionLogDays (0 or less: 30); set by the UI goroutine, read by the redraw goroutine

func logPath() string { return filepath.Join(os.Getenv("LOCALAPPDATA"), LocalDir, "actions.log") }

// appendLog adds e in one O_APPEND write, on a line of its own even after a torn last line, then trims the file to the
// newest logMaxLines.
func appendLog(e logEntry) error {
	logMu.Lock()
	defer logMu.Unlock()
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(logPath()), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(logPath(), os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	if st, err := f.Stat(); err == nil && st.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, st.Size()-1); err == nil && last[0] != '\n' {
			b = append([]byte{'\n'}, b...)
		}
	}
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := trimLog(); err != nil {
		return fmt.Errorf("%w: %w", errLogTrim, err)
	}
	return nil
}

// trimLog rewrites the log with its newest logMaxLines lines when it holds more (a temp file, then a rename).
func trimLog() error {
	b, err := os.ReadFile(logPath())
	if err != nil || bytes.Count(b, []byte{'\n'}) <= logMaxLines {
		return err
	}
	lines := bytes.SplitAfter(b, []byte{'\n'})
	if len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	tmp := logPath() + ".tmp"
	if err := os.WriteFile(tmp, bytes.Join(lines[len(lines)-logMaxLines:], nil), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, logPath())
}

// pruneLog drops the entries older than days (a line that does not parse, or has no t, stays) with a temp file and a rename. It runs
// at the window's start and once a day; logMu keeps appends out of the rewrite.
func pruneLog(days int, now time.Time) error {
	logMu.Lock()
	defer logMu.Unlock()
	if days <= 0 {
		days = defaultLogDays
	}
	b, err := os.ReadFile(logPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	cut := now.Unix() - int64(days)*86400
	var keep []byte
	for _, l := range bytes.Split(b, []byte{'\n'}) {
		var e struct {
			T *int64 `json:"t"`
		}
		if len(l) > 0 && (json.Unmarshal(l, &e) != nil || e.T == nil || *e.T >= cut) { // torn lines and lines without t stay
			keep = append(append(keep, l...), '\n')
		}
	}
	if len(keep) == len(b) {
		return nil
	}
	tmp := logPath() + ".tmp"
	if err := os.WriteFile(tmp, keep, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, logPath())
}

// readLog returns the newest max entries, newest first. A line that does not parse (a write torn by a kill) is skipped.
func readLog(max int) ([]logEntry, error) {
	b, err := os.ReadFile(logPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []logEntry
	for _, l := range slices.Backward(bytes.Split(b, []byte{'\n'})) {
		if len(out) == max {
			break
		}
		var e logEntry
		if len(l) > 0 && json.Unmarshal(l, &e) == nil {
			out = append(out, e)
		}
	}
	return out, nil
}
