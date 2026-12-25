package sample

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"
)

// fakeProc is one synthetic SYSTEM_PROCESS_INFORMATION entry.
type fakeProc struct {
	pid, ppid    int
	create       int64
	image        string
	user, kernel uint64 // 100 ns
	privWS       uint64
	hardFaults   uint32
	read, write  uint64
	threads      []uint32 // thread states
}

// buildSnap lays entries out as the kernel does: entry, its threads, then its UTF-16 image name.
func buildSnap(ps []fakeProc) []byte {
	sizes := make([]int, len(ps))
	total := 0
	for i, p := range ps {
		sizes[i] = spiSize + len(p.threads)*stiSize + (len(utf16.Encode([]rune(p.image)))*2+7)&^7
		total += sizes[i]
	}
	buf := make([]byte, total)
	base := uint64(uintptr(unsafe.Pointer(&buf[0])))
	le := binary.LittleEndian
	off := 0
	for i, p := range ps {
		e := buf[off:]
		if i < len(ps)-1 {
			le.PutUint32(e[offNext:], uint32(sizes[i]))
		}
		le.PutUint32(e[offThreads:], uint32(len(p.threads)))
		le.PutUint64(e[offPrivWS:], p.privWS)
		le.PutUint32(e[offHardFaults:], p.hardFaults)
		le.PutUint64(e[offCreate:], uint64(p.create))
		le.PutUint64(e[offUser:], p.user)
		le.PutUint64(e[offKernel:], p.kernel)
		le.PutUint64(e[offPID:], uint64(p.pid))
		le.PutUint64(e[offPPID:], uint64(p.ppid))
		le.PutUint64(e[offReadXfer:], p.read)
		le.PutUint64(e[offWriteXfer:], p.write)
		for j, s := range p.threads {
			le.PutUint32(e[spiSize+j*stiSize+offThreadState:], s)
		}
		if p.image != "" {
			name := utf16.Encode([]rune(p.image))
			at := spiSize + len(p.threads)*stiSize
			for j, c := range name {
				le.PutUint16(e[at+2*j:], c)
			}
			le.PutUint16(e[offImageLen:], uint16(2*len(name)))
			le.PutUint64(e[offImageBuf:], base+uint64(off+at))
		}
		off += sizes[i]
	}
	return buf
}

func TestParseSnapshotSynthetic(t *testing.T) {
	buf := buildSnap([]fakeProc{
		{pid: 0, threads: []uint32{2, 2}}, // Idle: no image name
		{pid: 4, ppid: 0, create: 10, image: "System", user: 5, kernel: 7, privWS: 4096, hardFaults: 3,
			read: 100, write: 200, threads: []uint32{1, 5, 5}},
		{pid: 1234, ppid: 4, create: 99, image: "café.exe", threads: []uint32{1}},
	})
	raws, ready, err := ParseProcSnapshot(buf)
	if err != nil {
		t.Fatal(err)
	}
	if ready != 2 || len(raws) != 3 {
		t.Fatalf("ready %d, %d entries", ready, len(raws))
	}
	want := RawProc{PID: 4, PPID: 0, Create: 10, Image: "System", CPU100ns: 12, PrivateWS: 4096, HardFaults: 3,
		ReadBytes: 100, WriteBytes: 200}
	if raws[1] != want {
		t.Fatalf("got %+v\nwant %+v", raws[1], want)
	}
	if raws[0].Image != "" || raws[2].Image != "café.exe" || raws[2].PPID != 4 || raws[2].Create != 99 {
		t.Fatalf("entries %+v %+v", raws[0], raws[2])
	}
}

