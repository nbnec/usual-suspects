package flight

import (
	"bytes"
	"compress/flate"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"daybook/sample"
)

// winRing fills r like a busy Windows host: n frames, each with procs full process entries carrying ~100-byte command lines.
func winRing(r *Recorder, n, procs int) {
	ps := make([]sample.Proc, procs)
	for i := range ps {
		ps[i] = sample.Proc{PID: 1000 + i*4, Start: 133000000000000000 + uint64(i), Comm: fmt.Sprintf("proc%04d.exe", i),
			Cmdline: `"C:\Program Files\Some Vendor\App\` + strings.Repeat("x", 50) + fmt.Sprintf(`.exe" --flag %d`, i),
			Group:   "winsvc-name+other", CPU: 0.3, RSS: 12345678, User: `NT AUTHORITY\SYSTEM`, IO: 1234}
	}
	for s := range n {
		f := sample.Frame{Seq: uint64(s + 1), T: 1767000000 + int64(s)}
		f.Host.CPU.User, f.Host.CPU.Idle = 50, 50
		f.Procs = ps[:min(20, procs)]
		f.Win = &sample.Win{Cores: make([]sample.Core, 16), GPU: make([]sample.GPU, 3)}
		if s%7 == 0 { // a few identities come and go
			ps[s%procs].PID += 100000
		}
		r.Add(f, append([]sample.Proc(nil), ps...))
	}
}

// Saving a Windows-sized ring (300 x 570 processes) must not add more than 20 MiB of heap: the collector runs
// under a 200 MiB Job Object commit cap with ~124 MiB in steady use.
func TestSavePeakHeapWindowsRing(t *testing.T) {
	dir := t.TempDir()
	r := New(dir, 300, 50, 7)
	defer r.Close()
	winRing(r, 300, 570)
	runtime.GC()
	debug.FreeOSMemory()
	var a runtime.MemStats
	runtime.ReadMemStats(&a)
	var peak uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			peak = max(peak, m.HeapInuse)
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	t0 := time.Now()
	if err := r.write(filepath.Join(dir, "x.json.z"), "test", 1767000300, r.snapshot()); err != nil {
		t.Fatal(err)
	}
	close(stop)
	<-done
	grow := int64(peak) - int64(a.HeapInuse)
	t.Logf("baseline HeapInuse %.1f MiB, save peak %.1f MiB (+%.1f MiB), %v", float64(a.HeapInuse)/(1<<20), float64(peak)/(1<<20),
		float64(grow)/(1<<20), time.Since(t0))
	if grow > 20<<20 {
		t.Fatalf("save grew the heap by %.1f MiB, budget 20 MiB", float64(grow)/(1<<20))
	}
}

// writeOld is the earlier save: deep-copied frames with command lines, one json.Encoder call into flate.
func writeOld(w io.Writer, reason string, t int64, r *Recorder) error {
	r.mu.Lock()
	frames := make([]sample.Frame, len(r.ring))
	for i, e := range r.ring {
		frames[i] = e.f
		frames[i].Procs = make([]sample.Proc, len(e.procs))
		for j, p := range e.procs {
			if c := r.cmd[key(p)]; c != nil {
				p.Cmdline = c.line
			}
			frames[i].Procs[j] = p
		}
	}
	r.mu.Unlock()
	zw, _ := flate.NewWriter(w, flate.BestSpeed)
	rec := struct {
		Trigger string         `json:"trigger"`
		T       int64          `json:"t"`
		Frames  []sample.Frame `json:"frames"`
	}{reason, t, frames}
	if err := json.NewEncoder(zw).Encode(rec); err != nil {
		return err
	}
	return zw.Close()
}

// The streamed save writes the same bytes as the old one-shot encoder, compressed and decompressed, so every
// existing reader decodes the Linux and the Windows recordings as before. Also for an empty ring and HTML-escaped text.
func TestStreamedSaveMatchesOldFormat(t *testing.T) {
	for _, n := range []int{0, 1, 5} {
		dir := t.TempDir()
		r := New(dir, 300, 50, 7)
		winRing(r, n, 9)
		if n > 0 {
			r.Add(fr(uint64(n+1), 5, 0), []sample.Proc{{PID: 7, Start: 1, Comm: "<a&b>", Cmdline: `x --q "<tag>" & é`}})
		}
		reason := "psi io some avg10 25.0% <&>"
		var old bytes.Buffer
		if err := writeOld(&old, reason, 42, r); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "new.json.z")
		if err := r.write(p, reason, 42, r.snapshot()); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		inflate := func(b []byte) []byte {
			x, err := io.ReadAll(flate.NewReader(bytes.NewReader(b)))
			if err != nil {
				t.Fatal(err)
			}
			return x
		}
		if a, b := inflate(old.Bytes()), inflate(got); !bytes.Equal(a, b) {
			t.Fatalf("%d frames: JSON differs\nold %.300s\nnew %.300s", n, a, b)
		}
		if !bytes.Equal(old.Bytes(), got) {
			t.Errorf("%d frames: compressed bytes differ (JSON identical)", n)
		}
		r.Close()
	}
}
