// The Network tab's media-upload pipeline panels: the status panel (current upload, bandwidth controller, the server and disks) and
// the upload queue. Their data is pipeline.go's; an add-on (pipeaddon.go) adds rows to the status panel and a third box.
package main

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gioui.org/layout"
	"gioui.org/unit"

	"usualsuspects/ui/chart"
)

// barProgress keeps the bar from moving back within ONE upload: it returns the larger of done and the furthest shown for key.
func barProgress(key string, done float64) float64 {
	if key == barMem.src {
		done = math.Max(done, barMem.done)
	}
	barMem.src, barMem.done = key, done
	return done
}

// barMem: the upload the progress bar belongs to, and the furthest it has shown (the UI goroutine only).
var barMem struct {
	src  string
	done float64
}

// uploadKey identifies one upload. The name alone is not enough: uploads can share a name such as "Season NN", so one inherited
// another's size and showed 100 % at once. The START time from the .status file is part of the key.
func uploadKey(name, started string) string { return name + "|" + started }

var reIDs = regexp.MustCompile(`\s*\[(tmdbid|imdbid|tvdbid)-[^\]]*\]`)

// uploadProgress: size, bytes done and the how-line of the current upload (p.Cur set with Bytes > 0). The bar's furthest-shown
// memory is applied here, so calling it twice for one frame gives one answer.
func uploadProgress(p pipeline, sent float64) (size, done float64, how string) {
	size, done, how = p.Cur.Bytes, 0.0, "direct rclone upload"
	route := "via " + remoteCfg.label()
	if p.Via != nil {
		if p.Via["route"] == "box" {
			route = "straight to the box"
		}
		if p.Via["stage"] == "rsync" {
			// The size the controller read on the server every 30 s (bw-state.json) + the bytes the collector saw rsync send since (not
			// rate x time, which swung). The size counts only while it belongs to this upload; otherwise the bar uses it alone.
			staged, _ := p.BW["stage_bytes"].(float64)
			src, _ := p.Via["source"].(string)
			if bs, _ := p.BW["stage_src"].(string); bs == src {
				staged += math.Max(0, sent-p.RemSent)
			}
			done = barProgress(src, math.Min(size, staged))
			how = fmt.Sprintf("%s, rsync at %v KiB/s (%v), restarts %v", route, p.Via["rate_kbps"], p.Via["reason"], p.Via["restarts"])
		} else {
			done = size
			how = fmt.Sprintf("%s: %v", route, p.Via["stage"])
		}
	} else if p.RcOK {
		// rclone upload (a large upload): rclone's own byte counter, one rclone process per .status file.
		done = barProgress(uploadKey(p.Cur.Name, p.Cur.Started), math.Min(size, p.RcSent))
		how = "direct rclone upload (progress from rclone's own counter)"
	}
	return
}

// pipelineLines: the status panel's text, in the order status lays it out (headings, the bar and an add-on's rows are not in it):
// with a current upload its name, the bar's caption, the speed line and the how line, else "(none)"; then the controller line;
// then the server line, the disks line and, when the collector was late, its line.
var pipelineLines = func(p pipeline, media, sent float64, tf string) []string {
	var out []string
	if p.Cur != nil && p.Cur.Bytes > 0 {
		size, done, how := uploadProgress(p, sent)
		name := p.Cur.Name
		switch strings.ToLower(filepath.Ext(name)) { // only real file extensions: "(Vol. 4 Deluxe)" must stay whole
		case ".mkv", ".mp4", ".m4v", ".avi", ".ts", ".m2ts", ".wmv", ".mov", ".mpg":
			name = strings.TrimSuffix(name, filepath.Ext(name))
		}
		name = reIDs.ReplaceAllString(name, "")
		eta := "--"
		if media > 1e4 {
			eta = spanDur((size - done) / media)
		}
		started := p.Cur.Started
		if t, err := time.ParseInLocation("2006-01-02T15:04:05", started, time.Local); err == nil {
			started = t.Format(tf)
		}
		out = append(out, name, fmt.Sprintf("%.1f %%   %s / %s", 100*done/size, human(done), human(size)),
			fmt.Sprintf("%.1f Mbit/s · ETA %s · started %s", media*8/1e6, eta, started), how)
	} else {
		out = append(out, "(none)")
	}
	if bw := p.BW; bw != nil {
		backlog := ""
		if b, ok := bw["backlog_gb"].(float64); ok {
			backlog = fmt.Sprintf(" (upload backlog %.0f GB)", b)
		}
		out = append(out, fmt.Sprintf("uploads %v%s · %v", bw["rate"], backlog, bw["reason"]))
	} else {
		out = append(out, "no bw-state.json: the bandwidth controller is not running")
	}
	if at, ok := remoteAt(p); ok {
		remux := strings.TrimSpace(p.BW["remux"].(string))
		if remux == "" {
			remux = "none"
		}
		tmp, _ := p.BW["var_tmp_free"].(float64)
		out = append(out, fmt.Sprintf("box-remux running: %s   /var/tmp free %s", remux, human(tmp)),
			fmt.Sprintf("%s state from the bandwidth controller, %.0f s old", remoteCfg.label(), time.Since(at).Seconds()))
	} else {
		out = append(out, remoteCfg.label()+" state: not read yet (bandwidth controller)")
	}
	out = append(out, fmt.Sprintf("D: %s free   E: %s free", human(float64(p.Disks["D:"])), human(float64(p.Disks["E:"]))))
	if late, ok := p.Health["late"].(float64); ok && late > 0 {
		out = append(out, fmt.Sprintf("collector: %.0f late events in the last minute", late))
	}
	return out
}

