package sample

import (
	"bytes"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// HostSampler reads host CPU, memory and PSI from procfs under Root
// ("/" in production, testdata in tests). Not safe for concurrent use.
type HostSampler struct {
	Root string

	buf     []byte
	prevCPU [8]uint64 // user nice system idle iowait irq softirq steal
	haveCPU bool
	// prevCores/curCores swap each tick so the per-core parse does not allocate.
	prevCores, curCores [][8]uint64
	prevPSI             [3]psiPrev // cpu, memory, io
}

func (h *HostSampler) read(rel string) ([]byte, error) { return h.readMax(rel, 0) }

// readMax is read stopping after max bytes (0 = no limit), for files a process controls.
func (h *HostSampler) readMax(rel string, max int) ([]byte, error) {
	f, err := os.Open(filepath.Join(h.Root, rel))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if h.buf == nil {
		h.buf = make([]byte, 0, 4096)
	}
	h.buf = h.buf[:0]
	for {
		if max > 0 && len(h.buf) >= max {
			return h.buf[:max], nil
		}
		if len(h.buf) == cap(h.buf) {
			h.buf = append(h.buf, 0)[:len(h.buf)]
		}
		n, err := f.Read(h.buf[len(h.buf):cap(h.buf)])
		h.buf = h.buf[:len(h.buf)+n]
		if err == io.EOF {
			return h.buf, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func (h *HostSampler) Sample(now time.Time) (Host, error) {
	var out Host
	if err := h.cpu(&out); err != nil {
		return out, err
	}
	if err := h.mem(&out); err != nil {
		return out, err
	}
	h.psi(&out, now)
	// Root space is best effort: a statfs failure must not fail the tick.
	if free, total, err := statFree(h.Root); err == nil {
		out.RootFree, out.RootTotal = free, total
	}
	return out, nil
}

func (h *HostSampler) cpu(out *Host) error {
	b, err := h.read("proc/stat")
	if err != nil {
		return err
	}
	line, _, _ := bytes.Cut(b, []byte("\n"))
	f := bytes.Fields(line)
	if len(f) < 9 || string(f[0]) != "cpu" {
		return errBadFormat("proc/stat")
	}
	out.NCPU = 0
	cores, coresOK := h.curCores[:0], true
	for _, l := range bytes.Split(b, []byte("\n")) {
		if len(l) > 3 && string(l[:3]) == "cpu" && l[3] >= '0' && l[3] <= '9' {
			out.NCPU++
			c, ok := parseCoreLine(l)
			coresOK = coresOK && ok
			cores = append(cores, c)
		}
	}
	prevCores := h.prevCores
	if coresOK {
		out.Cores = coreCPU(prevCores, cores)
		h.prevCores, h.curCores = cores, prevCores[:0]
	} else { // a malformed cpuN line: gap now and next tick
		h.prevCores, h.curCores = nil, cores[:0]
	}
	var cur [8]uint64
	for i := range cur {
		cur[i], err = strconv.ParseUint(string(f[i+1]), 10, 64)
		if err != nil {
			return err
		}
	}
	prev, had := h.prevCPU, h.haveCPU
	h.prevCPU, h.haveCPU = cur, true
	if !had {
		return nil
	}
	var d [8]float64
	var total float64
	for i := range cur {
		if cur[i] < prev[i] { // counter reset: gap
			return nil
		}
		d[i] = float64(cur[i] - prev[i])
		total += d[i]
	}
	if total == 0 {
		return nil
	}
	pct := func(v float64) float64 { return v * 100 / total }
	// guest fields are already inside user, so they are not read at all.
	out.CPU = CPUPct{
		User:   pct(d[0] + d[1]),
		System: pct(d[2] + d[5] + d[6]),
		IOWait: pct(d[4]),
		Steal:  pct(d[7]),
		Idle:   pct(d[3]),
	}
	return nil
}

// parseCoreLine reads the 8 counters after "cpuN"; ok is false when the line is short or not numeric.
func parseCoreLine(l []byte) (c [8]uint64, ok bool) {
	f := bytes.Fields(l)
	if len(f) < 9 {
		return c, false
	}
	for i := range c {
		v, err := strconv.ParseUint(string(f[i+1]), 10, 64)
		if err != nil {
			return c, false
		}
		c[i] = v
	}
	return c, true
}

// coreCPU turns two reads into per-core percentages, with the same buckets as the total. Nil when there is no
// previous read, the core count changed or any counter went backwards.
func coreCPU(prev, cur [][8]uint64) []CoreCPU {
	if len(prev) == 0 || len(prev) != len(cur) {
		return nil
	}
	out := make([]CoreCPU, len(cur))
	for i := range cur {
		var d [8]float64
		var total float64
		for j := range d {
			if cur[i][j] < prev[i][j] {
				return nil
			}
			d[j] = float64(cur[i][j] - prev[i][j])
			total += d[j]
		}
		if total == 0 { // offline or fully idle-free tick: all zeros
			continue
		}
		pct := func(v float64) float64 { return v * 100 / total }
		out[i] = CoreCPU{User: pct(d[0] + d[1]), System: pct(d[2] + d[5] + d[6]), IOWait: pct(d[4]), Steal: pct(d[7])}
	}
	return out
}

// BusyTicks is user+nice+system+irq+softirq from the latest /proc/stat read
// (guest is already inside user; idle, iowait and steal are not busy).
func (h *HostSampler) BusyTicks() uint64 {
	c := h.prevCPU
	return c[0] + c[1] + c[2] + c[5] + c[6]
}

func (h *HostSampler) mem(out *Host) error {
	b, err := h.read("proc/meminfo")
	if err != nil {
		return err
	}
	var total, avail, buffers, cached, srec, swapT, swapF uint64
	dst := map[string]*uint64{
		"MemTotal": &total, "MemAvailable": &avail, "Buffers": &buffers, "Cached": &cached,
		"SReclaimable": &srec, "SwapTotal": &swapT, "SwapFree": &swapF,
	}
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		k, v, ok := bytes.Cut(line, []byte(":"))
		p := dst[string(k)]
		if !ok || p == nil {
			continue
		}
		num, _, _ := bytes.Cut(bytes.TrimSpace(v), []byte(" "))
		n, err := strconv.ParseUint(string(num), 10, 64)
		if err != nil {
			return err
		}
		*p = n * 1024
	}
	if total == 0 {
		return errBadFormat("proc/meminfo")
	}
	out.Mem = Mem{
		Used:      sub(total, avail),
		Cache:     buffers + cached + srec,
		Available: avail,
		SwapUsed:  sub(swapT, swapF),
	}
	return nil
}

func sub(a, b uint64) uint64 {
	if b > a {
		return 0
	}
	return a - b
}

// psi is best effort: PSI is optional in the kernel, so a missing or
// unparsable file leaves its fields zero and never fails the tick.
func (h *HostSampler) psi(out *Host, now time.Time) {
	p := &out.PSI
	files := []struct {
		rel string
		avg [2]*float64 // some, full
		us  [2]*float64
	}{
		{"proc/pressure/cpu", [2]*float64{&p.CPUSome}, [2]*float64{&p.CPUSomeUs}},
		{"proc/pressure/memory", [2]*float64{&p.MemSome, &p.MemFull}, [2]*float64{&p.MemSomeUs, &p.MemFullUs}},
		{"proc/pressure/io", [2]*float64{&p.IOSome, &p.IOFull}, [2]*float64{&p.IOSomeUs, &p.IOFullUs}},
	}
	for i, f := range files {
		avg, tot, ok := h.readPSI(f.rel)
		if !ok {
			continue
		}
		prev := h.prevPSI[i]
		h.prevPSI[i] = psiPrev{tot: tot, at: now, ok: true}
		for k := range avg {
			if f.avg[k] != nil {
				*f.avg[k] = avg[k]
			}
		}
		secs := now.Sub(prev.at).Seconds()
		if !prev.ok || secs <= 0 {
			continue
		}
		for k := range tot {
			// counter reset: gap
			if f.us[k] != nil && tot[k] >= prev.tot[k] {
				*f.us[k] = float64(tot[k]-prev.tot[k]) / secs
			}
		}
	}
}

// readPSI parses the some/full lines of one pressure file.
func (h *HostSampler) readPSI(rel string) (avg [2]float64, tot [2]uint64, ok bool) {
	b, err := h.read(rel)
	if err != nil {
		return
	}
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		kind, rest, _ := bytes.Cut(line, []byte(" "))
		i := 0
		switch string(kind) {
		case "some":
		case "full":
			i = 1
		default:
			continue
		}
		for _, kv := range bytes.Fields(rest) {
			k, v, _ := bytes.Cut(kv, []byte("="))
			switch string(k) {
			case "avg10":
				if avg[i], err = strconv.ParseFloat(string(v), 64); err != nil {
					return avg, tot, false
				}
			case "total":
				if tot[i], err = strconv.ParseUint(string(v), 10, 64); err != nil {
					return avg, tot, false
				}
			}
		}
	}
	return avg, tot, true
}

type psiPrev struct {
	tot [2]uint64 // some, full total= in us
	at  time.Time
	ok  bool
}

type errBadFormat string

func (e errBadFormat) Error() string { return "unexpected format: " + string(e) }

// FreeBytes reports space available on path's volume. A failed statfs (or a non-Linux build)
// reports unlimited, so it never pauses recording.
func FreeBytes(path string) uint64 {
	if free, _, err := statFree(path); err == nil {
		return free
	}
	return math.MaxUint64
}
