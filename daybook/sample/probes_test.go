package sample

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// statusServer serves the body returned by cur() on a temp unix socket.
func statusServer(t *testing.T, cur func() string) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "ts.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/localapi/v0/status" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, cur())
	}))
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	return sock
}

func status(ip string, online bool, rx, tx int64) string {
	return fmt.Sprintf(`{"Self":{"HostName":"server"},"Peer":{
"nodekey:aaaa":{"HostName":"other","TailscaleIPs":["100.64.0.9","fd7a::9"],"Online":true,"RxBytes":999999,"TxBytes":999999},
"nodekey:bbbb":{"HostName":"laptop","TailscaleIPs":["%s","fd7a::1"],"Online":%v,"RxBytes":%d,"TxBytes":%d}}}`, ip, online, rx, tx)
}

func seq(bodies ...string) func() string {
	var mu sync.Mutex
	i := 0
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		b := bodies[min(i, len(bodies)-1)]
		i++
		return b
	}
}

func TestPeerCounterRates(t *testing.T) {
	sock := statusServer(t, seq(status("100.64.0.1", true, 1000, 5000), status("100.64.0.1", true, 3000, 6000)))
	p := &PeerCounter{Socket: sock, PeerIP: "100.64.0.1"}
	rx, tx, on, err := p.Sample(pt0)
	if err != nil || rx != 0 || tx != 0 || !on {
		t.Fatalf("first: %v %v %v %v", rx, tx, on, err)
	}
	rx, tx, on, err = p.Sample(pt0.Add(5 * time.Second))
	if err != nil || rx != 400 || tx != 200 || !on {
		t.Fatalf("second: %v %v %v %v", rx, tx, on, err)
	}
}

func TestPeerCounterResetIsGap(t *testing.T) {
	sock := statusServer(t, seq(status("100.64.0.1", true, 9000, 9000), status("100.64.0.1", true, 100, 9500)))
	p := &PeerCounter{Socket: sock, PeerIP: "100.64.0.1"}
	p.Sample(pt0)
	rx, tx, _, err := p.Sample(pt0.Add(5 * time.Second))
	if err != nil || rx != 0 || tx != 100 {
		t.Fatalf("got rx=%v tx=%v err=%v", rx, tx, err)
	}
}

func TestPeerFoundByIPNotHostname(t *testing.T) {
	sock := statusServer(t, seq(status("100.64.0.1", true, 10, 10)))
	p := &PeerCounter{Socket: sock, PeerIP: "100.64.0.1"}
	if _, _, _, err := p.Sample(pt0); err != nil {
		t.Fatal(err)
	}
	p = &PeerCounter{Socket: sock, PeerIP: "100.1.1.1"}
	if _, _, _, err := p.Sample(pt0); err == nil {
		t.Fatal("missing peer must be an error")
	}
}

func TestPeerOfflineFlag(t *testing.T) {
	sock := statusServer(t, seq(status("100.64.0.1", false, 10, 10)))
	p := &PeerCounter{Socket: sock, PeerIP: "100.64.0.1"}
	_, _, on, err := p.Sample(pt0)
	if err != nil || on {
		t.Fatalf("on=%v err=%v", on, err)
	}
}

func TestPingTimeoutReturnsError(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("ICMP ping is linux-only")
	}
	start := time.Now()
	_, err := Ping(t.Context(), "192.0.2.1", 200*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) { // an instant socket failure is not a timeout
		t.Fatalf("err = %v, want a timeout (context.DeadlineExceeded)", err)
	}
	if d := time.Since(start); d > 300*time.Millisecond {
		t.Fatalf("took %v", d)
	}
}

var pt0 = time.Unix(1_700_000_000, 0)
