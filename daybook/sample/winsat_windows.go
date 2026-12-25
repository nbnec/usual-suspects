package sample

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// WinSat samples saturation, CPU speed, GPU engines and memory (one PDH query) and the power source.
// Sample runs single-flight in the sat slot; ResetRates may be called from another goroutine.
type WinSat struct {
	Shared *WinShared // gets the per-process GPU map

	core satCore
	q    *pdhQuery
}

func (w *WinSat) ResetRates() { w.core.ResetRates() }

func (w *WinSat) Sample(now time.Time) (Win, error) {
	if w.core.collect == nil {
		w.core.Shared, w.core.collect, w.core.onAC, w.core.names, w.core.ctxSw = w.Shared, w.collect, onACPower, AdapterNames, contextSwitches
		w.core.pageFiles = (&pageFileReader{}).read
	}
	return w.core.sample(now)
}

func (w *WinSat) collect() (pdhData, error) {
	if w.q == nil {
		q, err := openPDH(satCounters)
		if err != nil {
			return nil, err
		}
		w.q = q
	}
	return w.q.collect()
}

type pdhQuery struct {
	h        uintptr
	paths    []string
	counters []uintptr // 0: the counter could not be added
	buf      []byte
	// size and n are PdhGetFormattedCounterArrayW's out-parameters. They live here, on the heap: pdhCall passes them as
	// untracked uintptrs (unsafe.Pointer rule 4), so a stack copy could move before PDH writes to it.
	size, n uint32
}

func openPDH(paths []string) (*pdhQuery, error) {
	q := &pdhQuery{paths: paths, counters: make([]uintptr, len(paths)), buf: make([]byte, 256<<10)}
	if _, err := pdhCall(procPdhOpenQueryW, 0, 0, uintptr(unsafe.Pointer(&q.h))); err != nil {
		return nil, err
	}
	var missing []string
	for i, p := range paths {
		s, err := windows.UTF16PtrFromString(p)
		if err == nil {
			_, err = pdhCall(procPdhAddEnglishCounterW, q.h, uintptr(unsafe.Pointer(s)), 0, uintptr(unsafe.Pointer(&q.counters[i])))
		}
		if err != nil {
			q.counters[i] = 0
			missing = append(missing, p)
		}
	}
	if len(missing) == len(paths) {
		pdhCall(procPdhCloseQuery, q.h)
		return nil, errors.New("pdh: no counter could be added")
	}
	if len(missing) > 0 { // their fields stay 0; the log says why
		fmt.Fprintf(os.Stderr, "daybook: pdh counters missing: %s\n", strings.Join(missing, ", "))
	}
	return q, nil
}

func (q *pdhQuery) collect() (pdhData, error) {
	if _, err := pdhCall(procPdhCollectQueryData, q.h); err != nil {
		return nil, err
	}
	d := make(pdhData, len(q.paths))
	for i, h := range q.counters {
		if h == 0 {
			continue
		}
		m, err := q.array(h)
		if err != nil {
			continue // no valid data for this counter this time (e.g. no instances): absent
		}
		d[q.paths[i]] = m
	}
	return d, nil
}

// array reads every instance of a counter; instances whose status is not valid data are skipped.
func (q *pdhQuery) array(h uintptr) (map[string]float64, error) {
	for {
		q.size, q.n = uint32(len(q.buf)), 0
		st, err := pdhCall(procPdhGetFormattedCounterArrayW, h, pdhFmtDouble, uintptr(unsafe.Pointer(&q.size)),
			uintptr(unsafe.Pointer(&q.n)), uintptr(unsafe.Pointer(&q.buf[0])))
		if st == pdhMoreData {
			q.buf = make([]byte, q.size+q.size/4)
			continue
		}
		if err != nil {
			return nil, err
		}
		items := unsafe.Slice((*pdhFmtItem)(unsafe.Pointer(&q.buf[0])), min(q.n, uint32(len(q.buf))/uint32(unsafe.Sizeof(pdhFmtItem{}))))
		m := make(map[string]float64, len(items))
		for _, it := range items {
			if it.status == pdhCstatusValid || it.status == pdhCstatusNewData {
				m[windows.UTF16PtrToString(it.name)] = it.value
			}
		}
		return m, nil
	}
}

// AdapterNames names the display adapters by LUID, via D3DKMTEnumAdapters2 and the registry info query.
// An adapter whose query fails (a render-only adapter on this machine) is left out and gets a gpu-<4hex> key.
func AdapterNames() (map[string]Adapter, error) {
	for _, p := range []*windows.LazyProc{procD3DKMTEnumAdapters2, procD3DKMTQueryAdapterInfo, procD3DKMTCloseAdapter} {
		if err := p.Find(); err != nil {
			return nil, err
		}
	}
	var e d3dkmtEnumAdapters2
	if r, _, _ := procD3DKMTEnumAdapters2.Call(uintptr(unsafe.Pointer(&e))); r != 0 { // the count first
		return nil, fmt.Errorf("D3DKMTEnumAdapters2: 0x%08x", uint32(r))
	}
	if e.n == 0 {
		return nil, errors.New("D3DKMTEnumAdapters2: no adapters")
	}
	list := make([]d3dkmtAdapterInfo, e.n)
	e.list = &list[0]
	if r, _, _ := procD3DKMTEnumAdapters2.Call(uintptr(unsafe.Pointer(&e))); r != 0 {
		return nil, fmt.Errorf("D3DKMTEnumAdapters2: 0x%08x", uint32(r))
	}
	out := map[string]Adapter{}
	for _, a := range list[:min(e.n, uint32(len(list)))] {
		var ri d3dkmtAdapterRegistryInfo
		q := d3dkmtQueryAdapterInfo{hAdapter: a.hAdapter, typ: kmtqaiRegistryInfo, data: unsafe.Pointer(&ri), size: uint32(unsafe.Sizeof(ri))}
		r, _, _ := procD3DKMTQueryAdapterInfo.Call(uintptr(unsafe.Pointer(&q)))
		h := a.hAdapter // D3DKMT_CLOSEADAPTER is just the handle
		procD3DKMTCloseAdapter.Call(uintptr(unsafe.Pointer(&h)))
		name := windows.UTF16ToString(ri.adapter[:])
		if r != 0 || name == "" {
			continue
		}
		luid := fmt.Sprintf("luid_0x%08x_0x%08x", uint32(a.luidHigh), a.luidLow)
		out[luid] = Adapter{Name: name, NVIDIA: strings.Contains(strings.ToUpper(name), "NVIDIA")}
	}
	if len(out) == 0 {
		return nil, errors.New("D3DKMTQueryAdapterInfo: no adapter named")
	}
	return out, nil
}