func (u *ui) status(gtx layout.Context, p pipeline, media float64) layout.Dimensions {
	head := func(s string) layout.FlexChild {
		return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions { return label(u.th, gtx, s, u.tok.Text2, 11) })
		})
	}
	line := func(s string, col color.NRGBA) layout.FlexChild {
		return layout.Rigid(func(gtx layout.Context) layout.Dimensions { return wrapLabel(u.th, gtx, s, col, 11, 2) })
	}
	lines, i := pipelineLines(p, media, u.sent, u.clock(false)), 0
	next := func() string { // sequential: pipelineLines' order mirrors the conditions below
		if i >= len(lines) {
			return ""
		}
		i++
		return lines[i-1]
	}
	ch := []layout.FlexChild{head("Current upload")}
	if p.Cur != nil && p.Cur.Bytes > 0 {
		size, done, _ := uploadProgress(p, u.sent)
		frac := done / size
		name, caption, speed, how := next(), next(), next(), next()
		ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions { return label(u.th, gtx, name, u.tok.Text1, bodySp) }),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				w, h := gtx.Constraints.Max.X, gtx.Sp(15)
				chart.FillRect(gtx.Ops, image.Rect(0, 0, w, h), u.tok.Bg)
				chart.FillRect(gtx.Ops, image.Rect(0, 0, int(float64(w)*frac), h), u.tok.Violet)
				g2 := gtx
				g2.Constraints = layout.Exact(image.Pt(w, h))
				layout.Center.Layout(g2, func(gtx layout.Context) layout.Dimensions { return label(u.th, gtx, caption, u.tok.Text1, 10) })
				return layout.Dimensions{Size: image.Pt(w, h)}
			}),
			line(speed, u.tok.Text1), line(how, u.tok.Text2))
	} else {
		ch = append(ch, line(next(), u.tok.Text2))
	}
	ch = append(ch, head("Bandwidth controller"))
	if p.BW != nil {
		ch = append(ch, line(next(), u.tok.Text1))
	} else {
		ch = append(ch, line("▲ "+next(), u.tok.Warn))
	}
	if addon.Status != nil {
		ch = append(ch, addon.Status(u, gtx, p)...)
	}
	ch = append(ch, head(remoteCfg.label()+" and disks"))
	if _, ok := remoteAt(p); ok {
		ch = append(ch, line(next(), u.tok.Text1))
		if remoteFresh(p) {
			ch = append(ch, line(next(), u.tok.Text2))
		} else {
			ch = append(ch, line("▲ "+next(), u.tok.Warn))
		}
	} else {
		ch = append(ch, line("▲ "+next(), u.tok.Warn))
	}
	ch = append(ch, line(next(), u.tok.Text1))
	if late, ok := p.Health["late"].(float64); ok && late > 0 {
		ch = append(ch, line(next(), u.tok.Text2))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, ch...)
}

// remoteAt: when the bandwidth controller last read the server, if bw-state.json holds a complete reading (remote_at, remux, var_tmp_free).
func remoteAt(p pipeline) (time.Time, bool) {
	s, _ := p.BW["remote_at"].(string)
	_, r := p.BW["remux"].(string)
	_, f := p.BW["var_tmp_free"].(float64)
	t, err := time.ParseInLocation("2006-01-02T15:04:05", s, time.Local)
	return t, err == nil && r && f
}

// remoteFresh: the reading is at most 120 s old (the controller reads every 30 s).
func remoteFresh(p pipeline) bool {
	t, ok := remoteAt(p)
	return ok && time.Since(t) <= 120*time.Second
}

func strconvF(s string) (float64, error) {
	var v float64
	_, err := fmt.Sscan(strings.TrimSpace(s), &v)
	return v, err
}

func (u *ui) queueBox(gtx layout.Context, p pipeline) layout.Dimensions {
	var rows [][]cell
	for _, q := range p.Queue {
		gb, gk := "?", 1e9
		if q.GB >= 0 {
			gb, gk = fmt.Sprintf("%.1f", q.GB), q.GB
		}
		state, sk := "waiting", 1+gk/1000 // State order = run order
		if q.Running {
			// short step name; the rsync route's own stage wins while it checks the MD5
			ph := q.Phase
			if p.Via != nil && p.Via["stage"] == "verify" {
				ph = "verify"
			}
			if ph == "" {
				ph = "running"
			}
			state, sk = "▶ "+ph, 0
		}
		rows = append(rows, []cell{{q.Name, nil}, {gb, gk}, {state, sk}})
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions { return u.queue.layout(gtx, u.th, rows) }),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			var ls []string
			for _, l := range p.QLog {
				if len(l) > 11 {
					ls = append(ls, l[11:])
				}
			}
			return wrapLabel(u.th, gtx, strings.Join(ls, "\n"), u.tok.Text2, 10, 3)
		}))
}
