package main

import (
	"image"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"

	"usualsuspects/ui/chart"
)

// chartUI is this computer's Overview on v, drawn through a router.
func chartUI(t *testing.T, v ServerView) (*ui, *srvTab, *input.Router) {
	t.Helper()
	stubKeys(t)
	u, s := lapUI(t, v, lvOverview)
	r := new(input.Router)
	drawRouted(u, r)
	drawRouted(u, r)
	return u, s, r
}

// chartOrigin moves the pointer down the middle of the charts until it is over chart idx and returns the chart's
// top-left in window coordinates.
func chartOrigin(t *testing.T, u *ui, s *srvTab, r *input.Router, idx int) image.Point {
	t.Helper()
	for y := 0; y < 1048; y += 8 {
		at := image.Pt(900, y)
		r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(at.X), float32(at.Y))})
		drawRouted(u, r)
		if s.hoverChart == idx && s.hoverX >= 0 {
			return at.Sub(image.Pt(s.hoverX, s.hoverY))
		}
	}
	t.Fatalf("the pointer never reached chart %d", idx)
	return image.Point{}
}

// legendAt is the window point at the middle of chart idx's legend entry for name.
func legendAt(t *testing.T, u *ui, s *srvTab, r *input.Router, idx int, name string) image.Point {
	t.Helper()
	o := chartOrigin(t, u, s, r, idx)
	for _, l := range s.legend[idx] {
		if l.name == name {
			return o.Add(center(l.r))
		}
	}
	t.Fatalf("no legend entry %q in chart %d", name, idx)
	return image.Point{}
}

// openLegend right-clicks name's legend entry in chart idx; the legend menu must open.
func openLegend(t *testing.T, u *ui, s *srvTab, r *input.Router, idx int, name string) {
	t.Helper()
	rightClickAt(r, legendAt(t, u, s, r, idx, name))
	drawRouted(u, r)
	drawRouted(u, r)
	if !u.mn.open {
		t.Fatalf("no legend menu on %q", name)
	}
}

// firstLayer is chart idx's first process layer in its legend.
func firstLayer(t *testing.T, s *srvTab, idx int) string {
	t.Helper()
	for _, l := range s.legend[idx] {
		if l.kind == focusProc && strings.Contains(l.name, "/") {
			return l.name
		}
	}
	t.Fatalf("no process layer in chart %d", idx)
	return ""
}

// idleFrames fails when frames keep coming: the settling frames' wakeup is read first.
func idleFrames(t *testing.T, u *ui, r *input.Router, what string) {
	t.Helper()
	drawRouted(u, r)
	drawRouted(u, r)
	r.WakeupTime()
	for range 3 {
		drawRouted(u, r)
		if at, ok := r.WakeupTime(); ok {
			t.Fatalf("%s: a wakeup at %v", what, at)
		}
	}
}

// openPlot right-clicks chart idx's plot at (x, y), chart coordinates; the plot menu must open.
func openPlot(t *testing.T, u *ui, r *input.Router, o image.Point, x, y int) {
	t.Helper()
	rightClickAt(r, o.Add(image.Pt(x, y)))
	drawRouted(u, r)
	drawRouted(u, r)
	if !u.mn.open {
		t.Fatalf("no plot menu at (%d, %d)", x, y)
	}
}

// A right press in a plot opens its menu, headed by the pointer's time; it pins nothing by itself. One in the legend
// row's empty space does nothing; one on a legend entry opens the entry's menu.
func TestPlotRightClickOpensMenu(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	o := chartOrigin(t, u, s, r, ovLatency)
	x := s.axis.X1 - 40
	for _, l := range s.legend[ovLatency] {
		if image.Pt(x, 5).In(l.r) {
			t.Fatalf("(%d, 5) is on legend entry %q", x, l.name)
		}
	}
	rightClickAt(r, o.Add(image.Pt(x, 5))) // the legend row's empty space is no plot
	drawRouted(u, r)
	if s.pinT != 0 || u.mn.open {
		t.Fatalf("a right press in the legend row: pin %d, menu %v", s.pinT, u.mn.open)
	}
	s.selA, s.selB = s.axis.T0+10, s.axis.T0+20
	openPlot(t, u, r, o, x, 40)
	if s.pinT != 0 || s.selB != s.axis.T0+20 || s.sticky != "" {
		t.Fatalf("the press pinned %d, selection %d-%d, sticky %q", s.pinT, s.selA, s.selB, s.sticky)
	}
	if want := time.Unix(s.axis.T(x), 0).Format("15:04:05"); u.mn.header != want {
		t.Fatalf("header %q, want the pointer time %q", u.mn.header, want)
	}
	if got := labelsOf(u.mn.levels[0].items); len(got) == 0 || got[0] != "Pin here" || slices.Contains(got, "Unpin") {
		t.Fatalf("unpinned plot menu %q", got)
	}
	idleFrames(t, u, r, "plot menu open")
	u.mn.close()
	s.pinT = s.axis.T(x - 20)
	drawRouted(u, r)
	openPlot(t, u, r, o, x, 40)
	pickItem(t, u, r, "Unpin")
	if s.pinT != 0 {
		t.Fatalf("Unpin left pin %d", s.pinT)
	}
	openLegend(t, u, s, r, ovLatency, "win.disk.read_ms")
	if u.mn.header != "read" {
		t.Fatalf("header %q, want the entry's shown name", u.mn.header)
	}
}

