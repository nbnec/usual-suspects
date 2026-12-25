package sample

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// NVML samples the NVIDIA GPU (device 0) through nvml.dll at an absolute Path. Sample runs single-flight in the NVML
// slot; g is the idle gate read from the previous sat result.
// shortcut: device 0 only (one NVIDIA GPU assumed); a second one needs nvmlDeviceGetCount and keys per index.
type NVML struct {
	Path string

	p nvmlPoller
}

func (n *NVML) Sample(now time.Time, g NVMLGate) ([]GPU, string) {
	if n.p.api == nil {
		n.p.api = &nvmlDLL{path: n.Path, dll: windows.NewLazyDLL(n.Path), procs: map[string]*windows.LazyProc{}}
	}
	return n.p.sample(now, g)
}

// Resume is called on a detected sleep, from the tick goroutine: the next Sample waits, then re-initialises NVML.
func (n *NVML) Resume() { n.p.Resume() }

var (
	powrprof        = windows.NewLazySystemDLL("powrprof.dll")
	powerRegister   = powrprof.NewProc("PowerRegisterSuspendResumeNotification")
	powerUnregister = powrprof.NewProc("PowerUnregisterSuspendResumeNotification")
)

// powerSub is DEVICE_NOTIFY_SUBSCRIBE_PARAMETERS (powrprof.h); one per process, kept for its lifetime.
var powerSub struct{ callback, context uintptr }

// WatchPower subscribes n to suspend and resume notifications, so NVML is shut down before a sleep. It needs no
// window or message loop (DEVICE_NOTIFY_CALLBACK, a system thread), so it works in a SYSTEM task in session 0.
// Call it once per process; stop unsubscribes.
func (n *NVML) WatchPower() (stop func(), err error) {
	if err := powerRegister.Find(); err != nil {
		return nil, err
	}
	powerSub.callback = windows.NewCallback(func(_, event, _ uintptr) uintptr { n.p.power(uint32(event)); return 0 })
	var h uintptr
	const deviceNotifyCallback = 2
	if r, _, _ := powerRegister.Call(deviceNotifyCallback, uintptr(unsafe.Pointer(&powerSub)), uintptr(unsafe.Pointer(&h))); uint32(r) != 0 {
		return nil, fmt.Errorf("PowerRegisterSuspendResumeNotification: %w", windows.Errno(r))
	}
	return func() { powerUnregister.Call(h) }, nil
}

type nvmlDLL struct {
	path  string
	dll   *windows.LazyDLL
	procs map[string]*windows.LazyProc
	dev   uintptr
	o     nvmlOut
}

// nvmlOut holds every out-parameter. call() passes addresses as uintptr through a variadic helper, which the
// compiler does not track (unsafe.Pointer rule 4), so they must not live on a goroutine stack that can move.
// nvmlDLL is always heap-allocated (NVML.Sample) and used single-flight, so one set is enough.
type nvmlOut struct {
	dev       uintptr
	name      [96]byte // NVML_DEVICE_NAME_V2_BUFFER_SIZE
	v, period uint32
	util      struct{ gpu, mem uint32 }          // nvmlUtilization_t
	mem       struct{ total, free, used uint64 } // nvmlMemory_t
	pstate    int32
	throttle  uint64
}

func (d *nvmlDLL) call(name string, args ...uintptr) error {
	p := d.procs[name]
	if p == nil {
		p = d.dll.NewProc(name)
		d.procs[name] = p
	}
	if err := p.Find(); err != nil {
		return err
	}
	if r, _, _ := p.Call(args...); uint32(r) != 0 {
		return fmt.Errorf("%s: %w", name, nvmlCode(int32(r)))
	}
	return nil
}