func TestParseRejectsBadOffset(t *testing.T) {
	buf := buildSnap([]fakeProc{{pid: 4, image: "System"}, {pid: 8, image: "a.exe"}})
	binary.LittleEndian.PutUint32(buf[offNext:], uint32(len(buf)+8))
	if _, _, err := ParseProcSnapshot(buf); err == nil {
		t.Fatal("offset past the buffer accepted")
	}
	binary.LittleEndian.PutUint32(buf[offNext:], 16) // inside the entry: would overlap
	if _, _, err := ParseProcSnapshot(buf); err == nil {
		t.Fatal("overlapping offset accepted")
	}
	if _, _, err := ParseProcSnapshot(buf[:100]); err == nil {
		t.Fatal("short buffer accepted")
	}
}

func TestParseRejectsThreadOverrun(t *testing.T) {
	buf := buildSnap([]fakeProc{{pid: 4, image: "System", threads: []uint32{1}}})
	binary.LittleEndian.PutUint32(buf[offThreads:], 1000)
	if _, _, err := ParseProcSnapshot(buf); err == nil {
		t.Fatal("thread array past the buffer accepted")
	}
}

// fakeWin drives a WinProcSampler with synthetic snapshots and counted opens.
type fakeWin struct {
	procs  []fakeProc
	opens  map[int]int // calls per pid
	calls  int         // calls in the current scan
	openFn func(pid int) (string, string, string, error)
}

func newFakeWin(n int, procs ...fakeProc) (*fakeWin, *WinProcSampler) {
	f := &fakeWin{procs: procs, opens: map[int]int{}}
	p := &WinProcSampler{
		N:    n,
		Snap: func(buf []byte) ([]byte, error) { return buildSnap(f.procs), nil },
		Open: func(pid int) (string, string, string, error) {
			f.opens[pid]++
			f.calls++
			if f.openFn != nil {
				return f.openFn(pid)
			}
			return fmt.Sprintf(`C:\Apps\P%d.exe`, pid), fmt.Sprintf("p%d --run", pid), `HOST1\user1`, nil
		},
		GroupOf: func(r RawProc, exe, cmdline string, parent func(int) (RawProc, bool)) (string, string) {
			return strings.TrimSuffix(r.Image, ".exe"), "app"
		},
		Shared: &WinShared{},
	}
	return f, p
}

func (f *fakeWin) scan(t *testing.T, p *WinProcSampler, at time.Time, busy uint64) ([]Proc, ProcOther, []Proc, *Recon) {
	t.Helper()
	f.calls = 0
	top, other, full, rec, err := p.Sample(at, busy)
	if err != nil {
		t.Fatal(err)
	}
	return top, other, full, rec
}

func procOf(t *testing.T, list []Proc, pid int) Proc {
	t.Helper()
	for _, pr := range list {
		if pr.PID == pid {
			return pr
		}
	}
	t.Fatalf("pid %d not in list", pid)
	return Proc{}
}

func TestCPUAndIORatesFromDeltas(t *testing.T) {
	f, p := newFakeWin(5,
		fakeProc{pid: 10, create: 1, image: "a.exe", user: 1e7, kernel: 0, read: 1000, write: 0, privWS: 1 << 20},
		fakeProc{pid: 20, create: 2, image: "b.exe", user: 0, kernel: 0})
	_, _, full, rec := f.scan(t, p, t0, 0)
	if rec != nil || procOf(t, full, 10).CPU != 0 || procOf(t, full, 10).IO != 0 {
		t.Fatalf("first scan has rates: %+v %+v", rec, full)
	}
	f.procs[0].user += 1e7 // 1 s of CPU in 2 s: 50 %
	f.procs[0].kernel += 1e7 / 2
	f.procs[0].read += 3000
	f.procs[0].write += 1000
	f.procs[1].user = 1e7 / 2
	host := uint64(2e7) // 2 s of host busy = raw sum: Scale 1
	_, _, full, rec = f.scan(t, p, t0.Add(2*time.Second), host)
	a := procOf(t, full, 10)
	near(t, "a CPU", a.CPU, 75)
	near(t, "a IO", a.IO, 2000)
	near(t, "b CPU", procOf(t, full, 20).CPU, 25)
	if a.RSS != 1<<20 || a.Start != 1 || a.Comm != "P10.exe" || a.Cmdline != "p10 --run" || a.User != `HOST1\user1` || a.Group != "a" {
		t.Fatalf("proc fields %+v", a)
	}
	if rec == nil {
		t.Fatal("no recon")
	}
	near(t, "recon raw", rec.Raw, 100)
	near(t, "recon host", rec.Host, 100)
}

