// Usual Suspects window, Go version.
// Same graphs, tables, names and history log as the earlier version, drawn with Gio (pure Go, Direct3D).
// Only one of the two windows can run at a time: both listen on the collector's UDP port and write the same history files.
//
//	usualsuspects.exe                    open the window (maximized on the monitor named by -panel or settings.monitor; else the primary)
//	usualsuspects.exe -shot out.png -after 20   render one frame offscreen after collecting for N s, save it, exit
//	usualsuspects.exe -shot out.png -tab remote  the same for the remote tab (the configured server over ssh, see remoteclient.go)
//	usualsuspects.exe -shot out.png -tab remote -range 604800   ... at a remote range in seconds (default: the saved one)
//	usualsuspects.exe -shot out.png -tab network -view media   the Network tab's Media pipeline sub-tab (default: traffic; media needs pipeline_dir)
//	usualsuspects.exe -shot out.png -tab local  the local tab (daybook's socket, see remoteclient.go)
//	usualsuspects.exe -shot out.png -tab local -view gpu   ... in its GPU view (overview, gpu or cpu); -demo: synthetic data
//	usualsuspects.exe -shot out.png -tab settings  the Settings tab
//	... -frames N -every S    with -shot: N frames S seconds apart (S >= 0.1) from one process -> out-01.png ... out-NN.png, plus out-diff.txt
//	... -zoom 7500,7200       with -shot: zoom on the span from 7500 s to 7200 s before now, once the stream is live
//	... -scale 1.5            with -shot (hidden): render at 150 % (px per dp and sp); the shot stays 1920x1048 px
//	... -crop x0,y0,x1,y1     with -shot: save only that rectangle, 1:1; coordinates are in the shot's 1920x1048 space (PxPerDp 1), NOT the live window's pixels
//	(out-diff.txt: per consecutive pair, the share of changed pixels in the crop, excluding its rightmost 2 % = the newest bin)
//	tools\capture-window.ps1 -Out w.png [-Frames N -Every S]   capture the running window itself (PrintWindow)
//	usualsuspects.exe -act     -kind ... -result ...   the elevated helper, started by the window through UAC (elevate_windows.go)
//	usualsuspects.exe -toast-test   show one test Windows toast and the result in a message box, then exit (toast_windows.go)
//
// Settings (history length, column widths, sort order, tab): %LOCALAPPDATA%\usualsuspects\settings.json
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gioui.org/app"
	"gioui.org/gpu/headless"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget/material"
	"gioui.org/x/explorer"

	"usualsuspects/ui/theme"
)

type tableSettings struct {
	Widths []int `json:"widths"`
	SortBy int   `json:"sort_by"`
	Asc    bool  `json:"asc"`
}

