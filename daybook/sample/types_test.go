package sample

import (
	"encoding/json"
	"reflect"
	"testing"
)

func fp(v float64) *float64 { return &v }

func TestFrameJSONRoundTrip(t *testing.T) {
	psi := PSI{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	full := Frame{
		Seq: 7, T: 1761900000,
		Host:    Host{CPU: CPUPct{1, 2, 3, 4, 5}, Mem: Mem{1, 2, 3, 4}, PSI: psi, RootFree: 9, RootTotal: 10},
		Cgroups: []Cgroup{{ID: "docker-x.scope", Name: "docker-x", Kind: "container", CPU: 1.5, MemAnon: 2, MemFile: 3, IORead: 4, IOWrite: 5, PSI: psi, ThrottledPct: 6}},
		Procs:   []Proc{{PID: 1, Start: 2, Comm: "c", Cmdline: "cl", Group: "g", CPU: 3, RSS: 4}},
		Other:   ProcOther{CPU: 1, RSS: 2, Count: 3},
		Probes: Probes{InternetMs: fp(12), WatcherMs: fp(3), WatcherOffline: true, WatcherRx: 1, WatcherTx: 2, MountMs: fp(40),
			MountState: "ok", MountFree: 1, MountTotal: 2, SpaceFree: 3, SpaceTotal: 4, SpaceAt: 5},
		Media:  []Session{{App: "a", User: "u", Title: "t", Client: "c", Method: "m", Start: 1}},
		Self:   Self{CPU: 1, RSS: 2, TickMs: 3, Missed: 4, Shed: true},
		Events: []Event{{T: 1, Kind: "k", Text: "x"}},
	}
	for _, f := range []Frame{full, {Seq: 1}} {
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		var got Frame
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(f, got) {
			t.Fatalf("round trip differs:\n%s\n%+v\n%+v", b, f, got)
		}
		if f.Probes.InternetMs == nil && got.Probes.InternetMs != nil {
			t.Fatal("nil latency became non-nil")
		}
	}
}

// srvFrame has every field the server fills, with non-zero values.
func srvFrame() Frame {
	psi := PSI{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	return Frame{
		Seq: 7, T: 1761900000,
		Host:    Host{CPU: CPUPct{1, 2, 3, 4, 5}, Mem: Mem{1, 2, 3, 4}, PSI: psi, RootFree: 9, RootTotal: 10, NCPU: 4},
		Cgroups: []Cgroup{{ID: "docker-x.scope", Name: "docker-x", Kind: "container", CPU: 1.5, MemAnon: 2, MemFile: 3, IORead: 4, IOWrite: 5, PSI: psi, ThrottledPct: 6}},
		Procs:   []Proc{{PID: 1, Start: 2, Comm: "c", Cmdline: "cl", Group: "g", CPU: 3, RSS: 4}},
		Other:   ProcOther{CPU: 1, RSS: 2, Count: 3},
		Probes: Probes{InternetMs: fp(12), WatcherMs: fp(3), WatcherOffline: true, WatcherRx: 1, WatcherTx: 2, MountMs: fp(40),
			MountState: "ok", MountFree: 1, MountTotal: 2, SpaceFree: 3, SpaceTotal: 4, SpaceAt: 5},
		Media:       []Session{{App: "a", User: "u", Title: "t", Client: "c", Method: "m", Start: 1}},
		Self:        Self{CPU: 1, RSS: 2, TickMs: 3, Missed: 4, Shed: true, Paused: true, ProcScanSec: 2, ScanT: 1761899990, ScanFromT: 1761899980},
		Events:      []Event{{T: 1, Kind: "k", Text: "x"}},
		Recon:       &Recon{Raw: 1, Host: 2},
		MediaStatus: map[string]string{"jellyfin": "ok"},
	}
}

// The bytes a server frame marshalled to, plus scanT and scanFromT (the server
// fills both): the Windows fields must not show.
const srvFrameJSON = `{"seq":7,"t":1761900000,"host":{"cpu":{"user":1,"system":2,"ioWait":3,"steal":4,"idle":5},"mem":{"used":1,"cache":2,"available":3,"swapUsed":4},"psi":{"cpuSome":1,"memSome":2,"memFull":3,"ioSome":4,"ioFull":5,"cpuSomeUs":6,"memSomeUs":7,"memFullUs":8,"ioSomeUs":9,"ioFullUs":10},"rootFree":9,"rootTotal":10,"ncpu":4},"cgroups":[{"id":"docker-x.scope","name":"docker-x","kind":"container","cpu":1.5,"memAnon":2,"memFile":3,"ioRead":4,"ioWrite":5,"psi":{"cpuSome":1,"memSome":2,"memFull":3,"ioSome":4,"ioFull":5,"cpuSomeUs":6,"memSomeUs":7,"memFullUs":8,"ioSomeUs":9,"ioFullUs":10},"throttledPct":6}],"procs":[{"pid":1,"start":2,"comm":"c","cmdline":"cl","group":"g","cpu":3,"rss":4}],"other":{"cpu":1,"rss":2,"count":3},"probes":{"internetMs":12,"watcherMs":3,"watcherOffline":true,"watcherRx":1,"watcherTx":2,"mountMs":40,"mountState":"ok","mountFree":1,"mountTotal":2,"spaceFree":3,"spaceTotal":4,"spaceAt":5},"media":[{"app":"a","user":"u","title":"t","client":"c","method":"m","start":1}],"self":{"cpu":1,"rss":2,"tickMs":3,"missed":4,"shed":true,"paused":true,"procScanSec":2,"scanT":1761899990,"scanFromT":1761899980},"events":[{"t":1,"kind":"k","text":"x"}],"recon":{"raw":1,"host":2}}`

func TestSrvFrameJSONUnchanged(t *testing.T) {
	b, err := json.Marshal(srvFrame())
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != srvFrameJSON {
		t.Fatalf("server frame bytes changed:\n%s\nwant\n%s", b, srvFrameJSON)
	}
}

func TestFrameJSONRoundTripWin(t *testing.T) {
	ip := func(v int) *int { return &v }
	f := Frame{
		Seq: 1, T: 1761900000,
		Procs: []Proc{{PID: 4, Comm: "x.exe", CPU: 1, RSS: 2, IO: 3, GPU: 40, User: "user1",
			GPUs: []ProcGPU{{Key: "nvidia", Util: 40, Kind: "3d", Mem: 5}, {Key: "intel", Util: 2, Kind: "copy", Mem: 6}}}},
		Win: &Win{DiskReadMs: 1, DiskWriteMs: 2, DiskQueue: 3, HardFaults: 4, CommitUsed: 5, CommitLimit: 6, RunQueue: 7,
			CPUPerfPct: 8, CPUMHz: 9, DPCPct: 10, InterruptPct: 11, CtxSwitches: fp(12),
			Cores: []Core{{Util: 1, PerfPct: 2}, {Util: 3, PerfPct: 4}}, OnAC: true,
			GPU: []GPU{
				{Key: "nvidia", Name: "NVIDIA Example GPU", LUID: "0x0_0x1", Util: 50,
					Engines: map[string]float64{"3d": 50, "copy": 1}, DedicatedUsed: 7, SharedUsed: 8,
					TempC: fp(60), PowerW: fp(40), PowerLimitW: fp(100), ClockMHz: fp(1245), MemClockMHz: fp(5000),
					VideoClockMHz: fp(1100), MaxClockMHz: fp(2100), MemCtlPct: fp(20), EncPct: fp(0), DecPct: fp(3),
					PState: ip(0), Throttle: 1, MemTotal: 8 << 30},
				{Key: "intel", Name: "Intel UHD", LUID: "0x0_0x2", Util: 3, Engines: map[string]float64{"3d": 3}, SharedUsed: 9},
			},
			GPUState: "ok", Net: []NetProg{{Name: "firefox.exe", Up: 1, Down: 2}}, NetAt: 1761899998},
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var got Frame
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f, got) {
		t.Fatalf("round trip differs:\n%s\n%+v\n%+v", b, f, got)
	}
	if got.Win.GPU[1].TempC != nil || got.Win.GPU[1].PState != nil {
		t.Fatal("unpolled NVIDIA fields must stay nil")
	}
}