func TestCounterBackwardsIsGap(t *testing.T) {
	f, p := newFakeWin(5, fakeProc{pid: 10, create: 1, image: "a.exe", user: 5e7, read: 1e9})
	f.scan(t, p, t0, 0)
	f.procs[0].user, f.procs[0].read = 1e7, 0
	_, _, full, _ := f.scan(t, p, t0.Add(2*time.Second), 1e7)
	if pr := procOf(t, full, 10); pr.CPU != 0 || pr.IO != 0 {
		t.Fatalf("backwards counters gave %+v", pr)
	}
}

func TestRescaleUsesSameIntervalAsScan(t *testing.T) {
	var procs []fakeProc
	for i := range 30 {
		procs = append(procs, fakeProc{pid: 100 + i, create: int64(i), image: fmt.Sprintf("p%d.exe", i)})
	}
	f, p := newFakeWin(3, procs...)
	busy := uint64(5e9)
	at := t0
	f.scan(t, p, at, busy)
	for scan := 1; scan <= 4; scan++ {
		for i := range f.procs {
			f.procs[i].user += uint64(1e5 * (i + 1)) // raw sum 4.65e7 per scan
		}
		// The host busy advances every second, but only the 2-s total counts.
		hostDelta := uint64(6e7 + 1e7*scan) // 2 s
		busy += hostDelta
		at = at.Add(2 * time.Second)
		top, other, _, rec := f.scan(t, p, at, busy)
		want := float64(hostDelta) / 1e7 / 2 * 100
		sum := other.CPU
		for _, pr := range top {
			sum += pr.CPU
		}
		if d := sum - want; d > 0.01 || d < -0.01 {
			t.Fatalf("scan %d: top+other %.4f, host %.4f", scan, sum, want)
		}
		near(t, "recon host", rec.Host, want)
		near(t, "recon raw", rec.Raw, 4.65e7/1e7/2*100)
		if other.Count == 0 || len(top) < 3 {
			t.Fatalf("top %d other %+v", len(top), other)
		}
	}
}

func TestNewIdentityCountsAllItsCPU(t *testing.T) {
	f, p := newFakeWin(5, fakeProc{pid: 10, create: 1, image: "a.exe"})
	f.scan(t, p, t0, 0)
	f.procs = append(f.procs, fakeProc{pid: 20, create: 5, image: "b.exe", user: 1e7, read: 4000})
	_, _, full, _ := f.scan(t, p, t0.Add(2*time.Second), 1e7)
	b := procOf(t, full, 20)
	near(t, "new CPU", b.CPU, 50) // started after the previous snapshot: all of it is in this interval
	near(t, "new IO", b.IO, 2000)
}

func TestPIDReuseIsNewIdentity(t *testing.T) {
	f, p := newFakeWin(5, fakeProc{pid: 10, create: 1, image: "a.exe", user: 9e7})
	f.scan(t, p, t0, 0)
	f.procs[0] = fakeProc{pid: 10, create: 2, image: "b.exe", user: 1e7}
	_, _, full, _ := f.scan(t, p, t0.Add(2*time.Second), 1e7)
	pr := procOf(t, full, 10)
	if pr.Start != 2 || f.opens[10] != 2 || pr.Group != "b" {
		t.Fatalf("reused pid: %+v, opens %d", pr, f.opens[10])
	}
	near(t, "reused CPU", pr.CPU, 50) // not 9e7 backwards, not a huge delta
	_, _, newIDs, goneIDs := p.Shared.Scan()
	if len(newIDs) != 1 || newIDs[0] != (ProcID{PID: 10, Create: 2, Image: "b.exe", Group: "b"}) ||
		len(goneIDs) != 1 || goneIDs[0] != (ProcID{PID: 10, Create: 1, Image: "a.exe", Group: "a"}) {
		t.Fatalf("new %+v gone %+v", newIDs, goneIDs)
	}
}

