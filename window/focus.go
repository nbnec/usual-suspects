package main

import (
	"image"
	"math"
	"strings"

	"usualsuspects/ui/chart"
)

// focusKind says where a focus came from: it decides what dims and how names match. A cgroup, process or constable program
// (an entity) dims stack layers; a line or a heat row leaves the stacks alone.
type focusKind int

const (
	focusNone   focusKind = iota
	focusCg               // a cgroup "kind/name"
	focusProc             // a process "group/comm"
	focusNet              // a constable program
	focusSeries           // a line
	focusCore             // a heat row: "cpu.core<N>." or a throttle series
)

func (k focusKind) entity() bool { return k == focusCg || k == focusProc || k == focusNet }

// seriesKind is what a layer or line is, for focusMatch.
type seriesKind int

const (
	kindCg seriesKind = iota
	kindProc
	kindNet
	kindLine
	kindCore
)

// focusBoth is the name to highlight and its kind: the legend entry under the pointer, a heat row under the pointer, a side-panel row, then the
// sticky one. area (the layer or line under the pointer) never enters it, so hovering a plot leaves the draw order alone.
func (s *srvTab) focusBoth() (string, focusKind) {
	if s.hoverX >= 0 && !s.pressing {
		for _, l := range s.legend[s.hoverChart] {
			if l.action == "" && image.Pt(s.hoverX, s.hoverY).In(l.r) {
				return l.name, l.kind
			}
		}
		if s.hitKind[s.hoverChart] == focusCore && s.hit[s.hoverChart] != nil {
			if f := s.hit[s.hoverChart](s.hoverX, s.hoverY); f != "" {
				return f, focusCore
			}
		}
	}
	for i := range s.rowBtn {
		if s.rowBtn[i].Hovered() && s.rowName[i] != "" {
			return s.rowName[i], s.rowKind[i]
		}
	}
	if s.sticky == "" {
		return "", focusNone
	}
	return s.sticky, s.stickyKind
}

// legendHover is the name and kind of the legend entry under the pointer. Unlike focusBoth it holds through a press: an entry
// expanded on hover stays so on the press frame, so a click on its tail toggles it instead of reaching the plot.
func (s *srvTab) legendHover() (string, focusKind) {
	if s.hoverX >= 0 {
		for _, l := range s.legend[s.hoverChart] {
			if l.action == "" && image.Pt(s.hoverX, s.hoverY).In(l.r) {
				return l.name, l.kind
			}
		}
	}
	return "", focusNone
}

// normProg lower-cases a program or comm name and drops ".exe": constable writes "firefox", Windows process rows "firefox.exe".
func normProg(s string) string { return strings.TrimSuffix(strings.ToLower(s), ".exe") }

// focusMatch: same name; cgroup "kind/name" and process "group/comm" by group, across the two kinds only (src is what the focus
// is); constable program and process by comm, compared lower-case without ".exe". A core focus ("cpu.core3.") matches every
// series it prefixes.
func focusMatch(layer, focus string, kind seriesKind, src focusKind) bool {
	if focus == "" {
		return false
	}
	if layer == focus {
		return true
	}
	if kind == kindLine {
		return false
	}
	if kind == kindCore {
		return strings.HasSuffix(focus, ".") && strings.HasPrefix(layer, focus)
	}
	g, n := cutKind(focus)
	lg, ln := cutKind(layer)
	if g+"/" == unlistedPre {
		g = n // a group's unlisted processes: the layer stands for the group
	}
	if lg+"/" == unlistedPre {
		lg = ln
	}
	switch {
	case kind == kindCg && src == focusProc && g != "" && ln == g, kind == kindProc && src == focusCg && lg != "" && lg == n:
		return true
	case kind == kindNet || src == focusNet: // a program: compare comms
		return normProg(ln) == normProg(n)
	}
	return false
}

func cutKind(s string) (string, string) {
	for i := range len(s) {
		if s[i] == '/' {
			return s[:i], s[i+1:]
		}
	}
	return "", s
}

// stackHit is the layer under (col, y): the first cumulative top at or above y in draw order; "" outside the stack.
func stackHit(order []int, layers []Layer, tops [][]float32, ymap func(float64) float32, col, y int) string {
	for k, li := range order {
		if col < 0 || col >= len(tops[k]) {
			return ""
		}
		if float32(y) >= ymap(float64(tops[k][col])) {
			return layers[li].Name
		}
	}
	return ""
}

// lineHit is the spec whose line is within tol px of y at col, the nearest one; "" when none.
func lineHit(specs []lineSpec, cols [][]chart.Column, ymap func(float64) float32, col, y, tol int) string {
	best, name := float64(tol)+1, ""
	for i, sp := range specs {
		if sp.name == "" || sp.legendOnly || col < 0 || col >= len(cols[i]) {
			continue
		}
		c := cols[i][col]
		if c.N == 0 || math.IsNaN(c.Mean) {
			continue
		}
		if d := math.Abs(float64(ymap(c.Mean*sp.scale)) - float64(y)); d < best {
			best, name = d, sp.name
		}
	}
	return name
}
