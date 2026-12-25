package main

import (
	"bytes"
	"errors"
	"strconv"
)

// parseSelfStat returns utime+stime (clock ticks) and RSS bytes from a /proc/<pid>/stat line.
func parseSelfStat(b []byte) (ticks, rss uint64, err error) {
	i := bytes.LastIndexByte(b, ')') // comm may contain spaces and parens
	if i < 0 {
		return 0, 0, errors.New("self stat: no comm")
	}
	f := bytes.Fields(b[i+1:]) // f[0] is field 3 (state)
	if len(f) < 22 {
		return 0, 0, errors.New("self stat: short line")
	}
	var v [3]uint64
	for j, k := range [3]int{11, 12, 21} { // utime, stime, rss pages
		if v[j], err = strconv.ParseUint(string(f[k]), 10, 64); err != nil {
			return 0, 0, err
		}
	}
	return v[0] + v[1], v[2] * 4096, nil
}