func TestNewGoneIDsFromFullScanHandedOutOnce(t *testing.T) {
	f, p := newFakeWin(1, fakeProc{pid: 10, create: 1, image: "a.exe", privWS: 1 << 30},
		fakeProc{pid: 20, create: 1, image: "idle.exe", threads: []uint32{1, 1, 1}})
	f.scan(t, p, t0, 0)
	rq, _, newIDs, goneIDs := p.Shared.Scan()
	if rq != 3 || len(newIDs) != 0 || len(goneIDs) != 0 { // the first scan is the baseline, not news
		t.Fatalf("first scan: rq %v new %v gone %v", rq, newIDs, goneIDs)
	}
	f.procs = append(f.procs[:1], fakeProc{pid: 30, create: 4, image: "rclone.exe"}) // idle, outside top N
	top, _, _, _ := f.scan(t, p, t0.Add(2*time.Second), 0)
	if len(top) != 1 || top[0].PID != 10 {
		t.Fatalf("top %+v", top)
	}
	rq, _, newIDs, goneIDs = p.Shared.Scan()
	if rq != 0 || len(newIDs) != 1 || newIDs[0].Image != "rclone.exe" || len(goneIDs) != 1 || goneIDs[0].PID != 20 {
		t.Fatalf("rq %v new %+v gone %+v", rq, newIDs, goneIDs)
	}
	if _, _, n, g := p.Shared.Scan(); n != nil || g != nil {
		t.Fatalf("handed out twice: %v %v", n, g)
	}
}

func TestOpenOncePerIdentityEvenOnError(t *testing.T) {
	f, p := newFakeWin(5, fakeProc{pid: 10, create: 1, image: "a.exe"})
	f.openFn = func(int) (string, string, string, error) { return "", "", "", errors.New("access denied") }
	for i := range 4 {
		f.scan(t, p, t0.Add(time.Duration(2*i)*time.Second), 0)
	}
	if f.opens[10] != 1 {
		t.Fatalf("opened %d times", f.opens[10])
	}
}

func TestOpenCappedPerScan(t *testing.T) {
	var procs []fakeProc
	for i := range 300 {
		procs = append(procs, fakeProc{pid: 1000 + 4*i, create: int64(i), image: "burst.exe"})
	}
	f, p := newFakeWin(20, procs...)
	for scan := range 6 {
		f.scan(t, p, t0.Add(time.Duration(2*scan)*time.Second), 0)
		if f.calls > 50 {
			t.Fatalf("scan %d: %d opens", scan, f.calls)
		}
	}
	if len(f.opens) != 300 {
		t.Fatalf("%d of 300 opened after 6 scans", len(f.opens))
	}
	for pid, n := range f.opens {
		if n != 1 {
			t.Fatalf("pid %d opened %d times", pid, n)
		}
	}
}

func TestOpenPrefersTopN(t *testing.T) {
	var procs []fakeProc
	for i := range 120 {
		procs = append(procs, fakeProc{pid: 1000 + 4*i, create: int64(i), image: "x.exe"})
	}
	procs[119].privWS = 1 << 30 // the biggest, last in the snapshot
	f, p := newFakeWin(1, procs...)
	top, _, _, _ := f.scan(t, p, t0, 0)
	if f.opens[procs[119].pid] != 1 || top[0].Cmdline == "" {
		t.Fatalf("top-N process not opened first: %+v", top)
	}
}

