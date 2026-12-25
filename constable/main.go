// constable: per-program network traffic for the Usual Suspects window.
//
// Source: the kernel ETW provider Microsoft-Windows-Kernel-Network, the same one Resource Monitor uses. Opening it needs
// administrator rights, so the installed copy (under C:\Program Files\usualsuspects, admin-only folder) runs as SYSTEM under
// the scheduled task "\usualsuspects\constable". A Python version could not keep up with thousands of
// kernel callbacks per second (its interpreter lock stalled every other thread).
//
// Output, bytes/s per executable path, [up, down, up_tailnet, down_tailnet] (the tailnet pair is part of up/down):
//   - every 250 ms a UDP datagram to 127.0.0.1:47811 (the dashboard window listens there)
//   - every 2 s  <state>\constable.json;  every 60 s <state>\constable-health.json (events per ID, lost, late)
// Events are bucketed by their own timestamp and a bucket is published 2 s after it ends, because ETW hands events over in
// batches about once a second. Loopback traffic is skipped. "tailnet" = traffic to/from Tailscale addresses (100.64.0.0/10,
// fd7a:115c:a1e0::/48); the same bytes leave the Wi-Fi again inside tailscaled's encrypted UDP.
// Standard library only: nothing is downloaded to build it.
//
// Usage: constable.exe [-state DIR] [-selftest SECONDS]
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	session  = TraceSession
	bucket   = 250 * time.Millisecond
	delay    = 2 * time.Second // 1.2 s left ~30 % of events late (elevated selftest)
	udpAddr  = "127.0.0.1:47811"
	keywords = 0x10 | 0x20 // KERNEL_NETWORK_KEYWORD_IPV4 | _IPV6
)

// Microsoft-Windows-Kernel-Network {7DD42A49-5329-4832-8DFD-43D979153A88}
var provider = [16]byte{0x49, 0x2A, 0xD4, 0x7D, 0x29, 0x53, 0x32, 0x48, 0x8D, 0xFD, 0x43, 0xD9, 0x79, 0x15, 0x3A, 0x88}

var (
	advapi            = syscall.NewLazyDLL("advapi32.dll")
	pStartTrace       = advapi.NewProc("StartTraceW")
	pControlTrace     = advapi.NewProc("ControlTraceW")
	pEnableTraceEx2   = advapi.NewProc("EnableTraceEx2")
	pOpenTrace        = advapi.NewProc("OpenTraceW")
	pProcessTrace     = advapi.NewProc("ProcessTrace")
	pCloseTrace       = advapi.NewProc("CloseTrace")
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	pOpenProcess      = kernel32.NewProc("OpenProcess")
	pQueryFullImage   = kernel32.NewProc("QueryFullProcessImageNameW")
	pCloseHandle      = kernel32.NewProc("CloseHandle")
)

// Struct layouts (x64), checked against an earlier prototype:
// EVENT_TRACE_PROPERTIES 120 bytes (+ name), EVENT_TRACE_LOGFILEW 448, EVENT_RECORD: Id@40 TimeStamp@16 UserDataLength@86 UserData@96.
const propsSize = 120

func put32(b []byte, off int, v uint32) { *(*uint32)(unsafe.Pointer(&b[off])) = v }

func newProps() []byte {
	b := make([]byte, propsSize+1024)
	put32(b, 0, uint32(len(b))) // Wnode.BufferSize
	put32(b, 40, 1)             // Wnode.ClientContext: QPC timestamps
	put32(b, 44, 0x00020000)    // Wnode.Flags: WNODE_FLAG_TRACED_GUID
	put32(b, 48, 64)            // BufferSize (KB)
	put32(b, 52, 8)             // MinimumBuffers
	put32(b, 56, 64)            // MaximumBuffers
	put32(b, 64, 0x00000100)    // LogFileMode: EVENT_TRACE_REAL_TIME_MODE
	put32(b, 68, 1)             // FlushTimer: 1 s
	put32(b, 116, propsSize)    // LoggerNameOffset
	return b
}