// Pin here pins the pointer's moment and drops a selection; no highlight.
func TestPlotMenuPinHere(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	o := chartOrigin(t, u, s, r, ovLatency)
	x := s.axis.X1 - 40
	s.selA, s.selB = s.axis.T0+10, s.axis.T0+20
	openPlot(t, u, r, o, x, 40)
	pickItem(t, u, r, "Pin here")
	if s.pinT != s.axis.T(x) || s.selB != 0 || u.mn.open || s.sticky != "" {
		t.Fatalf("pin %d (want %d), selection %d-%d, menu %v, sticky %q", s.pinT, s.axis.T(x), s.selA, s.selB, u.mn.open, s.sticky)
	}
	// The Processes status explains the switch to [This range].
	t.Cleanup(s.proc.stopPoll)
	s.lview = lvProcs
	drawRouted(u, r)
	drawRouted(u, r)
	if want := "This range (pin) · At " + time.Unix(s.pinT, 0).Format("15:04:05") + " (pinned)"; !strings.HasPrefix(s.proc.status, want) || !strings.HasSuffix(s.proc.status, "Esc or Now: all processes") {
		t.Fatalf("Processes status %q, want %q", s.proc.status, want)
	}
}

// The layer under the pointer adds its legend menu as a submenu; with none under it (even with another layer
// pinned) there is none.
func TestPlotMenuEntryUnderPointer(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	layer := firstLayer(t, s, ovIO)
	o := chartOrigin(t, u, s, r, ovIO)
	x, y := pixelOf(t, s, ovIO, layer)
	shown := ""
	for _, l := range s.legend[ovIO] {
		if l.name == layer && l.entry != nil {
			shown = l.entry.name
		}
	}
	openPlot(t, u, r, o, x, y)
	sub := itemOf(t, u, shown)
	if sub.Label != shown || len(sub.Sub) == 0 {
		t.Fatalf("plot menu %q: want a %q submenu", labelsOf(u.mn.levels[0].items), shown)
	}
	want := []string{"Pin highlight", "Hide from this chart", "Show only this", showProcs, "Chart as lines", "Copy latest value"}
	if got := labelsOf(sub.Sub); !slices.Equal(got, want) {
		t.Fatalf("entry submenu %q, want the legend's %q", got, want)
	}
	u.mn.close()
	drawRouted(u, r)

	s.sticky, s.stickyKind = layer, focusProc // the highlight is not the pointer
	drawRouted(u, r)
	p := s.plot[ovIO]
	ex, ey := -1, -1
	for py := p.Min.Y; py < p.Max.Y && ex < 0; py++ {
		for px := p.Max.X - 1; px >= p.Min.X; px-- {
			if s.hit[ovIO](px, py) == "" {
				ex, ey = px, py
				break
			}
		}
	}
	if ex < 0 {
		t.Fatal("no empty pixel in the IO plot")
	}
	openPlot(t, u, r, o, ex, ey)
	if got := labelsOf(u.mn.levels[0].items); !slices.Equal(got, []string{"Pin here"}) {
		t.Fatalf("no layer under the pointer: items %q", got)
	}
}

// sideRowMenu right-clicks down the side panel until a row of kind opens its menu; it returns the row, the menu open.
func sideRowMenu(t *testing.T, u *ui, s *srvTab, r *input.Router, kind focusKind) int {
	t.Helper()
	i, _ := sideRowAt(t, u, s, r, kind)
	return i
}

// sideRowAt is sideRowMenu that also returns the window point pressed.
func sideRowAt(t *testing.T, u *ui, s *srvTab, r *input.Router, kind focusKind) (int, image.Point) {
	t.Helper()
	x := 1920 - sidePanelDp + 30
	for y := 0; y < 1048; y += 4 {
		rightClickAt(r, image.Pt(x, y))
		drawRouted(u, r)
		drawRouted(u, r)
		if u.mn.open {
			for i := range s.rowBtn {
				if u.mn.back == event.Tag(&s.rowBtn[i]) && s.rowKind[i] == kind {
					return i, image.Pt(x, y)
				}
			}
			u.mn.close()
			drawRouted(u, r)
		}
	}
	t.Fatalf("no side-panel row of kind %v opened a menu", kind)
	return -1, image.Point{}
}

