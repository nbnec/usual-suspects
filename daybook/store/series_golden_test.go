package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"daybook/sample"
)

// The golden files pin the rollup's series names and values for one frame each: the Linux one's and the Windows one's. window's
// frameSeries test reads the same files, so both sides agree on JSON tags and series names. DAYBOOK_UPDATE_GOLDEN=1
// rewrites them from goldenFrame and goldenWinFrame.
var (
	goldenPath    = filepath.Join("testdata", "series-golden.json")
	goldenWinPath = filepath.Join("testdata", "series-golden-win.json")
)

// srvGoldenSHA256 is series-golden.json plus self.shed: the Linux series must not change otherwise.
const srvGoldenSHA256 = "b5eeeb58bda538fe3c5823aa53f255eaac9cfdd8c8e07b908132a12588c1e17f"

type golden struct {
	Frame  json.RawMessage    `json:"frame"`
	Series map[string]float64 `json:"series"`
}

func goldenFrame() sample.Frame {
	ms := func(v float64) *float64 { return &v }
	return sample.Frame{Seq: 7, T: base,
		Host: sample.Host{CPU: sample.CPUPct{User: 30, System: 10, IOWait: 5, Steal: 1, Idle: 54},
			Mem: sample.Mem{Used: 3 << 30, Cache: 2 << 30, Available: 5 << 30, SwapUsed: 1 << 20},
			PSI: sample.PSI{CPUSome: 1.5, MemSome: 0.2, MemFull: 0.1, IOSome: 3, IOFull: 1}, RootFree: 40 << 30, RootTotal: 80 << 30, NCPU: 4},
		Cgroups: []sample.Cgroup{{ID: "docker-a.scope", Name: "jellyfin", Kind: "container", CPU: 20, MemAnon: 1 << 30, MemFile: 2 << 20,
			IORead: 100, IOWrite: 200, PSI: sample.PSI{CPUSome: 4, MemSome: 5, IOSome: 6}, ThrottledPct: 1}},
		Procs: []sample.Proc{{PID: 1, Comm: "ffmpeg", Cmdline: "ffmpeg -i x", Group: "jellyfin", CPU: 12, RSS: 300 << 20},
			{PID: 2, Comm: "ffmpeg", Group: "jellyfin", CPU: 3, RSS: 100 << 20}, {PID: 3, Comm: "sshd", Group: "ssh", CPU: 1, RSS: 8 << 20}},
		Other: sample.ProcOther{CPU: 2.5, RSS: 50 << 20, Count: 90},
		Probes: sample.Probes{InternetMs: ms(11), WatcherMs: ms(32), WatcherRx: 1000, WatcherTx: 2000, MountMs: ms(7), MountState: "ok",
			MountFree: 1 << 40, MountTotal: 5 << 40, SpaceFree: 2 << 40, SpaceTotal: 4 << 40},
		Self:  sample.Self{CPU: 0.4, RSS: 30 << 20, TickMs: 3, Paused: true},
		Recon: &sample.Recon{Raw: 40, Host: 41},
	}
}