type settings struct {
	WindowSec     float64                  `json:"window_sec"`
	Tables        map[string]tableSettings `json:"tables"`
	Tab           string                   `json:"tab"`
	RemoteRange   int64                    `json:"remote_range"`
	LocalRange    int64                    `json:"local_range"`
	ChartLines    map[string]bool          `json:"chart_lines"`         // chart mode key -> drawn as lines instead of a stack
	Notes         []rangeNote              `json:"notes"`               // at most 200, pruned past 35 days at load
	Proc          procSettings             `json:"proc"`                // the process table (procview.go)
	PowerView     *bool                    `json:"power_view"`          // on-battery shading and the battery line; nil: on
	PipelineDir   string                   `json:"pipeline_dir"`        // the media-upload pipeline folder; empty (the default): the pipeline view and its reads are off
	NetView       string                   `json:"net_view"`            // the Network tab's sub-tab: "media" (needs pipeline_dir), anything else: traffic
	Net           netSettings              `json:"net"`                 // adapter, router and second ping target; empty fields are detected or off
	Flags         flagSettings             `json:"flags,omitzero"`      // red-flag thresholds, switches and notification choices (flags.go)
	Remote        remoteSettings           `json:"remote,omitzero"`     // the remote host: no name and address, no tab for it (remotesettings.go)
	AlertName     string                   `json:"alert_name,omitzero"` // this computer's name in alert titles; empty: its Windows name
	Monitor       string                   `json:"monitor,omitzero"`    // the monitor to open on: its device ID or friendly name; empty: Windows' primary monitor (monitors.go)
	AlertsDir     string                   `json:"alerts_dir"`          // the alert drop folder for local flag notifications; empty (the default): off
	OSNotify      bool                     `json:"os_notify,omitzero"`  // also show a Windows notification per local flag alert while the window runs; off by default
	ActionLogDays int                      `json:"action_log_days"`     // days the action log keeps; 0 or less: 30
	// The Display panel's settings (display.go); "" or nil is the default, validDisplay resets a bad value to it.
	Font         string  `json:"font,omitzero"`          // a theme.Family name; "": IBM Plex Sans
	Weight       string  `json:"weight,omitzero"`        // "regular" or "light"
	TextSize     int     `json:"text_size,omitzero"`     // percent: 90, 100, 110 or 125; 0: 100
	MenuFont     string  `json:"menu_font,omitzero"`     // Display › Interface: a theme.Family name; "": the same as Font
	MenuWeight   string  `json:"menu_weight,omitzero"`   // "regular" or "light"; "": the same as Weight
	MenuSize     int     `json:"menu_size,omitzero"`     // Interface text in sp (body text; the rest scales with it): 11-14, not scaled by TextSize; 0: as the text
	Lines        string  `json:"lines,omitzero"`         // chart line weight, "thin" (the default) or "normal"
	NamedLayers  *int    `json:"named_layers,omitzero"`  // named layers per stack, 1-8; nil: 6 (an old "layers" key is ignored)
	Stacks       string  `json:"stacks,omitzero"`        // "stack" or "lines": the mode of a chart with no own ChartLines entry
	Crosshair    *bool   `json:"crosshair,omitzero"`     // the time cursor on every chart; nil: on
	Units        string  `json:"units,omitzero"`         // memory units, "GiB" or "GB"
	Clock        string  `json:"clock,omitzero"`         // "24h" or "12h"
	ReduceMotion *string `json:"reduce_motion,omitzero"` // "on" or "off"; nil or "": follow Windows' animation switch
	SmoothScroll bool    `json:"smooth_scroll,omitzero"` // Display › Smooth scrolling: move the picture by whole pixels between slot edges; off by default
	// The events panel on the host tabs (sidepanel.go).
	SidePanelDp        int    `json:"side_panel_dp,omitzero"`        // its width in dp; 0: 300, clamped at use
	SidePanelCollapsed bool   `json:"side_panel_collapsed,omitzero"` // folded to a 34-dp strip
	Backdrop           string `json:"backdrop,omitzero"`             // read only: the pre-Glass setting; loadSettings moves "solid" to Glass and clears it
	Glass              string `json:"glass,omitzero"`                // "" Panels (backdrop.go), "solid", "chrome" (top bars only) or "whole"
	HardEdges          bool   `json:"hard_edges,omitzero"`           // Soft edges off; the zero value keeps them on
	// Web search (search.go): the engine ("" is "ddg"), the SearXNG address or custom template, the approved templates.
	Search    string   `json:"search,omitzero"`
	SearchURL string   `json:"search_url,omitzero"`
	SearchOK  []string `json:"search_ok,omitzero"`
	Protected []string `json:"protected,omitzero"` // Settings › Actions: programs whose End dialog shows live activity; empty by default
	dirty     bool
	mu        sync.Mutex
	saveMu    sync.Mutex // marshal and write as one step: an older snapshot never lands after a newer one
	noSave    bool       // a -shot run, or the file could not be read or moved aside: never overwrite it
	unread    bool       // the file exists but could not be read or decoded: the values are defaults, not the user's
}

var settingsReadOnly bool // a -shot run: never rename or write the live settings file

func settingsPath() string { return filepath.Join(os.Getenv("LOCALAPPDATA"), LocalDir, SettingsFile) }