// stopSession stops constable's session, which outlives its process; "not found" (and any other error) is ignored.
func stopSession() {
	b := newProps()
	name, _ := syscall.UTF16PtrFromString(session)
	pControlTrace.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&b[0])), 1) // EVENT_TRACE_CONTROL_STOP
}

// ---------- aggregation ----------

type counts [4]uint64 // up, down, up_tailnet, down_tailnet

type agg struct {
	mu        sync.Mutex
	buckets   map[int64]map[uint32]*counts
	published int64
	seen      map[uint16]uint64
	late      uint64
}

var A = &agg{buckets: map[int64]map[uint32]*counts{}, seen: map[uint16]uint64{}}

func isLoop4(a []byte) bool { return a[0] == 127 }
func isTail4(a []byte) bool { return a[0] == 100 && a[1] >= 64 && a[1] <= 127 }
func isLoop6(a []byte) bool {
	for i := 0; i < 15; i++ {
		if a[i] != 0 {
			return false
		}
	}
	return a[15] == 1
}
func isTail6(a []byte) bool {
	return a[0] == 0xfd && a[1] == 0x7a && a[2] == 0x11 && a[3] == 0x5c && a[4] == 0xa1 && a[5] == 0xe0
}

// onEvent is called by ProcessTrace for every event (on the goroutine's locked OS thread). It must stay cheap.
func onEvent(rec uintptr) uintptr {
	id := *(*uint16)(unsafe.Pointer(rec + 40))
	ts := *(*int64)(unsafe.Pointer(rec + 16)) // FILETIME (ProcessTrace converts QPC to system time)
	n := int(*(*uint16)(unsafe.Pointer(rec + 86)))
	ud := *(*uintptr)(unsafe.Pointer(rec + 96))
	var send, v6 bool
	switch id {
	case 10, 42: // TCP / UDP data sent, IPv4
		send = true
	case 11, 43: // received, IPv4
	case 26, 58: // sent, IPv6
		send, v6 = true, true
	case 27, 59: // received, IPv6
		v6 = true
	default:
		A.mu.Lock()
		A.seen[id]++
		A.mu.Unlock()
		return 0
	}
	if n < 16 || (v6 && n < 40) || ud == 0 {
		return 0
	}
	d := unsafe.Slice((*byte)(unsafe.Pointer(ud)), n)
	pid := *(*uint32)(unsafe.Pointer(&d[0]))
	size := uint64(*(*uint32)(unsafe.Pointer(&d[4])))
	var tail bool
	if v6 {
		a, b := d[8:24], d[24:40]
		if isLoop6(a) || isLoop6(b) {
			return 0
		}
		tail = isTail6(a) || isTail6(b)
	} else {
		a, b := d[8:12], d[12:16]
		if isLoop4(a) || isLoop4(b) {
			return 0
		}
		tail = isTail4(a) || isTail4(b)
	}
	et := time.Unix(0, (ts-116444736000000000)*100)
	if d := time.Since(et); d > time.Minute || d < -time.Minute {
		et = time.Now()
	}
	bk := et.UnixNano() / int64(bucket)
	slot := 1 // [0] up, [1] down: all traffic; [2] up, [3] down: the tailnet part of it
	if send {
		slot = 0
	}
	A.mu.Lock()
	A.seen[id]++
	if bk <= A.published { // arrived after its bucket was sent: count it in the next one
		A.late++
		bk = A.published + 1
	}
	m := A.buckets[bk]
	if m == nil {
		m = map[uint32]*counts{}
		A.buckets[bk] = m
	}
	c := m[pid]
	if c == nil {
		c = &counts{}
		m[pid] = c
	}
	c[slot] += size
	if tail {
		c[slot+2] += size
	}
	A.mu.Unlock()
	return 0
}

// ---------- pid -> executable path ----------

type pathHit struct {
	path string
	at   time.Time
}

var paths = map[uint32]pathHit{}

