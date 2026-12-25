package store

import (
	"bytes"
	"encoding"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"daybook/sample"
)

func roundT0(t *testing.T, fs []sample.Frame) []sample.Frame {
	t.Helper()
	p, err := encodeT0(fs)
	if err != nil {
		t.Fatal(err)
	}
	var got []sample.Frame
	if err := decodeT0(p, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// zeroPtrs sets every pointer-to-scalar under v to a new zero, allocating pointers to structs and giving every slice of
// structs two elements. It walks the type itself, not t0Ptrs, so a pointer field added later is covered.
func zeroPtrs(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		if v.Elem().Kind() == reflect.Struct {
			zeroPtrs(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				zeroPtrs(v.Field(i))
			}
		}
	case reflect.Slice:
		if k := v.Type().Elem().Kind(); k == reflect.Struct || k == reflect.Pointer {
			v.Set(reflect.MakeSlice(v.Type(), 2, 2))
			for i := range 2 {
				zeroPtrs(v.Index(i))
			}
		}
	}
}

// checkZeroPtrs counts the pointers-to-scalar under v and reports each that is nil or non-zero.
func checkZeroPtrs(t *testing.T, v reflect.Value, name string) int {
	n := 0
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			t.Errorf("%s is nil", name)
		} else if v.Elem().Kind() == reflect.Struct {
			n += checkZeroPtrs(t, v.Elem(), name)
		} else if n++; !v.Elem().IsZero() {
			t.Errorf("%s = %v, want 0", name, v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() {
				n += checkZeroPtrs(t, v.Field(i), name+"."+f.Name)
			}
		}
	case reflect.Slice:
		if k := v.Type().Elem().Kind(); k == reflect.Struct || k == reflect.Pointer {
			if v.Len() != 2 {
				t.Errorf("%s: %d elements, want 2", name, v.Len())
			}
			for i := range v.Len() {
				n += checkZeroPtrs(t, v.Index(i), name+"[i]")
			}
		}
	}
	return n
}

func TestT0KeepsPointersToZero(t *testing.T) {
	fs := make([]sample.Frame, 2)
	for i := range fs {
		zeroPtrs(reflect.ValueOf(&fs[i]).Elem())
		fs[i].Seq = uint64(i + 1)
	}
	got := roundT0(t, fs)
	if len(got) != 2 {
		t.Fatalf("%d frames", len(got))
	}
	for i := range got {
		if n := checkZeroPtrs(t, reflect.ValueOf(got[i]), "Frame"); n == 0 {
			t.Errorf("frame %d: no pointers-to-scalar found", i)
		}
	}
	if p := got[1].Win.GPU[1].PState; p == nil || *p != 0 {
		t.Errorf("Win.GPU[1].PState = %v, want P0", p)
	}
}

func TestT0KeepsNilAndStructPointers(t *testing.T) {
	v := 3.0
	a := fr(1, base)
	a.Recon = &sample.Recon{}
	b := fr(2, base+1)
	b.Probes.InternetMs = &v
	b.Win = &sample.Win{GPU: []sample.GPU{{Key: "intel"}, {Key: "nvidia", TempC: &v}}}
	got := roundT0(t, []sample.Frame{a, b})
	if got[0].Recon == nil || *got[0].Recon != (sample.Recon{}) {
		t.Errorf("Recon = %v, want &Recon{}", got[0].Recon)
	}
	if got[0].Win != nil || got[1].Recon != nil {
		t.Errorf("nil Win/Recon came back: %v %v", got[0].Win, got[1].Recon)
	}
	pr := got[1].Probes
	if pr.InternetMs == nil || *pr.InternetMs != 3 || pr.WatcherMs != nil || pr.MountMs != nil {
		t.Errorf("probes %+v", pr)
	}
	g := got[1].Win.GPU
	if g[0].TempC != nil || g[0].PState != nil || g[1].TempC == nil || *g[1].TempC != 3 || g[1].PState != nil || got[1].Win.CtxSwitches != nil {
		t.Errorf("GPU pointers %+v", g)
	}
}

