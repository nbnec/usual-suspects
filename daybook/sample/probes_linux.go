//go:build linux

package sample

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
)

var pingSeq atomic.Uint32

// Ping sends one unprivileged ICMP echo and returns the round trip in ms.
// The kernel rewrites the echo ID on DGRAM sockets, so replies are matched by
// Seq plus payload.
func Ping(ctx context.Context, addr string, timeout time.Duration) (float64, error) {
	ip := net.ParseIP(addr)
	if ip == nil {
		return 0, fmt.Errorf("ping: %q is not an IP", addr)
	}
	conn, err := icmp.ListenPacket("udp4", "0.0.0.0")
	if err != nil {
		return 0, err
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	seq := int(pingSeq.Add(1) & 0xffff)
	payload := []byte(fmt.Sprintf("daybook-%d-%d", os.Getpid(), seq))
	msg := icmp.Message{Type: ipv4.ICMPTypeEcho, Body: &icmp.Echo{ID: os.Getpid() & 0xffff, Seq: seq, Data: payload}}
	b, err := msg.Marshal(nil)
	if err != nil {
		return 0, err
	}
	start := time.Now()
	if _, err := conn.WriteTo(b, &net.UDPAddr{IP: ip}); err != nil {
		return 0, err
	}
	buf := make([]byte, 1500)
	for {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return 0, fmt.Errorf("ping %s: %w", addr, ctx.Err())
			}
			if errors.Is(err, os.ErrDeadlineExceeded) { // the socket deadline can fire just before ctx's timer
				return 0, fmt.Errorf("ping %s: %w", addr, context.DeadlineExceeded)
			}
			return 0, err
		}
		rm, err := icmp.ParseMessage(1, buf[:n])
		if err != nil || rm.Type != ipv4.ICMPTypeEchoReply {
			continue
		}
		if e, ok := rm.Body.(*icmp.Echo); ok && e.Seq == seq && bytes.Equal(e.Data, payload) {
			return float64(time.Since(start)) / float64(time.Millisecond), nil
		}
	}
}
