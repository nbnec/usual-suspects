package stream

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"daybook/sample"
	"daybook/store"
)

var update = flag.Bool("update", false, "rewrite testdata/slim-pairs.ndjson")

// slimFrames are synthetic Windows frames (Windows kinds) plus one server-like frame whose container and service
// cgroups keep memFile, psi and throttledPct.
func slimFrames() []sample.Frame {
	gpu := []sample.ProcGPU{{Key: "nvidia", Util: 41.5, Kind: "3D", Mem: 512 << 20}, {Key: "intel", Util: 3, Kind: "VideoDecode", Mem: 64 << 20}}
	psi := sample.PSI{CPUSome: 1.5, MemSome: 0.25, IOSome: 3, CPUSomeUs: 1500}
	lap := sample.Frame{Seq: 7, T: 1_800_000_007, Host: sample.Host{NCPU: 16, CPU: sample.CPUPct{User: 12.5, Idle: 80}},
		Cgroups: []sample.Cgroup{
			{ID: "svc:Jellyfin", Name: "JellyfinServer", Kind: "winsvc", CPU: 4.5, MemAnon: 300 << 20, MemFile: 9, IORead: 1e5, IOWrite: 2e3, PSI: psi, ThrottledPct: 2},
			{ID: "task:Sample", Name: "Sample Task", Kind: "task", CPU: 0.5, MemAnon: 90 << 20},
			{ID: "app:firefox", Name: "firefox", Kind: "app", CPU: 22, MemAnon: 2 << 30, IOWrite: 4e4},
			{ID: "unattributed", Name: "unattributed", Kind: "unattributed", CPU: 1},
		},
		Procs: []sample.Proc{
			{PID: 31, Start: 99, Comm: "ffmpeg.exe", Group: "JellyfinServer", CPU: 30.25, RSS: 400 << 20, IO: 6e6, IOWrite: 2e6, GPU: 41.5, GPUs: gpu, User: "svc"},
			{PID: 50, Start: 12, Comm: "python.exe", Group: "python", CPU: 3, RSS: 2600 << 20, User: `HOST\user1`},
			{PID: 51, Start: 13, Comm: "python.exe", Group: "python", RSS: 10 << 20},
			{PID: 52, Start: 14, Comm: "ffmpeg.exe", Group: "JellyfinServer", CPU: 1, User: "svc"}, // a user shared with proc 0
		},
		Other: sample.ProcOther{CPU: 1, RSS: 5 << 20, Count: 120},
		Win:   lapWin(),
	}
	shed := sample.Frame{Seq: 8, T: 1_800_000_008, Procs: []sample.Proc{}, Win: &sample.Win{SatState: "ok"}} // no process scan
	srvF := sample.Frame{Seq: 9, T: 1_800_000_009, Host: sample.Host{NCPU: 4, PSI: psi},
		Cgroups: []sample.Cgroup{
			{ID: "docker-abc.scope", Name: "jellyfin", Kind: "container", CPU: 80, MemAnon: 1 << 30, MemFile: 2 << 30, IORead: 5e6, PSI: psi, ThrottledPct: 12.5},
			{ID: "nginx.service", Name: "nginx", Kind: "service", CPU: 1, MemAnon: 20 << 20, MemFile: 1 << 20},
		},
		Procs: []sample.Proc{{PID: 4, Start: 5, Comm: "ffmpeg", Group: "jellyfin", CPU: 75, RSS: 600 << 20}},
	}
	five := sample.Frame{Seq: 10, T: 1_800_000_005, Win: lapWin()}   // adapters
	minute := sample.Frame{Seq: 11, T: 1_800_000_060, Win: lapWin()} // adapters and known sizes
	return []sample.Frame{lap, shed, srvF, five, minute}
}

func lapWin() *sample.Win {
	return &sample.Win{CPUMHz: 2900, OnAC: true, SatState: "ok", GPUState: "ok",
		Adapters: []sample.NetAdapter{{Name: "Ethernet", Desc: "Synthetic 2.5GbE", Up: true, Rx: 1000, Tx: 2000}},
		Known:    []sample.KnownSize{{Name: "temp.x", Bytes: 5 << 20, Since: 1_799_990_000}},
		Zones:    []sample.ThermalZone{{Name: "TZ0", TempC: 41}}}
}

