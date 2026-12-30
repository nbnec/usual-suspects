// Command daybook samples a Linux host and streams frames over SSH.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"daybook/capctl"
	"daybook/flight"
	"daybook/logline"
	"daybook/mask"
	"daybook/sample"
	"daybook/store"
	"daybook/stream"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: daybook run [config]|stream|--version")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "--version":
		fmt.Printf("daybook %s %s\n", version, runtime.Version())
	case "run": // an optional config path, for test runs; the service uses configPath
		path := configPath
		if len(os.Args) > 2 {
			path = os.Args[2]
		}
		os.Exit(runService(path))
	case "stream": // sshd's forced command: any further arguments are ignored
		os.Exit(runRelay())
	default:
		fmt.Fprintf(os.Stderr, "daybook: unknown subcommand %q\n", os.Args[1])
		os.Exit(2)
	}
}

func runService(path string) int {
	cfg, err := LoadConfig(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "daybook:", err)
		logConfigError(err)
		return 1
	}
	return serve(context.Background(), cfg)
}

// serve runs the collector until parent ends or a signal arrives.
func serve(parent context.Context, cfg Config) int {
	if err := checkDataRoot(cfg); err != nil { // before openLog's MkdirAll
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if lf, err := openLog(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "daybook: log:", err)
	} else if lf != nil {
		defer lf.Close()
	}
	defer logline.Flush(2 * time.Second) // before the log closes
	var err error
	// Extra masking rules: add-only, installed once before Run and any sampler (mask.SetExtra is not safe later).
	rules, merr := mask.LoadExtra(absPath(cfg.MaskExtraFile))
	mask.SetExtra(rules)
	if merr != nil {
		fmt.Fprintln(os.Stderr, "daybook: mask:", merr)
		cfg.MaskErr = maskNotes(merr)
	}
	if cfg.Limits, cfg.SetRate, err = applyLimits(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "daybook:", cfg.Limits) // runs uncapped; Run reports it as a probe-error
	}
	if cfg.SetRate != nil { // the controller starts where applyLimits put the job: at the floor
		cfg.Cap = capctl.New(capRates(cfg))
	}
	st, err := store.Open(cfg.DataDir, func() uint64 { return sample.FreeBytes(cfg.DataDir) })
	if err != nil {
		fmt.Fprintln(os.Stderr, "daybook: store:", err)
		return 1
	}
	st.Floor, st.T1Days, st.T2Days, st.FlushSec = cfg.DiskFloorBytes, cfg.T1Days, cfg.T2Days, tier0FlushSec
	cfg.StartSeq = restartSeq(st.LastSeq())
	rec := flight.New(cfg.DataDir, 300, 50, 7)
	rec.Skip(st.Paused)
	srv, err := stream.Listen(cfg.SocketPath, st)
	if err != nil {
		fmt.Fprintln(os.Stderr, "daybook: socket:", err)
		st.Close()
		return 1
	}
	reads := make(chan string, readNotes)
	srv.SetReadNote(func(text string) {
		select {
		case reads <- text:
		default: // the tick has not taken the last readNotes yet: this one is dropped
		}
	})
	srv.SetCPU(procCPU)
	srv.SetPacer(newPacer(cfg))
	go srv.Serve()

	hch, hdone := make(chan health, 1), make(chan struct{})
	go func() { writeHealth(filepath.Join(cfg.DataDir, "health.json"), hch); close(hdone) }()

	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	err = Run(ctx, cfg, nil, newOut(st, rec, publishTo(srv), hch, cfg.Limits, reads), srv.SetHooks)
	stop() // a second signal now kills
	close(hch)
	<-hdone
	srv.Close()
	rec.Close()
	err = errors.Join(err, st.Close())
	if err != nil {
		fmt.Fprintln(os.Stderr, "daybook:", err)
		return 1
	}
	return 0
}

func runRelay() int {
	cfg, err := LoadConfig(configPath)
	if err != nil {
		json.NewEncoder(os.Stdout).Encode(stream.Msg{Kind: "error", Msg: "config: " + err.Error()})
		fmt.Fprintln(os.Stderr, "daybook stream:", err)
		return 2
	}
	err = stream.Relay(os.Stdin, os.Stdout, cfg.SocketPath)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, stream.ErrBadRequest):
		return 2
	default:
		fmt.Fprintln(os.Stderr, "daybook stream:", err)
		return 1
	}
}

// The read pacer's constants, provisional from the cap sweep (capbench -pace 0.8 -win 100ms); revisited after Build B's
// 24-h data.
const (
	paceShare    = 0.8
	paceWindow   = 100 * time.Millisecond
	paceMaxSleep = 250 * time.Millisecond
)

// newPacer is the history reads' pacer: nil (unpaced) with pace_reads off or when there is no cap to pace against.
func newPacer(cfg Config) *stream.Pacer { return pacerFor(cfg.PaceReads, paceRate(cfg)) }