// dcall is a device call on the current handle. With none (before Init, after Shutdown or a lost-device error) it
// returns without calling nvml.dll, so after a lost code the rest of that sample's device calls are skipped. (A
// device call after nvmlShutdown returns error 1 rather than crashing: probe.)
func (d *nvmlDLL) dcall(name string, args ...uintptr) error {
	if d.dev == 0 {
		return fmt.Errorf("%s: no device handle", name)
	}
	err := d.call(name, append([]uintptr{d.dev}, args...)...)
	if nvmlLost(err) {
		d.dev = 0
	}
	return err
}

func addr[T any](v *T) uintptr { return uintptr(unsafe.Pointer(v)) } // only for fields of d.o

func (d *nvmlDLL) Init() (string, error) {
	d.dev = 0
	if !filepath.IsAbs(d.path) { // a relative name would be searched for: never load an NVML from elsewhere
		return "", errors.New("nvml path is not absolute: " + d.path)
	}
	if err := d.call("nvmlInit_v2"); err != nil {
		if errors.Is(err, windows.ERROR_MOD_NOT_FOUND) || errors.Is(err, fs.ErrNotExist) {
			err = fmt.Errorf("%w: %w", ErrNoNVML, err)
		}
		return "", err
	}
	if err := d.call("nvmlDeviceGetHandleByIndex_v2", 0, addr(&d.o.dev)); err != nil {
		d.Shutdown()
		return "", err
	}
	d.dev = d.o.dev
	if err := d.dcall("nvmlDeviceGetName", addr(&d.o.name[0]), uintptr(len(d.o.name))); err != nil {
		if nvmlLost(err) { // the handle is gone: fail Init so it is retried, not polled with no handle
			d.Shutdown()
			return "", err
		}
		return "", nil // the name is cosmetic
	}
	return windows.ByteSliceToString(d.o.name[:]), nil
}

func (d *nvmlDLL) Shutdown() { d.dev = 0; d.call("nvmlShutdown") }

func (d *nvmlDLL) u32(name string, args ...uintptr) (uint32, error) {
	err := d.dcall(name, append(args, addr(&d.o.v))...)
	return d.o.v, err
}

func (d *nvmlDLL) MaxClock() (uint32, error)    { return d.u32("nvmlDeviceGetMaxClockInfo", 0) }
func (d *nvmlDLL) PowerLimit() (uint32, error)  { return d.u32("nvmlDeviceGetEnforcedPowerLimit") }
func (d *nvmlDLL) Temp() (uint32, error)        { return d.u32("nvmlDeviceGetTemperature", 0) }
func (d *nvmlDLL) Power() (uint32, error)       { return d.u32("nvmlDeviceGetPowerUsage") }
func (d *nvmlDLL) Clock(id int) (uint32, error) { return d.u32("nvmlDeviceGetClockInfo", uintptr(id)) }

func (d *nvmlDLL) Util() (uint32, uint32, error) {
	err := d.dcall("nvmlDeviceGetUtilizationRates", addr(&d.o.util))
	return d.o.util.gpu, d.o.util.mem, err
}

func (d *nvmlDLL) Memory() (uint64, uint64, error) {
	err := d.dcall("nvmlDeviceGetMemoryInfo", addr(&d.o.mem))
	return d.o.mem.used, d.o.mem.total, err
}

func (d *nvmlDLL) PState() (int, error) {
	err := d.dcall("nvmlDeviceGetPerformanceState", addr(&d.o.pstate))
	return int(d.o.pstate), err
}

func (d *nvmlDLL) Throttle() (uint64, error) {
	err := d.dcall("nvmlDeviceGetCurrentClocksThrottleReasons", addr(&d.o.throttle))
	return d.o.throttle, err
}

func (d *nvmlDLL) sampled(name string) (uint32, error) {
	err := d.dcall(name, addr(&d.o.v), addr(&d.o.period))
	return d.o.v, err
}

func (d *nvmlDLL) Encoder() (uint32, error) { return d.sampled("nvmlDeviceGetEncoderUtilization") }
func (d *nvmlDLL) Decoder() (uint32, error) { return d.sampled("nvmlDeviceGetDecoderUtilization") }
