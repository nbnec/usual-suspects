package main

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"image/color"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// legacyColours are the window's pre-palette-v2 constants; every view takes theme tokens instead.
var legacyColours = map[string]bool{"cBg": true, "cPanel": true, "cFg": true, "cDim": true, "cGrid": true, "cZero": true,
	"cAmber": true, "cRouter": true, "cSrv": true, "cGood": true, "cBar": true, "cWarn": true, "cHilite": true, "cWhite": true,
	"cOther": true, "hexc": true}

// TestChartsUseNoLegacyColours: no non-test file of the window names a legacy colour constant, calls hexc or holds a
// "#rrggbb" literal.
func TestChartsUseNoLegacyColours(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) < 20 {
		t.Fatalf("glob: %v, %d files", err, len(files))
	}
	hexLit := regexp.MustCompile(`^"#[0-9a-fA-F]{6}"$`)
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				if legacyColours[n.Name] {
					t.Errorf("%s uses legacy colour %s", file, n.Name)
				}
			case *ast.BasicLit:
				if n.Kind == token.STRING && hexLit.MatchString(n.Value) {
					t.Errorf("%s holds the colour literal %s", file, n.Value)
				}
			}
			return true
		})
	}
}

// TestStatusHasIcon: every status text the views build on demo and crafted data, in Warn or Crit, starts with an icon
// (▲ for a warning, ◆ for an error), after a "   ·   " separator; live states carry ● in OK.
func TestStatusHasIcon(t *testing.T) {
	bare := func(s string) string { return strings.TrimLeft(s, " ·") }
	seen := map[string]int{} // per level: one shared total would let one level carry the other
	bad := func(where, s string, col color.NRGBA) {
		if col != darkTok.Warn && col != darkTok.Crit {
			return
		}
		seen[map[color.NRGBA]string{darkTok.Warn: "warn", darkTok.Crit: "crit"}[col]]++
		s = bare(s)
		if col == darkTok.Warn && !strings.HasPrefix(s, "▲ ") || col == darkTok.Crit && !strings.HasPrefix(s, "◆ ") {
			t.Errorf("%s: %q is in a status colour without its icon", where, s)
		}
	}
	checked := 0
	colSink = func(s string, col color.NRGBA) {
		checked++
		bad("drawn", s, col)
	}
	t.Cleanup(func() { colSink = nil })

	// header items, every branch
	failed := serverEvent{Kind: "probe-error", Text: "limits: failed: SetInformationJobObject: Access is denied."}
	start := serverEvent{Kind: "collector-start", Text: "x"}
	views := []ServerView{
		{State: "live", AgeSec: 1, Frames: []serverFrame{{T: 1, Events: []serverEvent{start, failed}}, {T: 2, Win: &serverWin{GPUState: "nvml: stuck since 10:00"}}}},
		{State: "collector down since 15:04", AgeSec: math.NaN(), LastErr: "boom"},
		{State: "no key: x missing", AgeSec: 3, LastErr: "boom", Frames: []serverFrame{{T: 5, Self: serverSelf{Paused: true}}}},
	}
	for _, v := range views {
		for _, host := range []string{tabRemote, tabLocal} {
			for _, it := range headerItems(host, v, "0.4 %", false) {
				checked++
				bad(host+" header", it.text, it.col)
			}
		}
	}
	for _, it := range headerItems(tabLocal, views[0], "0.4 %", false) {
		if it.text == "● " && it.col != darkTok.OK {
			t.Errorf("the live dot is %v, want OK", it.col)
		}
	}
	// battery and throttling
	point := func(name string) (float64, bool) {
		return map[string]float64{"battery.rate_mw": -9000, "battery.capacity_mwh": 20000, "battery.full_mwh": 40000}[name], true
	}
	bi := batteryItem(point)
	bad("battery", bi.text, bi.col)
	bi = batteryItem(func(string) (float64, bool) { return 0, false })
	bad("battery", bi.text, bi.col)
	s := &srvTab{cfg: &settings{}, data: &serverData{Series: map[string]*seriesCol{"thermal.a.passive": {}}, Now: map[string]float64{"thermal.a.passive": 50, "win.on_ac": 0}}}
	hot := tempItems(s)
	if i := slices.IndexFunc(hot, func(it hdrItem) bool { return strings.Contains(it.text, "throttling: yes") }); i < 0 {
		t.Fatalf("no throttling item in %+v", hot)
	}
	for _, it := range hot {
		bad("temps", it.text, it.col)
	}
	// the flag line
	for _, f := range flagLine([]redFlag{{ID: "a", Level: flagCrit, What: "x"}, {ID: "b", Level: flagWarn, What: "y"}, {ID: "c", Level: flagInfo, What: "z"}}) {
		bad("flag line", f.s, f.col)
		if strings.Contains(f.s, "z") {
			seen["info"]++
		}
		if strings.Contains(f.s, "■") {
			t.Errorf("flag span %q keeps the old square", f.s)
		}
	}

	// refusal lines: a protected process, and an elevated retry
	for _, c := range []struct {
		pid   int
		name  string
		start uint64
	}{{300, "csrss.exe", 4000}, {200, "examplesvc.exe", 3000}} {
		f := newFake()
		f.procs[c.pid] = &fakeProc{start: c.start, ppid: 1, name: c.name, protErr: errors.New("OpenProcess: Access is denied.")}
		u, _ := actUI(t, ServerView{}, f)
		actReady(t, u, fakeRow(f, c.pid))
	}
	if checked < 20 {
		t.Errorf("%d status colours checked", checked)
	}
	for _, lv := range []string{"info", "warn", "crit"} {
		if seen[lv] == 0 {
			t.Errorf("no %s item was checked", lv)
		}
	}
}

