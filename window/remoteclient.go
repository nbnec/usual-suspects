// Remote tab data: one hidden ssh.exe running daybook's forced-command stream on the server (newline-delimited JSON, see
// daybook\stream\protocol.go), read into memory only. The local tab reads the same protocol from daybook's AF_UNIX
// socket (unixLauncher). The wire types below copy the fields and JSON tags of daybook's
// sample.Frame and store.Bucket; this module does not import daybook.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type serverFrame struct {
	Seq     uint64          `json:"seq"`
	T       int64           `json:"t"`
	Host    serverHost      `json:"host"`
	Cgroups []serverCgroup  `json:"cgroups"`
	Procs   []serverProc    `json:"procs"`
	Other   serverProcOther `json:"other"`
	Probes  serverProbes    `json:"probes"`
	Media   []serverSession `json:"media"`
	Self    serverSelf      `json:"self"`
	Events  []serverEvent   `json:"events"`
	Users   []string        `json:"users,omitzero"` // slim frames: the distinct process users; serverProc.UI indexes it (1-based)
	Recon   *serverRecon    `json:"recon"`          // nil: none this tick
	Win     *serverWin      `json:"win"`            // Windows host detail; nil on the server
	pre     *lapPre         // Local ring only: the frame reduced, Procs and Cgroups dropped (lapring.go)
}

// serverWin mirrors daybook's sample.Win. Rates are per second, times in ms, sizes in bytes.
type serverWin struct {
	DiskReadMs   float64         `json:"diskReadMs"`
	DiskWriteMs  float64         `json:"diskWriteMs"`
	DiskQueue    float64         `json:"diskQueue"`
	HardFaults   float64         `json:"hardFaults"`
	CommitUsed   uint64          `json:"commitUsed"`
	CommitLimit  uint64          `json:"commitLimit"`
	RunQueue     float64         `json:"runQueue"`
	CPUPerfPct   float64         `json:"cpuPerfPct"`
	CPUMHz       float64         `json:"cpuMHz"`
	DPCPct       float64         `json:"dpcPct"`
	InterruptPct float64         `json:"interruptPct"`
	CtxSwitches  *float64        `json:"ctxSwitches,omitzero"` // nil: no rate
	SatState     string          `json:"satState"`             // "ok", or why the PDH values above are absent
	Cores        []serverCore    `json:"cores"`
	OnAC         bool            `json:"onAC"`
	GPU          []serverGPU     `json:"gpu"`
	GPUState     string          `json:"gpuState"`
	Net          []serverNetProg `json:"net"`
	NetAt        int64           `json:"netAt"`
	// Additive fields, absent from collectors and slim frames that predate them (held by heldWin where slim thins them).
	MemModified   uint64           `json:"memModified,omitzero"`
	MemStandby    uint64           `json:"memStandby,omitzero"`
	MemFree       uint64           `json:"memFree,omitzero"`
	MemCompressed *uint64          `json:"memCompressed,omitzero"`
	PageFiles     []serverPageFile `json:"pageFiles,omitzero"`
	Drives        []serverDrive    `json:"drives,omitzero"`
	Known         []serverKnown    `json:"known,omitzero"`
	KnownCPUMs    float64          `json:"knownCPUMs,omitzero"`
	Disks         []serverDiskTemp `json:"disks,omitzero"`
	BatteryTempC  *float64         `json:"batteryTempC,omitzero"`
	Battery       *serverBattery   `json:"battery,omitzero"`
	Zones         []serverZone     `json:"zones,omitzero"`
	Adapters      []serverAdapter  `json:"adapters,omitzero"`
	Connectivity  *uint32          `json:"connectivity,omitzero"` // NLM_CONNECTIVITY flags; nil: no reading, 0 is a reading
}

type serverPageFile struct {
	Name  string `json:"name"`
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
	Peak  uint64 `json:"peak"`
}

type serverDrive struct {
	Root  string `json:"root,omitzero"`
	Free  uint64 `json:"free,omitzero"`
	Total uint64 `json:"total,omitzero"`
	State string `json:"state,omitzero"` // "" or "unavailable: <err>"
}

type serverKnown struct {
	Name  string `json:"name,omitzero"`
	Bytes uint64 `json:"bytes,omitzero"`
	Since int64  `json:"since,omitzero"`
	State string `json:"state,omitzero"` // "", "partial: <n> entries so far, <q> folders queued" or "unavailable: <err>"
}

type serverDiskTemp struct {
	Index int     `json:"index,omitzero"`
	Model string  `json:"model,omitzero"`
	TempC float64 `json:"tempC,omitzero"`
	WarnC float64 `json:"warnC,omitzero"`
}

