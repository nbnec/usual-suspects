// Display-only program names for legends, hover labels and side panels. Keys stay technical (a layer name, a focus, a
// highlight); only the string drawn changes, by Settings > Program names.
package main

import (
	"slices"
	"strings"
)

type nameKind int

const (
	nameProc  nameKind = iota // a process layer: "group/comm"
	nameGroup                 // a cgroup-style layer: "kind/name" (charts.go)
	nameNet                   // a constable program name
)

type namePlace int

const (
	placeLegend namePlace = iota
	placeFull             // hover label, side panel, legend menu header
)

// nameSrc is the host's friendly-name cache ("group/comm" -> name) and service table; svc nil means the server.
type nameSrc struct{ names, svc map[string]string }

func synthetic(key string) bool {
	return key == "other" || key == "exited" || strings.HasPrefix(key, "unattributed/") || strings.HasPrefix(key, unlistedPre)
}

// techOf is the string drawn today.
func techOf(key string, kind nameKind) string {
	if g, ok := strings.CutPrefix(key, unlistedPre); ok {
		return g + " (not listed)"
	}
	if kind == nameGroup {
		_, n := cutKind(key)
		return n
	}
	return key
}

// cached is the one friendly name shared by every cache entry that ok accepts, and how many distinct names they hold
// (0 none, 1 shared, 2 conflicting).
func cached(names map[string]string, ok func(group, comm string) bool) (name string, n int) {
	for k, v := range names {
		if g, c := cutKind(k); ok(g, c) {
			if n == 0 {
				name, n = v, 1
			} else if v != name {
				n = 2
			}
		}
	}
	return name, n
}

func groupEntries(name string) func(g, _ string) bool {
	return func(g, _ string) bool { return g == name }
}

func netEntries(key string) func(g, c string) bool {
	nk := normProg(key)
	return func(_, c string) bool { return normProg(c) == nk }
}

func friendlyOf(key string, kind nameKind, src nameSrc) string {
	tech := techOf(key, kind)
	if synthetic(key) {
		return tech
	}
	switch kind {
	case nameProc:
		if n := src.names[key]; n != "" {
			return n
		}
		g, c := cutKind(key)
		return friendlyName(procRow{Group: g, Comm: c}, src.svc)
	case nameGroup:
		k, name := cutKind(key)
		if src.svc == nil || (k != "winsvc" && k != "app") {
			return name
		}
		if n := src.svc[name]; n != "" && k == "winsvc" {
			return n
		}
		if n, c := cached(src.names, groupEntries(name)); c == 1 {
			return n
		}
		return name
	default:
		// Only the program's own group: a task's or service's entry names that task or service, not the program.
		nk := normProg(key)
		n, c := cached(src.names, func(g, cm string) bool {
			ncm := normProg(cm)
			return ncm == nk && strings.EqualFold(g, ncm)
		})
		if c == 1 {
			return n
		}
		return key
	}
}

// nameMissing reports that the cache could still teach the name; the fetch asks only for these.
func nameMissing(key string, kind nameKind, src nameSrc) bool {
	if synthetic(key) {
		return false
	}
	switch kind {
	case nameProc:
		_, ok := src.names[key]
		return src.svc != nil && !ok
	case nameGroup:
		k, name := cutKind(key)
		if src.svc == nil {
			return false
		}
		_, c := cached(src.names, groupEntries(name))
		return (k == "app" && c == 0) || (k == "winsvc" && c == 0 && src.svc[name] == "")
	default:
		_, c := cached(src.names, netEntries(key))
		return c == 0
	}
}

func shownName(mode, key string, kind nameKind, src nameSrc, place namePlace) string {
	f := ""
	if mode != "technical" { // friendlyOf is the costly part, and Technical never reads it
		f = friendlyOf(key, kind, src)
	}
	return formName(mode, key, kind, f, place)
}

