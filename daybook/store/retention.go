package store

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const day = 86400

// Prune deletes tier-0 days (with their command-line dictionaries) whose start is older than 7 days,
// tier-1 days whose start is older than T1Days (Linux 30; was 90) and tier-2 months that ended more
// than T2Days ago (0: 2 calendar years, as on Linux; Windows keeps 7), and replaces session titles in tier-2 buckets
// older than 90 days with per-user counts. Privacy limits are upper bounds: a day goes as soon as its oldest data
// passes the limit.
func (s *Store) Prune(now int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cut := func(sub, ext, layout string, old func(period) bool) error {
		ps, err := s.files(sub, ext, layout)
		for _, p := range ps {
			if old(p) {
				if rerr := os.Remove(p.path); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
					err = errors.Join(err, rerr)
				}
				delete(s.repaired, p.path)
			}
		}
		return err
	}
	t2cut := time.Unix(now, 0).UTC().AddDate(-2, 0, 0).Unix()
	if s.T2Days > 0 {
		t2cut = now - int64(s.T2Days)*day
	}
	return errors.Join(
		cut("t0", ".frames", dayLayout, func(p period) bool { return p.start < now-7*day }),
		cut("t0", ".cmd", dayLayout, func(p period) bool { return p.start < now-7*day }),
		cut("t1", ".agg", dayLayout, func(p period) bool { return p.start < now-int64(s.T1Days)*day }),
		cut("t2", ".agg", monthLayout, func(p period) bool { return p.end <= t2cut }),
		s.forgetTitles(now-90*day),
	)
}

// forgetTitles rewrites the tier-2 months holding flagged buckets that ended before cutoff.
func (s *Store) forgetTitles(cutoff int64) error {
	ps, err := s.files("t2", ".agg", monthLayout)
	old := func(h hdr) bool { return h.seq0 == 1 && h.t0+steps[1] <= cutoff }
	for _, p := range ps {
		if p.start >= cutoff {
			continue
		}
		hit := false
		if serr := scanFile(p.path, func(h hdr, _ int64) { hit = hit || old(h) }); serr != nil || !hit {
			err = errors.Join(err, serr)
			continue
		}
		err = errors.Join(err, rewrite(p.path, old))
	}
	return err
}

// rewrite replaces the records that match with title-free copies, via a temp file and rename.
func rewrite(path string, match func(hdr) bool) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	for off := 0; off+hdrLen <= len(b); {
		h := parseHdr(b[off:])
		end := off + hdrLen + int(h.n)
		if h.n > maxRecord || end > len(b) {
			break // torn tail: dropped
		}
		rec := b[off:end]
		off = end
		if match(h) {
			var bk Bucket
			if decode(rec[hdrLen:], &bk) != nil {
				continue // unreadable, and it may hold titles: dropped
			}
			countSessions(&bk)
			if rec, err = encodeRecord(hdr{t0: h.t0, t1: h.t1}, bk); err != nil {
				return err
			}
		}
		out.Write(rec)
	}
	tmp := path + ".tmp"
	err = writeSynced(tmp, out.Bytes())
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(path))
}

// writeSynced writes b to a new file and fsyncs it, so a rename never exposes unwritten data.
func writeSynced(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// syncDir makes a rename durable. Linux only: Windows cannot open a directory for fsync.
func syncDir(dir string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
