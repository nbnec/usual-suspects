//go:build !windows

package main

// selfUsage returns own CPU ticks and RSS bytes; ok is false when unreadable.
func selfUsage() (ticks, rss, commit uint64, ok bool) {
	b, err := readSelfStat()
	if err != nil {
		return 0, 0, 0, false
	}
	ticks, rss, err = parseSelfStat(b)
	return ticks, rss, 0, err == nil // commit: Windows only
}