// serverBattery: nil is unknown; a rate is negative while discharging.
type serverBattery struct {
	CapacityMWh *float64 `json:"capacityMWh,omitzero"`
	FullMWh     *float64 `json:"fullMWh,omitzero"`
	RateMW      *float64 `json:"rateMW,omitzero"`
}

type serverZone struct {
	Name       string  `json:"name,omitzero"`
	TempC      float64 `json:"tempC,omitzero"`
	PassivePct float64 `json:"passivePct,omitzero"`
	Reasons    uint32  `json:"reasons,omitzero"`
}

type serverAdapter struct {
	Name string  `json:"name"`
	Desc string  `json:"desc,omitzero"`
	Up   bool    `json:"up"`
	Rx   float64 `json:"rx"`
	Tx   float64 `json:"tx"`
}

// serverCoreCPU is one core's share of its own time, in percent (the server; Windows uses serverWin.Cores).
type serverCoreCPU struct {
	User   float64 `json:"user,omitzero"`
	System float64 `json:"system,omitzero"`
	IOWait float64 `json:"ioWait,omitzero"`
	Steal  float64 `json:"steal,omitzero"`
}

type serverCore struct {
	Util    float64 `json:"util"`
	PerfPct float64 `json:"perfPct"`
}

// serverGPU is one adapter; the pointer fields are NVIDIA-only and nil when not polled.
type serverGPU struct {
	Key           string             `json:"key"` // nvidia | intel | gpu-<4hex>
	Name          string             `json:"name"`
	LUID          string             `json:"luid"`
	Util          float64            `json:"util"`
	Engines       map[string]float64 `json:"engines"`
	DedicatedUsed uint64             `json:"dedicatedUsed"`
	SharedUsed    uint64             `json:"sharedUsed"`
	TempC         *float64           `json:"tempC,omitzero"`
	PowerW        *float64           `json:"powerW,omitzero"`
	PowerLimitW   *float64           `json:"powerLimitW,omitzero"`
	ClockMHz      *float64           `json:"clockMHz,omitzero"`
	MemClockMHz   *float64           `json:"memClockMHz,omitzero"`
	VideoClockMHz *float64           `json:"videoClockMHz,omitzero"`
	MaxClockMHz   *float64           `json:"maxClockMHz,omitzero"`
	MemCtlPct     *float64           `json:"memCtlPct,omitzero"`
	EncPct        *float64           `json:"encPct,omitzero"`
	DecPct        *float64           `json:"decPct,omitzero"`
	PState        *int               `json:"pState,omitzero"`
	Throttle      uint64             `json:"throttle,omitzero"` // NVML throttle-reasons bitmask
	MemTotal      uint64             `json:"memTotal,omitzero"`
}

type serverNetProg struct {
	Name string  `json:"name"`
	Up   float64 `json:"up"`
	Down float64 `json:"down"`
}

type serverRecon struct {
	Raw  float64 `json:"raw"`
	Host float64 `json:"host"`
}

type serverHost struct {
	CPU struct {
		User   float64 `json:"user"`
		System float64 `json:"system"`
		IOWait float64 `json:"ioWait"`
		Steal  float64 `json:"steal"`
		Idle   float64 `json:"idle"`
	} `json:"cpu"`
	Mem struct {
		Used      uint64 `json:"used"`
		Cache     uint64 `json:"cache"`
		Available uint64 `json:"available"`
		SwapUsed  uint64 `json:"swapUsed"`
	} `json:"mem"`
	PSI       serverPSI       `json:"psi"`
	RootFree  uint64          `json:"rootFree"`
	RootTotal uint64          `json:"rootTotal"`
	NCPU      int             `json:"ncpu"`
	Cores     []serverCoreCPU `json:"cores,omitzero"`
}

type serverPSI struct {
	CPUSome float64 `json:"cpuSome"`
	MemSome float64 `json:"memSome"`
	MemFull float64 `json:"memFull"`
	IOSome  float64 `json:"ioSome"`
	IOFull  float64 `json:"ioFull"`
}

type serverCgroup struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Kind         string    `json:"kind"`
	CPU          float64   `json:"cpu"`
	MemAnon      uint64    `json:"memAnon"`
	MemFile      uint64    `json:"memFile"`
	IORead       float64   `json:"ioRead"`
	IOWrite      float64   `json:"ioWrite"`
	PSI          serverPSI `json:"psi"`
	ThrottledPct float64   `json:"throttledPct"`
}

