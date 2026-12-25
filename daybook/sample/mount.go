package sample

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var cifsHeader = regexp.MustCompile(`^\d+\) `)

// ErrNoCIFSShare means no stats section names the share: normal while the share is not mounted.
var ErrNoCIFSShare = errors.New("no cifs section matches")

// CIFSShareBytes sums read+written bytes over every stats section whose header names shareSubstr.
func CIFSShareBytes(statsPath, shareSubstr string) (uint64, error) {
	f, err := os.Open(statsPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var sum uint64
	found, in, got := false, false, false
	var header string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if cifsHeader.MatchString(line) {
			if in && !got {
				return 0, fmt.Errorf("cifs section %q has no Bytes line", header)
			}
			in, got, header = strings.Contains(line, shareSubstr), false, line
			found = found || in
			continue
		}
		if in && strings.HasPrefix(line, "Bytes read:") {
			var r, w uint64
			if _, err := fmt.Sscanf(line, "Bytes read: %d Bytes written: %d", &r, &w); err != nil {
				return 0, fmt.Errorf("cifs: cannot parse %q: %v", line, err)
			}
			sum += r + w
			got = true
		}
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	if in && !got {
		return 0, fmt.Errorf("cifs section %q has no Bytes line", header)
	}
	if !found {
		return 0, fmt.Errorf("%w %q", ErrNoCIFSShare, shareSubstr)
	}
	return sum, nil
}

// SingleFlight runs at most one call at a time, so a hung mount costs one goroutine, not one per tick.
type SingleFlight struct {
	mu    sync.Mutex
	busy  bool
	since time.Time
}

// Do returns "ok", "timeout" (f keeps running and keeps the flight busy), or "stuck since <RFC3339>" without running f.
func (s *SingleFlight) Do(timeout time.Duration, f func() error) (string, error) {
	s.mu.Lock()
	if s.busy {
		since := s.since
		s.mu.Unlock()
		return "stuck since " + since.UTC().Format(time.RFC3339), nil
	}
	s.busy, s.since = true, time.Now()
	s.mu.Unlock()

	done := make(chan error, 1)
	go func() {
		err := f()
		s.mu.Lock()
		s.busy = false
		s.mu.Unlock()
		done <- err
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case err := <-done:
		return "ok", err
	case <-t.C:
		return "timeout", nil
	}
}

const mountCallTimeout = 3 * time.Second

type MountProbe struct {
	Mount     string // /srv/media
	Host      string // boxuser-sub1.box.example.net
	Port      int    // 445
	SpaceFile string // /var/lib/daybook/space.json

	latency, space SingleFlight
	// test seams; nil means production
	dial   func(addr string) error
	stat   func(path string) error
	statfs func(path string) (free, total uint64, err error)
}

// Latency times TCP connect plus os.Stat(Mount) as one guarded call.
func (b *MountProbe) Latency() (*float64, string) {
	dial, stat := b.dial, b.stat
	if dial == nil {
		dial = func(addr string) error {
			c, err := net.DialTimeout("tcp", addr, mountCallTimeout)
			if err == nil {
				c.Close()
			}
			return err
		}
	}
	if stat == nil {
		stat = func(p string) error { _, err := os.Stat(p); return err }
	}
	var ms float64
	state, err := b.latency.Do(mountCallTimeout, func() error {
		t0 := time.Now()
		if err := dial(net.JoinHostPort(b.Host, strconv.Itoa(b.Port))); err != nil {
			return err
		}
		if err := stat(b.Mount); err != nil {
			return err
		}
		ms = float64(time.Since(t0).Microseconds()) / 1000
		return nil
	})
	if state != "ok" {
		return nil, state
	}
	if err != nil {
		return nil, "error: " + err.Error()
	}
	return &ms, "ok"
}

type spaceFile struct {
	At    int64 `json:"at"`
	Space struct {
		Total uint64 `json:"total"`
		Free  uint64 `json:"free"`
	} `json:"space"`
}

// Space reports the mount (statfs, guarded) and the space file (SpaceFile). State is the first problem found, else "ok".
// aTotal==0 means the mount was not read; at==0 means the space file was not read. Its freshness is carried by at,
// so callers must not discard all values when state != "ok".
func (b *MountProbe) Space() (aFree, aTotal, bFree, bTotal uint64, at int64, state string) {
	sf := b.statfs
	if sf == nil {
		sf = statFree
	}
	state = "ok"
	var free, total uint64 // locals: a timed-out call may still write them later
	st, err := b.space.Do(mountCallTimeout, func() error {
		var e error
		free, total, e = sf(b.Mount)
		return e
	})
	switch {
	case st != "ok":
		state = st
	case err != nil:
		state = "error: " + err.Error()
	default:
		aFree, aTotal = free, total
	}

	raw, err := os.ReadFile(b.SpaceFile)
	if errors.Is(err, os.ErrNotExist) {
		return aFree, aTotal, 0, 0, 0, firstProblem(state, "space file not yet written")
	}
	var f spaceFile
	if err == nil {
		err = json.Unmarshal(raw, &f)
	}
	if err != nil {
		return aFree, aTotal, 0, 0, 0, firstProblem(state, "error: space file: "+err.Error())
	}
	if f.At == 0 {
		return aFree, aTotal, 0, 0, 0, firstProblem(state, "space file has no timestamp")
	}
	bFree, bTotal, at = f.Space.Free, f.Space.Total, f.At
	if time.Since(time.Unix(at, 0)) > time.Hour {
		state = firstProblem(state, "space file stale since "+time.Unix(at, 0).UTC().Format(time.RFC3339))
	}
	return
}

func firstProblem(cur, next string) string {
	if cur != "ok" {
		return cur
	}
	return next
}

// MountInUse gates the 10 s latency probe: share moved > 64 KiB in the last 10 s, or a media session is open.
func MountInUse(shareDelta uint64, sessionsOpen int) bool {
	return shareDelta > 64<<10 || sessionsOpen > 0
}