func exeOf(pid uint32) string {
	if h, ok := paths[pid]; ok && time.Since(h.at) < 5*time.Second { // short: Windows reuses a PID within seconds
		return h.path
	}
	name := ""
	switch pid {
	case 0:
		name = "idle"
	case 4:
		name = "system"
	default:
		h, _, _ := pOpenProcess.Call(0x1000, 0, uintptr(pid)) // PROCESS_QUERY_LIMITED_INFORMATION
		if h != 0 {
			buf := make([]uint16, 1024)
			sz := uint32(len(buf))
			if r, _, _ := pQueryFullImage.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&sz))); r != 0 {
				name = strings.ToLower(syscall.UTF16ToString(buf[:sz]))
			}
			pCloseHandle.Call(h)
		}
		if h, ok := paths[pid]; name == "" && ok {
			name = h.path // exited: its last events still arrive for ~2 s, keep its program (a reused PID resolves above)
		} else if name == "" {
			name = fmt.Sprintf("pid %d (exited)", pid)
		}
	}
	paths[pid] = pathHit{name, time.Now()}
	return name
}

// ---------- trace session ----------

type packet struct {
	T  float64             `json:"t"`
	Dt float64             `json:"dt"`
	P  map[string][4]int64 `json:"p"`
}

var (
	logfile []byte // kept referenced for the life of the session
	cb      = syscall.NewCallback(onEvent)
)

func startTrace() (uint64, error) {
	stopSession() // a leftover session from a crash or a killed task would block StartTrace
	props := newProps()
	name, _ := syscall.UTF16PtrFromString(session)
	var h uint64
	if r, _, _ := pStartTrace.Call(uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&props[0]))); r != 0 {
		return 0, fmt.Errorf("StartTraceW failed: %d (5 = not elevated)", r)
	}
	if r, _, _ := pEnableTraceEx2.Call(uintptr(h), uintptr(unsafe.Pointer(&provider[0])), 1, 5, keywords, 0, 0, 0); r != 0 {
		stopSession()
		return 0, fmt.Errorf("EnableTraceEx2 failed: %d", r)
	}
	logfile = make([]byte, 448)
	*(*uintptr)(unsafe.Pointer(&logfile[8])) = uintptr(unsafe.Pointer(name)) // LoggerName
	put32(logfile, 28, 0x00000100|0x10000000)                                // PROCESS_TRACE_MODE_REAL_TIME | _EVENT_RECORD
	*(*uintptr)(unsafe.Pointer(&logfile[424])) = cb                          // EventRecordCallback
	th, _, err := pOpenTrace.Call(uintptr(unsafe.Pointer(&logfile[0])))
	if th == ^uintptr(0) {
		stopSession()
		return 0, fmt.Errorf("OpenTraceW failed: %v", err)
	}
	return uint64(th), nil
}

// run collects until stop is closed; emit receives every published packet.
func run(stop <-chan struct{}, stateDir string, emit func(packet), logf func(string, ...any)) error {
	th, err := startTrace()
	if err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		handles := []uint64{th}
		pProcessTrace.Call(uintptr(unsafe.Pointer(&handles[0])), 1, 0, 0) // blocks until the session stops
		close(done)
	}()
	logf("collecting (session %s)", session)
	A.mu.Lock()
	A.buckets = map[int64]map[uint32]*counts{} // a restart drops what the old trace left pending
	A.published = time.Now().UnixNano()/int64(bucket) - 1
	A.mu.Unlock()

	tick := time.NewTicker(bucket / 2)
	defer tick.Stop()
	lastFile, lastHealth := time.Time{}, time.Now()
	var lastMsg []byte
	closeTrace := func() {
		pCloseTrace.Call(uintptr(th))
		stopSession()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
	prev := time.Now()
	for {
		select {
		case <-stop:
			closeTrace()
			A.mu.Lock()
			logf("session stopped; events by id %v, late %d", A.seen, A.late)
			A.mu.Unlock()
			return nil
		case <-done:
			return fmt.Errorf("ProcessTrace ended unexpectedly")
		case now := <-tick.C:
			wall, mono := now.Round(0).Sub(prev.Round(0)), now.Sub(prev)
			prev = now
			if clockStep(wall, mono) { // event times are anchored at open: reopen to re-anchor them
				closeTrace()
				return errClockStep{wall - mono}
			}
			if m := A.publish(now, emit); m != nil {
				lastMsg = m
			}
			if stateDir != "" && time.Since(lastFile) >= 2*time.Second && lastMsg != nil {
				lastFile = time.Now()
				writeFile(filepath.Join(stateDir, "constable.json"), lastMsg)
			}
			if stateDir != "" && time.Since(lastHealth) >= time.Minute {
				lastHealth = time.Now()
				A.mu.Lock()
				h, _ := json.Marshal(map[string]any{"t": float64(time.Now().UnixNano()) / 1e9, "events_by_id": A.seen, "late": A.late})
				A.seen = map[uint16]uint64{}
				A.late = 0
				A.mu.Unlock()
				writeFile(filepath.Join(stateDir, "constable-health.json"), h)
			}
		}
	}
}