// formName is key's name in mode given its friendly name f.
func formName(mode, key string, kind nameKind, f string, place namePlace) string {
	tech := techOf(key, kind)
	if mode == "technical" || synthetic(key) {
		return tech
	}
	if mode == "friendly" || place == placeLegend {
		return f
	}
	comm := tech
	if kind == nameProc {
		_, comm = cutKind(key)
	}
	if strings.EqualFold(f, comm) { // not normProg: "Firefox" vs "firefox.exe" still shows the file name
		return f
	}
	return f + " (" + comm + ")"
}

// fallback reports that key's friendly name f is only its technical form (a comm, a group, the key's own name), which the
// rules leave alone.
func fallback(key string, kind nameKind, f string) bool {
	if kind == nameProc {
		g, c := cutKind(key)
		return f == g || f == c
	}
	return f == techOf(key, kind)
}

// ownFriendly is key's friendly name without " +N" when it has one of its own, else "".
func ownFriendly(key string, kind nameKind, f string) string {
	if synthetic(key) || fallback(key, kind, f) {
		return ""
	}
	return cutCount(f, " +")
}

// shortFull is formName's placeFull form with only the friendly part shortened: " (comm)" is decided on f itself.
func shortFull(mode, key string, kind nameKind, f string, sh *shortener) string {
	full := formName(mode, key, kind, f, placeFull)
	if mode == "technical" || synthetic(key) {
		return full
	}
	return sh.shortName(f, fallback(key, kind, f)) + full[len(f):]
}

const legendRunes = 24

// capName cuts s to legendRunes runes, the last an ellipsis.
func capName(s string) string {
	if r := []rune(s); len(r) > legendRunes {
		return string(r[:legendRunes-1]) + "…"
	}
	return s
}

// layerNames is each layer's legend, long and full name in mode. long and full are the unshortened legend and full
// names: a legend name two layers share becomes the Both full form for them, then the technical one if still shared,
// in long and full alike (no two layers of a chart share a label anywhere). leg is the drawn legend name: the friendly
// name shortened and capped; a label two layers share falls back for them to the uncut short name, then long, then
// technical, counting the whole legend again at each step. own is each layer's ownFriendly ("" in Technical). Technical
// draws the keys' names as they are.
func layerNames(mode string, layers []Layer, kind nameKind, src nameSrc, sh *shortener) (leg, long, full, own []string) {
	fs, own := make([]string, len(layers)), make([]string, len(layers))
	for i, l := range layers {
		if mode != "technical" {
			fs[i] = friendlyOf(l.Name, kind, src)
		}
		long = append(long, formName(mode, l.Name, kind, fs[i], placeLegend))
		full = append(full, formName(mode, l.Name, kind, fs[i], placeFull))
	}
	if mode == "technical" {
		return slices.Clone(long), long, full, own
	}
	for _, alt := range []string{"both", "technical"} {
		n := map[string]int{}
		for _, s := range long {
			n[s]++
		}
		for i, l := range layers {
			if n[long[i]] > 1 {
				long[i] = shownName(alt, l.Name, kind, src, placeFull)
				full[i] = long[i]
			}
		}
	}
	short := make([]string, len(layers))
	for i, l := range layers {
		short[i] = long[i]
		if synthetic(l.Name) {
			leg = append(leg, long[i])
			continue
		}
		short[i] = sh.shortName(fs[i], fallback(l.Name, kind, fs[i]))
		leg, own[i] = append(leg, capName(short[i])), ownFriendly(l.Name, kind, fs[i])
	}
	for _, alt := range []func(i int) string{
		func(i int) string { return short[i] },
		func(i int) string { return long[i] },
		func(i int) string { return techOf(layers[i].Name, kind) },
	} {
		n := map[string]int{}
		for _, s := range leg {
			n[s]++
		}
		for i := range layers {
			if n[leg[i]] > 1 {
				leg[i] = alt(i)
			}
		}
	}
	return leg, long, full, own
}
