// Data side of the window: time-series rings, the collector's UDP feed, the adapter counters, pings, the collector health read and
// the 2-s history log (under %LOCALAPPDATA%). The media-upload pipeline's data is pipeline.go; its panels are pipelineview.go.
package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	histSec = 3600
	other   = "Everything else"
)

// netSettings: what the traffic chart and the latency chart watch. Empty fields are detected (defaultRoute) or off.
type netSettings struct {
	Adapter   string `json:"adapter,omitempty"`    // "" = the up adapter with a default gateway and the lowest Ipv4Metric
	Router    string `json:"router,omitempty"`     // "" = that adapter's first IPv4 gateway
	Ping2     string `json:"ping2,omitempty"`      // "" = off (no second latency series)
	Ping2Name string `json:"ping2_name,omitempty"` // the latency legend label; "" = Ping2 itself
}

func (n netSettings) ping2Label() string {
	if n.Ping2Name != "" {
		return n.Ping2Name
	}
	return n.Ping2
}

// resolveNet fills what ns leaves empty from route (adapterRoute: alias "" = the default route).
func resolveNet(ns netSettings, route func(string) (string, string, bool)) (alias, router string) {
	alias, router = ns.Adapter, ns.Router
	if alias != "" && router != "" {
		return
	}
	if a, gw, ok := route(ns.Adapter); ok {
		if alias == "" {
			alias = a
		}
		if router == "" {
			router = gw
		}
	}
	return
}

// Program groups, matched on the lower-case executable path; first match wins. The media-upload group stays first (an add-on
// inserts its own after it, pipeaddon.go).
type group struct {
	name, slug string
	match      func(p string) bool
}

