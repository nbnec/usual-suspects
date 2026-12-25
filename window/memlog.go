package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime/metrics"
	"runtime/pprof"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The hidden -memlog flag: an NDJSON line of memory numbers every minute and a heap profile every half hour, to find
// where the window's ~1 GB private memory sits (Go heap, or non-Go: D3D, glyph caches).

var procGetProcessMemoryInfo = windows.NewLazySystemDLL("kernelbase.dll").NewProc("K32GetProcessMemoryInfo")

// processMemoryCountersEx is PROCESS_MEMORY_COUNTERS_EX (psapi.h).
type processMemoryCountersEx struct {
	cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
	PrivateUsage               uintptr
}

// processMem returns this process's working set and private commit in bytes.
func processMem() (ws, private uint64) {
	var c processMemoryCountersEx
	c.cb = uint32(unsafe.Sizeof(c))
	if ok, _, _ := procGetProcessMemoryInfo.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&c)), uintptr(c.cb)); ok == 0 {
		return 0, 0
	}
	return uint64(c.WorkingSetSize), uint64(c.PrivateUsage)
}

// memPub holds what the UI goroutine publishes once per frame; the logger reads only these, never UI state.
var memPub struct {
	on                                                  atomic.Bool
	tab, framesRemote, framesLocal, serRemote, serLocal atomic.Int64
}

// publishMem is called from u.layout: the visible tab (index into tabNames) and the sizes the leak hunt cares about.
// series_remote and series_local read 0 while that tab is hidden (it drops its built data): not a
// drop to zero in the data. frames_* are the rings and stay.
func (u *ui) publishMem() {
	if !memPub.on.Load() {
		return
	}
	memPub.tab.Store(int64(slices.Index(tabNames[:], u.tab)))
	for _, h := range u.hosts {
		fr, se := h.client.ringLen(), 0
		if d := h.tab.data; d != nil {
			se = len(d.Series)
		}
		if h.name == tabRemote {
			memPub.framesRemote.Store(int64(fr))
			memPub.serRemote.Store(int64(se))
		} else {
			memPub.framesLocal.Store(int64(fr))
			memPub.serLocal.Store(int64(se))
		}
	}
}

func (c *ServerClient) ringLen() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.frames)
}

var memSamples = []metrics.Sample{{Name: "/gc/heap/live:bytes"}, {Name: "/memory/classes/total:bytes"},
	{Name: "/memory/classes/heap/released:bytes"}, {Name: "/gc/cycles/total:gc-cycles"}}

// memLine is one sample as a JSON object.
func memLine(now time.Time) map[string]any {
	ws, private := processMem()
	metrics.Read(memSamples)
	u := func(i int) uint64 { return memSamples[i].Value.Uint64() }
	mapped := u(1) - u(2) // committed Go memory: released memory is decommitted on Windows
	tab := ""
	if i := int(memPub.tab.Load()); i >= 0 && i < len(tabNames) {
		tab = tabNames[i]
	}
	return map[string]any{"t": now.Unix(), "private": private, "ws": ws, "heap_live": u(0), "go_mapped": mapped,
		"non_go": int64(private) - int64(mapped), "gc": u(3), "tab": tab,
		"frames_remote": memPub.framesRemote.Load(), "frames_local": memPub.framesLocal.Load(),
		"series_remote": memPub.serRemote.Load(), "series_local": memPub.serLocal.Load()}
}

// startMemLog logs to dir until stop is called (stop waits for the goroutine). profileEvery <= 0: no profiles.
func startMemLog(dir string, sampleEvery, profileEvery time.Duration, keep int) (stop func()) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		os.Stderr.WriteString("memlog: " + err.Error() + "\n")
		return func() {}
	}
	memPub.on.Store(true)
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		st := time.NewTicker(sampleEvery)
		defer st.Stop()
		var pc <-chan time.Time
		if profileEvery > 0 {
			pt := time.NewTicker(profileEvery)
			defer pt.Stop()
			pc = pt.C
		}
		for {
			select {
			case <-quit:
				return
			case now := <-st.C:
				b, _ := json.Marshal(memLine(now))
				f, err := os.OpenFile(filepath.Join(dir, "memlog-"+now.Format("20060102")+".ndjson"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
				if err == nil {
					f.Write(append(b, '\n'))
					f.Close()
				}
			case now := <-pc:
				// milliseconds in the name: a 10 ms test interval would otherwise collide within a second
				if f, err := os.Create(filepath.Join(dir, "heap-"+now.Format("150405.000")+".pprof")); err == nil {
					pprof.Lookup("heap").WriteTo(f, 0)
					f.Close()
				}
				pruneProfiles(dir, keep)
			}
		}
	}()
	return func() { close(quit); <-done }
}

// pruneProfiles deletes all but the newest keep heap profiles (by modification time: names wrap at midnight).
func pruneProfiles(dir string, keep int) {
	files, _ := filepath.Glob(filepath.Join(dir, "heap-*.pprof"))
	mod := func(p string) time.Time {
		if fi, err := os.Stat(p); err == nil {
			return fi.ModTime()
		}
		return time.Time{}
	}
	slices.SortFunc(files, func(a, b string) int {
		if c := mod(b).Compare(mod(a)); c != 0 {
			return c
		}
		return strings.Compare(b, a)
	})
	for _, p := range files[min(keep, len(files)):] {
		os.Remove(p)
	}
}

// memLogMaybe starts the default log (%LOCALAPPDATA%\usualsuspects\prof) when -memlog was given and no shot is taken.
func memLogMaybe(on, shot bool) (stop func()) {
	if !on || shot {
		return func() {}
	}
	return startMemLog(filepath.Join(os.Getenv("LOCALAPPDATA"), LocalDir, "prof"), time.Minute, 30*time.Minute, 24)
}
