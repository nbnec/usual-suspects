package sample

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	nvmlRetry     = 10 * time.Minute // after a missing DLL, a failed init or every call failing
	nvmlIdleRetry = 10 * time.Second // a failed re-init after an idle shutdown
	nvmlIdleAfter = 60 * time.Second
	nvmlAwakeMem  = 256 << 20 // a CUDA context or the desktop holds more: the dGPU is awake anyway
	nvmlRefresh   = 10 * time.Minute
	nvmlSettle    = 30 * time.Second // after a resume, before the first NVML call: the dGPU and its driver power back up
	pstateUnknown = 32
	nvmlCalls     = 11 // per-sample calls; all failing is "unavailable"
)

// GPUThrottleBenign marks GPU.Throttle's bits that never count as throttling: NVML GpuIdle and DisplayClockSetting.
const GPUThrottleBenign uint64 = 0x1 | 0x100

// NVMLGate is what the idle gate reads from the previous sat-slot result.
type NVMLGate struct {
	Known     bool    // the NVIDIA adapter was identified in PDH; false: poll every tick
	Load      float64 // its max engine load, %
	Dedicated uint64  // its dedicated memory in use, bytes
	OnAC      bool
}

// GateOf reads the gate inputs from a sat result.
func GateOf(w Win) NVMLGate {
	g := NVMLGate{OnAC: w.OnAC}
	if i := slices.IndexFunc(w.GPU, func(g GPU) bool { return g.Key == "nvidia" }); i >= 0 {
		g.Known, g.Load, g.Dedicated = true, w.GPU[i].Util, w.GPU[i].DedicatedUsed
	}
	return g
}

// nvmlAPI is the NVML surface used, for device 0. nvml_windows.go binds it to nvml.dll; tests fake it.
type nvmlAPI interface {
	Init() (name string, err error) // nvmlInit_v2, the device handle and its name
	Shutdown()
	MaxClock() (uint32, error)   // graphics, MHz
	PowerLimit() (uint32, error) // enforced, mW
	Util() (gpu, mem uint32, err error)
	Memory() (used, total uint64, err error)
	Temp() (uint32, error)  // °C
	Power() (uint32, error) // mW
	Clock(id int) (uint32, error)
	PState() (int, error)
	Throttle() (uint64, error)
	Encoder() (uint32, error)
	Decoder() (uint32, error)
}

// ErrNoNVML is wrapped by Init when nvml.dll does not exist: no NVIDIA driver is installed.
var ErrNoNVML = errors.New("nvml.dll not found")

// nvmlCode is the return code of a failed NVML call.
type nvmlCode int32

func (c nvmlCode) Error() string { return fmt.Sprintf("NVML error %d", int32(c)) }

// nvmlLost reports a device-call error after which the session and its handle are not trusted: UNINITIALIZED (1),
// INVALID_ARGUMENT (2, the handle: every other argument is a constant), DRIVER_NOT_LOADED (9), GPU_IS_LOST (15),
// RESET_REQUIRED (16). Only nvmlShutdown, nvmlInit and a new handle recover from it.
func nvmlLost(err error) bool {
	var c nvmlCode
	return errors.As(err, &c) && (c == 1 || c == 2 || c == 9 || c == 15 || c == 16)
}

// nvmlPoller holds NVML's session, cached values and idle gate. Single-flight in the NVML slot; Resume is also
// called from the tick goroutine and power from a system thread. mu is held by a whole sample and by a suspend.
type nvmlPoller struct {
	mu            sync.Mutex
	api           nvmlAPI
	up            bool
	asleep        bool // shut down by the idle gate, a sleep or a lost device: a failed re-init retries in 10 s
	afterReset    bool // the next failed re-init is the first after a sleep or lost device: later ones retry in 10 min
	resumed       atomic.Bool
	settleTo      time.Time // no NVML call before this
	name          string
	maxClk, limit *float64
	cachedAt      time.Time
	onAC          bool
	idleFrom      time.Time // first sample of the current idle run; zero while awake
	retryAt       time.Time
	err           string
	none          bool // the last Init found no nvml.dll with no NVIDIA adapter known: "nvidia: none", not an error
}

