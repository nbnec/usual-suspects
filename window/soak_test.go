package main

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"
)

// soakPoint is the live Go heap after one simulated hour.
type soakPoint struct {
	Hour    int
	LiveMiB float64
}

// soakDrift renames part of a frame for the given simulated hour: new group, process and user names enter every hour, as
// they do on a desktop (realLapFrame alone keeps "group name %02d" fixed).
func soakDrift(f *serverFrame, hour int) {
	for c := range f.Cgroups {
		if c%6 == 0 {
			f.Cgroups[c].Name = fmt.Sprintf("%s h%d", f.Cgroups[c].Name, hour)
		}
	}
	for p := range f.Procs {
		pr := &f.Procs[p]
		var g int
		if _, err := fmt.Sscanf(pr.Group, "group name %d", &g); err == nil && g%6 == 0 {
			pr.Group = fmt.Sprintf("%s h%d", pr.Group, hour)
		}
		if p%4 == 0 {
			pr.Comm = fmt.Sprintf("h%d-%s", hour, pr.Comm)
		}
		if p%10 == 0 {
			pr.User = fmt.Sprintf(`HOST1\user%d`, hour)
		}
	}
}

// soakFeed hands n frames ending at second end to c through handle, as the socket reader does.
func soakFeed(t testing.TB, c *ServerClient, first *int, n int, end int64, hour int, remote bool) {
	for k := range n {
		f := realLapFrame(*first+k, 60)
		f.T = end - int64(n-1-k)
		if f.Win != nil {
			f.Win.NetAt = f.T
		}
		for e := range f.Events {
			f.Events[e].T = f.T
		}
		if remote { // The server is Linux: no Windows block
			f.Win = nil
		}
		soakDrift(&f, hour)
		b, err := json.Marshal(serverMsg{Kind: "frame", Frame: &f})
		if err != nil {
			t.Fatal(err)
		}
		if !c.handle(b, 0) {
			t.Fatal("frame refused")
		}
	}
	*first += n
}

// soakRun drives one ui headlessly (u.layout on op.Ops, no GPU) for the given number of simulated hours and returns the
// live Go heap after each. Frames come through the clients (handle), not lapUI's demo view, with names that drift every
// hour and times anchored to now: the wall-clock axis (remotetab.go hostNow) sees them, and each client's clock offset
// advances an hour per round so the axis moves on while the ring turns over.
// Each hour is six 10-minute segments, each 5 rounds of 2 minutes of frames then one draw: Local overview, local
// processes (the process table opens, then closes), remote, Network, local overview (one zoom in and out), remote.
// That is 30 min local, 20 min remote and 10 min Network (60 min; a 20/10/10 split would sum to only 40).
// The Network segment is a bare draw: the store is empty and no Network rows are fed. Its rings have fixed capacity
// (data.go newStore), so the Network tab is not a memory suspect.
// Out of its reach: non-Go memory (D3D, glyph caches). Only a live run with -memlog sees that.
func soakRun(t testing.TB, hours int) []soakPoint {
	t.Helper()
	srv, lap := newServerClientWith(noLaunch, ""), newLocalClientAt("unused")
	u := newUI(newStore())
	u.hosts[0].client, u.hosts[1].client = srv, lap
	t.Cleanup(func() { srv.Stop(); lap.Stop() })
	u.hosts[0].tab, u.hosts[1].tab = newSrvTab(3600), newSrvTab(3600)
	srvTab, lapTab := u.hosts[0].tab, u.hosts[1].tab
	base := time.Now().Unix()
	var pts []soakPoint
	var ns, nl int
	for h := 1; h <= hours; h++ {
		segs := []struct {
			tab  string
			view int
		}{{tabLocal, lvOverview}, {tabLocal, lvProcs}, {tabRemote, lvOverview}, {tabNetwork, 0}, {tabLocal, lvOverview}, {tabRemote, lvOverview}}
		for si, sg := range segs {
			u.tab = sg.tab
			if sg.tab == tabLocal {
				lapTab.lview = sg.view
			}
			for r := range 5 {
				end := base + int64(h-1)*3600 + int64(si)*600 + int64(r+1)*120 // the end of this round on the host clock
				off := []float64{float64(end-time.Now().Unix()) * 1000}
				for _, c := range []*ServerClient{srv, lap} {
					c.mu.Lock()
					c.offsets = off
					c.mu.Unlock()
				}
				soakFeed(t, srv, &ns, 120, end, h, true)
				soakFeed(t, lap, &nl, 120, end, h, false)
				drawFrames(u, 1)
				if si == 4 && r == 2 { // one zoom in and out
					now := hostNow(lap.Status())
					lapTab.zoomTo(lap, now-1800, now-1200, now)
					drawFrames(u, 2)
					lapTab.escape()
					drawFrames(u, 1)
				}
			}
		}
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		pts = append(pts, soakPoint{h, float64(ms.HeapAlloc) / (1 << 20)})
		t.Logf("hour %d: live heap %.1f MiB (server data series %d, local %d)", h, pts[h-1].LiveMiB, len(seriesOf(srvTab)), len(seriesOf(lapTab)))
	}
	return pts
}

func seriesOf(s *srvTab) map[string]*seriesCol {
	if s.data == nil {
		return nil
	}
	return s.data.Series
}

// TestWindowSoakHeap: six simulated hours must not grow the live heap beyond 5 % plus 5 MiB over hour one (once the
// rings are full, the heap should be flat). Slow: USUALSUSPECTS_SOAK=1.
func TestWindowSoakHeap(t *testing.T) {
	if os.Getenv("USUALSUSPECTS_SOAK") != "1" {
		t.Skip("set USUALSUSPECTS_SOAK=1")
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	pts := soakRun(t, 6)
	if limit := pts[0].LiveMiB*1.05 + 5; pts[5].LiveMiB > limit {
		t.Errorf("hour 6 holds %.1f MiB, hour 1 %.1f MiB (limit %.1f)", pts[5].LiveMiB, pts[0].LiveMiB, limit)
	}
}
