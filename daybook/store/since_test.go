package store

import (
	"errors"
	"slices"

	"daybook/sample"
)

// Since returns at most the newest limit tier-0 frames with Seq > seq, oldest first, including the
// pending frames (a test oracle for SinceEach). It reads newest first and stops early, so a stale seq costs at most
// limit frames.
// The lock is held only to copy the pending frames and the file sizes.
func (s *Store) Since(seq uint64, limit int) ([]sample.Frame, error) {
	s.mu.RLock()
	pend := slices.Clone(s.pending)
	days, err := s.files("t0", ".frames", dayLayout)
	s.mu.RUnlock()
	var out []sample.Frame // newest first until the end
	done := limit <= 0
	take := func(f sample.Frame) bool { // Seq rises with T, so the first old frame ends the walk
		if f.Seq <= seq {
			done = true
		} else {
			out = append(out, f)
			done = len(out) >= limit
		}
		return !done
	}
	for i := len(pend) - 1; i >= 0 && !done; i-- {
		take(pend[i])
	}
	for i := len(days) - 1; i >= 0 && !done; i-- {
		var hi uint64
		err = errors.Join(err, readRecords(days[i], func(h hdr) bool { hi = max(hi, h.seq1); return h.seq1 > seq }, true,
			func(fs []sample.Frame) bool {
				for j := len(fs) - 1; j >= 0 && take(fs[j]); j-- {
				}
				return !done
			}))
		if hi != 0 && hi <= seq {
			break // older days hold only older frames
		}
	}
	slices.Reverse(out)
	return out, err
}
