package main

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"testing"
)

func TestUnlistedRule(t *testing.T) {
	cg := func(kind, name string, cpu float64) serverCgroup {
		return serverCgroup{Kind: kind, Name: name, CPU: cpu}
	}
	pr := func(group string, cpu float64) serverProc {
		return serverProc{Group: group, Comm: group + ".exe", CPU: cpu}
	}
	groups := []serverCgroup{cg("app", "node", 700), cg("app", "x", 50)}
	procs := []serverProc{pr("node", 100), pr("node", 50), pr("x", 50)}
	for _, c := range []struct {
		name   string
		groups []serverCgroup
		procs  []serverProc
		other  serverProcOther
		want   map[string]float64
	}{
		{"split", groups, procs, serverProcOther{CPU: 560, Count: 9}, map[string]float64{"node": 550, "x": 0}},
		{"scaled to other", groups, procs, serverProcOther{CPU: 300, Count: 9}, map[string]float64{"node": 300, "x": 0}},
		{"nothing unlisted", groups, procs, serverProcOther{}, map[string]float64{"node": 0, "x": 0}},
		{"two kinds", []serverCgroup{cg("app", "svc", 100), cg("winsvc", "svc", 50)}, []serverProc{pr("svc", 30)}, serverProcOther{CPU: 200, Count: 9}, map[string]float64{"svc": 120}},
		{"left out", []serverCgroup{cg("task", "job", 90), cg("app", "other", 90), cg("docker", "web", 90)}, procs, serverProcOther{CPU: 200, Count: 9}, map[string]float64{}},
		{"no process scan", groups, nil, serverProcOther{}, map[string]float64{}},
	} {
		got := map[string]float64{}
		f := serverFrame{Cgroups: c.groups, Procs: c.procs, Other: c.other}
		unlistedSeries(&f, func(n string, v float64) { got[n] = v })
		want := map[string]float64{}
		for g, v := range c.want {
			want["proc.unlisted/"+g+".cpu"] = v
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: %v, want %v", c.name, got, want)
		}
	}
}

// The ring's reduced frames and whole frames give the same split, only with the process series on, and the frame
// daybook's rollup is compared with has none of it.
func TestUnlistedBothFramePaths(t *testing.T) {
	f := serverFrame{T: 100, Win: &serverWin{}, Cgroups: []serverCgroup{{Kind: "app", Name: "node", CPU: 700}},
		Procs: []serverProc{{Group: "node", Comm: "node.exe", CPU: 150}}, Other: serverProcOther{CPU: 560, Count: 40}}
	const name = "proc.unlisted/node.cpu"
	c := newLapCompactor()
	small := c.compact(f)
	for _, v := range []ServerView{{Frames: []serverFrame{f}}, {Frames: []serverFrame{small}, Names: c.names}} {
		if s := buildData(v, true).Series[name]; s == nil || s.Mean[0] != 550 {
			t.Errorf("series %+v", s)
		}
		if s := buildData(v, false).Series[name]; s != nil {
			t.Error("kept without the by-process toggle")
		}
	}
	frameSeries(&f, true, func(n string, _ float64) {
		if n == name {
			t.Error("frameSeries has it: daybook's golden files would differ")
		}
	})
}

// A program listed for 60 of a bucket's 3,600 frames at 100 % used 1.67 % of the hour, not 100.
func TestUnlistedFromBucket(t *testing.T) {
	agg := func(sum float64, n int) serverAgg { return serverAgg{Sum: sum, Count: n, Max: sum / float64(n)} }
	bk := serverBucket{T: 3600, Step: 3600, Series: map[string]serverAgg{
		"host.cpu.user":          agg(3600, 3600),
		"host.procs.other.cpu":   agg(3600*40, 3600),
		"cg.app/node.cpu":        agg(3600*30, 3600),
		"cg.app/brief.cpu":       agg(600, 60), // seen for a minute
		"cg.task/job.cpu":        agg(3600*30, 3600),
		"proc.node/node.exe.cpu": agg(6000, 60),
	}}
	d := buildData(ServerView{Buckets: []serverBucket{bk}}, true)
	for n, want := range map[string]float64{"proc.unlisted/node.cpu": 30 - 6000./3600, "proc.unlisted/brief.cpu": 600. / 3600} {
		if s := d.Series[n]; s == nil || math.Abs(s.Mean[0]-want) > 1e-9 {
			t.Errorf("%s: %+v, want %v", n, s, want)
		}
	}
	if d.Series["proc.unlisted/job.cpu"] != nil {
		t.Error("a scheduled task was split")
	}
	delete(bk.Series, "cg.app/node.cpu") // a server: no program groups
	delete(bk.Series, "cg.app/brief.cpu")
	for n := range buildData(ServerView{Buckets: []serverBucket{bk}}, true).Series {
		if len(n) > 14 && n[:14] == "proc.unlisted/" {
			t.Errorf("split on a server: %s", n)
		}
	}
}

