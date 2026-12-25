package stream

import (
	"slices"

	"daybook/sample"
	"daybook/store"
)

// slimMsgFrame is a frame as a slim client gets it: Procs and Cgroups carry only what the window's local tab reads
// (window charts.go frameSeries/frameTop/procValue, lapring.go procKinds), and Win is thinned as slimFrame says. The
// outer fields shadow the embedded ones.
type slimMsgFrame struct {
	sample.Frame
	Cgroups []slimCgroup `json:"cgroups"`
	Procs   []slimProc   `json:"procs"`
	Users   []string     `json:"users,omitzero"` // the frame's distinct user names; slimProc.UI is a 1-based index into it
}

// slimProc drops cmdline; pid and start stay for the window's process identity; user becomes UI, a 1-based index into the frame's Users (0: no user).
type slimProc struct {
	PID     int              `json:"pid,omitzero"`
	Start   uint64           `json:"start,omitzero"`
	Comm    string           `json:"comm,omitzero"`
	Group   string           `json:"group,omitzero"`
	CPU     float64          `json:"cpu,omitzero"`
	RSS     uint64           `json:"rss,omitzero"`
	IO      float64          `json:"io,omitzero"`
	IOWrite float64          `json:"ioWrite,omitzero"`
	GPU     float64          `json:"gpu,omitzero"`
	GPUs    []sample.ProcGPU `json:"gpus,omitzero"`
	UI      int              `json:"ui,omitzero"`
}

// slimCgroup drops id; memFile, psi and throttledPct only for the Windows kinds, whose series the window skips.
type slimCgroup struct {
	Name         string     `json:"name,omitzero"`
	Kind         string     `json:"kind,omitzero"`
	CPU          float64    `json:"cpu,omitzero"`
	MemAnon      uint64     `json:"memAnon,omitzero"`
	MemFile      uint64     `json:"memFile,omitzero"`
	IORead       float64    `json:"ioRead,omitzero"`
	IOWrite      float64    `json:"ioWrite,omitzero"`
	PSI          sample.PSI `json:"psi,omitzero"`
	ThrottledPct float64    `json:"throttledPct,omitzero"`
}

// slimFrame copies f; f's slices and Win are shared with the store and other clients and are not modified. Adapters
// go out every 5 s, Known and Zones every 60 s; a slim client keeps its last value in between. Adapter Desc never does.
func slimFrame(f *sample.Frame) slimMsgFrame {
	out := slimMsgFrame{Frame: *f}
	if f.Win != nil {
		w := *f.Win
		w.Adapters = nil
		if f.T%5 == 0 {
			w.Adapters = slices.Clone(f.Win.Adapters)
			for i := range w.Adapters {
				w.Adapters[i].Desc = ""
			}
		}
		if f.T%60 != 0 {
			w.Known, w.Zones = nil, nil
		}
		out.Win = &w
	}
	if f.Procs != nil {
		out.Procs = make([]slimProc, len(f.Procs))
	}
	for i, p := range f.Procs {
		out.Procs[i] = slimProc{PID: p.PID, Start: p.Start, Comm: p.Comm, Group: p.Group, CPU: p.CPU, RSS: p.RSS, IO: p.IO, IOWrite: p.IOWrite, GPU: p.GPU, GPUs: p.GPUs}
		if p.User != "" {
			out.Procs[i].UI = slices.Index(out.Users, p.User) + 1
			if out.Procs[i].UI == 0 { // a handful of users per frame: the linear search beats a map
				out.Users = append(out.Users, p.User)
				out.Procs[i].UI = len(out.Users)
			}
		}
	}
	if f.Cgroups != nil {
		out.Cgroups = make([]slimCgroup, len(f.Cgroups))
	}
	for i, c := range f.Cgroups {
		s := slimCgroup{Name: c.Name, Kind: c.Kind, CPU: c.CPU, MemAnon: c.MemAnon, IORead: c.IORead, IOWrite: c.IOWrite}
		if !store.WinKind(c.Kind) {
			s.MemFile, s.PSI, s.ThrottledPct = c.MemFile, c.PSI, c.ThrottledPct
		}
		out.Cgroups[i] = s
	}
	return out
}