// serverProc: daybook never streams command lines.
type serverProc struct {
	PID   int     `json:"pid"`
	Start uint64  `json:"start,omitzero"` // with PID, the process identity; exact as uint64 (a float64 loses FILETIME digits)
	Comm  string  `json:"comm"`
	Group string  `json:"group"`
	CPU   float64 `json:"cpu"`
	RSS   uint64  `json:"rss"`
	// Windows only.
	IO      float64         `json:"io,omitzero"`      // B/s read+write
	IOWrite float64         `json:"ioWrite,omitzero"` // B/s written
	UI      int             `json:"ui,omitzero"`      // slim frames: 1-based index into serverFrame.Users; resolveUsers turns it into User
	GPU     float64         `json:"gpu,omitzero"`     // max over adapters
	GPUs    []serverProcGPU `json:"gpus,omitzero"`
	User    string          `json:"user,omitzero"`
}

// serverProcGPU is one process's load on one adapter; Mem is its dedicated + shared GPU memory there.
type serverProcGPU struct {
	Key  string  `json:"key"`
	Util float64 `json:"util"`
	Kind string  `json:"kind"`
	Mem  uint64  `json:"mem"`
}

type serverProcOther struct {
	CPU   float64 `json:"cpu"`
	RSS   uint64  `json:"rss"`
	Count int     `json:"count"`
}

type serverProbes struct {
	InternetMs     *float64 `json:"internetMs"` // nil: no answer
	WatcherMs      *float64 `json:"watcherMs"`
	WatcherOffline bool     `json:"watcherOffline"`
	WatcherRx      float64  `json:"watcherRx"`
	WatcherTx      float64  `json:"watcherTx"`
	MountMs        *float64 `json:"mountMs"`
	MountState     string   `json:"mountState"`
	MountFree      uint64   `json:"mountFree"`
	MountTotal     uint64   `json:"mountTotal"`
	SpaceFree      uint64   `json:"spaceFree"`
	SpaceTotal     uint64   `json:"spaceTotal"`
}

type serverSession struct {
	App    string `json:"app"`
	User   string `json:"user"`
	Title  string `json:"title"`
	Client string `json:"client"`
	Method string `json:"method"`
	Start  int64  `json:"start"`
	// Bitrate is bits per second; 0 = unknown.
	Bitrate int64 `json:"bitrate,omitzero"`
}

type serverSelf struct {
	CPU         float64 `json:"cpu"`
	RSS         uint64  `json:"rss"`
	TickMs      float64 `json:"tickMs"`
	Missed      int     `json:"missed"`
	Shed        bool    `json:"shed"`
	Paused      bool    `json:"paused"`           // The server's 1-s history paused (disk low)
	ProcScanSec int     `json:"procScanSec"`      // seconds between the server's per-process scans
	ScanT       int64   `json:"scanT"`            // T of the scan the frame's procs came from; 0: none, or an older collector
	ScanFromT   int64   `json:"scanFromT"`        // start of the interval that scan's rates cover; 0: unknown
	Limits      string  `json:"limits,omitzero"`  // Windows: the Job Object cap state; "" on the server
	CapRate     uint32  `json:"capRate,omitzero"` // Windows: the hard cap's CpuRate in force (daybook sample.Self); 0: none
	// The tick's cost (daybook sample.Self); nil: not measured, or a frame older than these fields.
	TickCPUMs     *float64 `json:"tickCpuMs,omitzero"`
	TickProcCPUMs *float64 `json:"tickProcCpuMs,omitzero"`
	ScanMs        *float64 `json:"scanMs,omitzero"` // nil on a tick without a per-process scan
	GCPauseMs     *float64 `json:"gcPauseMs,omitzero"`
	GCCPUMs       *float64 `json:"gcCpuMs,omitzero"`
	GCCycles      *int     `json:"gcCycles,omitzero"`
}

