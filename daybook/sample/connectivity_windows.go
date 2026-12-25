package sample

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procCoCreateInstance = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")

var (
	clsidNetworkListManager = windows.GUID{Data1: 0xDCB00C01, Data2: 0x570F, Data3: 0x4A9B, Data4: [8]byte{0x8D, 0x69, 0x19, 0x9F, 0xDB, 0xA5, 0x72, 0x3B}}
	iidINetworkListManager  = windows.GUID{Data1: 0xDCB00000, Data2: 0x570F, Data3: 0x4A9B, Data4: [8]byte{0x8D, 0x69, 0x19, 0x9F, 0xDB, 0xA5, 0x72, 0x3B}}
)

const (
	vtRelease          = 2  // IUnknown
	vtGetConnectivity  = 13 // IUnknown 3 + IDispatch 4 + GetNetworks, GetNetwork, GetNetworkConnections, GetNetworkConnection, get_IsConnectedToInternet, get_IsConnected (netlistmgr.h)
	clsctxInprocServer = 1
	connReplyWait      = 20 * time.Second // below connStale: a hung call is an error, then a nil reading
)

type connReq chan connResult

// connThread owns one COM thread for the life of the process: the instance is kept (a create costs 2.6 ms CPU, a call
// 15 us). shortcut: no shutdown path, the process exit ends the thread; a panic ends it and every later read errors.
type connThread struct {
	once sync.Once
	req  chan connReq
	dead chan struct{}
	err  error
}

var connCOM connThread

func (t *connThread) start() {
	t.req, t.dead = make(chan connReq), make(chan struct{})
	go t.loop()
}

func (t *connThread) loop() {
	runtime.LockOSThread() // never unlocked: when this goroutine exits, its thread ends with it
	defer close(t.dead)
	defer func() {
		if r := recover(); r != nil {
			t.err = fmt.Errorf("connectivity thread panicked: %v", r)
		}
	}()
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil && err != windows.Errno(1) { // 1 is S_FALSE: already initialized, success
		t.err = fmt.Errorf("CoInitializeEx: %w", err)
		return
	}
	var obj unsafe.Pointer // the COM object: its first word is the vtable
	release := func() {
		if obj != nil {
			syscall.SyscallN(vtable(obj)[vtRelease], uintptr(obj))
			obj = nil
		}
	}
	defer release()
	for r := range t.req {
		var res connResult
		if obj == nil {
			hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidNetworkListManager)), 0, clsctxInprocServer,
				uintptr(unsafe.Pointer(&iidINetworkListManager)), uintptr(unsafe.Pointer(&obj)))
			if int32(hr) < 0 {
				obj, res.err = nil, fmt.Sprintf("CoCreateInstance: HRESULT %#x", uint32(hr))
			}
		}
		if obj != nil {
			var flags uint32 // stays valid across the call: it is read after SyscallN returns
			hr, _, _ := syscall.SyscallN(vtable(obj)[vtGetConnectivity], uintptr(obj), uintptr(unsafe.Pointer(&flags)))
			if int32(hr) < 0 {
				res.err = fmt.Sprintf("GetConnectivity: HRESULT %#x", uint32(hr))
				release() // re-created on the next run
			} else {
				res.flags = flags
			}
		}
		r <- res // buffered 1: a caller that timed out never blocks the thread
	}
}

func vtable(obj unsafe.Pointer) *[16]uintptr { return *(**[16]uintptr)(obj) }

// read asks the thread for a reading. It never waits longer than connReplyWait.
func (t *connThread) read() (uint32, error) {
	t.once.Do(t.start)
	r := make(connReq, 1)
	timeout := time.After(connReplyWait)
	select {
	case t.req <- r:
	case <-t.dead:
		return 0, t.deadErr()
	case <-timeout:
		return 0, errors.New("connectivity thread busy")
	}
	select {
	case res := <-r:
		if res.err != "" {
			return 0, errors.New(res.err)
		}
		return res.flags, nil
	case <-t.dead:
		return 0, t.deadErr()
	case <-timeout:
		return 0, errors.New("connectivity call did not return")
	}
}

func (t *connThread) deadErr() error {
	if t.err != nil {
		return t.err
	}
	return errors.New("connectivity thread stopped")
}

// NewConnSampler reads INetworkListManager::GetConnectivity: Windows' verdict, no packets, no network names.
func NewConnSampler() *ConnSampler { return &ConnSampler{Read: connCOM.read} }
