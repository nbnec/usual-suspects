package sample

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// constable.json shape (constable/main.go, type packet): [up, down, up_tailnet, down_tailnet] B/s.
const constableReal = `{"t":1700000000.75,"dt":0.25,"p":{"c:\\apps\\browser\\browser.exe":[0,6000,0,0],"c:\\apps\\vpn\\vpnclient.exe":[0,300,0,0],"c:\\apps\\tunnel\\tunnel.exe":[4000,70000,0,0],"c:\\apps\\sync\\syncd.exe":[8000,1000,0,0],"c:\\windows\\system32\\openssh\\ssh.exe":[0,64000,0,64000],"c:\\windows\\system32\\svchost.exe":[1000,1600,0,0]}}`

func constableFile(t *testing.T, body string, mtime time.Time) *ConstableReader {
	t.Helper()
	p := filepath.Join(t.TempDir(), "constable.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return &ConstableReader{Path: p}
}

func TestConstableParseRealShape(t *testing.T) {
	now := time.Now()
	r := constableFile(t, constableReal, now)
	got, at, err := r.Read(now)
	if err != nil || at != 1700000000 || len(got) != 6 {
		t.Fatalf("got %v at=%d err=%v", got, at, err)
	}
	if got[0] != (NetProg{"tunnel", 4000, 70000}) || got[1].Name != "ssh" {
		t.Fatalf("order/values: %v", got)
	}
}

func TestConstableSameNameSummedAndExited(t *testing.T) {
	now := time.Now()
	r := constableFile(t, `{"t":5,"dt":0.25,"p":{"c:\\a\\x.exe":[1,2,0,0],"c:\\b\\x.exe":[3,4,0,0],"pid 77 (exited)":[9,9,0,0]}}`, now)
	got, _, _ := r.Read(now)
	if len(got) != 2 || got[0].Name != "exited" || got[1] != (NetProg{"x", 4, 6}) {
		t.Fatalf("%v", got)
	}
}

func TestConstableStaleIsEmpty(t *testing.T) {
	now := time.Now()
	r := constableFile(t, constableReal, now.Add(-11*time.Second))
	got, at, err := r.Read(now)
	if got != nil || at != 0 || err != nil {
		t.Fatalf("got %v %d %v", got, at, err)
	}
	// constable not running is the same as stale: nothing, no error.
	if g, _, err := (&ConstableReader{Path: r.Path + ".missing"}).Read(now); g != nil || err != nil {
		t.Fatal("missing file should be empty without error")
	}
}

func TestConstableUnchangedMtimeNotReparsed(t *testing.T) {
	now := time.Now()
	r := constableFile(t, constableReal, now)
	r.Read(now)
	// Same mtime, different content: a re-parse would show it.
	os.WriteFile(r.Path, []byte(`{"t":1,"p":{}}`), 0o644)
	os.Chtimes(r.Path, now, now)
	got, _, _ := r.Read(now)
	if len(got) != 6 || r.parses != 1 {
		t.Fatalf("reparsed: %d parses, %v", r.parses, got)
	}
}

func TestConstableGarbageIsError(t *testing.T) {
	now := time.Now()
	r := constableFile(t, constableReal, now.Add(-time.Second))
	r.Read(now)
	os.WriteFile(r.Path, []byte("{not json"), 0o644)
	os.Chtimes(r.Path, now, now)
	got, _, err := r.Read(now)
	if err == nil || got != nil {
		t.Fatalf("want error and no stale reuse, got %v %v", got, err)
	}
	got, _, err = r.Read(now)
	if err != nil || got != nil {
		t.Fatalf("error must be reported once, got %v %v", got, err)
	}
}

// A read that meets constable replacing the file keeps the last result and retries on the next call; the third failure in
// a row is an error, and a good read starts the count again.
func TestConstableBusyFileRetried(t *testing.T) {
	now := time.Now()
	r := constableFile(t, constableReal, now.Add(-2*time.Second))
	r.Read(now)
	os.WriteFile(r.Path, []byte(`{"t":7,"p":{"c:\\x.exe":[1,2,0,0]}}`), 0o644)
	os.Chtimes(r.Path, now, now)
	busy := func(string) ([]byte, error) { return nil, errors.New("being used by another process") }
	for range 2 {
		r.readFile = busy
		for i := range constableTries - 1 {
			if got, _, err := r.Read(now); err != nil || len(got) == 0 {
				t.Fatalf("failure %d: %v, %v; want the last result", i+1, got, err)
			}
		}
		r.readFile = nil
		if got, at, err := r.Read(now); err != nil || at != 7 || len(got) != 1 {
			t.Fatalf("after the file is free: %v at %d, %v", got, at, err)
		}
		now = now.Add(time.Second)
		os.Chtimes(r.Path, now, now)
	}
	r.readFile = busy
	for range constableTries - 1 {
		r.Read(now)
	}
	if got, _, err := r.Read(now); err == nil || got != nil {
		t.Fatalf("failure %d in a row: %v, %v; want the error", constableTries, got, err)
	}
}

func TestConstableTop20PlusOther(t *testing.T) {
	now := time.Now()
	body := `{"t":5,"dt":0.25,"p":{`
	for i := 1; i <= 25; i++ {
		if i > 1 {
			body += ","
		}
		body += fmt.Sprintf(`"c:\\p\\a%02d.exe":[%d,0,0,0]`, i, i*10)
	}
	r := constableFile(t, body+"}}", now)
	got, _, _ := r.Read(now)
	if len(got) != 21 || got[0].Name != "a25" || got[19].Name != "a06" {
		t.Fatalf("%v", got)
	}
	if o := got[20]; o.Name != "other" || o.Up != 150 { // 10+..+50
		t.Fatalf("other = %v", o)
	}
}
