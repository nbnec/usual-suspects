// Command catchbench measures the CPU one local-tab catch-up costs the collector, offline: it loads a captured hour
// of frames into a fresh store, serves it with a real stream.Server and replays the window's 60-minute request from a
// child process. The prediction scales the two CPU shares by the factors measured live under the Job Object cap.
//
//	catchbench -frames hour.ndjson [-slim] [-runs 10] [-cpu-rate 62] [-synthIOWrite=false]
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"daybook/sample"
	"daybook/store"
	"daybook/stream"
)

// Slowdown factors, live (capped) seconds per CPU-second, from a calibration run.
const (
	kStore = 24.59 // 35.92 s live store pauses / 1.461 median storeCPU
	kSend  = 21.55 // 10.69 s live encode/send / 0.496 median sendCPU
)

// avail is the CPU left for catch-up under cpu_rate r, in % of one core on 16 logical CPUs: 0.94 is the collector's
// own steady sampling. The live factors scale by avail(31)/avail(r).
func avail(r int) float64 { return float64(r)*16/100 - 0.94 }

const appendBatch = 250 // under the store's 300-slot queue

func main() {
	frames := flag.String("frames", "", "NDJSON of {\"kind\":\"frame\",\"frame\":...} lines")
	slim := flag.Bool("slim", false, "ask for slim frames")
	runs := flag.Int("runs", 10, "runs")
	cpuRate := flag.Int("cpu-rate", 62, "Job Object cpu_rate to predict for (k_store and k_send are calibrated at 31)")
	synth := flag.Bool("synthIOWrite", true, "set IOWrite = IO/2 on procs that have none, for a capture that predates the field")
	client := flag.Bool("client", false, "internal: the child that reads the catch-up")
	sock := flag.String("sock", "", "internal: socket path")
	want := flag.Int("n", 0, "internal: frames to read")
	flag.Parse()
	if *client {
		os.Exit(runClient(*sock, *want, *slim))
	}
	if *frames == "" {
		fatal("need -frames")
	}
	if avail(*cpuRate) <= 0 {
		fatal("-cpu-rate leaves no CPU beyond the collector's own sampling")
	}
	scale := avail(31) / avail(*cpuRate)
	if err := checkClock(); err != nil {
		fatal(err)
	}
	fs, err := load(*frames)
	if err != nil {
		fatal(err)
	}
	if *synth {
		for i := range fs {
			for j := range fs[i].Procs {
				if p := &fs[i].Procs[j]; p.IOWrite == 0 && p.IO > 0 {
					p.IOWrite = p.IO / 2
				}
			}
		}
	}
	var tot, st, sd, pred, predN, wall, med []float64
	var bytesN int
	for i := 0; i < *runs; i++ {
		r, err := runOnce(fs, *slim)
		if err != nil {
			fatal(fmt.Errorf("run %d: %w", i+1, err))
		}
		fmt.Printf("run %2d: total %.3f  store %.3f  send %.3f  wall %.2fs  bytes %d  frame median %d B\n", i+1, r.total, r.store, r.total-r.store, r.wall, r.bytes, r.med)
		tot, st, sd, wall, bytesN = append(tot, r.total), append(st, r.store), append(sd, r.total-r.store), append(wall, r.wall), r.bytes
		med = append(med, float64(r.med))
		pred = append(pred, r.store*kStore+(r.total-r.store)*kSend)
		predN = append(predN, pred[len(pred)-1]*scale)
	}
	fmt.Printf("frames %d  bytes %d  runs %d\n", len(fs), bytesN, *runs)
	for _, l := range []struct {
		name string
		v    []float64
	}{{"total CPU-s", tot}, {"storeCPU", st}, {"sendCPU", sd}, {"wall s", wall}, {"frame line bytes", med}, {"predicted @31 s", pred}, {fmt.Sprintf("predicted @%d s", *cpuRate), predN}} {
		fmt.Printf("%-16s median %.3f  min %.3f  max %.3f\n", l.name, median(l.v), slices.Min(l.v), slices.Max(l.v))
	}
	fmt.Printf("k_store %.3f  k_send %.3f (at cpu_rate 31)  cpu-rate %d  scale %.4f\n", kStore, kSend, *cpuRate, scale)
}

func fatal(v any) {
	fmt.Fprintln(os.Stderr, "catchbench:", v)
	os.Exit(1)
}

func median(v []float64) float64 {
	s := slices.Sorted(slices.Values(v))
	n := len(s)
	return (s[(n-1)/2] + s[n/2]) / 2
}

