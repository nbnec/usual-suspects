// The CPU of a program group's processes that daybook does not list one by one. The process list is cut to the heaviest,
// so forty small "node" processes would all sit in "other"; the group's own CPU is in the frame, so the chart can name them.
package main

import (
	"maps"
	"slices"
	"strings"
)

const unlistedPre = "unlisted/" // the layer name's prefix in "CPU by process": unlisted/<group>

// splitGroup: the group kinds that are programs. Only the Windows collector has them, so a server's chart stays whole.
func splitGroup(kind, name string) bool {
	return (kind == "app" || kind == "winsvc") && name != "other"
}

// unlisted is each group's CPU less its listed processes', scaled down together when the sum passes other.
func unlisted(group, listed map[string]float64, other float64) map[string]float64 {
	u, sum := make(map[string]float64, len(group)), 0.0
	for _, g := range slices.Sorted(maps.Keys(group)) { // a fixed order: the same frame gives the same sum to the last bit
		u[g] = max(0, group[g]-listed[g])
		sum += u[g]
	}
	if sum > other {
		for g := range u {
			u[g] *= max(0, other) / sum
		}
	}
	return u
}

// unlistedSeries puts proc.unlisted/<group>.cpu for each program group of f. It is not in frameSeries: daybook does not
// store it. A frame with groups and no process scan (after a long stall) gets none: there the split is unknown, not 0.
func unlistedSeries(f *serverFrame, put func(string, float64)) {
	if len(f.Procs) == 0 && f.Other.Count == 0 {
		return
	}
	group, listed := map[string]float64{}, map[string]float64{}
	for _, c := range f.Cgroups {
		if splitGroup(c.Kind, c.Name) {
			group[c.Name] += c.CPU
		}
	}
	if len(group) == 0 {
		return
	}
	for i := range f.Procs {
		listed[f.Procs[i].Group] += f.Procs[i].CPU
	}
	for g, v := range unlisted(group, listed, f.Other.CPU) {
		put("proc."+unlistedPre+g+".cpu", v)
	}
}

type splitCol struct {
	name string
	c    *seriesCol
}

// weighSplit makes the split's values at the open rolled point time means, as in a bucket: a group that lived 3 s of the
// point's 60 counts for those 3 s only, or the split would eat the rest of "other".
func (b *dataBuilder) weighSplit() {
	i := len(b.d.Ts) - 1
	scan := b.acc[scanSeries]
	if scan == nil || scan.pt != i {
		return
	}
	for _, s := range b.split {
		if a := b.acc[s.name]; a != nil && a.pt == i {
			s.c.Mean[i] = a.sum / scan.n
		}
	}
}

// unlistedBucket is unlistedSeries over a bucket's time means. A program that ran briefly has few frames in its series,
// so sums are divided by the bucket's frames (its scans for processes), never by the series' own count.
func unlistedBucket(b *serverBucket, put func(string, float64)) {
	scan := b.Series[scanSeries]
	if scan.Count == 0 {
		return
	}
	group, listed, frames := map[string]float64{}, map[string]float64{}, 0.0
	for name, a := range b.Series {
		id, ok := strings.CutSuffix(name, ".cpu")
		if !ok {
			continue
		}
		if cg, ok := strings.CutPrefix(id, "cg."); ok {
			frames = max(frames, float64(a.Count))
			if kind, g := cutKind(cg); splitGroup(kind, g) {
				group[g] += a.Sum
			}
		} else if p, ok := strings.CutPrefix(id, "proc."); ok {
			if i := strings.LastIndexByte(p, '/'); i >= 0 {
				listed[p[:i]] += a.Sum / float64(scan.Count)
			}
		}
	}
	for g := range group {
		group[g] /= frames
	}
	for g, v := range unlisted(group, listed, scan.Sum/float64(scan.Count)) {
		put("proc."+unlistedPre+g+".cpu", v)
	}
}
