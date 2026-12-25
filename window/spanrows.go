package main

import (
	"cmp"
	"math"
	"slices"
)

// spanRow is one process (identified by pid and start) averaged over a span.
type spanRow struct {
	PID                        int
	Start                      uint64
	Comm, Group, User          string
	CPU, RSS, IO, IOWrite, GPU float64 // means over the span's scanned seconds (RSS: over its scans' readings)
	Seconds                    int     // seconds this process was in a frame's top rows
}

// spanRows means each (pid, start) over the seconds in [from, to), the way RangeQuery does: a scanned second where the
// process is absent counts 0, a second without a scan is no denominator. coverage is scanned seconds found / (to-from).
// A scanned second is one with rows or Other.Count, as the Scanned series counts it. A frame whose scan interval is known
// (ScanT and ScanFromT set) counts once, when it brings a fresh scan (ScanT advanced), on the seconds of
// (ScanFromT, ScanT] inside the span: its copies count nothing, so a 10-s scan under shed weighs its 10 s, as the charts
// place it (backdate). A frame of an older collector (ScanT 0) counts its own second, a scan without a known start its
// ScanT's second only. RSS, a level, is the mean of the scans' readings, each counted once.
func spanRows(frames []serverFrame, names []string, from, to int64) (rows []spanRow, coverage float64) {
	type key struct {
		pid   int
		start uint64
	}
	idx := map[key]int{}
	scanned, readings, last, lastScan := 0.0, 0.0, int64(math.MinInt64), int64(0)
	for i := range frames {
		f := &frames[i]
		if f.T <= last { // a repeated or older second counts once, as addFrame
			continue
		}
		last = f.T
		w := 0.0
		switch st, sf := f.Self.ScanT, f.Self.ScanFromT; {
		case st == 0: // an older collector: the frame's own second
			w = boolSeries(f.T >= from && f.T < to)
		case st <= lastScan: // a copy: its scan counted where it was fresh
		case sf != 0:
			w = float64(max(0, min(st+1, to)-max(sf+1, from)))
		default: // a scan with no start: its own second; the next scan covers its copies
			w = boolSeries(st >= from && st < to)
		}
		lastScan = max(lastScan, f.Self.ScanT)
		if w == 0 {
			continue
		}
		ps := frameRows(f, names)
		if len(ps) == 0 && f.Other.Count == 0 {
			continue
		}
		scanned, readings = scanned+w, readings+1
		for _, p := range ps {
			k := key{p.PID, p.Start}
			j, ok := idx[k]
			if !ok {
				j = len(rows)
				idx[k] = j
				rows = append(rows, spanRow{PID: p.PID, Start: p.Start, Comm: p.Comm, Group: p.Group, User: p.User})
			}
			r := &rows[j]
			// rates weigh the seconds they cover; RSS is a level, one reading at ScanT
			r.CPU, r.IO, r.IOWrite, r.GPU = r.CPU+w*p.CPU, r.IO+w*p.IO, r.IOWrite+w*p.IOWrite, r.GPU+w*p.GPU
			r.RSS += float64(p.RSS)
			r.Seconds += int(w)
		}
	}
	if scanned == 0 {
		return nil, 0
	}
	n := scanned
	for i := range rows {
		r := &rows[i]
		r.CPU, r.RSS, r.IO, r.IOWrite, r.GPU = r.CPU/n, r.RSS/readings, r.IO/n, r.IOWrite/n, r.GPU/n
	}
	slices.SortFunc(rows, func(a, b spanRow) int { return cmp.Or(cmp.Compare(a.PID, b.PID), cmp.Compare(a.Start, b.Start)) })
	return rows, n / float64(to-from)
}