func TestFailedOpenUsesSnapshotImage(t *testing.T) {
	f, p := newFakeWin(5, fakeProc{pid: 10, create: 1, image: "MsMpEng.exe"}, fakeProc{pid: 4, create: 1, image: "System"})
	f.openFn = func(pid int) (string, string, string, error) {
		if pid == 4 {
			return "", "", "", nil // opened, but no image path (System, Registry)
		}
		return "", "", "", errors.New("access denied")
	}
	_, _, full, _ := f.scan(t, p, t0, 0)
	if pr := procOf(t, full, 10); pr.Comm != "MsMpEng.exe" || pr.Cmdline != "" || pr.User != "" {
		t.Fatalf("failed open: %+v", pr)
	}
	if pr := procOf(t, full, 4); pr.Comm != "System" {
		t.Fatalf("no exe: %+v", pr)
	}
}

func TestCmdlineCapped(t *testing.T) {
	f, p := newFakeWin(5, fakeProc{pid: 10, create: 1, image: "a.exe"})
	f.openFn = func(int) (string, string, string, error) {
		return `C:\a.exe`, "  " + strings.Repeat("é", 400) + " ", "", nil
	}
	_, _, full, _ := f.scan(t, p, t0, 0)
	if c := procOf(t, full, 10).Cmdline; len(c) > maxCmdline || !strings.HasPrefix(c, "é") || strings.ContainsRune(c, '\uFFFD') {
		t.Fatalf("cmdline len %d %q", len(c), c[:10])
	}
}

func TestCachePrunedWhenGone(t *testing.T) {
	f, p := newFakeWin(5, fakeProc{pid: 10, create: 1, image: "a.exe"}, fakeProc{pid: 20, create: 1, image: "b.exe"})
	f.scan(t, p, t0, 0)
	f.procs = f.procs[:1]
	f.scan(t, p, t0.Add(2*time.Second), 0)
	if len(p.prev) != 1 || len(p.opened) != 1 {
		t.Fatalf("caches hold %d states, %d opens", len(p.prev), len(p.opened))
	}
	if _, ok := p.opened[winKey{20, 1}]; ok {
		t.Fatal("gone identity still cached")
	}
}

func TestResetRatesIsFirstSample(t *testing.T) {
	f, p := newFakeWin(5, fakeProc{pid: 10, create: 1, image: "a.exe"})
	f.scan(t, p, t0, 0)
	f.procs[0].user += 1e7
	f.scan(t, p, t0.Add(2*time.Second), 1e7)
	p.ResetRates()
	f.procs[0].user += 50e7 // CPU and the interval across a sleep: never a rate
	f.procs = append(f.procs, fakeProc{pid: 20, create: 9, image: "b.exe", user: 7e7})
	_, _, full, rec := f.scan(t, p, t0.Add(900*time.Second), 51e7)
	if rec != nil || procOf(t, full, 10).CPU != 0 || procOf(t, full, 20).CPU != 0 {
		t.Fatalf("after reset: rec %+v full %+v", rec, full)
	}
	if _, _, n, _ := p.Shared.Scan(); len(n) != 1 || n[0].PID != 20 { // identities survive a reset
		t.Fatalf("new IDs after reset %+v", n)
	}
	f.procs[0].user += 1e7
	_, _, full, rec = f.scan(t, p, t0.Add(902*time.Second), 52e7)
	if rec == nil {
		t.Fatal("no rates after the post-reset baseline")
	}
	near(t, "after reset", procOf(t, full, 10).CPU, 50)
	if f.opens[10] != 1 {
		t.Fatalf("reset reopened: %d", f.opens[10])
	}
}

