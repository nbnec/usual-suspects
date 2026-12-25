//go:build windows

// capbench measures the collector's hard CPU cap offline: under a Windows Job Object
// hard cap, how do the 1-s ticker's stalls and a read burst's length behave? From the capsweep tool.
//
// Workload as capsweep: about 60 MB of live decoded frames, steady per-second garbage, and a read burst of -frames
// frame decode+encodes every -burst seconds. -rate N holds a fixed cap; -adaptive drives the real daybook/capctl
// controller once a second from the machine's busy share (GetSystemTimes) and this process's CPU, and moves the job's
// rate as the collector does (no run queue: rqFresh is false). -pace share sleeps a burst whenever its CPU over the last
// -win exceeds share x the current cap; at the adaptive ceiling it does not pace.
//
// It caps only itself. Run it serially, never while another session measures.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"sort"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"daybook/capctl"
	"daybook/sample"
)

type jobCPURate struct{ ControlFlags, CpuRate uint32 }

var (
	job        windows.Handle
	sysTimes   = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemTimes")
	ncpu       = capctl.CPUCount()
	fixedRate  uint32 // -rate, when not adaptive
	controller *capctl.Ctl
)

func setRate(rate uint32) error {
	r := jobCPURate{0x1 | 0x4, rate} // ENABLE | HARD_CAP
	_, err := windows.SetInformationJobObject(job, windows.JobObjectCpuRateControlInformation, uintptr(unsafe.Pointer(&r)), uint32(unsafe.Sizeof(r)))
	return err
}

func capSelf(rate uint32) error {
	var err error
	if job, err = windows.CreateJobObject(nil, nil); err != nil {
		return err
	}
	if err := setRate(rate); err != nil {
		return err
	}
	var m windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	m.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
	m.ProcessMemoryLimit = 300 << 20
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&m)), uint32(unsafe.Sizeof(m))); err != nil {
		return err
	}
	return windows.AssignProcessToJobObject(job, windows.CurrentProcess())
}

// cpu is the process's CPU time from its cycle count (exact, unlike GetProcessTimes' 15.6 ms ticks).
func cpu() time.Duration {
	c, err := sample.ProcessCycles(windows.CurrentProcess())
	if err != nil {
		return 0
	}
	return time.Duration(float64(c) / sample.CycleHz() * 1e9)
}