func TestT0PathsBuild(t *testing.T) {
	// 3 Probes latencies, 9 Self tick figures, 4 Self lock fields, Win.CtxSwitches, Win.MemCompressed, Win.BatteryTempC, 3 in Win.Battery,
	// Win.Connectivity, 11 per Win.GPU element.
	if len(t0Ptrs) != 34 {
		t.Errorf("%d pointer paths, want 34", len(t0Ptrs))
	}
	for _, c := range []struct {
		v    any
		want string
	}{
		{struct{ A [][]*int }{}, "two slices"},
		{struct{ A []struct{ B []*int } }{}, "two slices"},
		{struct{ M map[string]*int }{}, "map"},
	} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), c.want) {
					t.Errorf("%T: panic %v, want %q", c.v, r, c.want)
				}
			}()
			ptrPaths(reflect.TypeOf(c.v))
		}()
	}
}

// TestT0PathNames pins the pointer paths a record names, in table order. A change here is fine (records carry their
// own names); this documents what older records may hold.
func TestT0PathNames(t *testing.T) {
	want := []string{
		"Probes.InternetMs", "Probes.WatcherMs", "Probes.MountMs",
		"Self.TickCPUMs", "Self.TickProcCPUMs", "Self.ScanMs", "Self.ScanCPUMs", "Self.GCPauseMs", "Self.GCCPUMs", "Self.GCCycles", "Self.LockedMB", "Self.LockedImageMB", "Self.LockFail", "Self.LockRefused", "Self.WakeMs", "Self.TailMs",
		"Win.CtxSwitches",
		"Win.GPU[].TempC", "Win.GPU[].PowerW", "Win.GPU[].PowerLimitW", "Win.GPU[].ClockMHz", "Win.GPU[].MemClockMHz",
		"Win.GPU[].VideoClockMHz", "Win.GPU[].MaxClockMHz", "Win.GPU[].MemCtlPct", "Win.GPU[].EncPct", "Win.GPU[].DecPct",
		"Win.GPU[].PState", "Win.MemCompressed", "Win.BatteryTempC", "Win.Battery.CapacityMWh", "Win.Battery.FullMWh", "Win.Battery.RateMW", "Win.Connectivity",
	}
	if !slices.Equal(t0Names, want) {
		t.Errorf("paths %q\nwant %q", t0Names, want)
	}
}

// zeroRecord is a record with Probes.InternetMs and Win.GPU[1].PState pointing to zero and every other pointer nil.
func zeroRecord(t *testing.T) t0Record {
	t.Helper()
	zero, p0 := 0.0, 0
	f := fr(1, base)
	f.Probes.InternetMs = &zero
	f.Win = &sample.Win{GPU: []sample.GPU{{Key: "intel"}, {Key: "nvidia", PState: &p0}}}
	p, err := encodeT0([]sample.Frame{f})
	if err != nil {
		t.Fatal(err)
	}
	var rec t0Record
	if err := gob.NewDecoder(bytes.NewReader(p[1:])).Decode(&rec); err != nil {
		t.Fatal(err)
	}
	if len(rec.Zero) != 2 {
		t.Fatalf("zero list %+v, want 2 entries", rec.Zero)
	}
	return rec
}

// TestBatteryZeroRateSurvivesStore: a rate of 0 (AC, full) is a reading, with or without the battery's other values.
func TestBatteryZeroRateSurvivesStore(t *testing.T) {
	zero, capacity := 0.0, 100000.0
	for name, b := range map[string]sample.Battery{"with capacity": {CapacityMWh: &capacity, RateMW: &zero}, "alone": {RateMW: &zero}} {
		f := fr(1, base)
		f.Win = &sample.Win{Battery: &b}
		p, err := encodeT0([]sample.Frame{f})
		if err != nil {
			t.Fatal(err)
		}
		var rec t0Record
		if err := gob.NewDecoder(bytes.NewReader(p[1:])).Decode(&rec); err != nil {
			t.Fatal(err)
		}
		got := decodeRecord(t, rec)
		if got.Win.Battery == nil || got.Win.Battery.RateMW == nil || *got.Win.Battery.RateMW != 0 {
			t.Errorf("%s: rate %+v, want a pointer to 0", name, got.Win.Battery)
		}
		if got.Win.Battery != nil && got.Win.Battery.FullMWh != nil {
			t.Errorf("%s: full %v, want nil", name, *got.Win.Battery.FullMWh)
		}
	}
}