func TestGPUFromSharedAndInUnion(t *testing.T) {
	f, p := newFakeWin(1,
		fakeProc{pid: 10, create: 1, image: "busy.exe", privWS: 1 << 30},
		fakeProc{pid: 20, create: 1, image: "game.exe"},
		fakeProc{pid: 30, create: 1, image: "model.exe"},
		fakeProc{pid: 5, create: 1, image: "idle.exe"}) // lowest PID: wins every zero tie
	p.Shared.SetGPUByPID(map[int][]ProcGPU{
		20: {{Key: "intel", Util: 10, Kind: "3d", Mem: 1}, {Key: "nvidia", Util: 80, Kind: "3d", Mem: 2}},
		30: {{Key: "nvidia", Util: 0, Kind: "3d", Mem: 4 << 30}}, // an idle process holding a loaded model
	})
	top, other, _, _ := f.scan(t, p, t0, 0)
	if len(top) != 3 || other.Count != 1 {
		t.Fatalf("top %+v other %+v", top, other)
	}
	g := procOf(t, top, 20)
	if g.GPU != 80 || len(g.GPUs) != 2 || g.GPUs[1].Key != "nvidia" {
		t.Fatalf("gpu fields %+v", g)
	}
	procOf(t, top, 30)
}

func TestTopNUnionOverCPURSSIO(t *testing.T) {
	f, p := newFakeWin(1,
		fakeProc{pid: 10, create: 1, image: "cpu.exe"},
		fakeProc{pid: 20, create: 1, image: "rss.exe", privWS: 1 << 30},
		fakeProc{pid: 30, create: 1, image: "io.exe"},
		fakeProc{pid: 40, create: 1, image: "none.exe"})
	f.scan(t, p, t0, 0)
	f.procs[0].user += 1e7
	f.procs[2].read += 1e6
	top, other, _, _ := f.scan(t, p, t0.Add(2*time.Second), 1e7)
	if len(top) != 3 || other.Count != 1 || top[0].PID != 10 {
		t.Fatalf("top %+v other %+v", top, other)
	}
}

func TestWinSharedCopyOnSet(t *testing.T) {
	s := &WinShared{}
	groups := []Cgroup{{ID: "a", CPU: 1}}
	newIDs := []ProcID{{PID: 1}}
	goneIDs := []ProcID{{PID: 2}}
	s.SetScan(2, groups, newIDs, goneIDs)
	groups[0].CPU, newIDs[0].PID, goneIDs[0].PID = 99, 99, 99
	rq, g, n, gone := s.Scan()
	if rq != 2 || g[0].CPU != 1 || n[0].PID != 1 || gone[0].PID != 2 {
		t.Fatalf("set aliasing: %v %+v %+v %+v", rq, g, n, gone)
	}
	g[0].CPU = 77
	if _, g2, _, _ := s.Scan(); g2[0].CPU != 1 {
		t.Fatal("get aliasing: groups")
	}

	m := map[int][]ProcGPU{5: {{Key: "nvidia", Util: 3}}}
	s.SetGPUByPID(m)
	m[5][0].Util, m[6] = 99, nil
	got := s.GPUByPID()
	if len(got) != 1 || got[5][0].Util != 3 {
		t.Fatalf("set aliasing: gpu %+v", got)
	}
	got[5][0].Util, got[7] = 55, nil
	if again := s.GPUByPID(); len(again) != 1 || again[5][0].Util != 3 {
		t.Fatalf("get aliasing: gpu %+v", again)
	}

	cores := []float64{1, 2}
	s.SetCores(cores)
	cores[0] = 99
	c := s.Cores()
	c[1] = 99
	if c2 := s.Cores(); c2[0] != 1 || c2[1] != 2 {
		t.Fatalf("cores aliasing %v", c2)
	}
}

func TestWinSharedKeepsUnreadIDs(t *testing.T) {
	s := &WinShared{}
	s.SetScan(0, nil, []ProcID{{PID: 1}}, nil)
	s.SetScan(0, nil, []ProcID{{PID: 2}}, []ProcID{{PID: 1}})
	if _, _, n, g := s.Scan(); len(n) != 2 || len(g) != 1 {
		t.Fatalf("lost IDs between Scans: %+v %+v", n, g)
	}
}