// unslim reads a slim frame the way a slim client does: users[ui-1] becomes the proc's User.
func unslim(t *testing.T, b []byte) sample.Frame {
	t.Helper()
	var s struct {
		Frame sample.Frame
		Users []string `json:"users"`
		Procs []struct {
			sample.Proc
			UI int `json:"ui"`
		} `json:"procs"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &s.Frame); err != nil {
		t.Fatal(err)
	}
	f := s.Frame
	if s.Procs != nil {
		f.Procs = make([]sample.Proc, len(s.Procs))
	}
	for i, p := range s.Procs {
		f.Procs[i] = p.Proc
		if p.UI != 0 {
			f.Procs[i].User = s.Users[p.UI-1]
		}
	}
	return f
}

// slimmed is f with the fields a slim frame drops zeroed.
func slimmed(f sample.Frame) sample.Frame {
	if f.Procs != nil {
		f.Procs = append([]sample.Proc{}, f.Procs...)
	}
	for i := range f.Procs {
		p := &f.Procs[i]
		p.Cmdline = ""
	}
	if f.Cgroups != nil {
		f.Cgroups = append([]sample.Cgroup{}, f.Cgroups...)
	}
	for i := range f.Cgroups {
		c := &f.Cgroups[i]
		c.ID = ""
		if store.WinKind(c.Kind) {
			c.MemFile, c.PSI, c.ThrottledPct = 0, sample.PSI{}, 0
		}
	}
	if f.Win != nil {
		w := *f.Win
		w.Adapters = nil
		if f.T%5 == 0 {
			for _, a := range f.Win.Adapters {
				a.Desc = ""
				w.Adapters = append(w.Adapters, a)
			}
		}
		if f.T%60 != 0 {
			w.Known, w.Zones = nil, nil
		}
		f.Win = &w
	}
	return f
}

// TestSlimWinCadence: adapters every 5 s and known sizes and zones every 60 s by T, never an adapter description; the
// frame the store and full clients share stays whole.
func TestSlimWinCadence(t *testing.T) {
	for _, tc := range []struct {
		t               int64
		adapters, known bool
	}{{1_800_000_001, false, false}, {1_800_000_004, false, false}, {1_800_000_005, true, false}, {1_800_000_059, false, false}, {1_800_000_060, true, true}} {
		f := sample.Frame{Seq: 1, T: tc.t, Win: lapWin()}
		w := f.Win
		b, err := json.Marshal(slimFrame(&f))
		if err != nil {
			t.Fatal(err)
		}
		for k, want := range map[string]bool{`"adapters"`: tc.adapters, `"known"`: tc.known, `"zones"`: tc.known, `"desc"`: false} {
			if got := bytes.Contains(b, []byte(k)); got != want {
				t.Errorf("T %d: %s present %v, want %v: %s", tc.t, k, got, want, b)
			}
		}
		if f.Win != w || !reflect.DeepEqual(*w, *lapWin()) {
			t.Errorf("T %d: the input frame changed: %+v", tc.t, *w)
		}
		full, err := json.Marshal(Msg{Kind: "frame", Frame: &f})
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{`"adapters"`, `"known"`, `"zones"`, `"desc"`} {
			if !bytes.Contains(full, []byte(k)) {
				t.Errorf("T %d: full frame lost %s", tc.t, k)
			}
		}
	}
	srvF := sample.Frame{Seq: 1, T: 1_800_000_060}
	if s := slimFrame(&srvF); s.Win != nil {
		t.Errorf("a frame with no Win gained one: %+v", s.Win)
	}
}

func TestSlimKeepsReadFields(t *testing.T) {
	for _, f := range slimFrames() {
		if len(f.Procs) > 0 {
			f.Procs[0].Cmdline = "ffmpeg -i /secret/title.mkv"
		}
		b, err := json.Marshal(slimFrame(&f))
		if err != nil {
			t.Fatal(err)
		}
		_, tail, _ := bytes.Cut(b, []byte(`"cgroups":`)) // the mirrors come last
		if f.Seq == 7 && !bytes.Contains(b, []byte(`"users":["svc","HOST\\user1"]`)) {
			t.Errorf("frame 7: users table not as expected (svc shared once): %s", b)
		}
		if f.Seq == 8 && bytes.Contains(b, []byte(`"users"`)) {
			t.Errorf("frame 8 has a users table: %s", b)
		}
		for _, k := range []string{`"cmdline"`, `"id"`, "secret"} {
			if bytes.Contains(tail, []byte(k)) || bytes.Contains(b, []byte("secret")) {
				t.Errorf("frame %d: slim JSON has %s: %s", f.Seq, k, b)
			}
		}
		got := unslim(t, b)
		if want := slimmed(f); !reflect.DeepEqual(got, want) {
			t.Errorf("frame %d:\n got %+v\nwant %+v", f.Seq, got, want)
		}
	}
}

// TestSlimFixtures keeps testdata/slim-pairs.ndjson, {"full":<frame>,"slim":<slim frame>} per line, in step with the
// code; the window's tests read it.
func TestSlimFixtures(t *testing.T) {
	var buf bytes.Buffer
	for _, f := range slimFrames() {
		b, err := json.Marshal(struct {
			Full *sample.Frame `json:"full"`
			Slim slimMsgFrame  `json:"slim"`
		}{&f, slimFrame(&f)})
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(append(b, '\n'))
	}
	path := filepath.Join("testdata", "slim-pairs.ndjson")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(old, buf.Bytes()) {
		t.Fatalf("%s is stale: go test ./stream -run TestSlimFixtures -update", path)
	}
}

// rawLines reads n lines as they came over the wire.
func rawLines(t *testing.T, c *conn, n int) []string {
	t.Helper()
	var out []string
	for len(out) < n {
		c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if !c.sc.Scan() {
			t.Fatalf("after %d lines: %v", len(out), c.sc.Err())
		}
		out = append(out, c.sc.Text())
	}
	return out
}

func TestSlimRequest(t *testing.T) {
	fs := slimFrames()
	now := time.Now().Unix()
	src := &fakeSrc{}
	for i := range fs[:2] { // history; the third frame goes live
		fs[i].T = now - 10 + int64(i)
		src.add(fs[i])
	}
	srv, p := start(t, src)
	slim := dial(t, p, `{"fromSeq":0,"range":300,"step":1,"slim":true}`)
	full := dial(t, p, `{"fromSeq":0,"range":300,"step":1}`)
	hist := map[*conn][]string{slim: rawLines(t, slim, 2), full: rawLines(t, full, 2)}
	slim.sync()
	full.sync()
	srv.Publish(fs[2])
	for c, h := range hist {
		h = append(h, rawLines(t, c, 1)...)
		for i, line := range h {
			if c == slim {
				var m struct {
					Kind  string
					Frame json.RawMessage
				}
				if err := json.Unmarshal([]byte(line), &m); err != nil || m.Kind != "frame" {
					t.Fatalf("slim line %d: %v %s", i, err, line)
				}
				if want := slimmed(fs[i]); !reflect.DeepEqual(unslim(t, m.Frame), want) || strings.Contains(line, `"cmdline"`) {
					t.Errorf("slim line %d is not the slim frame %d: %s", i, fs[i].Seq, line)
				}
				continue
			}
			want, _ := json.Marshal(Msg{Kind: "frame", Frame: &fs[i]})
			if line != string(want) {
				t.Errorf("full line %d:\n got %s\nwant %s", i, line, want)
			}
		}
	}

	if r, err := ParseRequest([]byte(`{"slim":true}`)); err != nil || !r.Slim {
		t.Errorf("ParseRequest slim: %+v %v", r, err)
	}
	if _, err := ParseRequest([]byte(`{"slim":true,"thin":true}`)); !errors.Is(err, ErrBadRequest) {
		t.Errorf("unknown field accepted: %v", err)
	}
}