func decodeRecord(t *testing.T, rec t0Record) sample.Frame {
	t.Helper()
	var b bytes.Buffer
	b.WriteByte(gobMark)
	if err := gob.NewEncoder(&b).Encode(&rec); err != nil {
		t.Fatal(err)
	}
	var got []sample.Frame
	if err := decodeT0(b.Bytes(), &got); err != nil || len(got) != 1 {
		t.Fatalf("decodeT0: %d frames, %v", len(got), err)
	}
	return got[0]
}

// TestT0PathsByName: a record written with another table order (here reversed) still restores each pointer to zero on
// its own field.
func TestT0PathsByName(t *testing.T) {
	rec := zeroRecord(t)
	rec.Paths = slices.Clone(rec.Paths)
	slices.Reverse(rec.Paths)
	for i := range rec.Zero {
		rec.Zero[i].Field = uint32(len(rec.Paths)-1) - rec.Zero[i].Field
	}
	got := decodeRecord(t, rec)
	if p := got.Probes.InternetMs; p == nil || *p != 0 {
		t.Errorf("Probes.InternetMs = %v, want &0", p)
	}
	if p := got.Win.GPU[1].PState; p == nil || *p != 0 {
		t.Errorf("Win.GPU[1].PState = %v, want P0", p)
	}
	if got.Probes.WatcherMs != nil || got.Probes.MountMs != nil || got.Win.CtxSwitches != nil || got.Win.GPU[0].PState != nil || got.Win.GPU[1].DecPct != nil {
		t.Errorf("a pointer to zero landed on another field: %+v %+v", got.Probes, got.Win)
	}
}

// TestT0UnknownPathIgnored: a path name the table no longer has (a field removed or renamed) is skipped, not applied.
func TestT0UnknownPathIgnored(t *testing.T) {
	rec := zeroRecord(t)
	rec.Paths = slices.Clone(rec.Paths)
	rec.Paths[rec.Zero[0].Field] = "Probes.GoneMs"
	got := decodeRecord(t, rec)
	if got.Probes.InternetMs != nil || got.Probes.WatcherMs != nil || got.Probes.MountMs != nil {
		t.Errorf("probes %+v, want all nil", got.Probes)
	}
	if p := got.Win.GPU[1].PState; p == nil || *p != 0 {
		t.Errorf("Win.GPU[1].PState = %v, want P0", p)
	}
}

// normalise makes empty slices and maps nil under v: gob drops them, and the window only ranges over them.
func normalise(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			normalise(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				normalise(v.Field(i))
			}
		}
	case reflect.Slice, reflect.Map:
		if v.Len() == 0 {
			v.SetZero()
		} else if v.Kind() == reflect.Slice {
			for i := range v.Len() {
				normalise(v.Index(i))
			}
		}
	}
}

func localFrames(n int) []sample.Frame {
	rng := rand.New(rand.NewPCG(7, 8))
	fs := make([]sample.Frame, n)
	for i := range fs {
		fs[i] = localFrame(uint64(i+1), base+int64(i), rng)
	}
	return fs
}

// srvFrame is shaped like a server frame: cgroups of both kinds with PSI, media sessions, events, Recon, and no Win.
func srvFrame(seq uint64, t int64) sample.Frame {
	psi := sample.PSI{CPUSome: 1.5, MemSome: 0.25, MemFull: 0.1, IOSome: 4, IOFull: 2, CPUSomeUs: 15000, MemSomeUs: 2500, IOSomeUs: 40000, IOFullUs: 20000}
	f := sample.Frame{Seq: seq, T: t, Other: sample.ProcOther{CPU: 2, RSS: 1 << 28, Count: 180}}
	f.Host = sample.Host{CPU: sample.CPUPct{User: 12, System: 3, IOWait: 0.5, Steal: 0.1, Idle: 84.4},
		Mem: sample.Mem{Used: 5 << 30, Cache: 3 << 30, Available: 4 << 30}, PSI: psi, RootFree: 40 << 30, RootTotal: 80 << 30, NCPU: 4}
	f.Cgroups = []sample.Cgroup{
		{ID: "docker-0123.scope", Name: "jellyfin", Kind: "container", CPU: 25, MemAnon: 1 << 29, MemFile: 1 << 27, IORead: 1e6, IOWrite: 2e5, PSI: psi, ThrottledPct: 0.5},
		{ID: "nginx.service", Name: "nginx", Kind: "service", CPU: 1, MemAnon: 1 << 24, PSI: sample.PSI{CPUSome: 0.1}},
	}
	f.Procs = []sample.Proc{{PID: 1000, Start: 5000, Comm: "ffmpeg", Group: "jellyfin", CPU: 20, RSS: 1 << 28},
		{PID: 1001, Start: 5001, Comm: "nginx", Group: "nginx", CPU: 0.5, RSS: 1 << 22}}
	ms := 12.5
	f.Probes = sample.Probes{InternetMs: &ms, WatcherOffline: true, MountState: "idle", MountFree: 1 << 40, MountTotal: 5 << 40}
	f.Media = []sample.Session{{App: "jellyfin", User: "user1", Title: "Some Film (2019)", Client: "Android", Method: "DirectPlay", Start: t - 600}}
	f.Self = sample.Self{CPU: 0.4, RSS: 30 << 20, TickMs: 3, ProcScanSec: 5}
	f.Events = []sample.Event{{T: t, Kind: "container-start", Text: "jellyfin"}, {T: t, Kind: "peer-offline", Text: "watcher"}}
	f.Recon = &sample.Recon{Raw: 21, Host: 15.6}
	return f
}