// goldenWinFrame is a Windows frame: Windows group kinds, processes on two adapters (one holding memory without load),
// both GPUs with the NVIDIA one polled and throttled (0x44), an idle unnamed adapter and one with memory in use.
func goldenWinFrame() sample.Frame {
	v := func(x float64) *float64 { return &x }
	u64 := func(x uint64) *uint64 { return &x }
	u32 := func(x uint32) *uint32 { return &x }
	ps := 2
	return sample.Frame{Seq: 9, T: base,
		Host: sample.Host{CPU: sample.CPUPct{User: 12, System: 4, Idle: 84}, Mem: sample.Mem{Used: 20 << 30, Cache: 6 << 30, Available: 11 << 30},
			RootFree: 300 << 30, RootTotal: 900 << 30, NCPU: 16},
		Cgroups: []sample.Cgroup{
			{ID: "winsvc/JellyfinServer", Name: "JellyfinServer", Kind: "winsvc", CPU: 3, MemAnon: 400 << 20, IORead: 1000, IOWrite: 2000},
			{ID: "task/Sample Bot", Name: "Sample Bot", Kind: "task", CPU: 1.5, MemAnon: 90 << 20, IOWrite: 512},
			{ID: "app/firefox", Name: "firefox", Kind: "app", CPU: 10, MemAnon: 1200 << 20, IORead: 5120},
			{ID: "unattributed", Name: "unattributed", Kind: "unattributed", CPU: 0.2, MemAnon: 5 << 20},
			{ID: "other", Name: "other", Kind: "app", CPU: 0.5, MemAnon: 10 << 20},
		},
		Procs: []sample.Proc{
			{PID: 10, Start: 1, Comm: "firefox.exe", Group: "firefox", CPU: 8, RSS: 900 << 20, IO: 4096, IOWrite: 2048, GPU: 12, User: "user1",
				GPUs: []sample.ProcGPU{{Key: "intel", Util: 5, Kind: "3d", Mem: 64 << 20}, {Key: "nvidia", Util: 12, Kind: "videodecode", Mem: 1 << 30}}},
			{PID: 11, Start: 2, Comm: "firefox.exe", Group: "firefox", CPU: 2, RSS: 300 << 20, IO: 1024, GPU: 1, User: "user1",
				GPUs: []sample.ProcGPU{{Key: "nvidia", Util: 1, Kind: "3d", Mem: 100 << 20}}},
			{PID: 12, Start: 3, Comm: "jellyfin.exe", Group: "JellyfinServer", CPU: 3, RSS: 400 << 20, IO: 3000, IOWrite: 1500, User: "SYSTEM",
				GPUs: []sample.ProcGPU{{Key: "nvidia", Mem: 50 << 20}}},
			{PID: 13, Start: 4, Comm: "pwsh.exe", Group: "Sample Bot", CPU: 1.5, RSS: 90 << 20, IO: 512, User: "user1"},
		},
		Other: sample.ProcOther{CPU: 1.2, RSS: 2 << 30, Count: 530},
		Self: sample.Self{CPU: 0.3, RSS: 40 << 20, TickMs: 4, ProcScanSec: 2, TickCPUMs: v(2.5), TickProcCPUMs: v(6), ScanMs: v(3.5),
			GCPauseMs: v(0.1), GCCPUMs: v(1.2), GCCycles: &ps},
		Recon: &sample.Recon{Raw: 26, Host: 25.5},
		Win: &sample.Win{DiskReadMs: 1.5, DiskWriteMs: 3.2, DiskQueue: 0.04, HardFaults: 12, CommitUsed: 24 << 30, CommitLimit: 40 << 30,
			RunQueue: 2, CPUPerfPct: 110.5, CPUMHz: 2000, DPCPct: 0.3, InterruptPct: 0.6, CtxSwitches: v(25000), SatState: "ok",
			Cores: []sample.Core{{Util: 20, PerfPct: 105}, {Util: 5, PerfPct: 98}}, OnAC: true,
			GPU: []sample.GPU{
				{Key: "gpu-1a2b", LUID: "0x00000000_0x00011a2b", Engines: map[string]float64{"3d": 0}},
				{Key: "gpu-3c4d", LUID: "0x00000000_0x00013c4d", Engines: map[string]float64{"3d": 0}, SharedUsed: 1 << 20},
				{Key: "intel", Name: "Intel(R) UHD Graphics", LUID: "0x00000000_0x0000d1a2", Util: 7,
					Engines: map[string]float64{"3d": 7, "videodecode": 2}, SharedUsed: 300 << 20},
				{Key: "nvidia", Name: "NVIDIA Example GPU", LUID: "0x00000000_0x0000e3f4", Util: 40,
					Engines: map[string]float64{"3d": 40, "videoencode": 10}, DedicatedUsed: 2 << 30, SharedUsed: 100 << 20,
					TempC: v(55), PowerW: v(30.5), PowerLimitW: v(100), ClockMHz: v(1245), MemClockMHz: v(5000), VideoClockMHz: v(1100),
					MaxClockMHz: v(1500), MemCtlPct: v(20), EncPct: v(10), DecPct: v(0), PState: &ps, Throttle: 0x44, MemTotal: 8 << 30},
			},
			GPUState: "ok", Net: []sample.NetProg{{Name: "firefox.exe", Up: 1000, Down: 50000}, {Name: "jellyfin.exe", Up: 2e6, Down: 3000}},
			NetAt:       base - 1,
			MemModified: 300 << 20, MemStandby: 4 << 30, MemFree: 1 << 30, MemCompressed: u64(512 << 20),
			PageFiles: []sample.PageFile{{Name: `C:\pagefile.sys`, Total: 8 << 30, Used: 2 << 30, Peak: 3 << 30}},
			Drives:    []sample.Drive{{Root: `C:\`, Free: 300 << 30, Total: 900 << 30}, {Root: `D:\`, State: "unavailable: test"}},
			Known: []sample.KnownSize{{Name: "temp", Bytes: 5 << 30, Since: base - 100}, {Name: "downloads", Bytes: 20 << 30},
				{Name: "cache", Bytes: 1 << 20, State: "partial: 12 entries so far"}},
			KnownCPUMs: 40,
			Disks:      []sample.DiskTemp{{Index: 0, Model: "Sample NVMe", TempC: 41, WarnC: 70}}, BatteryTempC: v(31.5),
			Battery: &sample.Battery{CapacityMWh: v(40000), FullMWh: v(50000), RateMW: v(-12000)},
			Zones:   []sample.ThermalZone{{Name: "TZ00", TempC: 62, PassivePct: 10, Reasons: 0x5}},
			Adapters: []sample.NetAdapter{{Name: "Wi-Fi", Desc: "Sample Wireless", Up: true, Rx: 5000, Tx: 800},
				{Name: "Ethernet 2", Up: false}},
			Connectivity: u32(0x440)},
	}
}

func goldenBytes(f sample.Frame) []byte {
	a := newAcc(f.T, 1)
	a.add(&f)
	g := golden{Series: map[string]float64{}}
	g.Frame, _ = json.Marshal(f)
	for n, v := range a.b.Series {
		g.Series[n] = v.Sum
	}
	b, _ := json.MarshalIndent(g, "", " ")
	return append(b, '\n')
}

// checkGolden compares the rollup of path's frame with path's series and returns them.
func checkGolden(t *testing.T, path string, frame func() sample.Frame) map[string]float64 {
	t.Helper()
	if os.Getenv("DAYBOOK_UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, goldenBytes(frame()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	var f sample.Frame
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(g.Frame, &f); err != nil {
		t.Fatal(err)
	}
	a := newAcc(f.T, 1)
	a.add(&f)
	got := map[string]float64{}
	for n, v := range a.b.Series {
		got[n] = v.Sum
	}
	if !maps.Equal(got, g.Series) {
		t.Fatalf("series differ from %s:\n got %v\nwant %v", path, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(g.Series)))
	}
	return got
}

func TestSeriesGolden(t *testing.T) {
	got := checkGolden(t, goldenPath, goldenFrame)
	for _, n := range []string{"host.cpu.busy_core", "host.procs.other.cpu", "host.procs.other.rss", "recon.raw_pct", "recon.host_pct",
		"probe.mount_free", "probe.mount_total", "probe.space_free", "probe.space_total",
		"cg.container/jellyfin.psi_cpu_some", "cg.container/jellyfin.psi_mem_some", "cg.container/jellyfin.psi_io_some"} {
		if _, ok := got[n]; !ok {
			t.Errorf("no series %s", n)
		}
	}
	if v := got["host.cpu.busy_core"]; v != (100-54-5)*4 {
		t.Errorf("busy_core = %v, want 164", v)
	}
}

// TestSeriesGoldenSrvUnchanged: the Linux golden file is byte for byte the pinned one, and the Linux frame as built
// here (with every field set today, which the file's older frame lacks: procScanSec) still rolls up to its series.
func TestSeriesGoldenSrvUnchanged(t *testing.T) {
	b, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	if h := sha256.Sum256(b); hex.EncodeToString(h[:]) != srvGoldenSHA256 {
		t.Errorf("%s changed: sha256 %x", goldenPath, h)
	}
	var want, got golden
	if err := errors.Join(json.Unmarshal(b, &want), json.Unmarshal(goldenBytes(goldenFrame()), &got)); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got.Series, want.Series) {
		t.Errorf("the server's series changed:\n got %v\nwant %v", got.Series, want.Series)
	}
}

func TestSeriesGoldenWin(t *testing.T) {
	got := checkGolden(t, goldenWinPath, goldenWinFrame)
	want := map[string]float64{
		"win.disk.read_ms": 1.5, "win.disk.write_ms": 3.2, "win.disk.queue": 0.04, "win.hard_faults": 12, "win.commit.used": 24 << 30,
		"win.commit.limit": 40 << 30, "win.run_queue": 2, "win.cpu.perf_pct": 110.5, "win.cpu.mhz": 2000, "win.on_ac": 1,
		"win.cpu.dpc": 0.3, "win.cpu.interrupt": 0.6, "win.ctx_switches": 25000,
		"cpu.core0.util": 20, "cpu.core0.perf": 105, "cpu.core1.util": 5, "cpu.core1.perf": 98,
		"gpu.nvidia.util": 40, "gpu.nvidia.engine.3d": 40, "gpu.nvidia.engine.videoencode": 10, "gpu.nvidia.ded_mem": 2 << 30,
		"gpu.nvidia.shared_mem": 100 << 20, "gpu.nvidia.temp": 55, "gpu.nvidia.power_w": 30.5, "gpu.nvidia.power_limit_w": 100,
		"gpu.nvidia.clock_mhz": 1245, "gpu.nvidia.mem_clock_mhz": 5000, "gpu.nvidia.video_clock_mhz": 1100, "gpu.nvidia.max_clock_mhz": 1500,
		"gpu.nvidia.mem_ctl": 20, "gpu.nvidia.enc": 10, "gpu.nvidia.dec": 0, "gpu.nvidia.pstate": 2,
		"gpu.nvidia.throttle.idle": 0, "gpu.nvidia.throttle.app_clocks": 0, "gpu.nvidia.throttle.sw_power_cap": 1,
		"gpu.nvidia.throttle.hw_slowdown": 0, "gpu.nvidia.throttle.sync_boost": 0, "gpu.nvidia.throttle.sw_thermal": 0,
		"gpu.nvidia.throttle.hw_thermal": 1, "gpu.nvidia.throttle.power_brake": 0, "gpu.nvidia.throttle.display_clocks": 0,
		"gpu.intel.util": 7, "gpu.intel.engine.3d": 7, "gpu.intel.engine.videodecode": 2, "gpu.intel.ded_mem": 0, "gpu.intel.shared_mem": 300 << 20,
		"gpu.gpu-3c4d.util": 0, "gpu.gpu-3c4d.engine.3d": 0, "gpu.gpu-3c4d.ded_mem": 0, "gpu.gpu-3c4d.shared_mem": 1 << 20,
		"proc.firefox/firefox.exe.io": 5120, "proc.firefox/firefox.exe.gpu": 13, "proc.firefox/firefox.exe.gpu.nvidia": 13,
		"proc.firefox/firefox.exe.gpu.intel": 5, "proc.firefox/firefox.exe.gpumem.nvidia": 1<<30 + 100<<20, "proc.firefox/firefox.exe.gpumem.intel": 64 << 20,
		"proc.JellyfinServer/jellyfin.exe.gpu": 0, "proc.JellyfinServer/jellyfin.exe.gpumem.nvidia": 50 << 20,
		"net.firefox.exe.up": 1000, "net.firefox.exe.down": 50000, "net.jellyfin.exe.up": 2e6, "net.jellyfin.exe.down": 3000,
		"cg.task/Sample Bot.cpu": 1.5, "cg.task/Sample Bot.mem_anon": 90 << 20, "cg.task/Sample Bot.io_write": 512,
		"cg.app/other.cpu": 0.5,
		"self.tick_cpu_ms": 2.5, "self.scan_ms": 3.5,
	}
	for n, w := range want {
		if v, ok := got[n]; !ok || v != w {
			t.Errorf("%s = %v (present %v), want %v", n, v, ok, w)
		}
	}
	for _, n := range []string{"gpu.gpu-1a2b.util", "gpu.gpu-1a2b.shared_mem", "gpu.intel.temp", "gpu.intel.throttle.idle",
		"proc.JellyfinServer/jellyfin.exe.gpu.nvidia", "proc.Sample Bot/pwsh.exe.gpumem.nvidia",
		"cg.task/Sample Bot.mem_file", "cg.task/Sample Bot.throttled", "cg.task/Sample Bot.psi_cpu_some",
		"cg.winsvc/JellyfinServer.psi_mem_some", "cg.app/firefox.psi_io_some", "cg.unattributed/unattributed.mem_file"} {
		if _, ok := got[n]; ok {
			t.Errorf("series %s should not exist", n)
		}
	}
}

// A gap frame (all-zero CPU) or a shed tick (no process scan) adds no busy or other point.
func TestNoBusyOrOtherOnGaps(t *testing.T) {
	f := sample.Frame{T: base, Host: sample.Host{NCPU: 4}, Self: sample.Self{Shed: true}}
	a := newAcc(f.T, 1)
	a.add(&f)
	for _, n := range []string{"host.cpu.busy_core", "host.procs.other.cpu", "recon.raw_pct", "probe.mount_free"} {
		if _, ok := a.b.Series[n]; ok {
			t.Errorf("gap frame has %s", n)
		}
	}
}

// TestSaturationOnlyWhenOK: a PDH collect that is stuck, failed or pending stores no saturation, per-core or
// win.on_ac series, and a nil context-switch rate stores none; GPU and network series stay.
func TestSaturationOnlyWhenOK(t *testing.T) {
	f := goldenWinFrame()
	w := *f.Win
	w.SatState, f.Win = "pdh: stuck since 2026-10-31T12:00:00Z", &w
	a := newAcc(f.T, 1)
	a.add(&f)
	for n := range a.b.Series {
		for _, p := range []string{"win.disk.", "win.hard_faults", "win.commit.", "win.run_queue", "win.cpu.", "win.ctx_switches", "cpu.core"} {
			if strings.HasPrefix(n, p) {
				t.Errorf("stuck PDH stored %s", n)
			}
		}
	}
	for _, n := range []string{"gpu.nvidia.temp", "net.firefox.exe.up"} {
		if _, ok := a.b.Series[n]; !ok {
			t.Errorf("no %s", n)
		}
	}
	if _, ok := a.b.Series["win.on_ac"]; ok { // OnAC is only read by PDH: without it, false is not "on battery"
		t.Error("stuck PDH stored win.on_ac")
	}
	w.SatState, w.CtxSwitches = "ok", nil
	a = newAcc(f.T, 1)
	a.add(&f)
	if _, ok := a.b.Series["win.on_ac"]; !ok {
		t.Error("ok PDH stored no win.on_ac")
	}
	if _, ok := a.b.Series["win.ctx_switches"]; ok {
		t.Error("nil context-switch rate stored")
	}
	if _, ok := a.b.Series["win.disk.queue"]; !ok {
		t.Error("ok PDH stored no disk queue")
	}
}

// TestWindowsZeroFieldsNotStored: a Windows group stores no mem_file, throttled or psi_* series; a server
// container still stores all of them.
func TestWindowsZeroFieldsNotStored(t *testing.T) {
	f := sample.Frame{T: base, Cgroups: []sample.Cgroup{{Name: "Sample Bot", Kind: "task", CPU: 1}, {Name: "jellyfin", Kind: "container", CPU: 1}}}
	a := newAcc(f.T, 1)
	a.add(&f)
	for _, s := range []string{"mem_file", "throttled", "psi_cpu_some", "psi_mem_some", "psi_io_some"} {
		if _, ok := a.b.Series["cg.task/Sample Bot."+s]; ok {
			t.Errorf("task group stored %s", s)
		}
		if _, ok := a.b.Series["cg.container/jellyfin."+s]; !ok {
			t.Errorf("container lost %s", s)
		}
	}
	for _, s := range []string{"cpu", "mem_anon", "io_read", "io_write"} {
		if _, ok := a.b.Series["cg.task/Sample Bot."+s]; !ok {
			t.Errorf("task group has no %s", s)
		}
	}
}

// An NVML entry with no PDH adapter (no LUID: PDH pending, stuck, or a key mismatch) stores no util or
// memory series, so gpu.nvidia.util never alternates between NVML and PDH; its NVML-only fields stay.
func TestNVMLOnlyGPUNoPDHSeries(t *testing.T) {
	temp, st := 55.0, 2
	f := sample.Frame{T: base, Win: &sample.Win{SatState: "pdh: pending", GPU: []sample.GPU{
		{Key: "nvidia", Name: "N", Util: 99, DedicatedUsed: 9 << 20, TempC: &temp, PState: &st, MemTotal: 8 << 30}}}}
	a := newAcc(f.T, 1)
	a.add(&f)
	for _, s := range []string{"util", "ded_mem", "shared_mem"} {
		if _, ok := a.b.Series["gpu.nvidia."+s]; ok {
			t.Errorf("NVML-only entry stored %s", s)
		}
	}
	for _, s := range []string{"temp", "pstate", "throttle.idle"} {
		if _, ok := a.b.Series["gpu.nvidia."+s]; !ok {
			t.Errorf("NVML-only entry lost %s", s)
		}
	}
	f.Win.GPU[0].LUID = "0x00000000_0x0000e3f4" // merged onto its PDH adapter: util and memory are PDH's
	a = newAcc(f.T, 1)
	a.add(&f)
	if _, ok := a.b.Series["gpu.nvidia.util"]; !ok {
		t.Error("PDH adapter lost util")
	}
}