// waitPrivate draws until the private copy in flight is back and returns what it wrote.
func waitPrivate(t *testing.T, u *ui, r *input.Router) string {
	t.Helper()
	for range 3 {
		drawRouted(u, r)
	}
	for i := 0; i < 200 && u.cp.res != nil; i++ {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	got, ok := takePrivate()
	if !ok {
		t.Fatal("no private copy")
	}
	return got
}

// A side panel's process row has the name-only menu, by right press and by Shift+F10 on its focus; Copy name works on
// a chart view and Go to process filters [Now].
func TestSidePanelRowMenu(t *testing.T) {
	v := lapView(t, 300, nil)
	u, s, r := chartUI(t, v)
	s.pinT = v.Frames[150].T
	drawRouted(u, r)
	i := sideRowMenu(t, u, s, r, focusProc)
	_, comm := cutKind(s.rowName[i])
	if u.mn.header != comm {
		t.Fatalf("header %q, want %q", u.mn.header, comm)
	}
	want := []string{"Highlight in charts", showProcs, "Copy name", "Search the web for this program", "Add to protected programs"}
	if got := labelsOf(u.mn.levels[0].items); !slices.Equal(got, want) {
		t.Fatalf("items %q, want %q", got, want)
	}
	idleFrames(t, u, r, "side row menu open")
	takePrivate()
	pickItem(t, u, r, "Copy name")
	if got := waitPrivate(t, u, r); got != comm {
		t.Fatalf("Copy name copied %q, want %q", got, comm)
	}

	var tags []event.Tag
	for k := range s.rowBtn {
		tags = append(tags, &s.rowBtn[k])
	}
	for k := 0; k < 120 && focusedOf(r, tags) < 0; k++ {
		r.WakeupTime() // as app.Window: a Tab no filter takes moves the focus
		r.Queue(input.SystemEvent{Event: key.Event{Name: key.NameTab, State: key.Press}})
		if _, handled := r.WakeupTime(); !handled {
			r.MoveFocus(key.FocusForward)
		}
		drawRouted(u, r)
	}
	row := focusedOf(r, tags)
	if row < 0 || s.rowKind[row] != focusProc {
		t.Fatalf("Tab reached side row %d", row)
	}
	pressKey(r, key.NameF10, key.ModShift)
	drawRouted(u, r)
	drawRouted(u, r)
	if _, c := cutKind(s.rowName[row]); !u.mn.open || u.mn.header != c {
		t.Fatalf("Shift+F10: menu %v header %q, want %q", u.mn.open, u.mn.header, c)
	}
	pickItem(t, u, r, showProcs)
	if _, c := cutKind(s.rowName[row]); s.lview != lvProcs || s.proc.filter.Text() != c || s.proc.ranged || s.proc.sel != (procID{}) {
		t.Fatalf("Go to process: view %d filter %q ranged %v sel %v", s.lview, s.proc.filter.Text(), s.proc.ranged, s.proc.sel)
	}
}

// A side panel's net row (a program) has its legend entry's items: Highlight, Go to process, Copy name, Search.
func TestSideNetRowMenu(t *testing.T) {
	v := lapView(t, 300, nil)
	u, s, r := chartUI(t, v)
	s.pinT = v.Frames[150].T
	drawRouted(u, r)
	i := sideRowMenu(t, u, s, r, focusNet)
	name := s.rowName[i]
	if u.mn.header != name {
		t.Fatalf("header %q, want %q", u.mn.header, name)
	}
	want := []string{"Highlight in charts", showProcs, "Copy name", "Search the web for this program"}
	if got := labelsOf(u.mn.levels[0].items); !slices.Equal(got, want) {
		t.Fatalf("items %q, want %q", got, want)
	}
	idleFrames(t, u, r, "net row menu open")
	pickItem(t, u, r, "Highlight in charts")
	if s.sticky != name || s.stickyKind != focusNet {
		t.Fatalf("sticky %q (%v), want %q as a program", s.sticky, s.stickyKind, name)
	}
	sideRowMenu(t, u, s, r, focusNet)
	pickItem(t, u, r, "Highlight in charts") // sets, as the row menu's does: a second pick keeps it
	if s.sticky != name || s.stickyKind != focusNet {
		t.Fatalf("second Highlight: sticky %q (%v), want %q", s.sticky, s.stickyKind, name)
	}
	sideRowMenu(t, u, s, r, focusNet)
	takePrivate()
	pickItem(t, u, r, "Copy name")
	if got := waitPrivate(t, u, r); got != name {
		t.Fatalf("Copy name copied %q, want %q", got, name)
	}

	sideRowMenu(t, u, s, r, focusNet)
	search, goTo := itemOf(t, u, "Search the web"), itemOf(t, u, showProcs)
	u.mn.close()
	search.Do() // the name only: no company
	tmpl, err := searchTemplate(u.settings.Search, u.settings.SearchURL)
	if want := searchURL(tmpl, name, ""); err != nil || u.mdl != &u.sh.mdl || u.sh.url != want {
		t.Fatalf("search: modal %v url %q, want %q (%v)", u.mdl == &u.sh.mdl, u.sh.url, want, err)
	}
	u.sh.mdl.open = false
	goTo.Do()
	if s.lview != lvProcs || s.proc.ranged || s.proc.filter.Text() != name || s.proc.sel != (procID{}) {
		t.Fatalf("Go to process: view %d ranged %v filter %q sel %v", s.lview, s.proc.ranged, s.proc.filter.Text(), s.proc.sel)
	}
}

// A left click on a side-panel row still toggles its highlight: the menu's tag sits inside the row's Clickable.
func TestSideRowClickHighlights(t *testing.T) {
	v := lapView(t, 300, nil)
	u, s, r := chartUI(t, v)
	s.pinT = v.Frames[150].T
	drawRouted(u, r)
	for _, kind := range []focusKind{focusProc, focusNet} {
		i, at := sideRowAt(t, u, s, r, kind)
		u.mn.close()
		drawRouted(u, r)
		name := s.rowName[i]
		clickAt(r, at)
		drawRouted(u, r)
		if s.sticky != name || s.stickyKind != kind {
			t.Fatalf("kind %v: click made %q (%v) sticky, want %q", kind, s.sticky, s.stickyKind, name)
		}
		clickAt(r, at)
		drawRouted(u, r)
		if s.sticky != "" {
			t.Fatalf("kind %v: a second click left %q sticky", kind, s.sticky)
		}
	}
}

// Each side-panel row is one Tab stop: its menu's tag takes no focus of its own.
func TestSidePanelTabStops(t *testing.T) {
	v := lapView(t, 300, nil)
	u, s, r := chartUI(t, v)
	s.pinT = v.Frames[150].T
	drawRouted(u, r)
	var tags []event.Tag
	for k := range s.rowBtn {
		tags = append(tags, &s.rowBtn[k])
	}
	tab := func() {
		r.WakeupTime()
		r.Queue(input.SystemEvent{Event: key.Event{Name: key.NameTab, State: key.Press}})
		if _, handled := r.WakeupTime(); !handled {
			r.MoveFocus(key.FocusForward)
		}
		drawRouted(u, r)
	}
	for k := 0; k < 120 && focusedOf(r, tags) != 0; k++ {
		tab()
	}
	if focusedOf(r, tags) != 0 || s.rowName[1] == "" {
		t.Fatalf("Tab reached row %d; second row %q", focusedOf(r, tags), s.rowName[1])
	}
	tab()
	if got := focusedOf(r, tags); got != 1 {
		t.Fatalf("the Tab after row 0 focused row %d, want 1", got)
	}
}

func TestLegendMenuItems(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	openLegend(t, u, s, r, ovLatency, "win.disk.read_ms")
	want := []string{"Pin highlight", "Hide from this chart", "Show only this", "Copy latest value"}
	if got := labelsOf(u.mn.levels[0].items); !slices.Equal(got, want) {
		t.Fatalf("line entry items %q, want %q", got, want)
	}
	u.mn.close()
	drawRouted(u, r)
	layer := firstLayer(t, s, ovIO)
	openLegend(t, u, s, r, ovIO, layer)
	want = []string{"Pin highlight", "Hide from this chart", "Show only this", showProcs, "Chart as lines", "Copy latest value"}
	if got := labelsOf(u.mn.levels[0].items); !slices.Equal(got, want) {
		t.Fatalf("layer items %q, want %q", got, want)
	}
	if _, name, _ := strings.Cut(layer, "/"); !strings.Contains(u.mn.header, name) {
		t.Fatalf("header %q for %q", u.mn.header, layer)
	}
	pickItem(t, u, r, "Pin highlight")
	if s.sticky != layer || s.stickyKind != focusProc {
		t.Fatalf("sticky %q (%v), want %q", s.sticky, s.stickyKind, layer)
	}
	openLegend(t, u, s, r, ovIO, layer)
	if itemOf(t, u, "Unpin highlight").Label != "Unpin highlight" {
		t.Fatal("a pinned entry offers no unpin")
	}
	pickItem(t, u, r, "Chart as lines")
	if !u.chartLines("local:proc.io") {
		t.Fatal("Chart as lines did not switch the chart")
	}
	openLegend(t, u, s, r, ovIO, layer)
	itemOf(t, u, "Chart as stack")
}

// The pinned value is the column at the pin, not the newest; the label follows the Clock setting.
func TestCopyValueAtPin(t *testing.T) {
	v := lapView(t, 300, func(f *serverFrame, i int) { f.Win.DiskReadMs = float64(i) })
	u, s, r := chartUI(t, v)
	pin := v.Frames[150].T
	s.pinT = pin
	drawRouted(u, r)
	openLegend(t, u, s, r, ovLatency, "win.disk.read_ms")
	if it := itemOf(t, u, "Copy value at"); it.Label != "Copy value at "+time.Unix(pin, 0).Format("15:04:05") {
		t.Fatalf("label %q", it.Label)
	}
	binMean := func(t int64) string { // the column holding second t: the mean of its bin's frames
		b := max(s.axis.Bin, 1)
		from := chart.FloorDiv(t, b) * b
		sum, n := 0.0, 0
		for _, f := range v.Frames {
			if f.T >= from && f.T < from+b {
				sum, n = sum+f.Win.DiskReadMs, n+1
			}
		}
		return fmtVal(sum / float64(n))
	}
	want := binMean(pin)
	pickItem(t, u, r, "Copy value at "+time.Unix(pin, 0).Format("15:04:05"))
	drawRouted(u, r)
	if _, got, ok := r.WriteClipboard(); !ok || string(got) != want {
		t.Fatalf("copied %q (%v), want %q", got, ok, want)
	}
	if u.tst.text != "Value copied · "+strconv.Itoa(len(want))+" characters" {
		t.Fatalf("toast %q", u.tst.text)
	}
	u.settings.Clock = "12h"
	openLegend(t, u, s, r, ovLatency, "win.disk.read_ms")
	if it := itemOf(t, u, "Copy value at"); it.Label != "Copy value at "+time.Unix(pin, 0).Format("3:04:05 PM") {
		t.Fatalf("12h label %q", it.Label)
	}
	u.mn.close()
	s.escape()
	drawRouted(u, r)
	openLegend(t, u, s, r, ovLatency, "win.disk.read_ms")
	pickItem(t, u, r, "Copy latest value")
	drawRouted(u, r)
	if _, got, _ := r.WriteClipboard(); string(got) != binMean(v.Frames[299].T) || string(got) == want {
		t.Fatalf("latest copied %q, want %q", got, binMean(v.Frames[299].T))
	}
}

// Hide drops a layer or line from its chart only; Show only keeps one; Esc brings them all back.
func TestHideAndShowOnly(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	layer := firstLayer(t, s, ovIO)
	layers := s.stack("proc.io", u.layers()).layers
	at := slices.IndexFunc(layers, func(l Layer) bool { return l.Name == layer })
	openLegend(t, u, s, r, ovIO, layer)
	pickItem(t, u, r, "Hide from this chart")
	drawRouted(u, r)
	d := drawnOf(s, ovIO)
	if slices.Contains(d.order, at) || len(d.order) != len(layers)-1 || !strings.Contains(legendOf(s, ovIO), layer[strings.Index(layer, "/")+1:]) {
		t.Fatalf("hidden %q (%d): order %v of %d, legend %q", layer, at, d.order, len(layers), legendOf(s, ovIO))
	}
	if o := drawnOf(s, ovMem); len(o.order) == 0 {
		t.Fatal("another chart lost its layers")
	}
	openLegend(t, u, s, r, ovIO, layer)
	pickItem(t, u, r, "Show only this")
	drawRouted(u, r)
	if d := drawnOf(s, ovIO); !slices.Equal(d.order, []int{at}) {
		t.Fatalf("show only %d: order %v", at, d.order)
	}
	openLegend(t, u, s, r, ovLatency, "win.disk.read_ms")
	pickItem(t, u, r, "Hide from this chart")
	drawRouted(u, r)
	if d := drawnOf(s, ovLatency); d.alpha[0] != 0 || d.alpha[1] == 0 {
		t.Fatalf("hidden line: alpha %v", d.alpha)
	}
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if d := drawnOf(s, ovIO); len(d.order) != len(layers) {
		t.Fatalf("after Esc: order %v of %d", d.order, len(layers))
	}
	if d := drawnOf(s, ovLatency); d.alpha[0] == 0 {
		t.Fatalf("after Esc: alpha %v", d.alpha)
	}

	// Nothing left to draw, and the pointer on a hidden entry (a focus that is not drawn), as stack and as lines.
	for _, lines := range []bool{false, true} {
		u.settings.ChartLines = map[string]bool{"local:proc.io": lines}
		s.only[ovIO], s.hidden[ovIO] = layer, []string{layer}
		drawRouted(u, r)
		if d := drawnOf(s, ovIO); len(d.order) != 0 || d.lines != lines {
			t.Fatalf("lines %v, all hidden: order %v (lines %v)", lines, d.order, d.lines)
		}
		s.only[ovIO] = ""
		r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(0, 0)})
		pt := legendAt(t, u, s, r, ovIO, layer)
		r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(pt.X), float32(pt.Y))})
		drawRouted(u, r)
		drawRouted(u, r)
		if f, _ := s.focusBoth(); f != layer {
			t.Fatalf("lines %v: the pointer is not on the hidden entry (focus %q)", lines, f)
		}
		if d := drawnOf(s, ovIO); slices.Contains(d.order, at) || len(d.order) != len(layers)-1 {
			t.Fatalf("lines %v, hovering the hidden entry: order %v", lines, d.order)
		}
		s.escape()
	}

	// Hide and show-only belong to the view: another view and back shows everything.
	s.hidden[ovIO] = []string{layer}
	s.lview = lvCPU
	drawRouted(u, r)
	s.lview = lvOverview
	drawRouted(u, r)
	if d := drawnOf(s, ovIO); len(d.order) != len(layers) || s.hidden[ovIO] != nil {
		t.Fatalf("after a view switch: order %v of %d, hidden %v", d.order, len(layers), s.hidden[ovIO])
	}
}