// clockStep: the wall clock moved over 1 s more or less than the monotonic clock between two ticks (an NTP step, a
// manual change, possibly a wake). The trace's event times stay on the old wall clock until it is reopened.
func clockStep(wall, mono time.Duration) bool {
	d := wall - mono
	return d > time.Second || d < -time.Second
}

type errClockStep struct{ by time.Duration }

func (e errClockStep) Error() string { return fmt.Sprintf("wall clock stepped by %v", e.by.Round(time.Millisecond)) }

// publish emits every bucket that is ready at now, in order, and returns the last packet's JSON (nil if none).
func (a *agg) publish(now time.Time, emit func(packet)) (last []byte) {
	ready := now.Add(-delay).UnixNano() / int64(bucket)
	a.mu.Lock()
	if ready-a.published > int64(time.Minute/bucket) || ready < a.published-1 {
		// A sleep or a clock step: skip the gap rather than replay every bucket in it (or wait for the clock to catch up
		// and send the lumped "late" bucket as one 250-ms rate). Keep only buckets from ready to now.
		hi := now.UnixNano()/int64(bucket) + 1
		for k := range a.buckets {
			if k < ready || k > hi {
				delete(a.buckets, k)
			}
		}
		a.published = ready - 1
	}
	a.mu.Unlock()
	for {
		a.mu.Lock()
		if a.published >= ready {
			a.mu.Unlock()
			return last
		}
		a.published++
		bk := a.published
		snap := a.buckets[bk]
		delete(a.buckets, bk)
		a.mu.Unlock()
		p := packet{T: float64((bk+1)*int64(bucket)) / 1e9, Dt: bucket.Seconds(), P: map[string][4]int64{}}
		for pid, c := range snap {
			exe := exeOf(pid)
			e := p.P[exe]
			for i := 0; i < 4; i++ {
				e[i] += int64(float64(c[i]) / bucket.Seconds())
			}
			p.P[exe] = e
		}
		emit(p)
		last, _ = json.Marshal(p)
	}
}

func writeFile(path string, data []byte) {
	tmp := path + ".tmp"
	if os.WriteFile(tmp, data, 0o644) != nil {
		return
	}
	for i := 0; i < 5; i++ {
		if os.Rename(tmp, path) == nil {
			return
		}
		time.Sleep(50 * time.Millisecond) // a reader has it open
	}
}

// ---------- modes ----------

func nicCounters() (sent, recv int64) {
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		`$s=Get-NetAdapterStatistics -Name 'Wi-Fi'; "$($s.SentBytes) $($s.ReceivedBytes)"`).Output()
	if err == nil {
		fmt.Sscan(string(out), &sent, &recv)
	}
	return
}