func loadSettings() *settings {
	s := &settings{WindowSec: 900, Tables: map[string]tableSettings{}}
	var notes []string
	if b, err := os.ReadFile(settingsPath()); err == nil {
		b, notes = keepStrings(b, "search_ok")
		var pn []string
		b, pn = keepStrings(b, "protected")
		notes = append(notes, pn...)
		err := json.Unmarshal(b, s)
		var te *json.UnmarshalTypeError
		for errors.As(err, &te) && te.Field != "" { // a wrong-typed value: drop it alone and decode the rest again
			fmt.Fprintf(os.Stderr, "settings: %s is a %s, not a %v; using its default\n", te.Field, te.Value, te.Type)
			nb, ok := dropKey(b, te.Field)
			if !ok { // a path with a dotted map key: keep what decoded
				err = nil
				break
			}
			b, *s = nb, settings{}
			err = json.Unmarshal(b, s)
		}
		if err != nil { // torn or corrupt: keep it as .bad (one copy), start from defaults
			*s = settings{WindowSec: 900, unread: true}
			what := "left in place (read-only run)"
			if !settingsReadOnly {
				if e := os.Rename(settingsPath(), settingsPath()+".bad"); e != nil {
					s.noSave, what = true, fmt.Sprintf("not moved to .bad (%v), not saving", e)
				} else {
					what = "moved to .bad"
				}
			}
			fmt.Fprintf(os.Stderr, "settings: %s unreadable (%v); %s, using defaults\n", settingsPath(), err, what)
		}
	} else if !errors.Is(err, fs.ErrNotExist) { // held by AV or a backup, or an I/O error: the file may be good
		s.noSave, s.unread = true, true
		fmt.Fprintf(os.Stderr, "settings: %s unreadable (%v); using defaults, not saving\n", settingsPath(), err)
	}
	s.noSave = s.noSave || settingsReadOnly
	if !settingsReadOnly { // temp files of saves cut off by a kill: unique names are never reused, so they would pile up
		old, _ := filepath.Glob(filepath.Join(filepath.Dir(settingsPath()), "settings-*.tmp"))
		for _, f := range old {
			os.Remove(f)
		}
	}
	if s.WindowSec == 0 {
		s.WindowSec = 900
	}
	if s.Tables == nil {
		s.Tables = map[string]tableSettings{}
	}
	s.pruneNotes(time.Now().Unix())
	if s.Backdrop == glassSolid && s.Glass == "" { // the old Backdrop "Solid colour"; an explicit glass key wins
		s.Glass = glassSolid
	}
	s.Backdrop = "" // read, never written again
	var fn []string
	s.Flags, fn = validFlagSettings(s.Flags)
	for _, n := range slices.Concat(notes, fn, validDisplay(s), validSearch(s), validNames(s)) {
		fmt.Fprintln(os.Stderr, "settings: "+n)
	}
	return s
}

// dropKey removes the value at a dotted path (json.UnmarshalTypeError.Field) from the JSON object b; false when the path
// does not resolve. UseNumber keeps integers exact through the round trip.
func dropKey(b []byte, path string) ([]byte, bool) {
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if d.Decode(&m) != nil {
		return nil, false
	}
	keys := strings.Split(path, ".")
	cur := m
	for _, k := range keys[:len(keys)-1] {
		if cur, _ = cur[k].(map[string]any); cur == nil {
			return nil, false
		}
	}
	last := keys[len(keys)-1]
	if _, ok := cur[last]; !ok {
		return nil, false
	}
	delete(cur, last)
	out, err := json.Marshal(m)
	return out, err == nil
}

func (s *settings) powerView() bool { return s.PowerView == nil || *s.PowerView }

// set changes fields under mu (the saver goroutine marshals under mu) and marks the file for writing.
func (s *settings) set(f func(*settings)) {
	s.mu.Lock()
	f(s)
	s.dirty = true
	s.mu.Unlock()
}

func (s *settings) saveIfDirty() {
	s.mu.Lock()
	d := s.dirty
	s.mu.Unlock()
	if d {
		s.save()
	}
}