// Go to process never picks a row (a chart view's process list is never current): with a stale list naming one
// process, with no list, and with several, it shows the [Now] table filtered by the name, nothing selected, and a
// pending go to process is dropped.
func TestLegendGoToProcessFilters(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	layer := firstLayer(t, s, ovIO)
	group, comm, _ := strings.Cut(layer, "/")
	two := []procRow{{PID: 5, Start: 50, Comm: comm, Group: group, User: testUser}, {PID: 6, Start: 60, Comm: comm, Group: group, User: testUser},
		{PID: 7, Start: 70, Comm: "unrelated.exe", Group: "unrelated", User: testUser}}
	for _, c := range []struct {
		name string
		cur  []procRow
	}{{"stale, one", two[1:]}, {"empty", nil}, {"several", two}} {
		s.lview, s.proc.sel = lvOverview, procID{6, 60}
		s.proc.filter.SetText("")
		s.proc.cur, s.proc.listAt = c.cur, time.Time{}
		if c.cur != nil {
			s.proc.listAt = time.Now().Add(-time.Hour)
		}
		drawRouted(u, r)
		openLegend(t, u, s, r, ovIO, layer)
		it := itemOf(t, u, showProcs)
		if it.Disabled != "" {
			t.Fatalf("%s: disabled %q", c.name, it.Disabled)
		}
		// A go still pending when the item runs (a frame's procOpen would end it off the Processes view): run the
		// item directly so only the item can drop it.
		s.proc.pm.goID, s.proc.pm.goThen = procID{6, 60}, func() { t.Errorf("%s: a pending go ran", c.name) }
		u.mn.close()
		it.Do()
		if s.lview != lvProcs || s.proc.filter.Text() != comm || s.proc.sel != (procID{}) || s.proc.ranged || s.proc.pm.goThen != nil {
			t.Fatalf("%s: view %d filter %q sel %v ranged %v go pending %v", c.name, s.lview, s.proc.filter.Text(), s.proc.sel, s.proc.ranged, s.proc.pm.goThen != nil)
		}
	}
	blockPoll(t, s)
	setList(s, two)
	drawRouted(u, r)
	drawRouted(u, r)
	if len(s.proc.rows) != 2 || s.proc.sel != (procID{}) {
		t.Fatalf("the filtered table shows %d rows, sel %v", len(s.proc.rows), s.proc.sel)
	}
}