// No CPU counts twice: the layers and "other" add up to the listed processes plus the rest.
func TestOtherMinusUnlisted(t *testing.T) {
	f := serverFrame{T: 100, Win: &serverWin{}, Cgroups: []serverCgroup{{Kind: "app", Name: "node", CPU: 700}, {Kind: "app", Name: "x", CPU: 60}},
		Procs: []serverProc{{Group: "node", Comm: "node.exe", CPU: 150}, {Group: "x", Comm: "x.exe", CPU: 50}}, Other: serverProcOther{CPU: 580, Count: 40}}
	d := buildData(ServerView{Frames: []serverFrame{f}}, true)
	for n, want := range map[int]float64{8: 20, 1: 20 + 150 + 50 + 10} { // 580 - 550 (node) - 10 (x); with one slot the rest joins it
		layers, other := StackTopN(d, "proc.cpu", n)
		sum := other.Mean[0]
		for _, l := range layers {
			sum += l.Mean[0]
		}
		if layers[0].Name != "unlisted/node" || other.Mean[0] != want || sum != 150+50+580 {
			t.Errorf("%d slots: first %q, other %v (want %v), sum %v", n, layers[0].Name, other.Mean[0], want, sum)
		}
	}
}

// Live frames that roll into a minute: a group that lived 3 s of it counts for 3 s, and the stack adds up to the truth.
func TestUnlistedInRolledPoint(t *testing.T) {
	v := ServerView{Buckets: []serverBucket{{T: 0, Step: 60, Series: map[string]serverAgg{"host.cpu.user": {Count: 60}}}}}
	for i := range 60 {
		f := serverFrame{T: 60 + int64(i), Win: &serverWin{}, Cgroups: []serverCgroup{{Kind: "app", Name: "bg", CPU: 100}},
			Procs: []serverProc{{Group: "x", Comm: "x.exe", CPU: 1}}, Other: serverProcOther{CPU: 110, Count: 40}}
		if i >= 10 && i < 13 {
			f.Cgroups = append(f.Cgroups, serverCgroup{Kind: "app", Name: "brief", CPU: 100})
			f.Other.CPU = 210
		}
		v.Frames = append(v.Frames, f)
	}
	d := buildData(v, true)
	layers, other := StackTopN(d, "proc.cpu", 8)
	got := map[string]float64{"other": other.Mean[1]}
	for _, l := range layers {
		got[l.Name] = l.Mean[1]
	}
	for n, want := range map[string]float64{"unlisted/bg": 100, "unlisted/brief": 5, "x/x.exe": 1, "other": 10} {
		if math.Abs(got[n]-want) > 1e-9 {
			t.Errorf("%s: %v, want %v", n, got[n], want)
		}
	}
}

// A fresh scan places its split, like its processes, on the seconds it covers.
func TestUnlistedBackdated(t *testing.T) {
	frame := func(t, scan, from int64, cpu float64) serverFrame {
		return serverFrame{T: t, Win: &serverWin{}, Self: serverSelf{ScanT: scan, ScanFromT: from}, Cgroups: []serverCgroup{{Kind: "app", Name: "node", CPU: cpu}},
			Procs: []serverProc{{Group: "node", Comm: "node.exe", CPU: 10}}, Other: serverProcOther{CPU: 900, Count: 40}}
	}
	d := buildData(ServerView{Frames: []serverFrame{frame(100, 100, 98, 110), frame(101, 100, 98, 110), frame(102, 102, 100, 510)}}, true)
	if got := d.Series["proc.unlisted/node.cpu"].Mean; !slices.Equal(got, []float64{100, 500, 500}) {
		t.Fatalf("%v", got)
	}
}

// BenchmarkStackTopNProcCPU: an hour of 1-s points with 60 process series, then with 40 split groups more.
func BenchmarkStackTopNProcCPU(b *testing.B) {
	for _, groups := range []int{0, 40} {
		b.Run(fmt.Sprint(groups), func(b *testing.B) {
			d := &serverData{Series: map[string]*seriesCol{}}
			add := func(name string, x float64) {
				c := &seriesCol{Mean: make([]float64, 3600)}
				for i := range c.Mean {
					c.Mean[i] = x
				}
				d.Series[name] = c
			}
			for i := range 3600 {
				d.Ts, d.Step = append(d.Ts, int64(i)), append(d.Step, 1)
			}
			add(scanSeries, 500)
			for p := range 60 {
				add(fmt.Sprintf("proc.g%d/p.exe.cpu", p), float64(p))
			}
			for g := range groups {
				add(fmt.Sprintf("proc.unlisted/g%d.cpu", g), float64(g%7))
			}
			for b.Loop() {
				StackTopN(d, "proc.cpu", 8)
			}
		})
	}
}