var groups = []group{
	{"Media upload (rclone, rsync)", "media_upload", func(p string) bool {
		return strings.HasSuffix(p, `\rclone.exe`) || strings.HasSuffix(p, `\rsync.exe`) || strings.Contains(p, `\chocolatey\lib\rsync\`)
	}},
	{"Firefox", "firefox", func(p string) bool { return strings.HasSuffix(p, `\firefox.exe`) }},
	{"Jellyfin MPV Shim", "jellyfin_shim", func(p string) bool { return strings.Contains(p, `\jellyfin mpv shim\`) }},
	{"Jellyfin server (local)", "jellyfin_server", func(p string) bool { return strings.HasSuffix(p, `\jellyfin\jellyfin.exe`) }},
	{"Tailscale tunnel", "tailscale", func(p string) bool { return strings.HasSuffix(p, `\tailscaled.exe`) }},
	{other, "other", func(string) bool { return true }},
}

func groupOf(p string) string {
	for _, g := range groups {
		if g.match(p) {
			return g.name
		}
	}
	return other
}

// ring is a fixed-capacity time series of (t, a, b).
type ring struct {
	t, a, b []float64
	i, n    int
}

func newRing(capacity int) *ring {
	return &ring{t: make([]float64, capacity), a: make([]float64, capacity), b: make([]float64, capacity)}
}

func (r *ring) add(t, a, b float64) {
	r.t[r.i], r.a[r.i], r.b[r.i] = t, a, b
	r.i = (r.i + 1) % len(r.t)
	if r.n < len(r.t) {
		r.n++
	}
}

// view returns the samples with t >= since, oldest first (copies).
func (r *ring) view(since float64) (t, a, b []float64) {
	start := 0
	if r.n == len(r.t) {
		start = r.i
	}
	for k := 0; k < r.n; k++ {
		j := (start + k) % len(r.t)
		if r.t[j] >= since {
			t, a, b = append(t, r.t[j]), append(a, r.a[j]), append(b, r.b[j])
		}
	}
	return
}

// mean over [t0, t1), ignoring NaN; ok=false when there is no sample in the range.
func (r *ring) mean(t0, t1 float64) (a, b float64, ok bool) {
	t, va, vb := r.view(t0)
	var sa, sb float64
	var na, nb int
	for i := range t {
		if t[i] >= t1 {
			continue
		}
		ok = true
		if !math.IsNaN(va[i]) {
			sa += va[i]
			na++
		}
		if !math.IsNaN(vb[i]) {
			sb += vb[i]
			nb++
		}
	}
	if na > 0 {
		a = sa / float64(na)
	} else {
		a = math.NaN()
	}
	if nb > 0 {
		b = sb / float64(nb)
	} else {
		b = math.NaN()
	}
	return
}

type store struct {
	mu         sync.Mutex
	nic        *ring
	groups     map[string]*ring
	lat        *ring
	recent     []map[string][4]float64 // last 20 collector packets (5 s), for the busiest-programs table
	lastPacket time.Time
	udpOK      bool           // this window owns the collector port, and so the history log
	mediaRate  float64        // bytes/s, media-upload group
	mediaSent  float64        // bytes sent by the media-upload group since the window started (sum of the 250-ms slots)
	pipe       pipeline       // the media-upload pipeline (pipeline.go); zero unless a pipeline folder is set
	pipeStop   chan struct{}  // closes the running pipeline poll; nil when none runs. Not under mu: startPipeline's caller only
	health     map[string]any // constable-health.json, read every 5 s by runHealth
	netCfg     netSettings    // the settings setNet resolved; retryNet detects from them again
	nicName    string         // the adapter the traffic chart reads; "" = none found, the chart stays empty
	router     string         // first latency target; "" = none found
	ping2      string         // second latency target; "" = off
}

// routeFn is adapterRoute; tests replace it.
var routeFn = adapterRoute

// netRetry: how often runPing detects again while the adapter or router is still empty.
const netRetry = 30 * time.Second

// setNet resolves the network settings before the feeds start; retryNet fills what stayed empty later. A found adapter or
// router is kept: detection does not follow a later change of route.
func (s *store) setNet(ns netSettings) {
	alias, router := resolveNet(ns, routeFn)
	s.mu.Lock()
	s.netCfg, s.nicName, s.router, s.ping2 = ns, alias, router, ns.Ping2
	s.mu.Unlock()
}

// retryNet detects the adapter and router again when either is still empty (a window started before Wi-Fi connected).
// A value pinned in settings is never empty, so it is never replaced.
func (s *store) retryNet() {
	s.mu.Lock()
	ns, done := s.netCfg, s.nicName != "" && s.router != ""
	s.mu.Unlock()
	if done {
		return
	}
	alias, router := resolveNet(ns, routeFn)
	s.mu.Lock()
	if s.nicName == "" {
		s.nicName = alias
	}
	if s.router == "" {
		s.router = router
	}
	s.mu.Unlock()
}

func newStore() *store {
	s := &store{nic: newRing(histSec*10 + 100), lat: newRing(histSec + 50),
		groups: map[string]*ring{}}
	for _, g := range groups {
		s.groups[g.name] = newRing(histSec*4 + 100)
	}
	return s
}

// ---------- feeds ----------

func (s *store) runUDP() {
	addr, _ := net.ResolveUDPAddr("udp", "127.0.0.1:47811")
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "udp:", err) // another window holds the port: it also owns the history log
		return
	}
	s.mu.Lock()
	s.udpOK = true
	s.mu.Unlock()
	buf := make([]byte, 1<<20)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		s.packet(buf[:n])
	}
}

// packet takes one collector packet into the store; a malformed one is dropped.
func (s *store) packet(b []byte) {
	var pkt struct {
		T float64               `json:"t"`
		P map[string][4]float64 `json:"p"`
	}
	if json.Unmarshal(b, &pkt) != nil {
		return
	}
	sums := map[string][2]float64{}
	for p, v := range pkt.P {
		g := groupOf(p)
		x := sums[g]
		x[0] += v[0] * 8
		x[1] += v[1] * 8
		sums[g] = x
	}
	s.mu.Lock()
	s.lastPacket = time.Now()
	for _, g := range groups {
		x := sums[g.name]
		s.groups[g.name].add(pkt.T, x[0], x[1])
	}
	s.mediaRate = sums[groups[0].name][0] / 8
	s.mediaSent += s.mediaRate * 0.25 // each packet is one 250-ms slot
	if addon.Feed != nil {
		addon.Feed(s, pkt.T, sums)
	}
	s.recent = append(s.recent, pkt.P)
	if len(s.recent) > 20 {
		s.recent = s.recent[len(s.recent)-20:]
	}
	s.mu.Unlock()
}

func (s *store) runNIC() {
	type sample struct{ up, dn float64 }
	var smooth []sample
	var t0 time.Time
	var s0, r0 uint64
	for range time.Tick(100 * time.Millisecond) {
		s.mu.Lock()
		name := s.nicName // retryNet may set it later
		s.mu.Unlock()
		sent, recv, ok := nicCounters(name)
		now := time.Now()
		if !ok {
			continue
		}
		if !t0.IsZero() {
			dt := now.Sub(t0).Seconds()
			if dt > 0 {
				smooth = append(smooth, sample{float64(sent-s0) * 8 / dt, float64(recv-r0) * 8 / dt})
				if len(smooth) > 5 {
					smooth = smooth[1:]
				}
				var u, d float64
				for _, x := range smooth { // 0.5 s moving average
					u += x.up
					d += x.dn
				}
				s.mu.Lock()
				s.nic.add(unix(now), u/float64(len(smooth)), d/float64(len(smooth)))
				s.mu.Unlock()
			}
		}
		t0, s0, r0 = now, sent, recv
	}
}

func (s *store) runPing() {
	p := newPinger()
	var tried time.Time
	for {
		t0 := time.Now()
		if t0.Sub(tried) >= netRetry {
			s.retryNet()
			tried = t0
		}
		s.mu.Lock()
		router, ping2 := s.router, s.ping2
		s.mu.Unlock()
		r, h := -1.0, -1.0 // no target: no reply
		if router != "" {
			r = p.ping(router)
		}
		if ping2 != "" {
			h = p.ping(ping2)
		}
		nan := func(v float64) float64 {
			if v < 0 {
				return math.NaN()
			}
			return v
		}
		s.mu.Lock()
		s.lat.add(unix(t0), nan(r), nan(h))
		s.mu.Unlock()
		if d := time.Second - time.Since(t0); d > 0 {
			time.Sleep(d)
		}
	}
}

// ---------- history ----------

// histDir is %LOCALAPPDATA%\usualsuspects\history: a func because the variable is read when a test or a start sets it (a package
// variable built at init could not follow it).
func histDir() string { return filepath.Join(os.Getenv("LOCALAPPDATA"), LocalDir, "history") }

// startHistory loads the last hour; a -shot run deletes no old file (it must not touch the live window's history).
func (s *store) startHistory(shot bool) { s.loadHistory(!shot) }

// healthPath: the collector's own health file; Traffic shows its late-event count.
var healthPath = ConstableDir + `\constable-health.json`

func (s *store) readHealth() {
	h := readJSON(healthPath)
	s.mu.Lock()
	s.health = h
	s.mu.Unlock()
}

// runHealth reads the collector's health file every 5 s.
func (s *store) runHealth() {
	for {
		s.readHealth()
		time.Sleep(5 * time.Second)
	}
}

func histCols() []string {
	c := []string{"time", "wifi_up", "wifi_down"}
	for _, g := range groups {
		c = append(c, g.slug+"_up", g.slug+"_down")
	}
	return append(c, "router_ms", "ping2_ms")
}

// runHistory writes one row per 2 s for the slot ending 2 s ago (the collector's numbers arrive 2 s late).
func (s *store) runHistory() {
	last := 0.0
	for range time.Tick(time.Second) {
		e := math.Floor((unix(time.Now())-2)/2) * 2
		if e <= last {
			continue
		}
		last = e
		st := e - 2
		mb := func(r *ring) []string {
			a, b, ok := r.mean(st, e)
			if !ok {
				return []string{"", ""}
			}
			return []string{fmt.Sprintf("%.3f", a/1e6), fmt.Sprintf("%.3f", b/1e6)}
		}
		s.mu.Lock()
		if !s.udpOK {
			s.mu.Unlock()
			continue
		}
		row := append([]string{time.Unix(int64(e), 0).Format("2006-01-02T15:04:05")}, mb(s.nic)...)
		for _, g := range groups {
			row = append(row, mb(s.groups[g.name])...)
		}
		if r, h, ok := s.lat.mean(st, e); ok {
			f := func(v float64) string {
				if math.IsNaN(v) {
					return ""
				}
				return fmt.Sprintf("%.0f", v)
			}
			row = append(row, f(r), f(h))
		} else {
			row = append(row, "", "")
		}
		s.mu.Unlock()
		os.MkdirAll(histDir(), 0o755)
		path := filepath.Join(histDir(), time.Unix(int64(e), 0).Format("20060102")+".csv")
		_, err := os.Stat(path)
		f, ferr := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if ferr != nil {
			continue
		}
		if err != nil {
			fmt.Fprintln(f, strings.Join(histCols(), ","))
		}
		fmt.Fprintln(f, strings.Join(row, ","))
		f.Close()
	}
}

// loadHistory fills the rings with the last hour from the log; prune also removes files older than 30 days (a -shot run
// shares the live window's folder and deletes nothing).
func (s *store) loadHistory(prune bool) {
	ents, _ := os.ReadDir(histDir())
	for _, e := range ents {
		if inf, err := e.Info(); prune && err == nil && strings.HasSuffix(e.Name(), ".csv") && time.Since(inf.ModTime()) > 30*24*time.Hour {
			os.Remove(filepath.Join(histDir(), e.Name()))
		}
	}
	since := unix(time.Now()) - histSec
	seen := map[string]bool{}
	for _, day := range []time.Time{time.Unix(int64(since), 0), time.Now()} {
		path := filepath.Join(histDir(), day.Format("20060102")+".csv")
		if seen[path] {
			continue
		}
		seen[path] = true
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		if !sc.Scan() {
			f.Close()
			continue
		}
		head := strings.Split(sc.Text(), ",")
		ix := map[string]int{}
		for i, c := range head {
			ix[c] = i
		}
		num := func(r []string, k string) (float64, bool) {
			i, ok := ix[k]
			if !ok || i >= len(r) || r[i] == "" {
				return 0, false
			}
			v, err := strconv.ParseFloat(r[i], 64)
			return v, err == nil
		}
		s.mu.Lock()
		for sc.Scan() {
			r := strings.Split(sc.Text(), ",")
			if len(r) != len(head) {
				continue
			}
			tm, err := time.ParseInLocation("2006-01-02T15:04:05", r[0], time.Local)
			if err != nil || unix(tm) < since {
				continue
			}
			t := unix(tm)
			if u, ok := num(r, "wifi_up"); ok {
				d, _ := num(r, "wifi_down")
				s.nic.add(t, u*1e6, d*1e6)
			}
			for _, g := range groups {
				if u, ok := num(r, g.slug+"_up"); ok {
					d, _ := num(r, g.slug+"_down")
					s.groups[g.name].add(t, u*1e6, d*1e6)
				}
			}
			rm, okr := num(r, "router_ms")
			hm, okh := num(r, "ping2_ms")
			if !okr {
				rm = math.NaN()
			}
			if !okh {
				hm = math.NaN()
			}
			s.lat.add(t, rm, hm)
		}
		s.mu.Unlock()
		f.Close()
	}
}

func unix(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