// A click focuses the chart; Left and Right then move the pin one column, starting at the newest, and nothing
// keeps frames coming while it is focused and pinned.
func TestChartArrowsMovePin(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	o := chartOrigin(t, u, s, r, ovLatency)
	clickAt(r, o.Add(image.Pt(s.axis.X1-40, 40)))
	drawRouted(u, r)
	tag := []event.Tag{&s.tags[ovLatency]}
	if focusedOf(r, tag) != 0 {
		t.Fatal("a click did not focus the chart")
	}
	s.escape() // the click pinned; Esc would also let go of the chart
	drawRouted(u, r)
	b := max(s.axis.Bin, 1)
	newest := chart.FloorDiv(s.axis.T1-1, b) * b
	pressKey(r, key.NameRightArrow, 0)
	drawRouted(u, r)
	if s.pinT != newest || focusedOf(r, tag) != 0 {
		t.Fatalf("first Right: pin %d, want the newest column %d", s.pinT, newest)
	}
	pressKey(r, key.NameLeftArrow, 0)
	pressKey(r, key.NameLeftArrow, 0)
	drawRouted(u, r)
	if s.pinT != newest-2*b {
		t.Fatalf("two Lefts: pin %d, want %d", s.pinT, newest-2*b)
	}
	pressKey(r, key.NameRightArrow, 0)
	pressKey(r, key.NameRightArrow, 0)
	pressKey(r, key.NameRightArrow, 0)
	drawRouted(u, r)
	if s.pinT != newest {
		t.Fatalf("past the end: pin %d, want %d", s.pinT, newest)
	}
	drawRouted(u, r)
	r.WakeupTime()
	for range 3 {
		drawRouted(u, r)
		if at, ok := r.WakeupTime(); ok {
			t.Fatalf("a focused, pinned chart asked for a frame at %v", at)
		}
	}
}

