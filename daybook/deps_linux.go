//go:build linux

package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"daybook/sample"
)

func prodDeps(cfg Config) deps {
	hs := &sample.HostSampler{Root: "/"}
	users := &sample.UserNames{} // one cache for both samplers
	cg := &sample.CgroupSampler{Root: "/sys/fs/cgroup", NamesFile: cfg.NamesFile, Users: users}
	ps := &sample.ProcSampler{Root: "/proc", N: cfg.TopN, NameOf: cg.NameOf, Users: users}
	pc := &sample.PeerCounter{Socket: cfg.TailscaleSocket, PeerIP: cfg.WatcherIP}
	mount := &sample.MountProbe{Mount: cfg.MountPath, Host: cfg.MountHost, Port: cfg.MountPort, SpaceFile: cfg.SpaceFile}
	d := deps{
		host: func(now time.Time) (sample.Host, uint64, error) {
			h, err := hs.Sample(now)
			return h, hs.BusyTicks(), err
		},
		cgroups: cg.Sample,
		procs: func(now time.Time, busy uint64) ([]sample.Proc, sample.ProcOther, []sample.Proc, *sample.Recon, error) {
			top, other, rec, err := ps.Sample(now, busy)
			if err != nil {
				return nil, sample.ProcOther{}, nil, nil, err
			}
			var r *sample.Recon
			if rec.HostPct > 0 { // 0: first scan or no host reference
				r = &sample.Recon{Raw: rec.RawSumPct, Host: rec.HostPct}
			}
			return top, other, ps.Last(), r, nil
		},
		self:      selfUsage,
		threadCPU: sample.ThreadCPU,
		procCPU:   procCPU,
		spawn:     func(f func()) { go f() },
	}
	// A probe whose key is empty is not started: its dep stays nil and run.go never kicks it.
	if cfg.CIFSShare != "" {
		d.cifs = func() (uint64, error) { return sample.CIFSShareBytes(cfg.CIFSStats, cfg.CIFSShare) }
	}
	if cfg.InternetAddr != "" {
		d.pingInternet = func(c context.Context) (float64, error) { return sample.Ping(c, cfg.InternetAddr, pingTimeout) }
	}
	if cfg.WatcherIP != "" {
		d.pingWatcher = func(c context.Context) (float64, error) { return sample.Ping(c, cfg.WatcherIP, pingTimeout) }
		if cfg.TailscaleSocket != "" { // the peer counter reads one tailnet peer: it needs both keys
			d.peer = pc.Sample
		}
	}
	if cfg.MountHost != "" {
		if mount.Port == 0 {
			mount.Port = 445 // SMB; mount_port is for a share on another port
		}
		d.mountLatency = mount.Latency
		d.mountSpace = func() spaceResult {
			var s spaceResult
			s.aFree, s.aTotal, s.bFree, s.bTotal, s.at, s.state = mount.Space()
			return s
		}
	}
	if mc, err := sample.LoadMediaConfig(cfg.MediaCredPath); err != nil {
		d.mediaErr = err
		fmt.Fprintf(os.Stderr, "daybook: media polling disabled: %v\n", err)
	} else {
		d.media = sample.NewMediaPoller(mc, nil).Poll
	}
	return d
}