type serverEvent struct {
	T    int64  `json:"t"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// serverBucket is one rolled-up interval [T, T+Step).
type serverBucket struct {
	T             int64                       `json:"t"`
	Step          int64                       `json:"step"`
	Series        map[string]serverAgg        `json:"series"`
	Top           map[string][]serverTopEntry `json:"top"`
	Sessions      []serverSession             `json:"sessions"`
	SessionCounts map[string]int              `json:"sessionCounts"`
	Events        []serverEvent               `json:"events"`
}

type serverAgg struct {
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Sum   float64 `json:"sum"`
	Count int     `json:"count"`
}

type serverTopEntry struct {
	Name  string  `json:"name"`
	Group string  `json:"group"`
	Sum   float64 `json:"sum"`
}

// serverRequest: Series (prefixes) trims the buckets to those series, without Top, sessions or events.
type serverRequest struct {
	FromSeq uint64   `json:"fromSeq"`
	Range   int64    `json:"range"`
	Step    int64    `json:"step"`
	Series  []string `json:"series,omitempty"`
	Slim    bool     `json:"slim,omitzero"` // Local only: the collector drops the fields the tab never reads
}

// serverMsg is every server line: backfill (chunks of <= 100 buckets until More is false), frame, ping (reply to a
// clock line), lag, error, reset, or a mid-stream request's rframe and reply (requests.go, which reads the reply's other
// keys). Below step 60 the history arrives as frames, with no backfill.
type serverMsg struct {
	Kind    string         `json:"kind"`
	Buckets []serverBucket `json:"buckets"`
	More    bool           `json:"more"`
	Frame   *serverFrame   `json:"frame"`
	T       int64          `json:"t"`
	Rx      int64          `json:"rx"`
	Msg     string         `json:"msg"`
	ID      uint32         `json:"id"` // rframe, reply: the request's id
}

const (
	serverRingMax = 3600 // frames kept in memory
	maxBuckets    = 4000 // daybook store.MaxBuckets
)

// ServerView is a copy of the client's state for one drawn frame.
type ServerView struct {
	Frames     []serverFrame  // by T, at most serverRingMax
	Buckets    []serverBucket // read-only and shared with the client: never mutate
	State      string         // "live", "connecting", "backfilling N min", "unreachable since 15:04 (...)", "no key: ...", "collector down since 15:04", "stopped"
	LastErr    string         // last server "error" line; cleared by a good backfill, so "live" doesn't hide it
	AgeSec     float64        // this computer's now minus the newest frame's time on this computer's clock; NaN before the first frame
	OffsetMs   float64        // The server clock minus this computer's clock
	RttMs      float64
	LastSeq    uint64
	FrameCount int        // frames received since the window started
	BucketVer  int        // bumped by every backfill, and when frames land before the newest (the charts rebuild)
	Names      []string   // Local: the series names the ring's lapPre ids index; read-only, nil on the remote
	Latest     *serverWin // the newest frame's whole Win with held values applied; read-only, nil before a Windows frame
}

// launchFunc starts the stream process; cancelling ctx must end it (and so close stdout).
type launchFunc func(ctx context.Context) (stdin io.WriteCloser, stdout io.Reader, wait func() error, err error)

type ServerClient struct {
	launch     launchFunc
	keyPath    string                                             // "": no key file to check (the local socket)
	downState  func(since time.Time, err error, tf string) string // the state after a failed or ended session; tf is the clock layout
	clock      func() string                                      // the clock layout now: read off the UI goroutine, so under the settings lock
	backoff    []time.Duration
	clockEvery time.Duration
	now        func() time.Time

	rangeWait time.Duration // how long a Range may stay silent; each rframe resets it
	rangeGap  time.Duration // the collector's limit between ranges, from the previous end

	reqSem chan struct{} // size 1: one mid-stream request at a time
	wmu    sync.Mutex    // one whole line at a time on stdin, after the first

	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	rangeSec    int64
	stepSec     int64
	frames      []serverFrame
	buckets     []serverBucket
	chunks      []serverBucket // a backfill in progress; swapped into buckets by its last chunk
	state       string
	startedAt   time.Time // the last Start that (re)connected: flagRow's pausedGrace runs from it
	lastSeq     uint64
	count       int
	offsets     []float64 // last 10
	rtts        []float64
	downSince   time.Time
	srvErr      string // last "error" line of this session
	lastErr     string
	gotBackfill bool
	bucketVer   int
	lap         *lapCompactor // Local only: frames are kept reduced
	noSlim      bool          // an older collector rejected "slim": ask for whole frames from now on
	held        heldWin
	histHeld    heldWin // for frames landing before the newest (a history fetch), in stream order; reset at each fromSeq 0
	latest      *serverWin
	asked       int64                  // host seconds: the oldest history cutoff a live session already asked for (MaxInt64: none)
	asking      int64                  // this session's cutoff, when it asks with fromSeq 0 (MaxInt64: it resumes)
	olderAt     time.Time              // the last bucketVer bump for frames landing before the newest
	olderPend   bool                   // such frames arrived after that bump
	stdin       io.Writer              // the live session's, published once the first line is out; nil otherwise
	nextID      uint32                 // never reset, so a reply from an older session finds no entry
	pending     map[uint32]*pendingReq // reply table
}

// tailLine keeps ssh's last non-empty stderr line (at most 200 bytes), so a failed start says why.
type tailLine struct {
	mu        sync.Mutex
	cur, last []byte
}

func (t *tailLine) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, b := range p {
		if b == '\n' || b == '\r' {
			if len(bytes.TrimSpace(t.cur)) > 0 {
				t.last = append(t.last[:0], t.cur...)
			}
			t.cur = t.cur[:0]
		} else if len(t.cur) < 200 {
			t.cur = append(t.cur, b)
		}
	}
	return len(p), nil
}

func (t *tailLine) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := bytes.TrimSpace(t.cur); len(s) > 0 {
		return string(s)
	}
	return string(bytes.TrimSpace(t.last))
}

// withTail adds the stderr tail to wait's error: "exit status 255: Permission denied (publickey)."
func withTail(wait func() error, tail *tailLine) func() error {
	return func() error {
		err := wait()
		if s := tail.String(); err != nil && s != "" {
			return fmt.Errorf("%w: %s", err, s)
		}
		return err
	}
}

// newRemoteClient is the remote's stream client for the configured remote. Unconfigured, its launcher only fails: the
// tab does not exist, so nothing starts it, and no ssh is ever built without a validated address.
func newRemoteClient() *ServerClient {
	c := remoteCfg
	if !c.ok() {
		return newServerClientWith(func(context.Context) (io.WriteCloser, io.Reader, func() error, error) {
			return nil, nil, nil, errors.New(c.state())
		}, "")
	}
	return newServerClientWith(sshLauncher(c), c.StreamKey)
}

func newServerClientWith(launch launchFunc, keyPath string) *ServerClient {
	return &ServerClient{launch: launch, keyPath: keyPath, downState: unreachableState, clock: func() string { return "15:04" }, clockEvery: 5 * time.Second, now: time.Now,
		state: "stopped", backoff: []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second},
		rangeWait: 60 * time.Second, rangeGap: 2 * time.Second, reqSem: make(chan struct{}, 1), pending: map[uint32]*pendingReq{},
		asked: math.MaxInt64, asking: math.MaxInt64}
}

func unreachableState(since time.Time, err error, tf string) string {
	s := "unreachable since " + since.Format(tf)
	if err != nil && err.Error() != "" {
		s += " (" + err.Error() + ")"
	}
	return s
}

// localSocket is daybook's stream socket (daybook\config_windows.go).
const localSocket = SocketPath

// collectorTask names the collector's scheduled task, the one place that does: the \usualsuspects\ folder in Task Scheduler (layout_windows.go).
const collectorTask = `-TaskPath '` + TaskFolder + `' -TaskName '` + DaybookTask + `'`

// localStartCmd is shown while the collector is down.
const localStartCmd = `Start-ScheduledTask ` + collectorTask + `   (PowerShell 7, run as administrator)`

func newLocalClient() *ServerClient { return newLocalClientAt(localSocket) }

// newLocalClientAt: no key file to check; localDownState names a failed session.
func newLocalClientAt(path string) *ServerClient {
	c := newServerClientWith(unixLauncher(path), "")
	c.downState, c.lap = localDownState, newLapCompactor()
	return c
}

// localDownState: nobody listening (a missing or stale socket file; on Windows both dial as WSAECONNREFUSED 10061), or
// a stream the collector ended, is "collector down" and the header adds the start command. Anything else (access denied,
// a server error line) is "collector unreachable" with its reason: starting the task would not help.
func localDownState(since time.Time, err error, tf string) string {
	if err == nil || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.Errno(10061)) || errors.Is(err, os.ErrNotExist) {
		return "collector down since " + since.Format(tf)
	}
	return "collector unreachable since " + since.Format(tf) + " (" + err.Error() + ")"
}

// unixConn closes once, from the session or from the cancelled context, and then releases wait.
type unixConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *unixConn) Close() error {
	c.once.Do(func() { c.Conn.Close(); close(c.closed) })
	return nil
}

// unixLauncher dials the collector's socket: the one conn is both stdin and stdout, and wait returns once it is closed.
func unixLauncher(path string) launchFunc {
	return func(ctx context.Context) (io.WriteCloser, io.Reader, func() error, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		if err != nil {
			return nil, nil, nil, err
		}
		uc := &unixConn{Conn: conn, closed: make(chan struct{})}
		context.AfterFunc(ctx, func() { uc.Close() })
		return uc, uc, func() error { <-uc.closed; return nil }, nil
	}
}

// sshLauncher runs the forced-command stream as the stream user at the remote's address, hidden like the other ssh calls
// (argv: remoteConf.streamArgv). No -n: the request and the clock lines go to its stdin.
func sshLauncher(c remoteConf) launchFunc {
	return func(ctx context.Context) (io.WriteCloser, io.Reader, func() error, error) {
		cmd := hidden(exec.CommandContext(ctx, sshExe, c.streamArgv()...))
		tail := &tailLine{}
		cmd.Stderr = tail
		cmd.WaitDelay = 2 * time.Second
		in, err := cmd.StdinPipe()
		if err != nil {
			return nil, nil, nil, err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, nil, nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, nil, nil, err
		}
		return in, out, withTail(cmd.Wait, tail), nil
	}
}

// chooseStep picks the tier step (1 s, 1 min, 1 h) whose bucket count is closest to the chart's pixel width, within the
// server's MaxBuckets; raw seconds only up to 1 h.
func chooseStep(rangeSec int64, px int) int64 {
	best, bestD := int64(3600), math.Inf(1)
	for _, s := range []int64{1, 60, 3600} {
		n := float64(rangeSec) / float64(s)
		if n > maxBuckets || (s == 1 && rangeSec > 3600) {
			continue
		}
		if d := math.Abs(math.Log(math.Max(n, 1) / float64(max(px, 1)))); d < bestD {
			best, bestD = s, d
		}
	}
	return best
}

// Start connects, or keeps the running connection when range and step are unchanged, or on a narrower range at step 1:
// the ring already holds it, and a reconnect sheds about 30 s of process scans.
func (c *ServerClient) Start(rangeSec, stepSec int64) {
	c.mu.Lock()
	same := c.cancel != nil && c.stepSec == stepSec && (c.rangeSec == rangeSec || stepSec == 1 && rangeSec < c.rangeSec)
	c.mu.Unlock()
	if same {
		return
	}
	c.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	c.mu.Lock()
	c.cancel, c.done, c.rangeSec, c.stepSec = cancel, done, rangeSec, stepSec
	c.state, c.downSince, c.startedAt = "connecting", time.Time{}, time.Now()
	if stepSec < 60 && c.buckets != nil { // this range comes as frames: a longer range's buckets don't belong
		c.buckets = nil
		c.bucketVer++
	}
	c.mu.Unlock()
	go c.run(ctx, rangeSec, stepSec, done)
}

// started is when the last Start (re)connected; zero before any.
func (c *ServerClient) started() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.startedAt
}

// Stop kills ssh and waits for the reader to end. The data stays, so a later Start resumes from the last seq.
func (c *ServerClient) Stop() {
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.cancel = nil
	c.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
	c.mu.Lock()
	c.state = "stopped"
	c.mu.Unlock()
}

func (c *ServerClient) Snapshot() ServerView {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.status()
	v.Frames, v.Buckets = slices.Clone(c.frames), c.buckets
	if c.lap != nil { // appends after this land beyond len, so the reader's part never changes
		v.Names = slices.Clip(c.lap.names)
	}
	return v
}

// Tail is a copy of the newest n frames: the flags read it every second, and Snapshot would clone all 3600.
func (c *ServerClient) Tail(n int) []serverFrame { return c.TailView(n).Frames }

// TailView is Status plus the newest n frames and this computer's series names, read under one lock.
func (c *ServerClient) TailView(n int) ServerView {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.status()
	v.Frames = slices.Clone(c.frames[max(0, len(c.frames)-n):])
	if c.lap != nil {
		v.Names = slices.Clip(c.lap.names)
	}
	return v
}

// Status is Snapshot without Frames and Buckets: cheap enough for every redraw.
func (c *ServerClient) Status() ServerView {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status()
}

func (c *ServerClient) status() ServerView {
	v := ServerView{State: c.state, LastErr: c.lastErr, AgeSec: math.NaN(), OffsetMs: median(c.offsets), RttMs: median(c.rtts),
		LastSeq: c.lastSeq, FrameCount: c.count, BucketVer: c.bucketVer, Latest: c.latest}
	if n := len(c.frames); n > 0 {
		v.AgeSec = float64(c.now().UnixMilli())/1000 - (float64(c.frames[n-1].T) - v.OffsetMs/1000) // The server time on this computer's clock
	}
	return v
}

// Restart reconnects on the same range and step, so the server sends a fresh backfill.
func (c *ServerClient) Restart() {
	c.mu.Lock()
	r, st, on := c.rangeSec, c.stepSec, c.cancel != nil
	c.mu.Unlock()
	if on {
		c.Stop()
		c.Start(r, st)
	}
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(xs))
	if n := len(s); n%2 == 0 {
		return (s[n/2-1] + s[n/2]) / 2
	}
	return s[len(s)/2]
}

func (c *ServerClient) setState(s string) {
	c.mu.Lock()
	c.state = s
	c.mu.Unlock()
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (c *ServerClient) run(ctx context.Context, rangeSec, stepSec int64, done chan struct{}) {
	defer close(done)
	fails := 0
	for ctx.Err() == nil {
		if _, err := os.Stat(c.keyPath); c.keyPath != "" && err != nil {
			c.setState("no key: " + c.keyPath + " missing")
			if !sleepCtx(ctx, 30*time.Second) { // the install creates it while the window runs
				return
			}
			continue
		}
		live, err := c.session(ctx, rangeSec, stepSec)
		if ctx.Err() != nil {
			return
		}
		if live {
			fails = 0
		}
		c.mu.Lock()
		if c.downSince.IsZero() {
			c.downSince = c.now()
		}
		if c.srvErr != "" {
			err = errors.New("error: " + c.srvErr)
		}
		c.state = c.downState(c.downSince, err, c.clock())
		c.mu.Unlock()
		d := c.backoff[min(fails, len(c.backoff)-1)]
		fails++
		if !sleepCtx(ctx, d) {
			return
		}
	}
}

// session runs one ssh process until its stdout ends; live reports whether a frame arrived, err the exit reason.
func (c *ServerClient) session(ctx context.Context, rangeSec, stepSec int64) (live bool, err error) {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.mu.Lock()
	c.state, c.srvErr, c.gotBackfill, c.chunks = "connecting", "", false, nil
	from := c.lastSeq
	c.asking = math.MaxInt64
	// Below step 60 a seq brings only newer frames (protocol.go): a range reaching past both what was asked for and the
	// ring's oldest frame (a wider range) needs fromSeq 0. A collector with less history than that sent all it had: a
	// reconnect then resumes. 5 s of slack for a missed tick at the edge.
	if cut := (c.now().UnixMilli()+int64(median(c.offsets)))/1000 - rangeSec; stepSec < 60 && rangeSec > 0 &&
		(from == 0 || cut+5 < c.asked && c.frames[0].T > cut+5) {
		from, c.asking = 0, cut
	}
	if from == 0 {
		c.histHeld = heldWin{} // a new history: its lists start over at its oldest frame
	}
	req, _ := json.Marshal(serverRequest{FromSeq: from, Range: rangeSec, Step: stepSec, Slim: c.lap != nil && !c.noSlim})
	c.mu.Unlock()
	in, out, wait, err := c.launch(sctx)
	if err != nil {
		return false, err
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // request, then a clock line now and every clockEvery; a write never stalls the reader
		defer wg.Done()
		if _, err := in.Write(append(req, '\n')); err != nil {
			return
		}
		c.mu.Lock()
		c.stdin = in
		c.mu.Unlock()
		for {
			c.wmu.Lock()
			_, err := fmt.Fprintf(in, "{\"kind\":\"clock\",\"c\":%d}\n", c.now().UnixMilli())
			c.wmu.Unlock()
			if err != nil {
				return
			}
			if !sleepCtx(sctx, c.clockEvery) {
				return
			}
		}
	}()
	r := bufio.NewReaderSize(out, 64<<10) // ReadBytes grows past the buffer: frames reach ~50 KB
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 && c.handle(line, c.now().UnixMilli()) {
			live = true
		}
		if err != nil {
			break
		}
	}
	cancel()
	in.Close()
	wg.Wait() // the writer can no longer publish stdin
	c.endRequests()
	return live, wait()
}

// handle applies one server line received at recvMs (this computer's unix ms); true for a frame.
func (c *ServerClient) handle(line []byte, recvMs int64) bool {
	var m serverMsg
	if json.Unmarshal(line, &m) != nil {
		return false // not ours (an ssh banner line, say)
	}
	switch m.Kind {
	case "rframe":
		if m.Frame != nil {
			c.rframe(m.ID, m.Frame)
		}
		return false
	case "reply":
		c.finish(m.ID, reqDone{line: line})
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch m.Kind {
	case "backfill":
		c.chunks = append(c.chunks, m.Buckets...)
		if !m.More {
			c.buckets, c.chunks, c.gotBackfill, c.lastErr = c.chunks, nil, true, ""
			if c.buckets == nil {
				c.buckets = []serverBucket{}
			}
			c.bucketVer++
		}
	case "frame":
		if m.Frame == nil {
			return false
		}
		resolveUsers(m.Frame)
		if n := len(c.frames); n == 0 || m.Frame.T >= c.frames[n-1].T { // history frames don't roll the held state back
			c.held.apply(m.Frame.T, m.Frame.Win)
			c.latest = m.Frame.Win
		} else {
			c.histHeld.apply(m.Frame.T, m.Frame.Win)
		}
		c.addFrame(*m.Frame)
		c.state, c.downSince = "live", time.Time{}
		c.asked = min(c.asked, c.asking)
		return true
	case "ping": // rx is this computer's time the clock line was sent
		push := func(xs []float64, v float64) []float64 {
			if xs = append(xs, v); len(xs) > 10 {
				xs = xs[1:]
			}
			return xs
		}
		c.offsets = push(c.offsets, float64(m.T)-float64(m.Rx+recvMs)/2)
		c.rtts = push(c.rtts, float64(recvMs-m.Rx))
		if c.state == "connecting" && !c.gotBackfill && c.rangeSec > 0 {
			c.state = fmt.Sprintf("backfilling %d min", c.rangeSec/60)
		}
	case "reset": // The server's daybook restarted and reuses seqs; the ring is keyed by T, so lower seqs simply replace
		c.lastSeq = 0
	case "error": // also voids a backfill in progress
		if c.lap != nil && strings.Contains(m.Msg, `unknown field "slim"`) { // older collector: retry without slim, no error shown
			c.noSlim, c.srvErr, c.lastErr, c.chunks = true, "", "", nil
			return false
		}
		c.srvErr, c.lastErr, c.chunks = m.Msg, m.Msg, nil
		c.state = "error: " + m.Msg
	}
	return false
}

func (c *ServerClient) addFrame(f serverFrame) {
	if c.lap != nil {
		f = c.lap.compact(f)
	}
	i := sort.Search(len(c.frames), func(i int) bool { return c.frames[i].T >= f.T })
	older := i < len(c.frames)-1 || i < len(c.frames) && c.frames[i].T != f.T // lands before the newest frame held
	if i < len(c.frames) && c.frames[i].T == f.T {
		// A history frame for a second the ring holds keeps the ring's copy: the same sample, but the history's held
		// lists may not have reached a send second yet. At the newest second the frame replaces (a daybook restart).
		if !older {
			c.frames[i] = f
		}
	} else {
		c.frames = slices.Insert(c.frames, i, f)
	}
	// The charts' builder appends only newer frames: a bucketVer bump makes it rebuild. A rebuild of an hour costs ~100 ms,
	// so while history streams in, at most once a second, and once more when frames reach the newest again.
	c.olderPend = c.olderPend || older
	if now := c.now(); c.olderPend && (!older || now.Sub(c.olderAt) >= time.Second) {
		c.bucketVer++
		c.olderAt, c.olderPend = now, false
	}
	if n := len(c.frames); n > serverRingMax {
		c.frames = c.frames[n-serverRingMax:]
	}
	c.lastSeq = f.Seq
	c.count++
}

// FetchBuckets is a one-shot history read (the remote tab's normal band): its own ssh process asks for rangeSec at step
// with only the series named by the prefixes (nil: all), reads the backfill chunks up to the last or an error line, then
// closes stdin and kills the process.
func (c *ServerClient) FetchBuckets(ctx context.Context, rangeSec, step int64, series []string) ([]serverBucket, error) {
	if _, err := os.Stat(c.keyPath); c.keyPath != "" && err != nil {
		return nil, fmt.Errorf("no key: %s", c.keyPath)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	in, out, wait, err := c.launch(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { in.Close(); cancel(); wait() }()
	req, _ := json.Marshal(serverRequest{FromSeq: 0, Range: rangeSec, Step: step, Series: series})
	if _, err := in.Write(append(req, '\n')); err != nil {
		return nil, err
	}
	r := bufio.NewReaderSize(out, 64<<10)
	var bs []serverBucket
	for {
		line, err := r.ReadBytes('\n')
		var m serverMsg
		if json.Unmarshal(line, &m) == nil {
			switch m.Kind {
			case "backfill":
				if bs = append(bs, m.Buckets...); !m.More {
					return bs, nil
				}
			case "error":
				return nil, errors.New("daybook: " + m.Msg)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("stream ended before the backfill: %w", err)
		}
	}
}

// resolveUsers fills Procs[i].User from a slim frame's Users; an index out of range leaves it empty.
func resolveUsers(f *serverFrame) {
	for i := range f.Procs {
		if p := &f.Procs[i]; p.UI > 0 && p.UI <= len(f.Users) {
			p.User = f.Users[p.UI-1]
		}
	}
}

// heldWin keeps the lists a slim client gets only on some seconds (adapters every 5 s, known and zones every 60 s).
// A nil list off its send second means "keep"; on it, the collector had none, so the list is genuinely empty.
type heldWin struct {
	adapters []serverAdapter
	known    []serverKnown
	zones    []serverZone
}

func held[T any](cur, kept []T, send bool) []T {
	switch {
	case cur != nil:
		return cur
	case send:
		return nil
	}
	return kept
}

// apply stores w's lists as the held ones and fills w's missing lists from them. A nil w (the server) changes nothing.
func (h *heldWin) apply(t int64, w *serverWin) {
	if w == nil {
		return
	}
	h.adapters = held(w.Adapters, h.adapters, t%5 == 0)
	h.known = held(w.Known, h.known, t%60 == 0)
	h.zones = held(w.Zones, h.zones, t%60 == 0)
	w.Adapters, w.Known, w.Zones = h.adapters, h.known, h.zones
}