// TestDataSeriesNotStatus: no series, layer or value in any chart legend is drawn in Warn, Crit or OK (status colours
// never colour data). A series entry starts with a mark; a legend note has none and may be a status.
func TestDataSeriesNotStatus(t *testing.T) {
	now := time.Now().Unix()
	series := 0
	check := func(name string, s *srvTab) {
		for _, d := range s.drawn {
			for i, txt := range d.legend {
				if !strings.HasPrefix(txt, "■ ") && !strings.HasPrefix(txt, "— ") && !strings.HasPrefix(txt, "· ") {
					continue
				}
				series++
				if c := d.cols[i]; c == darkTok.Warn || c == darkTok.Crit || c == darkTok.OK {
					t.Errorf("%s: %q is drawn in a status colour", name, txt)
				}
			}
		}
	}
	u, s := remoteViewUI(t, demoView(now, 3600, 1), lvOverview)
	drawFrames(u, 2)
	check("server overview", s)
	for view := range viewSlots {
		u, s := lapUI(t, localDemoView(now, 3600, 1), view)
		drawFrames(u, 2)
		check(viewNames[view], s)
	}
	if series < 40 { // views without charts (processes, events) add none
		t.Errorf("%d series entries checked, want many more", series)
	}
}

// TestStackLayersAvoidLineColours: a layer whose colour is a line's series colour moves to a free slot, the same way on
// every call; layers that do not clash keep theirs; and no stack in the demo views shares a colour with a line over it.
func TestStackLayersAvoidLineColours(t *testing.T) {
	lay := func(i ...int) (l []Layer) {
		for k, x := range i {
			l = append(l, Layer{Name: string(rune('a' + k)), Colour: darkTok.Series[x]})
		}
		return
	}
	in := lay(3, 1, 0)
	got := avoidColours(in, []color.NRGBA{darkTok.Series[3]})
	if got[0].Colour == darkTok.Series[3] || got[1].Colour != darkTok.Series[1] || got[2].Colour != darkTok.Series[0] {
		t.Errorf("layer colours %v: the layer on the line's colour must move, the others stay", got)
	}
	again := avoidColours(in, []color.NRGBA{darkTok.Series[3]})
	if !slices.EqualFunc(got, again, func(a, b Layer) bool { return a.Colour == b.Colour }) || in[0].Colour != darkTok.Series[3] {
		t.Error("recolouring must be stable and leave its input alone")
	}
	seen := map[color.NRGBA]bool{}
	for _, l := range got {
		if seen[l.Colour] {
			t.Errorf("colour %v used twice", l.Colour)
		}
		seen[l.Colour] = true
	}
	now := time.Now().Unix()
	var skipped []string
	for view := range viewSlots {
		u, s := lapUI(t, localDemoView(now, 3600, 1), view)
		drawFrames(u, 2)
		for _, d := range s.drawn {
			layerCols, lineCols := map[color.NRGBA]string{}, map[color.NRGBA]string{}
			for i, txt := range d.legend {
				switch {
				case strings.HasPrefix(txt, "■ "):
					layerCols[d.cols[i]] = txt
				case strings.HasPrefix(txt, "— "):
					lineCols[d.cols[i]] = txt
				}
			}
			inSeries := func(m map[color.NRGBA]string) (n int) { // Text, Other and dimmed colours are outside the pool
				for c := range m {
					if slices.Contains(darkTok.Series[:], c) {
						n++
					}
				}
				return
			}
			if inSeries(layerCols)+inSeries(lineCols) > len(darkTok.Series) { // no free slot left: the clash cannot be avoided
				skipped = append(skipped, viewNames[view]+": "+d.legend[0])
				continue
			}
			for c, ln := range lineCols {
				if lay, ok := layerCols[c]; ok && slices.Contains(darkTok.Series[:], c) {
					t.Errorf("%s: line %q shares a colour with layer %q", viewNames[view], ln, lay)
				}
			}
		}
	}
	for _, sk := range skipped {
		if strings.Contains(sk, "GPU by process") {
			t.Errorf("%s has more layers and lines than series; the overview GPU chart must fit", sk)
		}
	}
	t.Logf("skipped (over capacity): %q", skipped)
}