// pacerFor is newPacer with the rate given (nil: no cap known).
func pacerFor(on bool, rate func() (float64, bool)) *stream.Pacer {
	if !on || rate == nil {
		return nil
	}
	return stream.NewPacer(rate, paceShare, paceWindow, paceMaxSleep, procCPU, time.Now, stream.SleepDone)
}

// readNotes is how many history-read notes wait for the next frame before more are dropped.
const readNotes = 16

// publishTo hands a frame and its full process list to the stream. The full list is dated by the scan it came from,
// not by the frame: between scans it is a copy.
func publishTo(srv interface {
	SetFull(int64, []sample.Proc)
	Publish(sample.Frame)
}) func(sample.Frame, []sample.Proc) {
	return func(f sample.Frame, full []sample.Proc) { srv.SetFull(f.Self.ScanT, full); srv.Publish(f) }
}

// newOut returns Run's callback: it adds the store and recorder events and the stream's history-read notes (reads, nil:
// none) to the frame, then hands it to the store, the flight recorder and the stream, and every healthEvery seconds a
// summary to hch (nil: none) carrying limits (applyLimits' state). Nothing here blocks.
func newOut(st *store.Store, rec *flight.Recorder, publish func(sample.Frame, []sample.Proc), hch chan<- health, limits string, reads <-chan string) func(sample.Frame, []sample.Proc) {
	var healthAt int64 // T of the last health offer
	var paused bool
	var dropped uint64 // count in the last store-drops event
	var dropAt int64   // T of that event
	var saved string   // a recording scheduled on the previous frame
	return func(f sample.Frame, full []sample.Proc) {
		ev := func(kind, text string) { f.Events = append(f.Events, sample.Event{T: f.T, Kind: kind, Text: text}) }
		f.Self.Paused = st.Paused()
		if p := f.Self.Paused; p != paused {
			paused = p
			if p {
				ev("recording-paused", fmt.Sprintf("free space below %d MB: 1-s history paused", st.Floor>>20))
			} else {
				ev("recording-resumed", "1-s history resumed")
			}
		}
		if d := st.Dropped(); d > dropped && (dropAt == 0 || f.T >= dropAt+60) { // at most once a minute
			ev("store-drops", fmt.Sprintf("%d frames dropped since start", d))
			dropped, dropAt = d, f.T
		}
		if saved != "" {
			ev("flight-recording", saved)
			saved = ""
		}
	drain:
		for {
			select {
			case text := <-reads:
				ev("history-read", text)
			default:
				break drain
			}
		}
		st.Append(f)
		rec.Add(f, full)
		if path, err := rec.Check(f); err != nil {
			logline.Print("daybook: flight: " + err.Error())
		} else if path != "" {
			saved = filepath.Base(path)
		}
		publish(f, full)
		if hch != nil && f.T >= healthAt+healthEvery {
			healthAt = f.T
			offerHealth(hch, health{T: f.T, Seq: f.Seq, StoreDropped: st.Dropped(), Paused: st.Paused(),
				MountState: f.Probes.MountState, Media: f.MediaStatus, SelfCPU: f.Self.CPU, SelfRSS: f.Self.RSS, MemCommit: f.Self.MemCommit, Limits: limits})
		}
	}
}

// absPath makes the extra file's path absolute for messages (a relative mask_extra_file resolves against the service's working directory).
func absPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// maskNotes turns LoadExtra's errors into probe-error texts that say how to fix them: one text per bad line
// ("path:line: reason") or one for a read failure (no line number; the whole file is not loaded). A text has several
// lines: each command stands alone on its line, the shell and elevation on the line before, so it pastes as is.
func maskNotes(err error) []string {
	shell, restart := "in an elevated PowerShell 7:", restartTask
	if runtime.GOOS != "windows" {
		shell, restart = "on this host, in bash, as root:", "systemctl restart daybook"
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		fix := `& 'C:\Windows\System32\icacls.exe' '` + pe.Path + `' /grant '*S-1-5-18:R'`
		if runtime.GOOS != "windows" {
			fix = "chown root:daybook '" + pe.Path + "' && chmod 0640 '" + pe.Path + "'"
		}
		return []string{"mask extra file " + pe.Path + " cannot be read (" + pe.Err.Error() + "), so none of its rules are loaded\n" +
			"Make it a readable file, " + shell + "\n" + fix + "\nThen restart the collector, " + shell + "\n" + restart}
	}
	lines := strings.Split(err.Error(), "\n")
	for i, l := range lines {
		lines[i] = "mask extra file " + l + " (skipped); fix the line, then restart the collector, " + shell + "\n" + restart
	}
	return lines
}

// restartSeq is the first Seq after a restart. It skips 400 past the store's last: the frames lost with a killed process
// (up to the 300-frame store queue and the unflushed 10 s) were already streamed, and a client resuming inside reused
// Seqs would get no reset and silently miss frames. The stream, the store and the window take a gap in Seqs.
func restartSeq(last uint64) uint64 { return last + 1 + 400 }