// Shift+F10 on a focused chart opens the highlighted entry's menu, else the first entry's; focus comes back.
func TestChartShiftF10Menu(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	o := chartOrigin(t, u, s, r, ovLatency)
	clickAt(r, o.Add(image.Pt(s.axis.X1-40, 40)))
	drawRouted(u, r)
	s.escape()
	drawRouted(u, r)
	pressKey(r, key.NameF10, key.ModShift)
	drawRouted(u, r)
	drawRouted(u, r)
	if !u.mn.open || u.mn.header != "read" || u.mn.at.X >= 0 {
		t.Fatalf("menu %v header %q at %v, want the first entry's, centred", u.mn.open, u.mn.header, u.mn.at)
	}
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if u.mn.open || focusedOf(r, []event.Tag{&s.tags[ovLatency]}) != 0 {
		t.Fatal("Esc did not close the menu back to the chart")
	}
	s.sticky, s.stickyKind = "win.disk.write_ms", focusSeries
	drawRouted(u, r)
	pressKey(r, key.NameF10, key.ModShift)
	drawRouted(u, r)
	if !u.mn.open || u.mn.header != "write" {
		t.Fatalf("menu %v header %q, want the highlighted entry's", u.mn.open, u.mn.header)
	}
}

// Row 20: the focus outline is the keyboard's. A click (on any chart, one after another) or a pointer-opened menu
// focuses a chart without it; a key or a Tab draws it. Esc and a view switch let go of the chart, so the outline never
// follows a reused slot into another view.
func TestChartFocusOutline(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	var tags []event.Tag
	for i := range s.tags {
		tags = append(tags, &s.tags[i])
	}
	ring := func(idx int) bool { return drawnOf(s, idx).ring }
	anyRing := func() int { return slices.IndexFunc(s.drawn, func(d drawnChart) bool { return d.ring }) }
	oIO, oLat := chartOrigin(t, u, s, r, ovIO), chartOrigin(t, u, s, r, ovLatency)
	for _, c := range []struct {
		o   image.Point
		idx int
	}{{oIO, ovIO}, {oLat, ovLatency}} { // a second click moves the focus from a clicked chart to another
		clickAt(r, c.o.Add(image.Pt(s.axis.X1-40, 40)))
		drawRouted(u, r)
		if k := anyRing(); k >= 0 { // the press frame: the chart losing the focus must not flash it
			t.Fatalf("click on %d: the press frame outlined %+v", c.idx, s.drawn[k].idx)
		}
		drawRouted(u, r)
		if focusedOf(r, tags) != c.idx || ring(c.idx) {
			t.Fatalf("click on %d: focus %d, outline %v; want focused, no outline", c.idx, focusedOf(r, tags), ring(c.idx))
		}
	}
	rightClickAt(r, oIO.Add(image.Pt(s.axis.X1-40, 40))) // a plot menu on another chart, then Esc: focus back to it, no outline
	for range 2 {
		drawRouted(u, r)
		if k := anyRing(); k >= 0 {
			t.Fatalf("a plot menu over a clicked chart outlined %d", s.drawn[k].idx)
		}
	}
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if u.mn.open || focusedOf(r, tags) != ovIO || anyRing() >= 0 {
		t.Fatalf("plot menu closed: open %v, focus %d, outline on %d", u.mn.open, focusedOf(r, tags), anyRing())
	}
	pressKey(r, key.NameRightArrow, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if !ring(ovIO) {
		t.Fatal("Right on a clicked chart drew no outline")
	}
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if s.pinT != 0 || focusedOf(r, tags) >= 0 || anyRing() >= 0 {
		t.Fatalf("Esc: pin %d, chart %d focused, outline on %d", s.pinT, focusedOf(r, tags), anyRing())
	}
	idleFrames(t, u, r, "after Esc")

	rightClickAt(r, oLat.Add(image.Pt(s.axis.X1-40, 5))) // the legend row's empty space: no menu, so no mark on the chart
	drawRouted(u, r)
	r.Source().Execute(key.FocusCmd{Tag: &s.tags[ovLatency]}) // then the keyboard reaches it
	drawRouted(u, r)
	drawRouted(u, r)
	if u.mn.open || !ring(ovLatency) {
		t.Fatalf("keyboard focus after a menu-less right press: menu %v, outline %v", u.mn.open, ring(ovLatency))
	}
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)

	openPlot(t, u, r, oLat, s.axis.X1-40, 40) // a right press on an unfocused plot, then Esc closes the menu
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if u.mn.open || ring(ovLatency) {
		t.Fatalf("menu closed by Esc: open %v, outline %v", u.mn.open, ring(ovLatency))
	}

	clickAt(r, oIO.Add(image.Pt(s.axis.X1-40, 40)))
	drawRouted(u, r)
	r.MoveFocus(key.FocusForward)
	drawRouted(u, r)
	drawRouted(u, r)
	if k := focusedOf(r, tags); k < 0 || k == ovIO || !ring(k) {
		t.Fatalf("Tab after a click: chart %d focused, outline %v; want the next chart, outlined", k, k >= 0 && ring(k))
	}

	s.lview = lvCPU // the focused slot is drawn again on this view
	drawRouted(u, r)
	drawRouted(u, r)
	if k := focusedOf(r, tags); k >= 0 {
		t.Fatalf("a view switch kept chart slot %d focused (outline %v)", k, ring(k))
	}
	idleFrames(t, u, r, "after a view switch")

	s.lview = lvOverview
	s.escape()
	drawRouted(u, r)
	drawRouted(u, r)
	layer := firstLayer(t, s, ovIO)
	x, y := pixelOf(t, s, ovIO, layer)
	shown := ""
	for _, l := range s.legend[ovIO] {
		if l.name == layer && l.entry != nil {
			shown = l.entry.name
		}
	}
	t.Cleanup(s.proc.stopPoll)
	openPlot(t, u, r, oIO, x, y)
	pickItem(t, u, r, shown)
	drawRouted(u, r)
	sub := u.mn.levels[1]
	i := slices.IndexFunc(sub.items, func(it menuItem) bool { return it.Label == showProcs })
	if i < 0 {
		t.Fatalf("no Go to process in %q", labelsOf(sub.items))
	}
	clickAt(r, center(sub.rows[i].r))
	drawRouted(u, r)
	drawRouted(u, r)
	drawRouted(u, r)
	if s.lview != lvProcs || focusedOf(r, tags) >= 0 {
		t.Fatalf("plot menu Go to process: view %d, chart %d focused", s.lview, focusedOf(r, tags))
	}
}

