package sample

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCIFSShareFilter(t *testing.T) {
	got, err := CIFSShareBytes("testdata/cifs_stats.txt", "boxuser-sub1")
	if err != nil {
		t.Fatal(err)
	}
	if want := uint64(4000000000000 + 100 + 23); got != want {
		t.Fatalf("got %d want %d", got, want)
	}
	if n, err := CIFSShareBytes("testdata/cifs_stats.txt", "nope"); n != 0 || !errors.Is(err, ErrNoCIFSShare) {
		t.Fatalf("no match: got %d, %v", n, err)
	}
	if _, err := CIFSShareBytes("testdata/missing.txt", "x"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing file must error")
	}
}

func TestSingleFlightStuck(t *testing.T) {
	var sf SingleFlight
	release := make(chan struct{})
	started := make(chan struct{})
	first := make(chan string)
	go func() {
		st, _ := sf.Do(50*time.Millisecond, func() error { close(started); <-release; return nil })
		first <- st
	}()
	<-started
	if st := <-first; st != "timeout" {
		t.Fatalf("first: %q", st)
	}
	before := runtime.NumGoroutine()
	st, _ := sf.Do(time.Second, func() error { t.Error("must not run"); return nil })
	after := runtime.NumGoroutine()
	if !strings.HasPrefix(st, "stuck since ") {
		t.Fatalf("second: %q", st)
	}
	if _, err := time.Parse(time.RFC3339, strings.TrimPrefix(st, "stuck since ")); err != nil {
		t.Fatal(err)
	}
	if after > before {
		t.Fatalf("goroutines grew %d -> %d", before, after)
	}
	close(release)
	// once the blocked call returns, the flight frees up
	for i := 0; i < 100; i++ {
		if st, _ := sf.Do(time.Second, func() error { return nil }); st == "ok" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("flight never freed")
}

func TestSingleFlightError(t *testing.T) {
	var sf SingleFlight
	st, err := sf.Do(time.Second, func() error { return errors.New("boom") })
	if st != "ok" || err == nil || err.Error() != "boom" {
		t.Fatalf("%q %v", st, err)
	}
}

func TestMountInUseThreshold(t *testing.T) {
	cases := []struct {
		d    uint64
		s    int
		want bool
	}{{0, 0, false}, {65536, 0, false}, {65537, 0, true}, {0, 1, true}}
	for _, c := range cases {
		if got := MountInUse(c.d, c.s); got != c.want {
			t.Errorf("MountInUse(%d,%d)=%v", c.d, c.s, got)
		}
	}
}

func TestSpaceFileMissingIsState(t *testing.T) {
	b := &MountProbe{SpaceFile: filepath.Join(t.TempDir(), "none.json"), statfs: func(string) (uint64, uint64, error) { return 1, 2, nil }}
	aFree, aTotal, bFree, bTotal, at, state := b.Space()
	if aFree != 1 || aTotal != 2 || bFree != 0 || bTotal != 0 || at != 0 || state != "space file not yet written" {
		t.Fatalf("%d %d %d %d %d %q", aFree, aTotal, bFree, bTotal, at, state)
	}
}

func TestSpaceFileFreshAndStale(t *testing.T) {
	p := filepath.Join(t.TempDir(), "space.json")
	b := &MountProbe{SpaceFile: p, statfs: func(string) (uint64, uint64, error) { return 1, 2, nil }}
	now := time.Now().Unix()
	body := `{"at": %d, "space": {"total": 4398046511104, "used": 1099511627776, "free": 3298534883328}}`
	write := func(at int64) {
		s := strings.Replace(body, "%d", itoa(at), 1)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(now - 60)
	_, _, bFree, bTotal, at, state := b.Space()
	if bFree != 3298534883328 || bTotal != 4398046511104 || at != now-60 || state != "ok" {
		t.Fatalf("%d %d %d %q", bFree, bTotal, at, state)
	}
	write(now - 7200)
	_, _, bFree, _, at, state = b.Space()
	if bFree != 3298534883328 || at != now-7200 || !strings.HasPrefix(state, "space file stale since ") {
		t.Fatalf("%d %d %q", bFree, at, state)
	}
}

func TestLatency(t *testing.T) {
	b := &MountProbe{Mount: "/m", Host: "h", Port: 445,
		dial: func(string) error { time.Sleep(5 * time.Millisecond); return nil },
		stat: func(string) error { return nil }}
	ms, st := b.Latency()
	if st != "ok" || ms == nil || *ms < 5 {
		t.Fatalf("%v %q", ms, st)
	}
	b.stat = func(string) error { return errors.New("gone") }
	if ms, st := b.Latency(); ms != nil || st != "error: gone" {
		t.Fatalf("%v %q", ms, st)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestCIFSMalformedBytesLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "stats")
	const hdr = `1) \h\boxuser-sub1` + "\n"
	cases := []struct{ body, errPart string }{
		{hdr + "Bytes read: abc  Bytes written: 0\n", "Bytes read: abc"},
		{hdr + "SMBs: 1\n" + `2) \h\other` + "\nBytes read: 1  Bytes written: 1\n", "no Bytes line"},
		{hdr + "SMBs: 1\n", "no Bytes line"},
	}
	for _, c := range cases {
		if err := os.WriteFile(p, []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := CIFSShareBytes(p, "boxuser-sub1"); err == nil || !strings.Contains(err.Error(), c.errPart) {
			t.Errorf("%q: got %v, want error containing %q", c.body, err, c.errPart)
		}
	}
}

func TestLatencyTimeoutThenStuck(t *testing.T) {
	release := make(chan struct{})
	b := &MountProbe{Host: "h", Port: 1, dial: func(string) error { return nil },
		stat: func(string) error { <-release; return nil }}
	defer close(release)
	if ms, st := b.Latency(); ms != nil || st != "timeout" {
		t.Fatalf("%v %q", ms, st)
	}
	if ms, st := b.Latency(); ms != nil || !strings.HasPrefix(st, "stuck since ") {
		t.Fatalf("%v %q", ms, st)
	}
}

func TestSpaceMountBlocksFileStillReturned(t *testing.T) {
	p := filepath.Join(t.TempDir(), "space.json")
	now := time.Now().Unix()
	os.WriteFile(p, []byte(`{"at": `+itoa(now)+`, "space": {"total": 10, "used": 4, "free": 6}}`), 0o644)
	release := make(chan struct{})
	b := &MountProbe{SpaceFile: p, statfs: func(string) (uint64, uint64, error) { <-release; return 1, 2, nil }}
	defer close(release)
	aFree, aTotal, bFree, bTotal, at, state := b.Space()
	if aFree != 0 || aTotal != 0 || bFree != 6 || bTotal != 10 || at != now || state != "timeout" {
		t.Fatalf("%d %d %d %d %d %q", aFree, aTotal, bFree, bTotal, at, state)
	}
}

func TestSpaceFileNoTimestamp(t *testing.T) {
	p := filepath.Join(t.TempDir(), "space.json")
	os.WriteFile(p, []byte(`{"space": {"total": 10, "used": 4, "free": 6}}`), 0o644)
	b := &MountProbe{SpaceFile: p, statfs: func(string) (uint64, uint64, error) { return 1, 2, nil }}
	if _, _, _, _, at, state := b.Space(); at != 0 || state != "space file has no timestamp" {
		t.Fatalf("%d %q", at, state)
	}
}