func (p *nvmlPoller) unavailable(now time.Time, err string) ([]GPU, string) {
	p.err = err
	p.retryAt = now.Add(nvmlRetry)
	if p.asleep {
		p.retryAt = now.Add(nvmlIdleRetry)
	}
	return nil, "nvml: unavailable: " + err
}

// Resume marks the session as taken before a sleep. Hardening: NVML state from before a sleep is not trusted after
// it. (An access violation in nvml.dll once turned out to be an NVIDIA driver reinstall, not a sleep.) The next sample
// starts the settle time; after it the session is shut down and re-initialised.
func (p *nvmlPoller) Resume() { p.resumed.Store(true) }

// PBT_* power events (WinUser.h).
const (
	pbtSuspend         = 0x4
	pbtResumeSuspend   = 0x7
	pbtResumeAutomatic = 0x12
)

var nvmlSuspendWait = 1500 * time.Millisecond // Windows gives a suspend notification about 2 s

// power handles a suspend or resume notification. On suspend no new NVML call starts (the next sample settles),
// a sample in flight is waited for, and the session ends before the sleep, so nothing after resume touches
// pre-sleep NVML state. A sample stuck past the wait is left alone: the settle's reset shuts down after resume.
func (p *nvmlPoller) power(event uint32) {
	switch event {
	case pbtResumeSuspend, pbtResumeAutomatic:
		p.Resume()
	case pbtSuspend:
		p.Resume()
		for end := time.Now().Add(nvmlSuspendWait); !p.mu.TryLock(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				return
			}
		}
		if p.up {
			p.api.Shutdown()
			p.up = false
		}
		p.mu.Unlock()
	}
}

// reset ends the session: the handle is never used again, and the next Init builds fresh NVML state.
func (p *nvmlPoller) reset() {
	if p.up {
		p.api.Shutdown() // init is reference-counted: a re-init without this would keep the old state
	}
	p.up, p.asleep, p.afterReset, p.retryAt = false, true, true, time.Time{}
}