func TestT0MatchesJSON(t *testing.T) {
	fs := localFrames(5)
	fs[1].Win.Net, fs[2].Events, fs[3].Win.Cores = []sample.NetProg{}, []sample.Event{}, []sample.Core{}
	fs[4].Win = nil
	fs = append(fs, srvFrame(6, base+5))
	b, err := json.Marshal(fs)
	if err != nil {
		t.Fatal(err)
	}
	var viaJSON []sample.Frame
	if err := json.Unmarshal(b, &viaJSON); err != nil {
		t.Fatal(err)
	}
	viaGob := roundT0(t, fs)
	normalise(reflect.ValueOf(&viaJSON).Elem())
	normalise(reflect.ValueOf(&viaGob).Elem())
	if len(viaJSON) != len(viaGob) {
		t.Fatalf("%d frames via JSON, %d via gob", len(viaJSON), len(viaGob))
	}
	for i := range viaJSON {
		if !reflect.DeepEqual(viaJSON[i], viaGob[i]) {
			t.Fatalf("frame %d: gob and JSON round trips differ:\njson %+v\ngob  %+v", i, viaJSON[i], viaGob[i])
		}
	}
	if p := viaGob[0].Win.GPU[1].PState; p == nil || *p != 0 {
		t.Errorf("PState %v, want P0", p)
	}
}

func TestT0DropsUnstoredFields(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	f := fr(1, base)
	f.MediaStatus = map[string]string{"jellyfin": "unavailable: dial tcp: refused"}
	f.Procs = []sample.Proc{{PID: 1, Comm: "a", IO: 30, IORead: 10, IOWrite: 20}}
	feed(t, s, f)
	s.Close()
	if raw := inflateAll(t, dir+"/t0/2026-10-31.frames"); strings.Contains(raw, "refused") {
		t.Errorf("tier-0 record holds MediaStatus")
	}
	s = open(t, dir, plenty)
	defer s.Close()
	got, err := s.Since(0, 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("Since: %d frames, %v", len(got), err)
	}
	p := got[0].Procs[0]
	if got[0].MediaStatus != nil || p.IORead != 0 || p.IOWrite != 20 || p.IO != 30 {
		t.Errorf("MediaStatus %v, proc %+v", got[0].MediaStatus, p)
	}
}

// unstored walks v for fields tagged json:"-", through structs, pointers to structs and slices of structs, and returns
// their names. With set, it allocates along the way and makes each such field non-zero; else it reports each non-zero.
func unstored(t *testing.T, v reflect.Value, name string, set bool) []string {
	var out []string
	switch v.Kind() {
	case reflect.Pointer:
		if v.Type().Elem().Kind() != reflect.Struct {
			break
		}
		if v.IsNil() && set {
			v.Set(reflect.New(v.Type().Elem()))
		}
		if !v.IsNil() {
			out = unstored(t, v.Elem(), name, set)
		}
	case reflect.Slice:
		if v.Type().Elem().Kind() != reflect.Struct {
			break
		}
		if set {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		}
		for i := range v.Len() {
			out = append(out, unstored(t, v.Index(i), name+"[]", set)...)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if !f.IsExported() {
				continue
			}
			n := name + "." + f.Name
			if f.Tag.Get("json") != "-" {
				out = append(out, unstored(t, v.Field(i), n, set)...)
				continue
			}
			out = append(out, n)
			if set {
				setNonZero(t, v.Field(i), n)
			} else if !v.Field(i).IsZero() {
				t.Errorf("%s = %v came back from the store, want zero", n, v.Field(i))
			}
		}
	}
	return out
}

