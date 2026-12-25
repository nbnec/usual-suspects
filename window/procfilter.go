// The process table's filter box: a case-insensitive substring (spaces ignored) over the names, group, user and PID.
package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// procMatch: whether any of v's friendly name (full, or as sh shortens it for the table), technical name, group, user or
// PID contains f, trimmed, ignoring case and spaces (on both sides: "Example App" finds ExampleApp.exe). A blank f matches every row. The PID counts only on a one-process row: a Top row (Count 0) shows none.
func procMatch(v procRowView, f string, sh *shortener) bool {
	if strings.TrimSpace(f) == "" {
		return true
	}
	fields := []string{v.Friendly, v.shortFriendly(sh), v.Tech, v.Group, v.User}
	if v.Count == 1 {
		fields = append(fields, strconv.Itoa(v.ID.PID))
	}
	return matchAny(f, fields...)
}

// matchAny: whether any field contains f, trimmed, ignoring case and spaces on both sides; a blank f matches.
func matchAny(f string, fields ...string) bool {
	nf := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(f)), " ", "")
	if nf == "" {
		return true
	}
	for _, s := range fields {
		if strings.Contains(strings.ReplaceAll(strings.ToLower(s), " ", ""), nf) {
			return true
		}
	}
	return false
}

// filterRows is the rows procMatch keeps, before grouping; a blank f is rows itself.
func filterRows(rows []procRowView, f string, sh *shortener) []procRowView {
	if strings.TrimSpace(f) == "" {
		return rows
	}
	var out []procRowView
	for _, r := range rows {
		if procMatch(r, f, sh) {
			out = append(out, r)
		}
	}
	return out
}

// keepSel is sel while a row shown has it, else none: the details of a hidden process never show.
func keepSel(sel procID, shown []procRowView) procID {
	for _, r := range shown {
		if r.ID == sel {
			return sel
		}
	}
	return procID{}
}

// filterNote counts processes, the rows before grouping (held exiting rows included; a Top row is one name), never merged
// rows, so grouping leaves it unchanged.
func filterNote(shown, all int) string {
	return fmt.Sprintf("%d of %d processes shown", shown, all)
}

// deleteWordBack is Ctrl+Backspace on s with the selection [start, end) in runes: a selection goes; otherwise the
// spaces before the caret, then the word before them. It returns the text and the new caret.
func deleteWordBack(s string, start, end int) (string, int) {
	r := []rune(s)
	start, end = max(0, min(start, end, len(r))), min(max(start, end), len(r))
	if start == end {
		for start > 0 && unicode.IsSpace(r[start-1]) {
			start--
		}
		for start > 0 && !unicode.IsSpace(r[start-1]) {
			start--
		}
	}
	return string(r[:start]) + string(r[end:]), start
}

// rangeFilterNote explains why a filter can miss a process in [This range]: the collector keeps only the busiest per frame.
const rangeFilterNote = "Ranges list only the busiest processes; [Now] lists every process."