// Alt-Tab away and back after a click: Windows' focus loss reaches the clicked chart as a FocusEvent while the
// router keeps it focused; the chart stays unmarked by the keyboard, so no outline appears, then or after.
func TestChartOutlineWindowDeactivate(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	o := chartOrigin(t, u, s, r, ovLatency)
	clickAt(r, o.Add(image.Pt(s.axis.X1-40, 40)))
	drawRouted(u, r)
	drawRouted(u, r)
	for _, focus := range []bool{false, true} {
		r.Queue(key.FocusEvent{Focus: focus})
		drawRouted(u, r)
		drawRouted(u, r)
		if focusedOf(r, []event.Tag{&s.tags[ovLatency]}) != 0 || drawnOf(s, ovLatency).ring {
			t.Fatalf("window focus %v: chart focused %v, outline %v", focus, focusedOf(r, []event.Tag{&s.tags[ovLatency]}) == 0, drawnOf(s, ovLatency).ring)
		}
	}
}

// The process table's header row has a menu with the column toggles, by right press and by Shift+F10.
func TestHeaderMenuColumns(t *testing.T) {
	f, a, b := twoProcs()
	u, s, r := rowsUI(t, f, []procRow{a, b})
	var at image.Point
	for y := 0; y < 400 && !u.mn.open; y += 4 {
		at = image.Pt(10, y) // left of the plots (their gutter is at least 20 dp): a right press there pins nothing
		rightClickAt(r, at)
		drawRouted(u, r)
		drawRouted(u, r)
		if u.mn.open && s.proc.pm.open != nil {
			t.Fatalf("y %d opened a row menu before any header menu", y)
		}
	}
	if !u.mn.open {
		t.Fatal("no right press opened the header menu")
	}
	cols := itemOf(t, u, "Columns")
	if len(cols.Sub) == 0 {
		t.Fatal("Columns has no toggles")
	}
	i := slices.IndexFunc(cols.Sub, func(it menuItem) bool { return strings.HasSuffix(it.Label, procCols[colCPU].title) })
	if i < 0 || !strings.HasPrefix(cols.Sub[i].Label, "✓") {
		t.Fatalf("toggles %q: want CPU, on", labelsOf(cols.Sub))
	}
	cols.Sub[i].Do()
	if procColsOn(u.settings.Proc.Columns)[colCPU] {
		t.Fatal("the CPU toggle did not hide the column")
	}
	u.mn.close()
	drawRouted(u, r)
	clickAt(r, at) // a header click sorts and focuses the header row
	drawRouted(u, r)
	pressKey(r, key.NameF10, key.ModShift)
	drawRouted(u, r)
	drawRouted(u, r)
	if !u.mn.open || s.proc.pm.open != nil {
		t.Fatalf("Shift+F10 on the header: menu %v (row menu %v)", u.mn.open, s.proc.pm.open != nil)
	}
	itemOf(t, u, "Columns")
}

// A side-panel event row's menu copies the event's text through the private path: an event can carry a command line.
func TestEventMenuCopy(t *testing.T) {
	const text = "resumed after 2 h"
	u, _, r := chartUI(t, lapView(t, 300, func(f *serverFrame, i int) {
		if i == 100 {
			f.Events = []serverEvent{{T: f.T, Kind: "sleep-resume", Text: text}}
		}
	}))
	x := 1920 - sidePanelDp + 30
	for y := 0; y < 1048 && !u.mn.open; y += 4 {
		rightClickAt(r, image.Pt(x, y))
		drawRouted(u, r)
		drawRouted(u, r)
	}
	if !u.mn.open || !strings.Contains(u.mn.header, "sleep-resume") {
		t.Fatalf("event menu %v header %q", u.mn.open, u.mn.header)
	}
	takePrivate()
	pickItem(t, u, r, "Copy event text")
	drawRouted(u, r)
	for i := 0; i < 200 && u.cp.res != nil; i++ {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if got, ok := takePrivate(); !ok || got != text {
		t.Fatalf("copied %q (%v)", got, ok)
	}
	if _, got, ok := r.WriteClipboard(); ok {
		t.Fatalf("copied through Gio: %q", got)
	}
	if u.tst.text != "Event text copied · 17 characters" {
		t.Fatalf("toast %q", u.tst.text)
	}
}

// A Latest events row is a Tab stop; Shift+F10 on it opens its menu, and Esc gives the focus back to it.
func TestEventMenuKeyboard(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, func(f *serverFrame, i int) {
		if i == 100 {
			f.Events = []serverEvent{{T: f.T, Kind: "sleep-resume", Text: "resumed after 2 h"}}
		}
	}))
	var tags []event.Tag
	for i := range s.evTag {
		tags = append(tags, &s.evTag[i])
	}
	for i := 0; i < 80 && focusedOf(r, tags) < 0; i++ {
		r.WakeupTime() // as app.Window: a Tab no filter takes moves the focus
		r.Queue(input.SystemEvent{Event: key.Event{Name: key.NameTab, State: key.Press}})
		if _, handled := r.WakeupTime(); !handled {
			r.MoveFocus(key.FocusForward)
		}
		drawRouted(u, r)
	}
	row := focusedOf(r, tags)
	if row < 0 {
		t.Fatal("Tab never reached an event row")
	}
	pressKey(r, key.NameF10, key.ModShift)
	drawRouted(u, r)
	drawRouted(u, r)
	if !u.mn.open || !strings.Contains(u.mn.header, "sleep-resume") {
		t.Fatalf("Shift+F10 on the event row: menu %v header %q", u.mn.open, u.mn.header)
	}
	itemOf(t, u, "Copy event text")
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if u.mn.open || focusedOf(r, tags) != row {
		t.Fatalf("Esc: menu %v, focus on row %d, want %d", u.mn.open, focusedOf(r, tags), row)
	}
}