func setNonZero(t *testing.T, v reflect.Value, name string) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("unstored")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(7)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(7)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		setNonZero(t, k, name+"[key]")
		setNonZero(t, e, name+"[elem]")
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		setNonZero(t, v.Index(0), name+"[]")
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		setNonZero(t, v.Elem(), name)
	default:
		t.Fatalf("%s: setNonZero does not handle %s; extend it", name, v.Kind())
	}
}

// TestT0UnstoredByTag: every json:"-" field of sample.Frame, found by its tag, comes back zero from the store. A new
// json:"-" field that flush does not clear fails here (gob ignores json tags).
func TestT0UnstoredByTag(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, plenty)
	f := fr(1, base)
	fields := unstored(t, reflect.ValueOf(&f).Elem(), "Frame", true)
	for _, w := range []string{"Frame.MediaStatus", "Frame.Procs[].IORead"} {
		if !slices.Contains(fields, w) {
			t.Errorf("walk missed %s (found %v)", w, fields)
		}
	}
	feed(t, s, f)
	s.Close()
	s = open(t, dir, plenty)
	defer s.Close()
	got, err := s.Since(0, 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("Since: %d frames, %v", len(got), err)
	}
	if back := unstored(t, reflect.ValueOf(&got[0]).Elem(), "Frame", false); !slices.Contains(back, "Frame.Procs[].IORead") {
		t.Errorf("Procs did not come back, so IORead was not checked: %v", back)
	}
}

// TestT0GobIntoOtherType: a gob tier-0 record decodes only into *[]sample.Frame.
func TestT0GobIntoOtherType(t *testing.T) {
	g, err := encodeT0([]sample.Frame{fr(1, base)})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := packRecord(hdr{}, func(w io.Writer) error { _, err := w.Write(g); return err })
	if err != nil {
		t.Fatal(err)
	}
	var v []struct{ Seq uint64 }
	if err := decode(rec[hdrLen:], &v); err == nil {
		t.Errorf("decoded into %T: %v", &v, v)
	}
}

// TestMixedCodecDay: a day file of 3 JSON records (written before the gob change) then 3 gob records reads as one.
func TestMixedCodecDay(t *testing.T) {
	dir := t.TempDir()
	const perMin = 4
	minute := func(m int) []sample.Frame {
		fs := make([]sample.Frame, perMin)
		for k := range fs {
			fs[k] = fr(uint64(m*perMin+k+1), base+int64(m*60+k))
			fs[k].Procs = []sample.Proc{{PID: m, Start: 9, Comm: "p", Cmdline: "p --m"}}
		}
		return fs
	}
	// The old flush: a JSON record without command lines.
	s := open(t, dir, plenty)
	s.Close()
	for m := range 3 {
		fs := minute(m)
		for k := range fs {
			fs[k].Procs = []sample.Proc{{PID: m, Start: 9, Comm: "p"}}
		}
		rec, err := encodeRecord(hdr{seq0: fs[0].Seq, seq1: fs[perMin-1].Seq, t0: fs[0].T, t1: fs[perMin-1].T}, fs)
		if err != nil {
			t.Fatal(err)
		}
		if err := appendAtomic(dir+"/t0/2026-10-31.frames", nil, rec); err != nil {
			t.Fatal(err)
		}
	}
	s = open(t, dir, plenty)
	for m := 3; m < 6; m++ {
		feed(t, s, minute(m)...)
	}
	s.Close()
	if raw := inflateAll(t, dir+"/t0/2026-10-31.frames"); strings.Count(raw, "\x00") == 0 || !strings.HasPrefix(raw, "[") {
		t.Fatalf("day file is not JSON then gob")
	}
	s = open(t, dir, plenty)
	defer s.Close()
	want := make([]uint64, 6*perMin)
	for i := range want {
		want[i] = uint64(i + 1)
	}
	check := func(what string, fs []sample.Frame) {
		t.Helper()
		if !slices.Equal(seqs(fs), want) {
			t.Errorf("%s: seqs %v", what, seqs(fs))
		}
	}
	got, err := s.Since(0, 3600)
	if err != nil {
		t.Fatal(err)
	}
	check("Since", got)
	got = nil
	for _, limit := range []int{3600, 6*perMin - 1} { // the second makes SinceEach start mid-history
		got = nil
		if err := s.SinceEach(0, limit, 5, nil, func(fs []sample.Frame) bool {
			for _, f := range fs {
				f.Procs = append([]sample.Proc(nil), f.Procs...)
				got = append(got, f)
			}
			return true
		}); err != nil {
			t.Fatal(err)
		}
		if limit < len(want) {
			if len(got) != limit || got[0].Seq != 2 {
				t.Errorf("SinceEach(limit %d): seqs %v", limit, seqs(got))
			}
			continue
		}
		check("SinceEach", got)
	}
	days, _ := s.files("t0", ".frames", dayLayout)
	got, err = framesIn(days, nil, base, base+6*60)
	if err != nil {
		t.Fatal(err)
	}
	check("framesIn", got)
}

