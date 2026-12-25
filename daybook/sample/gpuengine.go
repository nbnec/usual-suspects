package sample

import (
	"strconv"
	"strings"
)

const luidLen = len("luid_0x00000000_0x00000000")

// cutLUID splits "luid_0x…_0x…<rest>" into the lower-cased LUID and the rest.
func cutLUID(s string) (luid, rest string, ok bool) {
	if len(s) < luidLen || !strings.HasPrefix(s, "luid_0x") || s[15:18] != "_0x" {
		return "", "", false
	}
	return strings.ToLower(s[:luidLen]), s[luidLen:], true
}

// cutPID splits "pid_N_<rest>".
func cutPID(s string) (pid int, rest string, ok bool) {
	s, ok = strings.CutPrefix(s, "pid_")
	if !ok {
		return 0, "", false
	}
	n, rest, ok := strings.Cut(s, "_")
	pid, err := strconv.Atoi(n)
	return pid, rest, ok && err == nil
}

// ParseEngineInstance parses a GPU Engine instance name,
// "pid_<pid>_luid_0x<hi>_0x<lo>_phys_<p>_eng_<n>_engtype_<type>". The LUID and type come back lower-cased.
// shortcut: phys is ignored (it is 0 unless adapters are linked, which laptops don't do).
func ParseEngineInstance(name string) (pid int, luid string, eng int, engType string, ok bool) {
	pid, rest, ok := cutPID(name)
	if !ok {
		return
	}
	if luid, rest, ok = cutLUID(rest); !ok {
		return
	}
	_, rest, ok1 := strings.Cut(rest, "_eng_")
	n, typ, ok2 := strings.Cut(rest, "_engtype_")
	eng, err := strconv.Atoi(n)
	if !ok1 || !ok2 || err != nil || typ == "" {
		return 0, "", 0, "", false
	}
	return pid, luid, eng, strings.ToLower(typ), true
}

func clampPct(v float64) float64 { return min(max(v, 0), 100) }

// GPUAggregate folds GPU Engine utilisation the way Task Manager does. An engine's load is the sum over its pids;
// an adapter's load per engine type is the max over that type's engines. A pid's load per adapter and type is the max
// over engines; its Util per adapter is the max over types, Kind the argmax. Both maps are keyed by LUID
// (ProcGPU.Key holds the LUID too); pids with no load are left out. Every value is clamped to 0-100.
func GPUAggregate(samples map[string]float64) (perPID map[int]map[string]ProcGPU, perAdapter map[string]map[string]float64) {
	type engine struct {
		luid string
		n    int
		typ  string
	}
	type pidType struct {
		pid       int
		luid, typ string
	}
	sum := map[engine]float64{}
	pidMax := map[pidType]float64{}
	for name, v := range samples {
		pid, luid, n, typ, ok := ParseEngineInstance(name)
		if !ok {
			continue
		}
		v = clampPct(v)
		sum[engine{luid, n, typ}] += v
		k := pidType{pid, luid, typ}
		pidMax[k] = max(pidMax[k], v)
	}
	perAdapter = map[string]map[string]float64{}
	for e, s := range sum {
		m := perAdapter[e.luid]
		if m == nil {
			m = map[string]float64{}
			perAdapter[e.luid] = m
		}
		m[e.typ] = max(m[e.typ], clampPct(s))
	}
	perPID = map[int]map[string]ProcGPU{}
	for k, v := range pidMax {
		if v <= 0 {
			continue
		}
		m := perPID[k.pid]
		if m == nil {
			m = map[string]ProcGPU{}
			perPID[k.pid] = m
		}
		g := m[k.luid]
		if v > g.Util || (v == g.Util && k.typ < g.Kind) { // ties go to the first type by name: stable
			g = ProcGPU{Key: k.luid, Util: v, Kind: k.typ, Mem: g.Mem}
		}
		m[k.luid] = g
	}
	return perPID, perAdapter
}