func selftest(seconds int, stateDir string) {
	say := func(f string, a ...any) { fmt.Printf(time.Now().Format("15:04:05 ")+f+"\n", a...) }
	totals := map[string]*[4]float64{}
	var lines []string
	logf := func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	emit := func(p packet) {
		for exe, v := range p.P {
			t := totals[exe]
			if t == nil {
				t = &[4]float64{}
				totals[exe] = t
			}
			for i := 0; i < 4; i++ {
				t[i] += float64(v[i]) * p.Dt
			}
		}
	}
	say("reading adapter counters")
	s0, r0 := nicCounters()
	stop := make(chan struct{})
	errc := make(chan error, 1)
	say("collecting for %d s", seconds)
	go func() { errc <- run(stop, "", emit, logf) }()
	time.Sleep(time.Duration(seconds)*time.Second + delay + 300*time.Millisecond)
	say("stopping")
	close(stop)
	var runErr error
	select {
	case runErr = <-errc:
	case <-time.After(10 * time.Second):
		runErr = fmt.Errorf("collector did not stop within 10 s")
	}
	s1, r1 := nicCounters()
	sec := float64(seconds)
	mb := func(b float64) float64 { return b * 8 / sec / 1e6 }
	rep := []string{fmt.Sprintf("selftest %d s at %s", seconds, time.Now().Format("2006-01-02T15:04:05"))}
	rep = append(rep, lines...)
	if runErr != nil {
		rep = append(rep, "ERROR: "+runErr.Error())
	}
	var up, dn float64
	for _, v := range totals {
		up += v[0] - v[2] // tailnet bytes are counted once, as tailscaled's encrypted UDP
		dn += v[1] - v[3]
	}
	rep = append(rep, fmt.Sprintf("Wi-Fi adapter:  up %6.1f  down %6.1f Mbit/s", mb(float64(s1-s0)), mb(float64(r1-r0))))
	rep = append(rep, fmt.Sprintf("programs (tailnet counted once, via tailscaled): up %6.1f  down %6.1f Mbit/s   (programs carry ~3-6 %% less: no IP/TCP headers)", mb(up), mb(dn)))
	keys := make([]string, 0, len(totals))
	for k := range totals {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := totals[keys[i]], totals[keys[j]]
		return a[0]+a[1] > b[0]+b[1]
	})
	for i, k := range keys {
		if i == 15 {
			break
		}
		v := totals[k]
		rep = append(rep, fmt.Sprintf("  %7.2f up %7.2f down   (tailnet %5.2f/%5.2f)  %s", mb(v[0]), mb(v[1]), mb(v[2]), mb(v[3]), k))
	}
	text := strings.Join(rep, "\n")
	fmt.Println(text)
	if stateDir != "" {
		os.MkdirAll(stateDir, 0o755)
		os.WriteFile(filepath.Join(stateDir, "selftest.txt"), []byte(text+"\n"), 0o644)
	}
}

func service(stateDir string) {
	os.MkdirAll(stateDir, 0o755)
	logPath := filepath.Join(stateDir, "constable.log")
	logf := func(f string, a ...any) {
		if st, err := os.Stat(logPath); err == nil && st.Size() > 1_000_000 {
			os.Rename(logPath, logPath+".1")
		}
		if fh, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintf(fh, "%s %s\n", time.Now().Format("2006-01-02T15:04:05"), fmt.Sprintf(f, a...))
			fh.Close()
		}
	}
	conn, err := net.Dial("udp", udpAddr)
	if err != nil {
		logf("udp: %v", err)
		os.Exit(1)
	}
	emit := func(p packet) {
		if b, err := json.Marshal(p); err == nil {
			conn.Write(b) // nobody listening is fine
		}
	}
	stop := make(chan struct{})
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; close(stop) }()
	logf("service start (pid %d)", os.Getpid())
	for {
		err := run(stop, stateDir, emit, logf)
		select {
		case <-stop:
			logf("service stop")
			return
		default:
		}
		if errors.As(err, new(errClockStep)) {
			logf("%v; reopening the trace", err)
			continue
		}
		logf("collector error: %v; retrying in 30 s", err)
		time.Sleep(30 * time.Second)
	}
}

func main() {
	stateDir := flag.String("state", ConstableDir, "directory for constable.json, constable-health.json, constable.log")
	st := flag.Int("selftest", 0, "collect for N seconds, print per-program totals against the Wi-Fi adapter's counters, exit")
	flag.Parse()
	if *st > 0 {
		selftest(*st, *stateDir)
		return
	}
	service(*stateDir)
}