func (p *nvmlPoller) sample(now time.Time, g NVMLGate) ([]GPU, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.resumed.Swap(false) {
		p.settleTo = now.Add(nvmlSettle)
	}
	if now.Before(p.settleTo) {
		return nil, "nvidia: resuming, not polled"
	}
	if !p.settleTo.IsZero() {
		p.settleTo = time.Time{}
		p.reset()
	}
	if g.Known && g.Load <= 0 && g.Dedicated <= nvmlAwakeMem {
		if p.idleFrom.IsZero() {
			p.idleFrom = now
		}
		if now.Sub(p.idleFrom) >= nvmlIdleAfter {
			if p.up {
				p.api.Shutdown()
				p.up, p.asleep = false, true
			}
			return nil, "nvidia: idle, not polled" // nothing polls while idle: nothing wakes it
		}
	} else {
		p.idleFrom = time.Time{}
	}
	if !p.up {
		if now.Before(p.retryAt) && !(p.none && g.Known) { // an adapter appeared since: retry now
			if p.none {
				return nil, "nvidia: none"
			}
			return nil, "nvml: unavailable: " + p.err
		}
		name, err := p.api.Init()
		if p.none = err != nil && errors.Is(err, ErrNoNVML) && !g.Known; p.none {
			p.retryAt = now.Add(nvmlRetry)
			return nil, "nvidia: none"
		}
		if err != nil {
			gs, st := p.unavailable(now, err.Error())
			if p.afterReset { // one quick retry after a sleep or lost device, then the normal 10 min
				p.asleep, p.afterReset = false, false
			}
			return gs, st
		}
		p.up, p.asleep, p.afterReset, p.name, p.cachedAt = true, false, false, name, time.Time{}
	}

	failed := 0
	var lost error
	bad := func(err error) bool {
		if err == nil {
			return false
		}
		failed++
		if lost == nil && nvmlLost(err) {
			lost = err
		}
		return true
	}
	val := func(v uint32, err error, scale float64) *float64 {
		if bad(err) {
			return nil
		}
		f := float64(v) * scale
		return &f
	}
	if p.cachedAt.IsZero() || now.Sub(p.cachedAt) >= nvmlRefresh {
		mc, err := p.api.MaxClock()
		p.maxClk = val(mc, err, 1)
		pl, err := p.api.PowerLimit()
		p.limit = val(pl, err, 0.001)
		p.cachedAt, failed = now, 0
	} else if g.OnAC != p.onAC { // laptop TGP follows the power source
		pl, err := p.api.PowerLimit()
		p.limit, failed = val(pl, err, 0.001), 0
	}
	p.onAC = g.OnAC
	cached := 0
	for _, v := range []*float64{p.maxClk, p.limit} {
		if v == nil {
			cached++
		}
	}

	out := GPU{Key: "nvidia", Name: p.name, MaxClockMHz: p.maxClk, PowerLimitW: p.limit}
	if u, m, err := p.api.Util(); !bad(err) {
		out.Util, out.MemCtlPct = float64(u), val(m, nil, 1)
	}
	if used, total, err := p.api.Memory(); !bad(err) {
		out.DedicatedUsed, out.MemTotal = used, total
	}
	v, err := p.api.Temp()
	out.TempC = val(v, err, 1)
	v, err = p.api.Power()
	out.PowerW = val(v, err, 0.001)
	for _, c := range []struct {
		id  int
		dst **float64
	}{{0, &out.ClockMHz}, {2, &out.MemClockMHz}, {3, &out.VideoClockMHz}} {
		v, err := p.api.Clock(c.id)
		*c.dst = val(v, err, 1)
	}
	if ps, err := p.api.PState(); !bad(err) && ps != pstateUnknown {
		out.PState = &ps
	}
	if t, err := p.api.Throttle(); !bad(err) {
		out.Throttle = t
	}
	v, err = p.api.Encoder()
	out.EncPct = val(v, err, 1)
	v, err = p.api.Decoder()
	out.DecPct = val(v, err, 1)

	if lost != nil {
		p.reset()
		return p.unavailable(now, "device lost: "+lost.Error())
	}
	if failed == nvmlCalls {
		p.api.Shutdown()
		p.up = false
		return p.unavailable(now, "every call failed")
	}
	switch n := failed + cached; n {
	case 0:
		return []GPU{out}, "ok"
	case 1:
		return []GPU{out}, "ok (1 field unavailable)"
	default:
		return []GPU{out}, fmt.Sprintf("ok (%d fields unavailable)", n)
	}
}

// MergeNVML puts NVML's detail on the PDH adapter with the same key. An NVML GPU with no PDH match (the
// adapter-name fallback) is appended as it is.
func MergeNVML(gpus, nv []GPU) []GPU {
	for _, n := range nv {
		i := slices.IndexFunc(gpus, func(g GPU) bool { return g.Key == n.Key })
		if i < 0 {
			gpus = append(gpus, n)
			continue
		}
		g := &gpus[i]
		g.TempC, g.PowerW, g.PowerLimitW = n.TempC, n.PowerW, n.PowerLimitW
		g.ClockMHz, g.MemClockMHz, g.VideoClockMHz, g.MaxClockMHz = n.ClockMHz, n.MemClockMHz, n.VideoClockMHz, n.MaxClockMHz
		g.MemCtlPct, g.EncPct, g.DecPct, g.PState = n.MemCtlPct, n.EncPct, n.DecPct, n.PState
		g.Throttle, g.MemTotal = n.Throttle, n.MemTotal
		if g.Name == "" {
			g.Name = n.Name
		}
	}
	return gpus
}
