package sample

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"time"
)

// PeerCounter reads one tailnet peer's cumulative byte counters from the
// local tailscaled API and turns them into B/s. Rx is bytes received from
// the peer, Tx bytes sent to it, as seen from this host.
type PeerCounter struct {
	Socket string // /var/run/tailscale/tailscaled.sock
	PeerIP string // peer's tailnet IPv4, e.g. 100.64.0.1

	havePrev       bool
	prevT          time.Time
	prevRx, prevTx uint64
}

type tsStatus struct {
	Peer map[string]struct {
		TailscaleIPs []string
		Online       bool
		RxBytes      uint64
		TxBytes      uint64
	}
}

func (p *PeerCounter) Sample(now time.Time) (rx, tx float64, online bool, err error) {
	c := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", p.Socket)
		}},
	}
	defer c.CloseIdleConnections()
	resp, err := c.Get("http://local-tailscaled.sock/localapi/v0/status")
	if err != nil {
		return 0, 0, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, 0, false, fmt.Errorf("tailscaled status: %s", resp.Status)
	}
	var st tsStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return 0, 0, false, err
	}
	for _, peer := range st.Peer {
		for _, ip := range peer.TailscaleIPs {
			if ip != p.PeerIP {
				continue
			}
			// sub saturates, so a counter that went backwards (daemon restart) is a gap.
			if dt := now.Sub(p.prevT).Seconds(); p.havePrev && dt > 0 {
				rx = float64(sub(peer.RxBytes, p.prevRx)) / dt
				tx = float64(sub(peer.TxBytes, p.prevTx)) / dt
			}
			p.havePrev, p.prevT, p.prevRx, p.prevTx = true, now, peer.RxBytes, peer.TxBytes
			return rx, tx, peer.Online, nil
		}
	}
	return 0, 0, false, fmt.Errorf("peer %s not found in tailscale status", p.PeerIP)
}