func TestSIDLookupCached(t *testing.T) {
	c := sidCache{}
	looks := 0
	look := func() (string, error) { looks++; return `HOST1\user1`, nil }
	for range 5 {
		if u := c.user("S-1-5-21-1", look); u != `HOST1\user1` {
			t.Fatalf("user %q", u)
		}
	}
	fail := func() (string, error) { looks++; return "", errors.New("none mapped") }
	for range 3 {
		if u := c.user("S-1-5-21-9", fail); u != "S-1-5-21-9" { // an unmapped SID shows as itself
			t.Fatalf("unmapped %q", u)
		}
	}
	if looks != 2 {
		t.Fatalf("%d lookups for 2 SIDs", looks)
	}
}

func TestHostCPUFromPerCPUTimes(t *testing.T) {
	prev := []cpuTimes{{Idle: 100, Kernel: 150, User: 50}, {Idle: 0, Kernel: 0, User: 0}}
	cur := []cpuTimes{{Idle: 160, Kernel: 230, User: 70}, {Idle: 25, Kernel: 50, User: 50}}
	// cpu0: idle 60, kernel 80 (sys 20), user 20 -> 40 % busy; cpu1: idle 25, sys 25, user 50 -> 75 %
	pct, cores, ok := hostCPU(prev, cur)
	if !ok || len(cores) != 2 {
		t.Fatalf("ok %v cores %v", ok, cores)
	}
	near(t, "core0", cores[0], 40)
	near(t, "core1", cores[1], 75)
	near(t, "user", pct.User, 70.0/200*100)
	near(t, "system", pct.System, 45.0/200*100)
	near(t, "idle", pct.Idle, 85.0/200*100)
	if busyOf(cur[0]) != 140 {
		t.Fatalf("busy %d", busyOf(cur[0]))
	}
	for _, bad := range [][]cpuTimes{nil, cur[:1], {{Idle: 1, Kernel: 1, User: 1}, cur[1]}} {
		if _, _, ok := hostCPU(prev, bad); ok {
			t.Fatalf("accepted %v", bad)
		}
	}
	if _, _, ok := hostCPU(nil, cur); ok {
		t.Fatal("first reading gave rates")
	}
}

func TestWinProcMasksCmdline(t *testing.T) {
	f, p := newFakeWin(5, fakeProc{pid: 10, create: 1, image: "app.exe"})
	f.openFn = func(int) (string, string, string, error) {
		return `C:\app.exe`, "app --token abc123", "", nil
	}
	_, _, full, _ := f.scan(t, p, t0, 0)
	if c := procOf(t, full, 10).Cmdline; c != "app --token [masked]" {
		t.Fatalf("cmdline %q", c)
	}
}

func TestWinSharedExeLifecycle(t *testing.T) {
	f, p := newFakeWin(5,
		fakeProc{pid: 10, create: 1, image: "a.exe"},
		fakeProc{pid: 20, create: 2, image: "b.exe"})
	f.scan(t, p, t0, 0)
	p.Shared.SetServices(map[int][]string{10: {"Svc1"}})
	d := p.Shared.Detail(10, 1)
	if d.Exe != `C:\Apps\P10.exe` || len(d.Services) != 1 || d.Services[0] != "Svc1" {
		t.Fatalf("detail %+v", d)
	}
	if d := p.Shared.Detail(10, 99); d.Exe != "" { // same pid, another identity
		t.Fatalf("pid reuse answered %+v", d)
	}
	f.procs = f.procs[1:] // pid 10 leaves
	f.scan(t, p, t0.Add(2*time.Second), 0)
	if d := p.Shared.Detail(10, 1); d.Exe != "" {
		t.Fatalf("gone process still has %+v", d)
	}
	if d := p.Shared.Detail(20, 2); d.Exe != `C:\Apps\P20.exe` {
		t.Fatalf("staying process lost its exe: %+v", d)
	}
}