// BenchmarkDecodeT0 decodes one minute of Windows frames from a gob record and from a JSON record; it logs the ratio and
// asserts nothing on timing (the gate is catchbench end to end).
func BenchmarkDecodeT0(b *testing.B) {
	fs := localFrames(60)
	for i := range fs {
		for j := range fs[i].Procs {
			fs[i].Procs[j].Cmdline = ""
		}
	}
	g, err := encodeT0(fs)
	if err != nil {
		b.Fatal(err)
	}
	gobRec, _ := packRecord(hdr{}, func(w io.Writer) error { _, err := w.Write(g); return err })
	jsonRec, _ := encodeRecord(hdr{}, fs)
	var tg, tj time.Duration
	for b.Loop() {
		var v []sample.Frame
		t0 := time.Now()
		if err := decode(gobRec[hdrLen:], &v); err != nil || len(v) != 60 {
			b.Fatal(err)
		}
		t1 := time.Now()
		if err := decode(jsonRec[hdrLen:], &v); err != nil || len(v) != 60 {
			b.Fatal(err)
		}
		tg, tj = tg+t1.Sub(t0), tj+time.Since(t1)
	}
	b.Logf("per 60-frame record: gob %v (%d B), json %v (%d B): json/gob %.1fx", tg/time.Duration(b.N), len(gobRec),
		tj/time.Duration(b.N), len(jsonRec), float64(tj)/float64(tg))
}

// TestConnectivityZeroSurvivesStore: 0 (disconnected) is a reading and must read back as a pointer to 0.
func TestConnectivityZeroSurvivesStore(t *testing.T) {
	zero := uint32(0)
	f := fr(1, base)
	f.Win = &sample.Win{Connectivity: &zero}
	p, err := encodeT0([]sample.Frame{f})
	if err != nil {
		t.Fatal(err)
	}
	var rec t0Record
	if err := gob.NewDecoder(bytes.NewReader(p[1:])).Decode(&rec); err != nil {
		t.Fatal(err)
	}
	if got := decodeRecord(t, rec); got.Win.Connectivity == nil || *got.Win.Connectivity != 0 {
		t.Errorf("connectivity %v, want a pointer to 0", got.Win.Connectivity)
	}
}

// t0Path names field under parent. The walks add "[]" for a slice or array element and "[key]" or "[value]" for a
// map side.
func t0Path(parent, field string) string {
	if parent == "" {
		return field
	}
	return parent + "." + field
}

// t0Opaque reports whether t or *t implements gob.GobEncoder or encoding.BinaryMarshaler, the interfaces gob encodes
// as a value. The field walks list such a type as one line and do not enter it.
func t0Opaque(t reflect.Type) bool {
	for _, i := range []reflect.Type{
		reflect.TypeFor[gob.GobEncoder](),
		reflect.TypeFor[encoding.BinaryMarshaler](),
	} {
		if t.Implements(i) || reflect.PointerTo(t).Implements(i) {
			return true
		}
	}
	return false
}

