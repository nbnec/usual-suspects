// -demo: a synthetic server for checking the remote tab without a server (3 containers, a service, one Jellyfin session,
// a few events, a watcher outage and a one-second spike), and a synthetic local computer for the local tab (localDemoView). Only
// used under -demo.
package main

import (
	"fmt"
	"hash/fnv"
	"math"
	"time"
)

// noise is a repeatable value in [0, 1) for (t, salt).
func noise(t int64, salt string) float64 {
	h := fnv.New64a()
	h.Write([]byte(salt))
	var b [8]byte
	for i := range b {
		b[i] = byte(t >> (8 * i))
	}
	h.Write(b[:])
	return float64(h.Sum64()>>11) / (1 << 53)
}

type demoTimes struct {
	now, sessStart, offFrom, offTo, spike int64
	events                                []serverEvent
}

func newDemoTimes(now int64) demoTimes {
	d := demoTimes{now: now, sessStart: now - 40*60, offFrom: now - 25*60, offTo: now - 22*60, spike: now - 2*86400 - 5*3600}
	d.events = []serverEvent{
		{T: now - 6*86400, Kind: "container-stop", Text: "backup"}, {T: now - 6*86400 + 40, Kind: "container-start", Text: "backup"},
		{T: now - 3*86400, Kind: "probe-error", Text: "mount: timeout"},
		{T: d.spike, Kind: "flight-recording", Text: "host CPU > 90 % for 30 s"},
		{T: now - 5*3600, Kind: "service-stop", Text: "daybook"}, {T: now - 5*3600 + 3, Kind: "service-start", Text: "daybook"},
		{T: d.offFrom, Kind: "peer-offline", Text: "watcher"}, {T: d.offTo, Kind: "peer-online", Text: "watcher"},
		{T: d.sessStart, Kind: "container-start", Text: "jellyfin transcode"},
	}
	return d
}