// The charts and the process table's header row are Tab stops on the host tabs: keyboard alone reaches the chart
// keys and the header menu.
func TestChartsAndHeaderAreTabStops(t *testing.T) {
	u, s, r := chartUI(t, lapView(t, 300, nil))
	var tags []event.Tag
	for i := range s.tags {
		tags = append(tags, &s.tags[i])
	}
	reached := func(tags []event.Tag) bool {
		for range 60 {
			r.WakeupTime() // as app.Window: a Tab no filter takes moves the focus
			r.Queue(input.SystemEvent{Event: key.Event{Name: key.NameTab, State: key.Press}})
			if _, handled := r.WakeupTime(); !handled {
				r.MoveFocus(key.FocusForward)
			}
			drawRouted(u, r)
			if focusedOf(r, tags) >= 0 {
				return true
			}
		}
		return false
	}
	if !reached(tags) {
		t.Fatal("Tab never reached a chart")
	}
	f, a, b := twoProcs()
	u, s, r = rowsUI(t, f, []procRow{a, b})
	if !reached([]event.Tag{&s.proc.headTag}) {
		t.Fatal("Tab never reached the process table's header row")
	}
}

// The server's legend has Go to process too: a cgroup entry finds its processes by their group, a process entry (by
// process) by its comm, in the remote's [Now] table.
func TestLegendGoToProcessSrv(t *testing.T) {
	for _, byProc := range []bool{false, true} {
		u, s := remoteViewUI(t, demoView(time.Now().Unix(), 3600, 1), lvOverview)
		t.Cleanup(s.proc.stopPoll)
		s.byProc = byProc
		drawFrames(u, 2)
		want := focusCg
		if byProc {
			want = focusProc
		}
		var q *legendAsk
		for i := range s.legend {
			for _, l := range s.legend[i] {
				if q == nil && l.kind == want && l.entry != nil && strings.Contains(l.name, "/") {
					q = &legendAsk{idx: i, l: l}
				}
			}
		}
		if q == nil {
			t.Fatalf("by process %v: no entry of kind %d on the server", byProc, want)
		}
		pickOf(t, u.legendItems(q), showProcs).Do()
		_, word := cutKind(q.l.name)
		if s.lview != lvProcs || s.proc.filter.Text() != word {
			t.Fatalf("%q: view %d filter %q", q.l.name, s.lview, s.proc.filter.Text())
		}
		for i := 0; i < 200 && len(s.proc.views) == 0; i++ {
			drawFrames(u, 1)
			time.Sleep(10 * time.Millisecond)
		}
		if len(s.proc.views) == 0 {
			t.Fatalf("%q: the table filtered by %q shows no row", q.l.name, word)
		}
	}
}

// GPU load "by engine type / by process" is a radio pair in the GPU load charts' own menus (the plot's and a legend
// entry's, which Shift+F10 opens), not a header button; no other chart, nor the same slot on another view, has it.
func TestGPUModeInChartMenu(t *testing.T) {
	u, s := lapUI(t, lapView(t, 300, nil), lvGPU)
	drawFrames(u, 2)
	labels := func() []string { return labelsOf(u.mn.levels[0].items) }
	for _, idx := range []int{gpuNvLoad, gpuIntel} {
		s.gpuByProc = false
		u.openChartMenu(&legendAsk{idx: idx, plot: true, t: time.Now().Unix()})
		if !u.mn.open || !slices.Contains(labels(), "✓ GPU load by engine type") || !slices.Contains(labels(), "    GPU load by process") {
			t.Fatalf("slot %d plot menu %q", idx, labels())
		}
		pickOf(t, u.mn.levels[0].items, "    GPU load by process").Do()
		u.mn.close()
		drawFrames(u, 1)
		if !s.gpuByProc || !strings.Contains(legendOf(s, idx), "load by process") {
			t.Fatalf("slot %d: by process %v, legend %q", idx, s.gpuByProc, legendOf(s, idx))
		}
		u.openChartMenu(&legendAsk{idx: idx, plot: true, t: time.Now().Unix()})
		if !slices.Contains(labels(), "✓ GPU load by process") {
			t.Fatalf("slot %d plot menu after the pick %q", idx, labels())
		}
		u.mn.close()
	}
	var q *legendAsk // a legend entry's menu (Shift+F10) on the NVIDIA load chart
	for _, l := range s.legend[gpuNvLoad] {
		if q == nil && l.name != "" && l.entry != nil {
			q = &legendAsk{idx: gpuNvLoad, l: l, at: image.Point{X: -1}}
		}
	}
	if q == nil {
		t.Fatal("no legend entry on the NVIDIA load chart")
	}
	u.openChartMenu(q)
	if !slices.Contains(labels(), "✓ GPU load by process") {
		t.Fatalf("legend menu %q", labels())
	}
	u.mn.close()
	if got := u.gpuModeItems(gpuNvMem); got != nil {
		t.Fatalf("NVIDIA memory offers %q", labelsOf(got))
	}
	s.lview = lvOverview // gpuNvLoad is ovCPU's slot there
	if got := u.gpuModeItems(gpuNvLoad); got != nil {
		t.Fatalf("the Overview's CPU chart offers %q", labelsOf(got))
	}
}