// t0FieldLines lists every exported field reachable from t0Record as "<path> <Go type>", in walk order. A type met
// twice lists its fields under each path, since gob matches each path. It panics on an interface, chan, func or
// unsafe.Pointer field, which gob cannot store by field names, and on a struct that contains itself, whose paths
// never end.
func t0FieldLines() []string {
	var out []string
	var onPath []reflect.Type
	var walk func(path string, t reflect.Type)
	walk = func(path string, t reflect.Type) {
		switch t.Kind() {
		case reflect.Interface, reflect.Chan, reflect.Func, reflect.UnsafePointer:
			panic(fmt.Sprintf("t0FieldLines: %s has type %s, which gob cannot store by field names", path, t))
		}
		if t0Opaque(t) {
			return
		}
		switch t.Kind() {
		case reflect.Pointer:
			walk(path, t.Elem())
		case reflect.Slice, reflect.Array:
			walk(path+"[]", t.Elem())
		case reflect.Map:
			walk(path+"[key]", t.Key())
			walk(path+"[value]", t.Elem())
		case reflect.Struct:
			if slices.Contains(onPath, t) {
				panic(fmt.Sprintf("t0FieldLines: %s repeats %s on its own path", path, t))
			}
			onPath = append(onPath, t)
			for i := range t.NumField() {
				if f := t.Field(i); f.IsExported() {
					p := t0Path(path, f.Name)
					out = append(out, p+" "+f.Type.String())
					walk(p, f.Type)
				}
			}
			onPath = onPath[:len(onPath)-1]
		}
	}
	walk("", reflect.TypeFor[t0Record]())
	return out
}

func TestT0Opaque(t *testing.T) {
	if !t0Opaque(reflect.TypeFor[time.Time]()) {
		t.Error("time.Time is not opaque")
	}
	if t0Opaque(reflect.TypeFor[zeroPtr]()) {
		t.Error("zeroPtr, a plain struct, is opaque")
	}
}

// TestT0FieldsPinned: gob matches fields by Go name, so renaming or removing a field of a tier-0 record loses it from
// stored history. testdata/frame-fields.txt lists every field; the test never writes it.
func TestT0FieldsPinned(t *testing.T) {
	b, err := os.ReadFile("testdata/frame-fields.txt")
	if err != nil {
		t.Fatal(err)
	}
	var file []string
	inFile := map[string]bool{}
	for l := range strings.Lines(string(b)) {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if inFile[l] {
			t.Errorf("duplicate line in testdata/frame-fields.txt: %s", l)
			continue
		}
		inFile[l] = true
		file = append(file, l)
	}
	code := t0FieldLines()
	if len(code) == 0 {
		t.Fatal("t0FieldLines found no fields")
	}
	inCode := map[string]bool{}
	for _, l := range code {
		inCode[l] = true
		if !inFile[l] {
			t.Errorf("new field: add this line to testdata/frame-fields.txt: %s", l)
		}
	}
	for _, l := range file {
		if !inCode[l] {
			t.Errorf("removed, renamed or retyped: %s; tier-0 records written before this change lose a renamed or removed field, and fail to decode if gob cannot convert the old type to the new one; restore the field, or accept the change and edit frame-fields.txt by hand", l)
		}
	}
}

// fields added or renamed after the build that wrote testdata/t0-all-fields.gob; they decode as zero
var t0FixtureAbsent = []string{"Frames[].Cgroups[].NoIO",
	"Frames[].Probes.WatcherMs", "Frames[].Probes.WatcherOffline", "Frames[].Probes.WatcherRx", "Frames[].Probes.WatcherTx",
	"Frames[].Probes.MountMs", "Frames[].Probes.MountState", "Frames[].Probes.MountFree", "Frames[].Probes.MountTotal",
	"Frames[].Probes.SpaceFree", "Frames[].Probes.SpaceTotal", "Frames[].Probes.SpaceAt",
	// added after the fixture
	"Frames[].Self.Stages", "Frames[].Self.WakeMs", "Frames[].Self.TailMs"}