func load(path string) ([]sample.Frame, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []sample.Frame
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var m struct {
				Kind  string       `json:"kind"`
				Frame sample.Frame `json:"frame"`
			}
			if jerr := json.Unmarshal(line, &m); jerr != nil {
				return nil, jerr
			}
			if m.Kind == "frame" {
				out = append(out, m.Frame)
			}
		}
		if err != nil {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no frames", path)
	}
	return out, nil
}

type result struct {
	total, store, wall float64
	bytes, med         int
}

// timed is the store Source with a CPU clock that stops while the caller's fn (sendFrame) runs, so the CPU outside fn
// is the store's and the CPU inside it is encode/send, with no apportioning.
type timed struct {
	*store.Store
	total, store float64
}

func (t *timed) SinceEach(seq uint64, limit, batch int, pause func(int) bool, fn func([]sample.Frame) bool) error {
	t.total, t.store = 0, 0
	start := procCPU()
	mark := start
	err := t.Store.SinceEach(seq, limit, batch, pause, func(h []sample.Frame) bool {
		in := procCPU()
		t.store += in - mark
		ok := fn(h)
		mark = procCPU()
		return ok
	})
	end := procCPU()
	t.store += end - mark
	t.total = end - start
	return err
}

func runOnce(fs []sample.Frame, slim bool) (result, error) {
	dir, err := os.MkdirTemp("", "catchbench")
	if err != nil {
		return result{}, err
	}
	defer os.RemoveAll(dir)
	s, err := fill(dir, fs)
	if err != nil {
		return result{}, err
	}
	defer s.Close()
	src := &timed{Store: s}
	sock := filepath.Join(dir, "s.sock")
	srv, err := stream.Listen(sock, src)
	if err != nil {
		return result{}, err
	}
	go srv.Serve()
	defer srv.Close()

	args := []string{"-client", "-sock", sock, "-n", strconv.Itoa(len(fs))}
	if slim {
		args = append(args, "-slim")
	}
	t0 := time.Now()
	out, err := exec.Command(os.Args[0], args...).Output()
	wall := time.Since(t0).Seconds()
	if err != nil {
		return result{}, fmt.Errorf("client: %w", err)
	}
	var n, b, m int
	if _, err := fmt.Sscan(string(out), &n, &b, &m); err != nil || n != len(fs) {
		return result{}, fmt.Errorf("client got %d of %d frames (%q)", n, len(fs), strings.TrimSpace(string(out)))
	}
	return result{src.total, src.store, wall, b, m}, nil
}

// fill writes fs into a fresh store in dir, retimed so the newest frame is 5 s old (the request's minT keeps all of
// them), then closes and reopens it so the last minute is on disk and recover() runs as it does live.
func fill(dir string, fs []sample.Frame) (*store.Store, error) {
	s, err := store.Open(dir, nil)
	if err != nil {
		return nil, err
	}
	t0 := time.Now().Unix() - 5 - int64(len(fs)-1)
	for i, f := range fs {
		f.T, f.Seq = t0+int64(i), uint64(i+1)
		s.Append(f)
		if (i+1)%appendBatch == 0 { // Append drops frames once its 300-slot queue is full
			for s.LastSeq() < f.Seq {
				time.Sleep(time.Millisecond)
			}
		}
	}
	if err := s.Close(); err != nil {
		return nil, err
	}
	if d := s.Dropped(); d != 0 {
		return nil, fmt.Errorf("store dropped %d frames", d)
	}
	return store.Open(dir, nil)
}

// runClient sends the window's request, discards lines (counting frames by prefix, so it never throttles the server)
// and prints "frames bytes" once want frames arrived.
func runClient(sock string, want int, slim bool) int {
	c, err := net.Dial("unix", sock)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer c.Close()
	req := `{"fromSeq":0,"range":3600,"step":1}`
	if slim {
		req = `{"fromSeq":0,"range":3600,"step":1,"slim":true}`
	}
	fmt.Fprintln(c, req)
	r := bufio.NewReaderSize(c, 1<<20)
	n, b := 0, 0
	var sizes []int
	for n < want {
		c.SetReadDeadline(time.Now().Add(2 * time.Minute))
		line, err := r.ReadSlice('\n')
		if err != nil {
			fmt.Fprintln(os.Stderr, "client:", err)
			break
		}
		b += len(line)
		if bytes.HasPrefix(line, []byte(`{"kind":"frame"`)) {
			n++
			sizes = append(sizes, len(line))
		}
	}
	slices.Sort(sizes)
	m := 0
	if len(sizes) > 0 {
		m = sizes[len(sizes)/2]
	}
	fmt.Println(n, b, m)
	if n != want {
		return 1
	}
	return 0
}