// systemTimes returns idle and busy (kernel - idle + user) 100-ns totals over all CPUs.
func systemTimes() (idle, busy uint64) {
	var i, k, u windows.Filetime
	sysTimes.Call(uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	v := func(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }
	return v(i), v(k) - v(i) + v(u)
}

// current is the cap in force and whether pacing is off (the adaptive ceiling).
func current() (rate uint32, atCeiling bool) {
	if controller != nil {
		return controller.Current(), controller.AtCeiling()
	}
	return fixedRate, false
}

type pacer struct {
	mu    sync.Mutex
	share float64
	win   time.Duration
	hist  []struct {
		t time.Time
		c time.Duration
	}
	slept time.Duration
}

func (p *pacer) pause() {
	if p == nil {
		return
	}
	for {
		rate, atCeiling := current()
		if atCeiling {
			return
		}
		limit := time.Duration(p.share * capctl.Pct(rate, ncpu) / 100 * float64(p.win)) // CPU allowed per window
		now, c := time.Now(), cpu()
		p.mu.Lock()
		p.hist = append(p.hist, struct {
			t time.Time
			c time.Duration
		}{now, c})
		for len(p.hist) > 1 && now.Sub(p.hist[0].t) > p.win {
			p.hist = p.hist[1:]
		}
		used, span := c-p.hist[0].c, now.Sub(p.hist[0].t)
		p.mu.Unlock()
		if span < p.win/4 || used <= time.Duration(float64(limit)*float64(span)/float64(p.win)) {
			return
		}
		time.Sleep(5 * time.Millisecond)
		p.mu.Lock()
		p.slept += 5 * time.Millisecond
		p.mu.Unlock()
	}
}

func main() {
	rate := flag.Int("rate", 62, "fixed cpu_rate (ignored with -adaptive)")
	adaptive := flag.Bool("adaptive", false, "drive the daybook/capctl controller between -floor and -ceil")
	floorPct := flag.Float64("floor", 15, "adaptive floor, % of one core")
	ceilPct := flag.Float64("ceil", 50, "adaptive ceiling, % of one core")
	secs := flag.Int("secs", 180, "run time")
	burst := flag.Int("burst", 20, "seconds between read bursts")
	nFrames := flag.Int("frames", 600, "frames per burst (decode+encode each)")
	paceShare := flag.Float64("pace", 0, "pace bursts to this share of the cap (0 = off)")
	win := flag.Duration("win", 100*time.Millisecond, "pacing window")
	frameFile := flag.String("frame", "", "NDJSON with frame lines")
	prio := flag.Bool("prio", false, "run as the collector does: above-normal class, tick thread at THREAD_PRIORITY_HIGHEST")
	trace := flag.Bool("trace", false, "print one line per second: host busy, self60, rate, tick ms, in a burst")
	flag.Parse()
	if sample.CycleHz() <= 0 { // calibrated before the cap
		fmt.Println("no cycle clock")
		os.Exit(1)
	}
	debug.SetMemoryLimit(225 << 20)
	start := uint32(*rate)
	if *adaptive {
		controller = capctl.New(capctl.Rate(*floorPct, ncpu), capctl.Rate(*ceilPct, ncpu))
		start = controller.Current()
	} else {
		fixedRate = start
	}
	if err := capSelf(start); err != nil {
		fmt.Println("cap failed:", err)
		os.Exit(1)
	}
	f, err := os.Open(*frameFile)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var line []byte
	for sc.Scan() {
		if len(sc.Bytes()) > 20000 {
			line = append([]byte(nil), sc.Bytes()...)
			break
		}
	}
	decode := func() map[string]any { var v map[string]any; json.Unmarshal(line, &v); return v }

	live := make([]map[string]any, 150)
	for i := range live {
		live[i] = decode()
	}
	go func() {
		i := 0
		for range time.Tick(time.Second) {
			for range 3 {
				b, _ := json.Marshal(decode())
				_ = b
			}
			live[i%len(live)] = decode()
			i++
		}
	}()
	var p *pacer
	if *paceShare > 0 {
		p = &pacer{share: *paceShare, win: *win}
	}
	var bmu sync.Mutex
	var bursts []float64
	var burstCPU time.Duration
	var inBurst bool
	go func() {
		time.Sleep(5 * time.Second)
		for range time.Tick(time.Duration(*burst) * time.Second) {
			t0, c0 := time.Now(), cpu()
			bmu.Lock()
			inBurst = true
			bmu.Unlock()
			for k := 0; k < *nFrames; k++ {
				b, _ := json.Marshal(decode())
				_ = b
				if k%4 == 0 {
					p.pause()
				}
			}
			bmu.Lock()
			inBurst = false
			bursts = append(bursts, time.Since(t0).Seconds())
			burstCPU += cpu() - c0
			bmu.Unlock()
		}
	}()

	runtime.LockOSThread()
	if *prio {
		windows.SetPriorityClass(windows.CurrentProcess(), windows.ABOVE_NORMAL_PRIORITY_CLASS)
		// x/sys lacks SetThreadPriority; 2 = THREAD_PRIORITY_HIGHEST, as daybook's threadprio_windows.go
		windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadPriority").Call(uintptr(windows.CurrentThread()), 2)
	}
	var durs []float64
	var burstSecs, burstAtCeil, changes int
	maxSelf := 0.0
	idle0, busy0 := systemTimes()
	proc0 := cpu()
	begin := time.Now()
	next := begin.Truncate(time.Second).Add(time.Second)
	for time.Since(begin) < time.Duration(*secs)*time.Second {
		time.Sleep(time.Until(next))
		t0 := time.Now()
		for time.Since(t0) < time.Millisecond {
		}
		_ = decode()
		tick := float64(time.Since(t0).Microseconds()) / 1000
		durs = append(durs, tick)
		// the controller, as daybook's tick runs it: after the frame, with the rate in force during this second
		idle1, busy1 := systemTimes()
		hostBusy := 0.0
		if d := (idle1 - idle0) + (busy1 - busy0); d > 0 {
			hostBusy = float64(busy1-busy0) / float64(d) * 100
		}
		idle0, busy0 = idle1, busy1
		proc1 := cpu()
		rateNow, _ := current()
		bmu.Lock()
		b := inBurst
		bmu.Unlock()
		if b {
			burstSecs++
			if controller != nil && controller.AtCeiling() {
				burstAtCeil++
			}
		}
		if controller != nil {
			r, change := controller.Step(t0, hostBusy, 0, false, proc1-proc0)
			if change {
				if err := setRate(r); err != nil {
					fmt.Println("setRate failed:", err)
				} else {
					controller.Accepted(r)
					changes++
				}
			}
			if controller.Eligible() {
				maxSelf = max(maxSelf, controller.Self60())
			}
		}
		proc0 = proc1
		if *trace {
			self := -1.0
			if controller != nil && controller.Eligible() {
				self = controller.Self60()
			}
			fmt.Printf("TRACE t=%d busy=%.1f self60=%.1f rate=%d tickMs=%.1f burst=%v\n", t0.Unix(), hostBusy, self, rateNow, tick, b)
		}
		next = next.Add(time.Second)
		for !next.After(time.Now()) {
			next = next.Add(time.Second)
		}
	}
	sort.Float64s(durs)
	n := func(th float64) int {
		k := 0
		for _, v := range durs {
			if v > th {
				k++
			}
		}
		return k
	}
	bmu.Lock()
	sort.Float64s(bursts)
	med, mx, perBurst := 0.0, 0.0, 0.0
	if len(bursts) > 0 {
		med, mx = bursts[len(bursts)/2], bursts[len(bursts)-1]
		perBurst = burstCPU.Seconds() / float64(len(bursts))
	}
	bmu.Unlock()
	mode := fmt.Sprintf("rate=%d (%.1f %% of one core)", *rate, capctl.Pct(uint32(*rate), ncpu))
	if controller != nil {
		mode = fmt.Sprintf("adaptive %.0f..%.0f %% (%d..%d) changes=%d burstSecsAtCeiling=%d/%d self60max=%.1f", *floorPct, *ceilPct,
			capctl.Rate(*floorPct, ncpu), capctl.Rate(*ceilPct, ncpu), changes, burstAtCeil, burstSecs, maxSelf)
	}
	slept := 0.0
	if p != nil {
		p.mu.Lock()
		slept = p.slept.Seconds()
		p.mu.Unlock()
	}
	fmt.Printf("SUMMARY %s pace=%.2f win=%v ticks=%d p99=%.1f max=%.1f >100ms=%d >300ms=%d >500ms=%d bursts=%d burstWall med=%.2fs max=%.2fs burstCPU=%.3fs paceSlept=%.1fs\n",
		mode, *paceShare, *win, len(durs), durs[int(.99*float64(len(durs)-1))], durs[len(durs)-1],
		n(100), n(300), n(500), len(bursts), med, mx, perBurst, slept)
}