// TestT0FixtureAllFields: testdata/t0-all-fields.gob is a stored tier-0 payload of two frames with every field set and
// one pointer to zero. Today's code must read every field t0FieldLines lists (the lines of testdata/frame-fields.txt)
// from it as non-zero, except those in t0FixtureAbsent.
func TestT0FixtureAllFields(t *testing.T) {
	p, err := os.ReadFile("testdata/t0-all-fields.gob")
	if err != nil {
		t.Fatal(err)
	}
	if len(p) == 0 || p[0] != gobMark {
		t.Fatal("testdata/t0-all-fields.gob is not a gob tier-0 payload")
	}
	var rec t0Record
	if err := gob.NewDecoder(bytes.NewReader(p[1:])).Decode(&rec); err != nil {
		t.Fatal(err)
	}
	k := slices.Index(rec.Paths, "Win.GPU[].PState")
	if want := []zeroPtr{{1, uint32(k), 1}}; k <= 0 || !slices.Equal(rec.Zero, want) {
		t.Fatalf("Win.GPU[].PState is path %d, Zero %v; want a path above 0 and Zero %v", k, rec.Zero, want)
	}
	var fs []sample.Frame
	if err := decodeT0(p, &fs); err != nil {
		t.Fatal(err)
	}
	if len(fs) != 2 || fs[1].Win == nil || len(fs[1].Win.GPU) < 2 {
		t.Fatalf("decoded %d frames, want 2, the second with a Win of at least 2 GPUs", len(fs))
	}
	if ps := fs[1].Win.GPU[1].PState; ps == nil || *ps != 0 {
		t.Errorf("frame 1 Win.GPU[1].PState %v, want a pointer to 0", ps)
	}

	// Frame 1 holds the pointer to zero, which gob drops; walk frame 0 only.
	rec.Frames = rec.Frames[:1]
	reached, zero := map[string]bool{}, map[string]bool{}
	// field is the path of the struct field holding v; a zero value anywhere below it, down to the next field, marks it.
	var walk func(field, path string, v reflect.Value)
	walk = func(field, path string, v reflect.Value) {
		if v.IsZero() {
			zero[field] = true
		}
		if t0Opaque(v.Type()) {
			return
		}
		switch v.Kind() {
		case reflect.Pointer:
			if !v.IsNil() {
				walk(field, path, v.Elem())
			}
		case reflect.Slice, reflect.Array:
			for i := range v.Len() {
				walk(field, path+"[]", v.Index(i))
			}
		case reflect.Map:
			for it := v.MapRange(); it.Next(); {
				walk(field, path+"[key]", it.Key())
				walk(field, path+"[value]", it.Value())
			}
		case reflect.Struct:
			for i := range v.NumField() {
				if f := v.Type().Field(i); f.IsExported() {
					fp := t0Path(path, f.Name)
					reached[fp] = true
					walk(fp, fp, v.Field(i))
				}
			}
		}
	}
	walk("", "", reflect.ValueOf(rec))

	absent := map[string]bool{}
	for _, a := range t0FixtureAbsent {
		absent[a] = true
	}
	inLines := map[string]bool{}
	for _, l := range t0FieldLines() {
		fp, _, _ := strings.Cut(l, " ")
		inLines[fp] = true
		switch {
		case absent[fp]:
			if reached[fp] && !zero[fp] {
				t.Errorf("%s is in t0FixtureAbsent but the fixture does not decode it as zero", fp)
			}
		case !reached[fp]:
			t.Errorf("%s: not reached in the fixture", fp)
		case zero[fp]:
			t.Errorf("%s decodes as zero from the fixture: stored history loses it, or list it in t0FixtureAbsent if the fixture predates it", fp)
		}
	}
	for _, a := range t0FixtureAbsent {
		if !inLines[a] {
			t.Errorf("%s is in t0FixtureAbsent but is not a field of t0Record", a)
		}
	}
}

// gob sends a map's zero values, unlike a struct's: a stage at 0 must come back as 0, not as missing.
func TestT0StagesRoundTrip(t *testing.T) {
	wake := 3040.0
	f := fr(1, base)
	f.Self.Stages, f.Self.WakeMs = map[string]float64{"host": 2000, "rest": 0}, &wake
	p, err := encodeT0([]sample.Frame{f})
	if err != nil {
		t.Fatal(err)
	}
	var got []sample.Frame
	if err := decodeT0(p, &got); err != nil {
		t.Fatal(err)
	}
	s := got[0].Self
	if rest, ok := s.Stages["rest"]; len(s.Stages) != 2 || s.Stages["host"] != 2000 || !ok || rest != 0 || s.WakeMs == nil || *s.WakeMs != 3040 {
		t.Fatalf("stages %v wakeMs %v", s.Stages, s.WakeMs)
	}
}