func (d demoTimes) frame(t int64) serverFrame {
	day := math.Sin(2 * math.Pi * float64((t+3600*3)%86400) / 86400) // peaks in the evening
	n := func(s string) float64 { return noise(t, s) }
	session := t >= d.sessStart && t <= d.now
	jf := 2 + 2*n("jf")
	if session {
		jf = 110 + 30*n("jf")
	}
	qb := math.Max(0, 25+18*day+10*n("qb"))
	if t == d.spike || (t > d.spike && t < d.spike+40) {
		qb = 330
	}
	nc := 3 + 2*n("nc")
	if (t/60)%60 == 5 { // hourly cron
		nc = 45
	}
	hm := 0.4 + 0.2*n("hm")
	f := serverFrame{T: t}
	f.Cgroups = []serverCgroup{
		{Kind: "container", Name: "jellyfin", CPU: jf, MemAnon: uint64((0.9 + 0.6*b2f(session)) * (1 << 30))},
		{Kind: "container", Name: "backup", CPU: qb, MemAnon: uint64((0.7 + 0.2*day) * (1 << 30))},
		{Kind: "container", Name: "nextcloud", CPU: nc, MemAnon: uint64(0.5 * (1 << 30))},
		{Kind: "service", Name: "daybook", CPU: hm, MemAnon: 30 << 20},
		{Kind: "user", Name: "alice (user)", MemAnon: 60 << 20},
	}
	f.Procs = []serverProc{
		{Comm: "jellyfin", Group: "jellyfin", CPU: math.Min(jf, 3+n("p1")), RSS: 700 << 20},
		{Comm: "backup", Group: "backup", CPU: qb, RSS: 600 << 20},
		{Comm: "php-fpm", Group: "nextcloud", CPU: nc, RSS: 400 << 20},
		{Comm: "daybook", Group: "daybook", CPU: hm, RSS: 28 << 20},
	}
	if session {
		f.Procs = append(f.Procs, serverProc{Comm: "ffmpeg", Group: "jellyfin", CPU: jf - 3, RSS: 600 << 20})
		f.Media = []serverSession{{App: "jellyfin", User: "user2", Title: "Some Show S01E01", Client: "Desktop Player", Method: "Transcode (HEVC → H.264)", Start: d.sessStart}}
	}
	used := 0.0
	for _, c := range f.Cgroups {
		used += float64(c.MemAnon)
	}
	// 4 cores; busy is the cgroups plus a little outside them (kernel threads, sshd), so the host line sits above the stack
	f.Other = serverProcOther{CPU: 1 + 2*n("oth"), RSS: 300 << 20, Count: 150}
	busy := jf + qb + nc + hm + f.Other.CPU + 2
	f.Host.NCPU = 4
	f.Host.CPU.User = busy / 4 * 0.8
	f.Host.CPU.System = busy / 4 * 0.2
	f.Host.CPU.IOWait = 0.5
	f.Host.CPU.Idle = 100 - busy/4 - 0.5
	for k := range 4 {
		share := busy / 4 * (0.4 + 1.2*n(fmt.Sprint("core", k)))
		f.Host.Cores = append(f.Host.Cores, serverCoreCPU{User: math.Min(share*0.8, 95), System: math.Min(share*0.2, 5)})
	}
	f.Host.Mem.Used = uint64(used + 0.8*(1<<30))
	f.Host.Mem.Cache = 3 << 30
	f.Host.Mem.Available = uint64(8<<30) - f.Host.Mem.Used
	f.Host.PSI = serverPSI{CPUSome: math.Max(0, 1.5+1.2*day+n("pc")) + 12*b2f(qb > 300), MemSome: 0.2 * n("pm"), MemFull: 0.05 * n("pm"), IOFull: 0.5*n("pi") + 2*b2f(session), IOSome: 2 + 3*n("pi") + 6*b2f(session)}
	f.Host.RootFree = uint64((36 + 6*float64(d.now-t)/(30*86400)) * (1 << 30)) // fills slowly
	f.Host.RootTotal = 80 << 30
	inet := 11 + 4*n("in")
	if n("in2") < 0.01 {
		inet = 60
	}
	f.Probes.InternetMs = &inet
	if !(t >= d.offFrom && t < d.offTo) {
		lp := 32 + 8*n("lp")
		f.Probes.WatcherMs = &lp
		f.Probes.WatcherRx = math.Max(0, 1.5e6*(1+day)*n("rx"))
		f.Probes.WatcherTx = 2e5 * n("tx")
		if session {
			f.Probes.WatcherTx = 1.2e6 + 3e5*n("tx")
		}
	}
	if session {
		bx := 7 + 3*n("bx")
		f.Probes.MountMs = &bx
	}
	f.Probes.MountFree, f.Probes.MountTotal = uint64((1.8-0.1*float64(d.now-t)/86400)*float64(1<<40)), 4<<40
	f.Probes.SpaceFree, f.Probes.SpaceTotal = 9<<40/10, 2<<40
	f.Self = serverSelf{CPU: 0.3 + 0.3*n("sc"), RSS: 28 << 20}
	for _, e := range d.events {
		if e.T == t {
			f.Events = append(f.Events, e)
		}
	}
	return f
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// bucket rolls up [t, min(t+step, until+1)) like daybook's rollup from a few weighted sample seconds: the 40-s spike counts
// 40 s (so min/max keep it and Sum/Top stay true), the session start counts 0 s (it only marks the session), and six
// regular samples share the rest. A bucket cut by until is the in-progress last one.
func (d demoTimes) bucket(t, step, until int64) serverBucket {
	dur := min(step, until-t+1)
	var ss []smp
	rest := float64(dur)
	if d.spike >= t && d.spike < t+dur {
		w := float64(min(40, t+dur-d.spike))
		ss, rest = append(ss, smp{d.spike, w}), rest-w
	}
	if d.sessStart >= t && d.sessStart < t+dur {
		ss = append(ss, smp{d.sessStart, 0})
	}
	for k := range int64(6) {
		st := t + k*dur/6
		if st >= d.spike && st < d.spike+40 {
			st = min(d.spike+40, t+dur-1)
		}
		ss = append(ss, smp{st, rest / 6})
	}
	return demoRollup(t, step, dur, ss, func(t int64) (serverFrame, bool) { return d.frame(t), true }, d.events)
}

type smp struct {
	t int64
	w float64 // seconds the sample stands for
}

// demoRollup is a bucket from weighted sample frames (frame false: no frame then, e.g. a sleep).
func demoRollup(t, step, dur int64, ss []smp, frame func(int64) (serverFrame, bool), events []serverEvent) serverBucket {
	b := serverBucket{T: t, Step: step, Series: map[string]serverAgg{}, Top: map[string][]serverTopEntry{}}
	topSum := map[string]map[string]*serverTopEntry{}
	seen := map[serverSession]bool{}
	for _, sm := range ss {
		f, ok := frame(sm.t)
		if !ok {
			continue
		}
		frameSeries(&f, true, func(name string, v float64) {
			g, ok := b.Series[name]
			if !ok {
				g = serverAgg{Min: v, Max: v}
			}
			g.Min, g.Max, g.Sum = min(g.Min, v), max(g.Max, v), g.Sum+v*sm.w
			b.Series[name] = g
		})
		for res, l := range frameTop(&f) {
			if topSum[res] == nil {
				topSum[res] = map[string]*serverTopEntry{}
			}
			for _, e := range l {
				if topSum[res][e.Name] == nil {
					topSum[res][e.Name] = &serverTopEntry{Name: e.Name, Group: e.Group}
				}
				topSum[res][e.Name].Sum += e.Sum * sm.w
			}
		}
		for _, s := range f.Media {
			if !seen[s] {
				seen[s] = true
				b.Sessions = append(b.Sessions, s)
			}
		}
	}
	for name, g := range b.Series { // shortcut: a name missing from some samples still counts dur seconds
		g.Count = int(dur)
		b.Series[name] = g
	}
	for res, m := range topSum {
		for _, e := range m {
			b.Top[res] = append(b.Top[res], *e)
		}
	}
	for _, e := range events {
		if e.T >= t && e.T < t+dur {
			b.Events = append(b.Events, e)
		}
	}
	return b
}

// demoView is what the client holds for (rangeSec, step) right after connecting: the last hour as frames and, above
// 60 min, a backfill up to now whose last bucket is in progress and overlaps the frames.
func demoView(now, rangeSec, step int64) ServerView {
	d := newDemoTimes(now)
	v := ServerView{State: "demo (synthetic data)", AgeSec: 0.4, OffsetMs: 3, RttMs: 21}
	for t := now - 3600 + 1; t <= now; t++ {
		v.Frames = append(v.Frames, d.frame(t))
	}
	if rangeSec > 3600 {
		for t := (now - rangeSec) / step * step; t <= now; t += step {
			v.Buckets = append(v.Buckets, d.bucket(t, step, now))
		}
	}
	v.FrameCount, v.LastSeq = len(v.Frames), uint64(len(v.Frames))
	return v
}

// demoBandBuckets is the normal band's input: 30 d of hourly buckets.
func demoBandBuckets(now int64) []serverBucket {
	d := newDemoTimes(now)
	var bs []serverBucket
	for t := (now - 30*86400) / 3600 * 3600; t+3600 <= now; t += 3600 {
		bs = append(bs, d.bucket(t, 3600, now))
	}
	return bs
}

// lapDemo is a synthetic local computer: a CUDA job on the NVIDIA GPU (power-capped), a Jellyfin upload with NVENC, firefox
// decoding video on both GPUs, a 6-min sleep and a battery span in the last hour, and nights asleep before that.
type lapDemo struct {
	now, sleepFrom, sleepTo, batFrom, batTo, cudaFrom, cudaTo, upFrom, upTo int64
	events                                                                  []serverEvent
}

func newLapDemo(now int64) lapDemo {
	d := lapDemo{now: now, sleepFrom: now - 52*60, sleepTo: now - 46*60, batFrom: now - 46*60, batTo: now - 34*60,
		cudaFrom: now - 28*60, cudaTo: now - 12*60, upFrom: now - 22*60, upTo: now - 6*60}
	d.events = []serverEvent{
		{T: now - 6*86400, Kind: "collector-start", Text: "first start"},
		{T: now - 2*86400, Kind: "task-start", Text: "Sample Bot"}, {T: now - 2*86400 + 420, Kind: "task-stop", Text: "Sample Bot"},
		{T: now - 3*3600, Kind: "probe-error", Text: "nvml: timeout after 2 s"},
		{T: d.sleepTo, Kind: "sleep-resume", Text: "slept 360 s"},
		{T: now - 40*60, Kind: "task-start", Text: "Sample Bot"}, {T: now - 38*60, Kind: "task-stop", Text: "Sample Bot"},
		{T: d.upFrom, Kind: "upload-start", Text: "JellyfinServer"}, {T: d.upTo, Kind: "upload-stop", Text: "JellyfinServer"},
	}
	return d
}

// asleep: the 6-min sleep in the last hour, and 02:00-07:00 local on the nights before the last 6 h.
func (d lapDemo) asleep(t int64) bool {
	if t >= d.sleepFrom && t < d.sleepTo {
		return true
	}
	h := time.Unix(t, 0).Hour()
	return t < d.now-6*3600 && h >= 2 && h < 7
}

func (d lapDemo) frame(t int64) (serverFrame, bool) {
	if d.asleep(t) || t > d.now {
		return serverFrame{}, false
	}
	n := func(s string) float64 { return noise(t, s) }
	day := math.Sin(2 * math.Pi * float64((t+3600*3)%86400) / 86400)
	cuda := t >= d.cudaFrom && t < d.cudaTo
	up := t >= d.upFrom && t < d.upTo
	bat := t >= d.batFrom && t < d.batTo
	task := (t >= d.now-40*60 && t < d.now-38*60) || (t >= d.now-2*86400 && t < d.now-2*86400+420)
	ff := 40 + 30*n("ff") + 20*day
	code := 8 + 6*n("code")
	py := 0.0
	if cuda {
		py = 95 + 10*n("py")
	}
	jf, ffm := 3+2*n("jf"), 0.0
	if up {
		jf, ffm = 12+4*n("jf"), 60+20*n("ffm")
	}
	pw := 35 * b2f(task) * (1 + 0.3*n("pw"))
	exp := 1 + n("exp")
	f := serverFrame{T: t}
	f.Cgroups = []serverCgroup{
		{Kind: "app", Name: "firefox", CPU: ff, MemAnon: uint64((2.1 + 0.3*day) * (1 << 30)), IORead: 2e5 * n("ffio")},
		{Kind: "app", Name: "Code", CPU: code, MemAnon: 900 << 20},
		{Kind: "app", Name: "python", CPU: py, MemAnon: uint64((0.2 + 2.5*b2f(cuda)) * (1 << 30)), IORead: 4e6 * b2f(cuda) * n("pyio")},
		{Kind: "winsvc", Name: "JellyfinServer", CPU: jf + ffm, MemAnon: uint64((0.5 + 0.4*b2f(up)) * (1 << 30)), IORead: 6e6 * b2f(up)},
		{Kind: "task", Name: "Sample Bot", CPU: pw, MemAnon: uint64(b2f(task) * (90 << 20))},
		{Kind: "app", Name: "explorer", CPU: exp, MemAnon: 150 << 20},
		{Kind: "unattributed", Name: "unattributed", CPU: 0.4 + 0.4*n("un"), MemAnon: 20 << 20},
	}
	g := func(key, kind string, util float64, mem uint64) serverProcGPU {
		return serverProcGPU{Key: key, Util: util, Kind: kind, Mem: mem}
	}
	ffDec := 8 + 6*n("ffd")
	f.Procs = []serverProc{
		{PID: 10, Comm: "firefox.exe", Group: "firefox", CPU: ff * 0.7, RSS: 1400 << 20, IO: 1.5e5 * n("ffio"), IOWrite: 9e4 * n("ffio"), GPU: ffDec,
			GPUs: []serverProcGPU{g("nvidia", "videodecode", ffDec, 1100<<20), g("intel", "3d", 4+3*n("ffi"), 90<<20)}},
		{PID: 11, Comm: "firefox.exe", Group: "firefox", CPU: ff * 0.3, RSS: 700 << 20, IO: 2e4},
		{PID: 20, Comm: "Code.exe", Group: "Code", CPU: code, RSS: 900 << 20, IO: 3e4 * n("cio"), GPU: 2,
			GPUs: []serverProcGPU{g("intel", "3d", 2+n("ci"), 60<<20)}},
		{PID: 30, Comm: "jellyfin.exe", Group: "JellyfinServer", CPU: jf, RSS: 500 << 20, IO: 1e4 + 2e6*b2f(up),
			GPUs: []serverProcGPU{g("nvidia", "", 0, 50<<20)}},
		{PID: 40, Comm: "explorer.exe", Group: "explorer", CPU: exp, RSS: 150 << 20, GPU: 1, GPUs: []serverProcGPU{g("intel", "3d", 1, 40<<20)}},
	}
	if cuda {
		f.Procs = append(f.Procs, serverProc{PID: 50, Comm: "python.exe", Group: "python", CPU: py, RSS: 2600 << 20, IO: 4e6 * n("pyio"), IOWrite: 1.5e6 * n("pyio"),
			GPU: 97, GPUs: []serverProcGPU{g("nvidia", "3d", 97, 5<<30)}})
	}
	enc := 0.0
	if up {
		enc = 35 + 5*n("enc")
		f.Procs = append(f.Procs, serverProc{PID: 31, Comm: "ffmpeg.exe", Group: "JellyfinServer", CPU: ffm, RSS: 400 << 20, IO: 6e6, IOWrite: 4e6,
			GPU: enc, GPUs: []serverProcGPU{g("nvidia", "videoencode", enc, 300<<20)}})
	}
	if task {
		f.Procs = append(f.Procs, serverProc{PID: 60, Comm: "pwsh.exe", Group: "Sample Bot", CPU: pw, RSS: 90 << 20, IO: 5e4})
	}
	busy, used := 0.0, 0.0
	for _, c := range f.Cgroups {
		busy += c.CPU
		used += float64(c.MemAnon)
	}
	f.Other = serverProcOther{CPU: 3 + 2*n("oth"), RSS: 2 << 30, Count: 540}
	busy += f.Other.CPU + 4
	f.Host.NCPU = 16
	f.Host.CPU.User, f.Host.CPU.System = busy/16*0.75, busy/16*0.25
	f.Host.CPU.Idle = 100 - busy/16
	f.Host.Mem.Used = uint64(used + 6*(1<<30))
	f.Host.Mem.Available = 16<<30 - f.Host.Mem.Used
	ctx := 18000 + 9000*n("ctx") + 30000*b2f(cuda)
	perf := 105 + 15*n("perf") - 40*b2f(bat)
	w := &serverWin{SatState: "ok", GPUState: "ok", OnAC: !bat, CtxSwitches: &ctx,
		DiskReadMs: 0.4 + 0.6*n("dr") + 6*b2f(cuda)*n("dr2"), DiskWriteMs: 0.8 + 1.5*n("dw"), DiskQueue: 0.02 + 0.3*b2f(up)*n("dq"),
		HardFaults: 2 + 10*n("hf") + 40*b2f(t >= d.cudaFrom && t < d.cudaFrom+40),
		CommitUsed: uint64(used + 9*(1<<30)), CommitLimit: 26 << 30, RunQueue: math.Floor(3 * n("rq") * (1 + 2*b2f(cuda))),
		CPUPerfPct: perf, CPUMHz: 2000, DPCPct: 0.2 + 0.3*n("dpc"), InterruptPct: 0.4 + 0.4*n("irq")}
	const giB = 1 << 30
	avail := float64(f.Host.Mem.Available)
	comp := uint64(1.5 * giB)
	w.MemModified, w.MemStandby, w.MemCompressed = uint64((0.2+0.3*n("mod"))*giB), uint64(0.7*avail), &comp
	w.MemFree = uint64(avail) - w.MemStandby
	w.PageFiles = []serverPageFile{{Name: `C:\pagefile.sys`, Total: 10 * giB, Used: uint64((1.2 + 2.5*b2f(cuda)) * giB), Peak: 5 * giB}}
	w.Drives = []serverDrive{{Root: `C:\`, Total: 500 * giB, Free: uint64((124 - 4*b2f(cuda) + 2*n("cf")) * giB)}, {Root: `D:\`, Total: 1000 * giB, Free: uint64((657 - 30*day) * giB)}}
	walk := t - t%300
	w.Known = []serverKnown{{Name: "pagefile.c", Bytes: 10 * giB}, {Name: "swapfile", Bytes: 256 << 20}, {Name: "shadow", Bytes: 18 * giB},
		{Name: "temp.windows", Bytes: uint64((0.4 + 0.2*b2f(cuda)) * giB), Since: walk}, {Name: "temp.systemtemp", Bytes: 90 << 20, Since: walk},
		{Name: "temp.users", State: "partial: 19069 entries so far"}}
	w.Disks = []serverDiskTemp{{Index: 0, Model: "Synthetic NVMe", TempC: 41 + 4*b2f(up) + 2*n("sd"), WarnC: 70}}
	w.Zones = []serverZone{{Name: `\_TZ.TZ00`, TempC: 27.8, PassivePct: 100}}
	for k := range 16 {
		util := math.Min(100, busy/16*(0.5+n(fmt.Sprint("c", k)))+40*b2f(cuda && k%4 == 0))
		w.Cores = append(w.Cores, serverCore{Util: util, PerfPct: perf - 10*float64(k%2) + 8*n(fmt.Sprint("p", k))})
	}
	intel := serverGPU{Key: "intel", Name: "Intel(R) UHD Graphics", LUID: "0x00000000_0x0000d1a2", Util: 8 + 6*n("iu"),
		Engines:    map[string]float64{"3d": 7 + 6*n("iu"), "copy": n("ic"), "videodecode": 0, "videoprocessing": 2 * n("ivp"), "legacyoverlay": 0},
		SharedUsed: 420 << 20}
	nv3d := 2 * n("n3")
	if cuda {
		nv3d = 97 + 3*n("nu")
	}
	nv := serverGPU{Key: "nvidia", Name: "NVIDIA Example GPU", LUID: "0x00000000_0x0000e3f4", Util: math.Max(math.Max(nv3d, enc), ffDec),
		Engines:       map[string]float64{"3d": nv3d, "copy": 2 * n("nc"), "videodecode": ffDec, "videoencode": enc},
		DedicatedUsed: uint64((1.9 + 5*b2f(cuda) + 0.3*b2f(up)) * (1 << 30)), SharedUsed: 110 << 20}
	if !bat { // on battery the dGPU idles and NVML is not polled
		ptr := func(x float64) *float64 { return &x }
		ps := 8
		power, clock := 14+6*n("pw"), 420+200*n("clk")
		throttle := uint64(1)
		switch {
		case cuda:
			ps, power, clock, throttle = 0, 96+3*n("pw"), 1245+40*n("clk"), 4
			if t > d.cudaTo-180 {
				throttle |= 0x40
			}
		case up:
			ps, power, clock, throttle = 2, 45+8*n("pw"), 1100+80*n("clk"), 0
		}
		nv.TempC, nv.PowerW, nv.PowerLimitW = ptr(48+30*b2f(cuda)+8*b2f(up)+2*n("tc")), ptr(power), ptr(100)
		nv.ClockMHz, nv.MemClockMHz, nv.VideoClockMHz, nv.MaxClockMHz = ptr(clock), ptr(405+4595*b2f(cuda || up)), ptr(clock*0.9), ptr(1500)
		nv.MemCtlPct, nv.EncPct, nv.DecPct = ptr(5+40*b2f(cuda)+5*n("mc")), ptr(enc), ptr(ffDec)
		nv.PState, nv.Throttle, nv.MemTotal = &ps, throttle, 8<<30
	}
	w.GPU = []serverGPU{intel, nv}
	w.Net = []serverNetProg{
		{Name: "firefox.exe", Up: 2e4 * n("fu"), Down: 6e5 * (1 + day) * n("fd")},
		{Name: "jellyfin.exe", Up: 2e5*n("ju") + 2.4e6*b2f(up), Down: 3e3},
		{Name: "Code.exe", Up: 3e3, Down: 2e4 * n("cd")},
		{Name: "python.exe", Up: 0, Down: 8e5 * b2f(cuda) * n("pd")},
	}
	w.NetAt = t - 1
	f.Win = w
	f.Self = serverSelf{CPU: 0.3 + 0.3*n("sc"), RSS: 42 << 20, TickMs: 4, ProcScanSec: 2, Limits: "limits: ok cpu_rate adaptive 94..313 mem 300 MiB, ws min 200 MiB, priority above normal", CapRate: 313}
	for _, e := range d.events {
		if e.T == t {
			f.Events = append(f.Events, e)
		}
	}
	return f, true
}

// bucket rolls up [t, t+step) from six even samples; one in a sleep counts as no frame, a bucket fully asleep is none.
func (d lapDemo) bucket(t, step, until int64) (serverBucket, bool) {
	dur := min(step, until-t+1)
	var ss []smp
	for k := range int64(6) {
		if st := t + k*dur/6; !d.asleep(st) {
			ss = append(ss, smp{st, float64(dur) / 6})
		}
	}
	if len(ss) == 0 {
		return serverBucket{}, false
	}
	b := demoRollup(t, step, dur, ss, d.frame, d.events)
	for name, g := range b.Series { // only the awake samples count
		g.Count = len(ss) * int(dur) / 6
		b.Series[name] = g
	}
	return b, true
}

// localDemoView is demoView for the local tab.
func localDemoView(now, rangeSec, step int64) ServerView {
	d := newLapDemo(now)
	v := ServerView{State: "demo (synthetic data)", AgeSec: 0.4}
	for t := now - 3600 + 1; t <= now; t++ {
		if f, ok := d.frame(t); ok {
			v.Frames = append(v.Frames, f)
		}
	}
	if rangeSec > 3600 {
		for t := (now - rangeSec) / step * step; t <= now; t += step {
			if b, ok := d.bucket(t, step, now); ok {
				v.Buckets = append(v.Buckets, b)
			}
		}
	}
	v.FrameCount, v.LastSeq = len(v.Frames), uint64(len(v.Frames))
	if n := len(v.Frames); n > 0 {
		v.Latest = v.Frames[n-1].Win
	}
	return v
}

// localDemoBandBuckets: 7 d of hourly buckets (this computer keeps no more).
func localDemoBandBuckets(now int64) []serverBucket {
	d := newLapDemo(now)
	var bs []serverBucket
	for t := (now - 7*86400) / 3600 * 3600; t+3600 <= now; t += 3600 {
		if b, ok := d.bucket(t, 3600, now); ok {
			bs = append(bs, b)
		}
	}
	return bs
}

// demoProcs is a synthetic procs reply: the demo frame's processes with pids, names and services, a churning worker
// (new and exiting rows), and filler services.
func demoProcs(local bool, now int64) procsReply {
	var ps []serverProc
	if local {
		f, _ := newLapDemo(now).frame(now)
		ps = f.Procs
	} else {
		ps = newDemoTimes(now).frame(now).Procs
	}
	r := procsReply{T: now}
	for i, p := range ps {
		row := procRow{PID: p.PID, Start: uint64(4000 + i), Comm: p.Comm, User: "demo", Group: p.Group, CPU: p.CPU, RSS: p.RSS,
			IO: p.IO, IOWrite: p.IOWrite, GPU: p.GPU}
		if row.PID == 0 {
			row.PID = 100 + i
		}
		if local {
			row.Start = 133_900_000_000_000_000 + uint64(i)*1e9
			row.Desc = map[string]string{"Code.exe": "Code Editor - Insiders", "firefox.exe": "Firefox"}[p.Comm]
			if p.Group == "JellyfinServer" {
				row.Services = []string{"JellyfinServer"}
			}
		}
		r.Rows = append(r.Rows, row)
	}
	w := now / 20 % 3 // a worker replaced every 20 s
	r.Rows = append(r.Rows, procRow{PID: 900 + int(w), Start: uint64(5000 + w), Comm: "worker.exe", User: "demo", Group: "worker", CPU: 1, RSS: 30 << 20})
	for i := range 30 {
		row := procRow{PID: 2000 + 4*i, Start: uint64(6000 + i), Comm: "svchost.exe", User: "SYSTEM", Group: fmt.Sprintf("DemoSvc%02d", i),
			CPU: 0.1 * float64(i%4), RSS: uint64(8+i) << 20, Services: []string{fmt.Sprintf("DemoSvc%02d", i)}}
		if !local {
			row = procRow{PID: 300 + i, Start: uint64(9000 + i), Comm: fmt.Sprintf("kworker/%d", i), User: "root", CPU: 0.05 * float64(i%3), RSS: 0}
		}
		r.Rows = append(r.Rows, row)
	}
	return r
}
