// Command catchcap makes one local-tab history request against the live collector and times it. It sends the request
// line and nothing else (no clock lines). Each catch-up costs the capped collector tens of seconds of work: run it
// sparingly.
//
//	catchcap [-slim] [-out file] [-sock path]
//
// "Store pauses" are the time to the first line plus the gap before each line that starts a new 300-frame store
// batch, detected as a gap over batchGap; the rest of the time to live is encode/send.
package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"
)

const batchGap = 1.0 // seconds between lines that marks a new store batch

func main() {
	slim := flag.Bool("slim", false, "ask for slim frames")
	out := flag.String("out", "", "write the raw lines here")
	sock := flag.String("sock", `C:\ProgramData\usualsuspects\daybook-stream\stream.sock`, "stream socket")
	flag.Parse()
	if err := run(*sock, *slim, *out); err != nil {
		fmt.Fprintln(os.Stderr, "catchcap:", err)
		os.Exit(1)
	}
}

func run(sock string, slim bool, outPath string) error {
	c, err := net.Dial("unix", sock)
	if err != nil {
		return err
	}
	defer c.Close()
	var out *os.File
	if outPath != "" {
		if out, err = os.Create(outPath); err != nil {
			return err
		}
		defer out.Close()
	}
	req := `{"fromSeq":0,"range":3600,"step":1}`
	if slim {
		req = `{"fromSeq":0,"range":3600,"step":1,"slim":true}`
	}
	t0 := time.Now()
	reqT := t0.Unix()
	if _, err := fmt.Fprintln(c, req); err != nil {
		return err
	}
	r := bufio.NewReaderSize(c, 1<<20)
	var at []float64 // arrival of each line, seconds since the request
	var bytesN int
	var commit uint64
	live := -1.0
	for live < 0 {
		c.SetReadDeadline(time.Now().Add(30 * time.Second))
		line, err := r.ReadBytes('\n')
		if err != nil {
			fmt.Println("end:", err)
			break
		}
		el := time.Since(t0).Seconds()
		at, bytesN = append(at, el), bytesN+len(line)
		if out != nil {
			out.Write(line)
		}
		if frame, t, mc := parseLine(line); frame {
			if t >= reqT { // older frames carry an earlier catch-up's peak
				commit = max(commit, mc)
			}
			if time.Now().Unix()-t <= 2 {
				live = el
			}
		}
	}
	fmt.Printf("lines=%d bytes=%.1fMB\n", len(at), float64(bytesN)/1e6)
	if len(at) == 0 {
		return nil
	}
	fmt.Printf("first line  %.2fs\n", at[0])
	if live < 0 {
		fmt.Println("time to live: not reached")
		return nil
	}
	store, other := split(at, live)
	fmt.Printf("time to live  %.2fs\n", live)
	fmt.Printf("store pauses  %.2fs  (first line + gaps over %.0fs before a batch's first line)\n", store, batchGap)
	fmt.Printf("encode/send   %.2fs\n", other)
	fmt.Printf("max self.mem_commit over frames with T >= request: %d bytes (%.1f MiB)\n", commit, float64(commit)/(1<<20))
	return nil
}

// split divides the time to live into store pauses (the wait for the first line plus every gap over batchGap) and the rest.
func split(at []float64, live float64) (store, other float64) {
	store = at[0]
	for i := 1; i < len(at); i++ {
		if g := at[i] - at[i-1]; g > batchGap {
			store += g
		}
	}
	return store, live - store
}

// parseLine reads a stream line without decoding it (a frame is ~100 KB): whether it is a frame, its T, and
// self.mem_commit (0 when absent). The prefix and key order are json.Marshal's for stream.Msg and sample.Frame.
func parseLine(line []byte) (frame bool, t int64, commit uint64) {
	if !bytes.HasPrefix(line, []byte(`{"kind":"frame"`)) {
		return
	}
	return true, intAfter(line, `"t":`), uint64(intAfter(line, `"mem_commit":`))
}

// intAfter is the integer following the first key in b, or 0.
func intAfter(b []byte, key string) int64 {
	i := bytes.Index(b, []byte(key))
	if i < 0 {
		return 0
	}
	b = b[i+len(key):]
	n := 0
	for n < len(b) && b[n] >= '0' && b[n] <= '9' {
		n++
	}
	v, _ := strconv.ParseInt(string(b[:n]), 10, 64)
	return v
}