// save writes a temporary file and renames it over the old one, so a kill mid-write leaves the old file whole.
func (s *settings) save() {
	if s.noSave {
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	b, _ := json.MarshalIndent(s, "", "  ")
	s.dirty = false
	s.mu.Unlock()
	if writeAtomic(settingsPath(), b) != nil {
		s.set(func(*settings) {}) // dirty again: the saver retries in 2 s
	}
}

// writeAtomic writes a unique temporary file (two instances cannot interleave), syncs it and renames it over p.
func writeAtomic(p string, b []byte) error {
	os.MkdirAll(filepath.Dir(p), 0o755)
	f, err := os.CreateTemp(filepath.Dir(p), "settings-*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), p)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func newUI(st *store) *ui {
	s := loadSettings() // first: the font settings choose the shaper
	th := material.NewTheme()
	th.Shaper, th.Face = theme.Shaper(s.face())
	th.Palette.Fg = darkTok.Text1
	th.Palette.Bg = darkTok.Bg
	th.Palette.ContrastBg = darkTok.Violet
	srv := s.Remote
	if srv == (remoteSettings{}) && testRemoteDefault != nil {
		srv = *testRemoteDefault
	}
	remoteCfg = resolveRemote(srv)
	mth := *th // the menus: th's palette; menuTheme gives them their own shaper when their face differs
	menuTheme(s, th, &mth, [2]string{})
	tok := theme.Dark()
	u := &ui{th: th, mth: &mth, tok: tok, text3: tok.Text3, st: st, windowSec: s.WindowSec, settings: s, tab: tabNetwork, hosts: []*hostTab{
		{tab: newSrvTab(s.RemoteRange), client: newRemoteClient(), name: tabRemote, bands: bandNames},
		{tab: newLocalSrvTab(s.LocalRange), client: newLocalClient(), name: tabLocal, bands: localBandNames},
	}}
	u.rebuildShort()
	u.notify = newNotifier(s.AlertsDir, writeAlert)
	u.notify.name = s.AlertName
	u.notify.setOS(s.OSNotify)
	for _, h := range u.hosts {
		h.client.clock = func() string { s.mu.Lock(); defer s.mu.Unlock(); return clockLayout(s.Clock, false) }
	}
	logDays.Store(int64(s.ActionLogDays))
	u.cur, u.sv, u.srv = u.hosts[0], u.hosts[0].tab, u.hosts[0].client
	if s.Tab == tabLocal || s.Tab == tabRemote && remoteCfg.ok() {
		u.tab = s.Tab
	}
	// Defaults: queue in run order, programs by upload.
	u.queue = u.savedTable("queue", []string{"Job", "GB", "State"}, []int{105, 40, 80}, 2, true)
	u.programs = u.savedTable("programs", []string{"Program", "Group", "Up", "Down"}, []int{150, 120, 55, 55}, 2, false)
	return u
}

// savedTable is a table whose widths and sort order come from, and are saved to, the settings' tables entry name.
func (u *ui) savedTable(name string, titles []string, widths []int, sortBy int, asc bool) *table {
	s := u.settings
	t := newTable(name, titles, widths, sortBy, asc)
	if ts, ok := s.Tables[name]; ok && len(ts.Widths) == len(widths) {
		t.widths, t.sortBy, t.asc = ts.Widths, ts.SortBy, ts.Asc
	}
	t.onSave = func() {
		ts := tableSettings{Widths: append([]int(nil), t.widths...), SortBy: t.sortBy, Asc: t.asc}
		s.set(func(st *settings) { st.Tables[name] = ts })
	}
	return t
}

// Gio patch 2 (third_party/gioui.org/README.usualsuspects.md): every glyph on a whole pixel, in the window, its shots and tests.
func init() { text.WholePixelGlyphs.Store(true) }

// mainHWND is the window's HWND once the event loop has it (0 before): the UAC prompt's owner.
var mainHWND atomic.Uintptr

// liveMemLimit is the Go soft memory limit of the live window. Soft: the GC runs more often as the Go heap nears it, and
// the heap may still pass it (it never fails an allocation). The 8-h profile showed Go mapping ~2.2x its live
// heap (rebuild garbage plus GOGC headroom); hidden tabs now drop their built data, so 640 MiB leaves room above the live
// heap while capping that headroom. Not for -shot or the -act helper: short-lived.
const liveMemLimit = 640 << 20

var setMemoryLimit = debug.SetMemoryLimit // a var: tests check the call

// memLimitMaybe sets liveMemLimit unless a shot is taken.
func memLimitMaybe(shot bool) {
	if !shot {
		setMemoryLimit(liveMemLimit)
	}
}

// beforeLoad lets a file added to a build act in the live window before main reads or writes the per-user folder.
var beforeLoad []func()

func main() {
	if len(os.Args) > 1 && os.Args[1] == "-act" { // the elevated helper: no settings, history, listener or LOCALAPPDATA
		os.Exit(actMain(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "-toast-test" { // hidden: one test toast and a message box (toast_windows.go)
		os.Exit(toastTestMain())
	}
	shot := flag.String("shot", "", "render one frame to this PNG and exit")
	after := flag.Int("after", 20, "with -shot: seconds of data collection before rendering")
	panel := flag.String("panel", "", "open maximized on the monitor whose device ID or friendly name contains this (default: settings.monitor; empty: the primary monitor)")
	tab := flag.String("tab", "", "with -shot: network, remote, local or settings (default: the saved tab)")
	rng := flag.Int64("range", 0, "with -shot: the remote and this computer's range in seconds (300 ... 2592000; this computer up to 604800)")
	frames := flag.Int("frames", 1, "with -shot: number of frames (out-01.png ...)")
	every := flag.Float64("every", 1, "with -shot -frames: seconds between frames (>= 0.1)")
	crop := flag.String("crop", "", "with -shot: save only x0,y0,x1,y1 (1920x1048 shot space)")
	zoomArg := flag.String("zoom", "", "with -shot: from_ago,to_ago, seconds before now")
	lview := flag.String("view", "", "Network tab: traffic or media; This computer view: overview, gpu, cpu, memory, waiting, disk, processes or events (the remote: overview, processes, events or commands)")
	demo := false // hidden -demo: synthetic remote and local data (demo.go)
	if i := slices.Index(os.Args, "-demo"); i > 0 {
		demo, os.Args = true, slices.Delete(os.Args, i, i+1)
	}
	memstats := false // hidden -memstats: print HeapAlloc after a GC once the shot is taken
	if i := slices.Index(os.Args, "-memstats"); i > 0 {
		memstats, os.Args = true, slices.Delete(os.Args, i, i+1)
	}
	memlog := false // hidden -memlog: a memory line a minute and a heap profile every 30 min (memlog.go); ignored with -shot
	if i := slices.Index(os.Args, "-memlog"); i > 0 {
		memlog, os.Args = true, slices.Delete(os.Args, i, i+1)
	}
	display := false // hidden -display: the Display panel open (at the start, on a host tab)
	if i := slices.Index(os.Args, "-display"); i > 0 {
		display, os.Args = true, slices.Delete(os.Args, i, i+1)
	}
	menu := false // hidden -menu row: with -shot on this computer's Processes view, the first row's menu open
	if i := slices.Index(os.Args, "-menu"); i > 0 && i+1 < len(os.Args) && os.Args[i+1] == "row" {
		menu, os.Args = true, slices.Delete(os.Args, i, i+2)
	}
	if i := slices.Index(os.Args, "-scale"); i > 0 && i+1 < len(os.Args) { // hidden -scale F: with -shot, px per dp and sp
		f, err := strconv.ParseFloat(os.Args[i+1], 32)
		if err != nil || !(f >= 0.5 && f <= 4) { // NaN fails every comparison
			os.Stderr.WriteString("-scale: want a number from 0.5 to 4 (1.25 is 125 %)\n")
			os.Exit(2)
		}
		shotScale, os.Args = float32(f), slices.Delete(os.Args, i, i+2)
	}
	notifyTest := false // hidden -notify-test (notify.go)
	if i := slices.Index(os.Args, "-notify-test"); i > 0 {
		notifyTest, os.Args = true, slices.Delete(os.Args, i, i+1)
	}
	flag.Parse()
	live := *shot == "" && !demo && !notifyTest
	if otherWindowRunning(!live) { // first: a second start touches no settings, key, shortcut, alert or port
		os.Exit(0)
	}
	if live {
		for _, f := range beforeLoad {
			f()
		}
	}
	settingsReadOnly = *shot != ""
	memLogMaybe(memlog, *shot != "")
	memLimitMaybe(*shot != "")

	st := newStore()
	u := newUI(st) // loads the settings first: the feeds below read settings.Net
	st.setNet(u.settings.Net)
	if demo && !remoteCfg.ok() { // the synthetic remote needs its tab
		remoteCfg = resolveRemote(remoteSettings{Name: "demo", Address: "192.0.2.1"})
	}
	if notifyTest { // hidden: one Warning alert through the real writer into alerts_dir, then exit
		if u.settings.AlertsDir == "" {
			os.Stderr.WriteString("notify-test: alerts_dir is not set in settings.json\n")
			os.Exit(1)
		}
		if err := notifyTestRun(u.settings.AlertsDir, u.settings.AlertName, time.Now()); err != nil {
			os.Stderr.WriteString("notify-test: " + err.Error() + "\n")
			os.Exit(1)
		}
		os.Exit(0)
	}
	if *shot != "" {
		u.notify = nil // a shot never notifies
	} else if err := pruneLog(int(logDays.Load()), time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "action log:", err)
	}
	st.startHistory(*shot != "")
	go st.runUDP()
	go st.runNIC()
	go st.runPing()
	go st.runHealth()
	if *shot == "" {
		go st.runHistory()
	}
	st.startPipeline(u.settings.PipelineDir) // empty: off, nothing under media-upload is read
	if *rng > 0 {
		u.hosts[0].tab, u.hosts[1].tab = newSrvTab(*rng), newLocalSrvTab(*rng)
		u.sv = u.hosts[0].tab
	}
	pickView(u.hosts[0].tab, u.hosts[1].tab, *lview)
	for _, h := range u.hosts {
		if demo {
			demoHost(h, wallNow().Unix())
		} else if h.name == tabLocal && *shot == "" { // -demo and -shot act on nothing
			h.tab.proc.act.ops, h.tab.proc.act.user = winOps{}, tokenUser()
			h.tab.proc.act.elevate = func(r actRequest) actResult { return runElevated(r, mainHWND.Load(), 60*time.Second) }
		}
	}
	go func() { // settings: write at most every 2 s
		for range time.Tick(2 * time.Second) {
			u.settings.saveIfDirty()
		}
	}()

	if !demo && *shot == "" {
		u.startLocalAtLaunch()
	}
	u.startToast(*shot != "", demo)
	if *shot != "" {
		switch *tab {
		case tabNetwork:
			u.tab = tabNetwork
			if v := strings.ToLower(*lview); v == "traffic" || v == "media" { // -view on the Network tab: its sub-tab
				u.settings.NetView = v
			}
		case tabRemote:
			if remoteCfg.ok() {
				u.tab = tabRemote
			}
		case tabLocal, tabSettings:
			u.tab = *tab
		case "":
		default:
			os.Stderr.WriteString("-tab: unknown tab " + *tab + " (network, remote, local or settings); using the saved tab\n")
		}
		var shown *hostTab
		for _, h := range u.hosts { // the same Start the first layout makes, so the shot shows the state after N s
			if h.name == u.tab {
				shown = h
				if !demo {
					h.client.Start(h.tab.rangeSec, h.tab.step(1920-8-sidePanelDp-64))
				}
			}
		}
		size := image.Pt(1920, 1048)
		cr, err := parseCrop(*crop, size)
		if err == nil && (*frames < 1 || *every < 0.1) {
			err = errors.New("-frames must be >= 1 and -every >= 0.1")
		}
		var fromAgo, toAgo int64
		if err == nil && *zoomArg != "" {
			fromAgo, toAgo, err = parseZoom(*zoomArg)
		}
		if err != nil {
			os.Stderr.WriteString("shot: " + err.Error() + "\n")
			os.Exit(1)
		}
		until := time.Now().Add(time.Duration(*after) * time.Second)
		go func() { // the flag line needs its evaluations, as in the running window
			for range time.Tick(time.Second) {
				u.evalFlags(time.Now().Unix())
			}
		}()
		if display {
			u.openDisplay()
			var ops op.Ops
			u.layout(shotContext(&ops, size)) // the panel sits under the header, measured by this first layout
		}
		if shown != nil && shown.tab.lview == lvProcs { // the process list polls from the view's first layout
			var ops op.Ops
			u.layout(shotContext(&ops, size))
		}
		if *zoomArg != "" && shown != nil {
			shotZoom(u, shown, size, fromAgo, toAgo, until)
		}
		time.Sleep(time.Until(until))
		if menu && shown != nil {
			var ops op.Ops
			u.layout(shotContext(&ops, size)) // the rows are built by a layout
			u.openRowMenuShot()
			u.layout(shotContext(&ops, size))
		}
		if err := runShots(u, *shot, size, cr, *frames, time.Duration(*every*float64(time.Second))); err != nil {
			os.Stderr.WriteString("shot: " + err.Error() + "\n")
			os.Exit(1)
		}
		if memstats {
			runtime.GC()
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			fmt.Printf("HeapAlloc %d\n", ms.HeapAlloc)
		}
		os.Exit(0)
	}

	go func() {
		w := new(app.Window)
		w.Option(app.Title(WindowTitle), app.Size(unit.Dp(1600), unit.Dp(1000)))
		u.invalidate = w.Invalidate
		u.pollBackdrop()                // the system's state before the first frame
		go u.runBackdropPoll()          // then every 5 s; a frame only on a change
		expl := explorer.NewExplorer(w) // the folder picker; it needs the window's events for its HWND (the dialog's owner)
		u.chooseFolder = expl.ChooseFolder
		go func() { // redraw cadence follows the history length (longer history moves fewer pixels per second)
			var flagAt, pruneAt time.Time
			for {
				if !demo && time.Since(flagAt) >= time.Second { // flags: once a second, both hosts
					flagAt = time.Now()
					u.evalFlags(flagAt.Unix())
					if flagAt.Sub(pruneAt) >= 24*time.Hour { // the action log: once a day (and at the start, above)
						pruneAt = flagAt
						go pruneLog(int(logDays.Load()), flagAt)
					}
				}
				time.Sleep(redrawDelay(u.windowSec, u.tab, u.scrollG.Load(), time.Now(), u.minimised.Load()))
				w.Invalidate()
			}
		}()
		var ops op.Ops
		placed := false
		for {
			ev := w.Event()
			expl.ListenEvents(ev)
			switch e := ev.(type) {
			case app.Win32ViewEvent:
				if e.HWND != 0 {
					mainHWND.Store(e.HWND)
				}
				if !placed && e.HWND != 0 {
					placed = true
					// Not inline: SetWindowPos waits for the window thread, which waits for this loop -> deadlock.
					mon := effectiveMonitor(*panel, u.settings) // read here: the settings belong to this loop
					go func(h uintptr) { setIcon(h); placeOnPanel(h, mon) }(e.HWND)
				}
			case app.DestroyEvent:
				mainHWND.Store(0) // osNotify refuses from here on
				for _, h := range u.hosts {
					h.client.Stop()
					h.tab.proc.det.clear()
				}
				u.settings.save()
				u.notify.drain(2 * time.Second) // a queued alert is written before the window goes
				osNoteClear()                   // no tray icon of a notification outlives the window
				os.Exit(0)
			case app.ConfigEvent:
				u.minimised.Store(e.Config.Mode == app.Minimized) // no faster smooth-scroll frames for a hidden window
			case app.FrameEvent:
				gtx := app.NewContext(&ops, e)
				u.layout(gtx)
				app.TransparentClear.Store(u.acrylic) // the patched Gio's clear follows this frame's fill
				e.Frame(gtx.Ops)
			}
		}
	}()
	app.Main()
}

// openDisplayAtStart opens the Display panel for the hidden -display flag, on a host tab only (the panel belongs to one).
// Its top is measured by the layout, so the first frame draws it at 0 and the next, at most 500 ms later, in place.
func (u *ui) openDisplayAtStart(on bool) {
	if on && (u.tab == tabLocal || u.tab == tabRemote) {
		u.openDisplay()
	}
}

// openRowMenuShot opens the menu of the current host's first process row, for the hidden -menu row and the goldens.
func (u *ui) openRowMenuShot() {
	p := &u.cur.tab.proc
	if i := slices.IndexFunc(p.views, func(v procRowView) bool { return v.ID != (procID{}) }); i >= 0 {
		u.openRowMenu(u.cur, p.views[i].ID, image.Pt(560, 640))
	}
}

// demoHost gives h the -demo data at now, with a crosshair and a selection to check their drawing.
func demoHost(h *hostTab, now int64) {
	sv := h.tab
	sv.demo = &ServerView{}
	if h.name == tabLocal {
		sv.setBands(localDemoBandBuckets(now), h.bands, nil)
		sv.proc.learnNames(demoProcs(true, now).Rows, map[string]string{}) // no fetch here; no real service names: goldens stay machine-free
		sv.proc.svc = map[string]string{}                                  // loaded: the demo Processes poll never calls the real svcNames
	} else {
		sv.setBands(demoBandBuckets(now), h.bands, nil)
	}
	sv.hoverX, sv.hoverY, sv.hoverChart = 1200, 130, chCPU // in the plot below the legend row at every scale: a hover label
	if sv.rangeSec <= 3600 {
		sv.selA, sv.selB = now-20*60, now-10*60
	} else {
		sv.pinT = now - 2*86400 - 5*3600 + 10
	}
}

// parseCrop returns the crop rectangle inside size; "" means the whole shot.
func parseCrop(s string, size image.Point) (image.Rectangle, error) {
	full := image.Rectangle{Max: size}
	if s == "" {
		return full, nil
	}
	var r image.Rectangle
	if n, err := fmt.Sscanf(strings.ReplaceAll(s, " ", ""), "%d,%d,%d,%d", &r.Min.X, &r.Min.Y, &r.Max.X, &r.Max.Y); err != nil || n != 4 {
		return full, fmt.Errorf("-crop %q: want x0,y0,x1,y1", s)
	}
	if r.Min.X < 0 || r.Min.Y < 0 || r.Max.X <= r.Min.X || r.Max.Y <= r.Min.Y || r.Max.X > size.X || r.Max.Y > size.Y {
		return full, fmt.Errorf("-crop %q: must be a non-empty rectangle inside %dx%d", s, size.X, size.Y)
	}
	return r, nil
}

// parseZoom reads -zoom: from_ago,to_ago, seconds before now, from the older end.
func parseZoom(s string) (fromAgo, toAgo int64, err error) {
	if n, e := fmt.Sscanf(strings.ReplaceAll(s, " ", ""), "%d,%d", &fromAgo, &toAgo); e != nil || n != 2 || toAgo < 0 || fromAgo <= toAgo {
		return 0, 0, fmt.Errorf("-zoom %q: want from_ago,to_ago in seconds before now, from_ago > to_ago >= 0", s)
	}
	return fromAgo, toAgo, nil
}

// shotZoom zooms h once its stream is live, which a fetch needs, and the tab has drawn once, which chooseZoom reads.
func shotZoom(u *ui, h *hostTab, size image.Point, fromAgo, toAgo int64, until time.Time) {
	for h.tab.demo == nil && h.client.Status().State != "live" && time.Now().Before(until) {
		time.Sleep(100 * time.Millisecond)
	}
	var ops op.Ops
	u.layout(shotContext(&ops, size))
	now := hostNow(h.client.Status())
	h.tab.zoomTo(h.client, now-fromAgo, now-toAgo, now)
}

// shotName: the path itself for one frame, else out-01.png ... (out-NN.png).
func shotName(path string, i, n int) string {
	if n <= 1 {
		return path
	}
	ext := filepath.Ext(path)
	return fmt.Sprintf("%s-%02d%s", strings.TrimSuffix(path, ext), i+1, ext)
}

// diffShare is the percentage of pixels of a and b (same size) that differ inside r, ignoring r's rightmost 2 %
// (the newest bin, still filling). The denominator is all of r, so 1 changed column of 100 reads 1.00.
func diffShare(a, b *image.RGBA, r image.Rectangle) float64 {
	end := r.Max.X - r.Dx()*2/100
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < end; x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				n++
			}
		}
	}
	return 100 * float64(n) / float64(r.Dx()*r.Dy())
}

// runShots renders n frames every d from one reused headless window and writes them (cropped) plus out-diff.txt.
func runShots(u *ui, path string, size image.Point, crop image.Rectangle, n int, d time.Duration) error {
	w, err := headless.NewWindow(size.X, size.Y)
	if err != nil {
		return err
	}
	defer w.Release()
	var prev *image.RGBA
	var diffs strings.Builder
	for i := 0; i < n; i++ {
		if i > 0 {
			time.Sleep(d)
		}
		img, err := renderShot(w, u, size)
		if err != nil {
			return err
		}
		if err := savePNG(shotName(path, i, n), img.SubImage(crop)); err != nil {
			return err
		}
		if prev != nil {
			fmt.Fprintf(&diffs, "%02d-%02d %.2f%%\n", i, i+1, diffShare(prev, img, crop))
		}
		prev = img
	}
	if n < 2 {
		return nil
	}
	return os.WriteFile(strings.TrimSuffix(path, filepath.Ext(path))+"-diff.txt", []byte(diffs.String()), 0o644)
}

// shotScale is a shot's px per dp and per sp (hidden -scale); the shot stays 1920x1048 px.
var shotScale float32 = 1

func shotContext(ops *op.Ops, size image.Point) layout.Context {
	return layout.Context{Ops: ops, Now: wallNow(), Metric: unit.Metric{PxPerDp: shotScale, PxPerSp: shotScale},
		Constraints: layout.Exact(size)}
}

func renderShot(w *headless.Window, u *ui, size image.Point) (*image.RGBA, error) {
	var ops op.Ops
	u.layout(shotContext(&ops, size)) // settles what a frame measures for the next (the chart gutter): the live window redraws
	ops.Reset()
	u.layout(shotContext(&ops, size))
	if err := w.Frame(&ops); err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rectangle{Max: size})
	return img, w.Screenshot(img)
}

func savePNG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}