// hslSat is the HSL saturation of c (0 for a pure grey).
func hslSat(c color.NRGBA) float64 {
	r, g, b := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	mx, mn := math.Max(r, math.Max(g, b)), math.Min(r, math.Min(g, b))
	if mx == mn {
		return 0
	}
	return (mx - mn) / (1 - math.Abs(mx+mn-1))
}

// TestDataLinesViolet: white, grey and the text tiers never colour data (light grey and white are
// reserved for alerts). Every series, layer and line entry drawn on demo data, and every Network pair series, is a
// tinted colour (saturation >= 0.1) that is neither a text tier nor a status colour.
func TestDataLinesViolet(t *testing.T) {
	banned := map[color.NRGBA]string{darkTok.Text1: "Text1", darkTok.Text2: "Text2", darkTok.Text3: "Text3",
		darkTok.Warn: "Warn", darkTok.Crit: "Crit", darkTok.OK: "OK"}
	n := 0
	check := func(where, what string, c color.NRGBA) {
		n++
		if b, ok := banned[c]; ok {
			t.Errorf("%s: %q is drawn in %s", where, what, b)
		} else if hslSat(c) < 0.1 {
			t.Errorf("%s: %q is drawn in the neutral %v", where, what, c)
		}
	}
	walk := func(name string, s *srvTab) {
		for _, d := range s.drawn {
			for i, txt := range d.legend {
				if strings.HasPrefix(txt, "■ ") || strings.HasPrefix(txt, "— ") || strings.HasPrefix(txt, "· ") && !strings.HasPrefix(txt, "· per process") {
					check(name, txt, d.cols[i])
				}
			}
		}
	}
	now := time.Now().Unix()
	u, s := remoteViewUI(t, demoView(now, 3600, 1), lvOverview)
	drawFrames(u, 2)
	walk("server overview", s)
	for view := range viewSlots {
		u, s := lapUI(t, localDemoView(now, 3600, 1), view)
		drawFrames(u, 2)
		walk(viewNames[view], s)
	}
	for _, pc := range append(slices.Clone(trafficPairs), mediaPairs...) {
		for _, se := range pc.series {
			check("Network "+pc.title, se.label, se.col())
		}
	}
	if n < 60 {
		t.Errorf("%d data colours checked, want many more", n)
	}
}
