package main

import (
	"image"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/gpu/headless"
	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"usualsuspects/ui/theme"
)

// panelUI is the local tab on demo frames, drawn through a router, with the Display panel open.
func panelUI(t *testing.T) (*ui, *srvTab, *input.Router) {
	t.Helper()
	stubKeys(t) // no key physically down
	u, s := lapUI(t, lapView(t, 300, nil), lvOverview)
	r := new(input.Router)
	drawRouted(u, r)
	drawRouted(u, r)
	u.dp.btn.Click()
	drawRouted(u, r)
	drawRouted(u, r)
	if !u.dp.open {
		t.Fatal("the ◐ button did not open the panel")
	}
	return u, s, r
}

// drawSized is drawRouted on a window of the given height (and width, 1920 by default).
func drawSized(u *ui, r *input.Router, h int, w ...int) {
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(append(w, 1920)[0], h)), Source: r.Source()}
	u.layout(gtx)
	r.Frame(&ops)
}

// drawScaled draws a size-px window at scale px per dp.
func drawScaled(u *ui, r *input.Router, size image.Point, scale float32) {
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale},
		Constraints: layout.Exact(size), Source: r.Source()}
	u.layout(gtx)
	r.Frame(&ops)
}

// Keyboard only on a small screen (1366x768 at 150 %): Tab to a control below the fold scrolls it into the panel.
func TestDisplayPanelTabScrolls(t *testing.T) {
	u, _, r := panelUI(t)
	p, size, scale := &u.dp, image.Pt(1366, 768), float32(1.5)
	drawScaled(u, r, size, scale)
	drawScaled(u, r, size, scale)
	r.Source().Execute(key.FocusCmd{Tag: &p.close})
	drawScaled(u, r, size, scale)
	visible := func(i int) bool { // tag i's row lies inside the scrolling rows' view, in the list's coordinates (inset 12 dp)
		ps := p.list.Position
		pad, h := int(12*scale+.5), ps.Length+ps.OffsetLast-ps.Offset
		sp, off := p.spans[i], ps.Offset
		return sp.Min.Y+pad >= off && sp.Max.Y+pad <= off+h
	}
	last := len(p.tags) - 2 // the last row's control; All settings, pinned below the rows, is the last Tab stop
	if p.tags[last+1] != event.Tag(&p.all) || visible(last) {
		t.Fatal("the last control is visible without scrolling: the window is not small enough for this test")
	}
	pressKey(r, key.NameTab, key.ModShift) // from the first control to All settings, then the last row's control
	pressKey(r, key.NameTab, key.ModShift)
	drawScaled(u, r, size, scale)
	drawScaled(u, r, size, scale)
	if !r.Source().Focused(p.tags[last]) || !visible(last) {
		t.Fatalf("Shift+Tab: last focused %v, visible %v (offset %d)", r.Source().Focused(p.tags[last]), visible(last), p.list.Position.Offset)
	}
	pressKey(r, key.NameTab, 0) // and back to the first, past All settings
	pressKey(r, key.NameTab, 0)
	drawScaled(u, r, size, scale)
	drawScaled(u, r, size, scale)
	if !r.Source().Focused(&p.close) || !visible(0) {
		t.Fatalf("Tab back to the first: focused %v, visible %v", r.Source().Focused(&p.close), visible(0))
	}
}

// A refused value's reason gets the panel's width, not the field's 64 dp column, where it was cut short.
func TestDisplayPanelReasonFullWidth(t *testing.T) {
	u, _, r := panelUI(t)
	r.Source().Execute(key.FocusCmd{Tag: &u.dp.layers.ed})
	drawRouted(u, r)
	u.dp.layers.ed.SetText("")
	r.Queue(key.EditEvent{Text: "12"})
	drawRouted(u, r)
	pressKey(r, key.NameReturn, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	var ops op.Ops // the reason's natural width
	want := u.ctlText(layout.Context{Ops: &ops, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Constraints{Max: image.Pt(1e6, 1e6)}}, "maximum 8", u.tok.Crit).Size.X
	if u.dp.layers.err != "maximum 8" || u.dp.reasonW != want || want <= 64 {
		t.Fatalf("reason %q drawn %d px wide, natural %d", u.dp.layers.err, u.dp.reasonW, want)
	}
}

// On a short window the font dropdown opens with room for its entries; picking System font swaps the shaper in the
// middle of the frame and keeps the stored Light weight, which has no effect there. Shorter still, the panel scrolls.
func TestDisplayPanelShortWindow(t *testing.T) {
	u, _, r := panelUI(t)
	const h = 520
	drawSized(u, r, h)
	u.setDisplay(func(st *settings) { st.Weight = "light" })
	u.dp.font.btn.Click()
	drawSized(u, r, h)
	drawSized(u, r, h)
	if !u.dp.font.open || u.dp.font.room <= 0 || u.dp.font.room >= h {
		t.Fatalf("font dropdown open %v, room %d", u.dp.font.open, u.dp.font.room)
	}
	u.dp.font.items[len(u.dp.font.items)-1].Click() // System font
	drawSized(u, r, h)
	drawSized(u, r, h)
	if u.settings.Font != string(theme.System) || u.dp.font.open || u.settings.Weight != "light" {
		t.Fatalf("pick: font %q open %v weight %q, want System, closed, light kept", u.settings.Font, u.dp.font.open, u.settings.Weight)
	}
	if _, face := theme.Shaper(theme.System, theme.Regular); u.th.Face != face {
		t.Fatalf("System with Light: face %q, want the System face", u.th.Face)
	}

	drawSized(u, r, 400)
	drawSized(u, r, 400) // the list's scroll range is set from the frame before
	r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: f32.Pt(1800, 300), Scroll: f32.Pt(0, 50)})
	drawSized(u, r, 400)
	if u.dp.list.Position.Offset == 0 {
		t.Fatal("a scroll over the panel on a 400 px window did not scroll it")
	}
}

// On a narrow window (1366 px at 150 %: 910 dp) the GPU view's header overflows; the ◐ button keeps its place at the
// right end, since nothing else opens the panel.
func TestDisplayButtonOnNarrowHeader(t *testing.T) {
	u, s := lapUI(t, lapView(t, 300, nil), lvGPU)
	r := new(input.Router)
	const w = 910
	drawSized(u, r, 768, w)
	drawSized(u, r, 768, w)
	for y := 0; y < 60 && !u.dp.open; y++ {
		clickAt(r, image.Pt(w-20, y))
		drawSized(u, r, 768, w)
	}
	if !u.dp.open || s.lview != lvGPU {
		t.Fatalf("no click at the header's right end opened the panel (view %d)", s.lview)
	}
}

func clickAt(r *input.Router, at image.Point) {
	p := f32.Pt(float32(at.X), float32(at.Y))
	r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: p})
}

// rightClickAt is clickAt with the secondary button.
func rightClickAt(r *input.Router, at image.Point) {
	p := f32.Pt(float32(at.X), float32(at.Y))
	r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonSecondary, Position: p},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: p})
}

func pressKey(r *input.Router, name key.Name, mods key.Modifiers) {
	r.Queue(key.Event{Name: name, State: key.Press, Modifiers: mods}, key.Event{Name: name, State: key.Release, Modifiers: mods})
}

// A pick redraws the charts behind the panel in the same frame.
func TestDisplayPanelLive(t *testing.T) {
	u, _, r := panelUI(t)
	u.dp.lines.btns[1].Click() // Normal
	ws := recordWidths(func() { drawRouted(u, r) })
	if u.settings.Lines != "normal" || !slices.Contains(ws, 1.5) {
		t.Fatalf("Lines %q, widths drawn in the same frame %v, want normal and 1.5", u.settings.Lines, ws)
	}
}

// focusedOf is the index in tags of the focused tag, or -1.
func focusedOf(r *input.Router, tags []event.Tag) int {
	return slices.IndexFunc(tags, func(t event.Tag) bool { return r.Source().Focused(t) })
}

func TestDisplayPanelBlocksInput(t *testing.T) {
	u, s, r := panelUI(t)
	// Closed: find a side-panel row under the panel's left margin that a click makes sticky. A pin lists the top
	// contributors as rows.
	u.dp.btn.Click()
	s.pinT = time.Now().Unix() - 30
	drawRouted(u, r)
	x := 1920 - 4 - displayPanelDp + sideDividerDp + 8 // the panel's left edge on the 1920-wide test frame, past the side panel's divider, plus a little
	var at image.Point
	for y := 100; y < 1048 && at == (image.Point{}); y += 3 {
		clickAt(r, image.Pt(x, y))
		drawRouted(u, r)
		drawRouted(u, r)
		if s.sticky != "" {
			at, s.sticky, s.stickyKind = image.Pt(x, y), "", focusNone
		}
	}
	if at == (image.Point{}) {
		t.Fatal("no clickable side-panel row under the panel")
	}
	u.dp.btn.Click()
	drawRouted(u, r)
	drawRouted(u, r)
	selA, selB, pin := s.selA, s.selB, s.pinT
	clickAt(r, at)
	drawRouted(u, r)
	drawRouted(u, r)
	if s.sticky != "" || s.selA != selA || s.selB != selB || s.pinT != pin {
		t.Fatalf("a click on the panel reached the tab: sticky %q sel %d-%d pin %d", s.sticky, s.selA, s.selB, s.pinT)
	}
	if !r.Source().Focused(&u.dp) && focusedOf(r, u.dp.tags) < 0 {
		t.Fatal("the click took the keyboard out of the panel")
	}
	for i := range 2 * len(u.dp.tags) { // Tab cycles inside the panel only
		pressKey(r, key.NameTab, 0)
		drawRouted(u, r)
		if focusedOf(r, u.dp.tags) < 0 {
			t.Fatalf("Tab %d left the panel", i+1)
		}
	}
}

func TestDisplayPanelEsc(t *testing.T) {
	u, s, r := panelUI(t)
	s.pinT, s.helpKept = 1234, "kept"
	u.dp.names.btn.Click()
	drawRouted(u, r)
	if !u.dp.names.open {
		t.Fatal("the program-names dropdown did not open")
	}
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if u.dp.names.open || !u.dp.open || s.pinT != 1234 || s.helpKept != "kept" {
		t.Fatalf("first Esc: dropdown open %v panel open %v pin %d help %q, want closed, open, untouched",
			u.dp.names.open, u.dp.open, s.pinT, s.helpKept)
	}
	u.dp.names.btn.Click()
	drawRouted(u, r)
	stubKeys(t, key.NameEscape) // a held Esc: it closes the dropdown, and its auto-repeat must not close the panel
	r.Queue(key.Event{Name: key.NameEscape, State: key.Press}, key.Event{Name: key.NameEscape, State: key.Press})
	drawRouted(u, r)
	r.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	drawRouted(u, r)
	if u.dp.names.open || !u.dp.open {
		t.Fatalf("held Esc: dropdown open %v panel open %v, want closed and open", u.dp.names.open, u.dp.open)
	}
	r.Queue(key.Event{Name: key.NameEscape, State: key.Release})
	stubKeys(t)
	drawRouted(u, r)
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if u.dp.open || s.pinT != 1234 || s.helpKept != "kept" {
		t.Fatalf("second Esc: panel open %v pin %d help %q, want closed and untouched", u.dp.open, s.pinT, s.helpKept)
	}
	pressKey(r, key.NameEscape, 0) // closed: Esc is the tab's again
	drawRouted(u, r)
	if s.pinT != 0 {
		t.Fatal("Esc with the panel closed did not reach the tab")
	}
}

// A field left focused when the panel closed does not commit its stale text on reopen; the reopened panel shows the
// settings as they are.
func TestDisplayPanelReopenSeeds(t *testing.T) {
	u, _, r := panelUI(t)
	if u.dp.layers.ed.Text() != "6" || !u.dp.cross.Value {
		t.Fatalf("opened: field %q crosshair %v, want the defaults \"6\" and on", u.dp.layers.ed.Text(), u.dp.cross.Value)
	}
	edit := func() { // a valid value typed, not committed
		r.Source().Execute(key.FocusCmd{Tag: &u.dp.layers.ed})
		drawRouted(u, r)
		u.dp.layers.ed.SetText("")
		r.Queue(key.EditEvent{Text: "3"})
		drawRouted(u, r)
	}
	edit()
	u.dp.close.Click() // the × drops it
	drawRouted(u, r)
	drawRouted(u, r)
	if u.dp.open || u.settings.NamedLayers != nil {
		t.Fatalf("× with an edit: panel open %v, layers %v, want closed and unset", u.dp.open, u.settings.NamedLayers)
	}
	u.dp.btn.Click()
	drawRouted(u, r)
	edit()
	u.tabBtn[0].Click() // another tab closes the panel and drops it
	drawRouted(u, r)
	u.tabBtn[2].Click()
	drawRouted(u, r)
	drawRouted(u, r)
	if u.dp.open || u.settings.NamedLayers != nil {
		t.Fatalf("tab switch with an edit: panel open %v, layers %v, want closed and unset", u.dp.open, u.settings.NamedLayers)
	}
	u.dp.btn.Click()
	drawRouted(u, r)
	edit()
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if u.dp.open || u.settings.NamedLayers != nil {
		t.Fatalf("Esc in the field: panel open %v, layers %v, want closed and unset", u.dp.open, u.settings.NamedLayers)
	}
	four, off := 4, false
	u.setDisplay(func(st *settings) { st.NamedLayers, st.Crosshair = &four, &off })
	u.dp.btn.Click()
	drawRouted(u, r)
	drawRouted(u, r)
	if u.layers() != 4 || u.dp.layers.ed.Text() != "4" || u.dp.cross.Value {
		t.Fatalf("reopened: layers %d field %q crosshair %v, want 4, \"4\", off", u.layers(), u.dp.layers.ed.Text(), u.dp.cross.Value)
	}
}

func TestSettingsKeyboardOrder(t *testing.T) {
	u, _, r := panelUI(t)
	p := &u.dp
	want := []event.Tag{&p.close, &p.layers.ed, &p.stacks.btns[0], &p.stacks.btns[1], &p.cross, &p.motion.btn, &p.smooth, &p.names.btn,
		&p.units.btns[0], &p.units.btns[1], &p.clock.btns[0], &p.clock.btns[1], &p.font.btn, &p.size.btn, &p.menuFont.btn, &p.menuSize.btn,
		&p.lines.btns[0], &p.lines.btns[1], &p.glass.btn, &p.all}
	walk := func(want []event.Tag) {
		t.Helper()
		for i := range len(want) + 1 {
			pressKey(r, key.NameTab, 0)
			drawRouted(u, r)
			if got := focusedOf(r, want); got != i%len(want) {
				t.Fatalf("Tab %d: focus on control %d, want %d", i+1, got, i%len(want))
			}
		}
		pressKey(r, key.NameTab, key.ModShift)
		drawRouted(u, r)
		if got := focusedOf(r, want); got != len(want)-1 {
			t.Fatalf("Shift+Tab from the first control: focus on %d, want the last", got)
		}
	}
	walk(want)
}

func TestDisplayPanelNoExtraWakeups(t *testing.T) {
	u, _, r := panelUI(t)
	r.WakeupTime() // the opening frames' own (the chart gutter settling)
	drawRouted(u, r)
	_, openWake := r.WakeupTime()
	u.dp.btn.Click()
	drawRouted(u, r)
	drawRouted(u, r)
	if _, closedWake := r.WakeupTime(); openWake && !closedWake {
		t.Fatal("the open panel asks for a frame with no input; the closed one does not")
	}
}

// A Stacks change drops the chart entries equal to the old default (they showed no choice of their own) and keeps the
// others; a chart toggled back to the default loses its entry.
func TestStacksChangeKeepsRealChoices(t *testing.T) {
	u, s, r := panelUI(t)
	i := slices.IndexFunc(s.legend[ovCPU], func(r rect) bool { return strings.HasPrefix(r.action, "mode:") })
	if i < 0 {
		t.Fatal("no mode entry in the CPU legend")
	}
	action := s.legend[ovCPU][i].action
	cpu := strings.TrimPrefix(action, "mode:")
	u.settings.ChartLines = map[string]bool{cpu: false, "local:net.total": true}
	u.dp.stacks.btns[1].Click() // Lines
	drawRouted(u, r)
	drawRouted(u, r)
	if u.settings.Stacks != "lines" || !drawnOf(s, ovCPU).lines {
		t.Fatalf("Stacks %q: the CPU chart with an entry equal to the old default still draws as a stack", u.settings.Stacks)
	}
	if v, ok := u.settings.ChartLines["local:net.total"]; !ok || !v {
		t.Fatalf("an entry that differed from the old default was dropped: %v", u.settings.ChartLines)
	}
	s.doAction(layout.Context{}, action) // to a stack: differs from the default, so kept
	if v, ok := u.settings.ChartLines[cpu]; !ok || v {
		t.Fatalf("toggle away from the default: %v", u.settings.ChartLines)
	}
	s.doAction(layout.Context{}, action) // back to the default: no entry
	if _, ok := u.settings.ChartLines[cpu]; ok {
		t.Fatalf("toggle back to the default kept its entry: %v", u.settings.ChartLines)
	}
}

// A held Esc that closed the Display panel must not repeat into the tab's Esc.
func TestHeldEscAfterPanelClose(t *testing.T) {
	u, s, r := panelUI(t)
	s.pinT = 1234
	stubKeys(t, key.NameEscape)
	r.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	drawRouted(u, r)
	if u.dp.open {
		t.Fatal("Esc did not close the panel")
	}
	for range 3 {
		r.Queue(key.Event{Name: key.NameEscape, State: key.Press})
		drawRouted(u, r)
	}
	if s.pinT != 1234 {
		t.Fatal("held Esc repeated into the tab's Esc")
	}
}

// A modal over the open Display panel: Esc cancels the modal only, Tab stays in the modal; a second Esc closes the panel.
func TestModalOverPanel(t *testing.T) {
	u, s, r := panelUI(t)
	s.pinT = 1234
	var m modal
	u.openModal(&m, "t", "", []string{"End", "Cancel"}, 1)
	drawRouted(u, r)
	drawRouted(u, r)
	pressKey(r, key.NameTab, 0)
	drawRouted(u, r)
	if !r.Source().Focused(&m.btns[0]) {
		t.Fatal("Tab left the modal")
	}
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if btn, done := u.modalResult(&m); !done || btn != 1 {
		t.Fatalf("Esc: (%d, %v), want (1, true)", btn, done)
	}
	if !u.dp.open || s.pinT != 1234 {
		t.Fatalf("Esc on the modal: panel open %v pin %d", u.dp.open, s.pinT)
	}
	pressKey(r, key.NameEscape, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if u.dp.open || s.pinT != 1234 {
		t.Fatalf("second Esc: panel open %v pin %d", u.dp.open, s.pinT)
	}
}

// The hidden -display flag opens the panel at the start on a host tab only.
func TestOpenDisplayAtStart(t *testing.T) {
	u, _ := lapUI(t, lapView(t, 300, nil), lvOverview)
	for _, c := range []struct {
		tab  string
		on   bool
		want bool
	}{{tabLocal, false, false}, {tabNetwork, true, false}, {tabSettings, true, false}, {tabRemote, true, true}} {
		u.dp.open, u.tab = false, c.tab
		u.openDisplayAtStart(c.on)
		if u.dp.open != c.want {
			t.Errorf("tab %s flag %v: open %v, want %v", c.tab, c.on, u.dp.open, c.want)
		}
	}
}

// The Glass row's six entries map onto (glass, hard_edges) both ways; Off and Top bars only leave hard_edges alone.
func TestGlassRowMapping(t *testing.T) {
	for i, c := range []struct {
		glass string
		hard  bool
	}{{glassSolid, false}, {glassChrome, false}, {"", false}, {"", true}, {glassWhole, false}, {glassWhole, true}} {
		if got := glassKey(c.glass, c.hard); got != glassKeys[i] {
			t.Errorf("(%q, %v) shows %q, want %q", c.glass, c.hard, got, glassKeys[i])
		}
		st := settings{HardEdges: !c.hard}
		st.setGlass(glassKeys[i])
		if st.Glass != c.glass || (c.glass != glassSolid && c.glass != glassChrome && st.HardEdges != c.hard) {
			t.Errorf("%q stores (%q, %v), want (%q, %v)", glassKeys[i], st.Glass, st.HardEdges, c.glass, c.hard)
		}
		if (c.glass == glassSolid || c.glass == glassChrome) && !st.HardEdges {
			t.Errorf("%q lost hard_edges", glassKeys[i])
		}
	}
	// Off and back to Panels keeps the edge choice.
	st := settings{Glass: "", HardEdges: true}
	st.setGlass(glassSolid)
	if glassKey(st.Glass, st.HardEdges) != glassSolid {
		t.Fatal("Off not shown")
	}
	st.setGlass(glassKey("", st.HardEdges))
	if st.Glass != "" || !st.HardEdges {
		t.Fatalf("Off and back: (%q, %v)", st.Glass, st.HardEdges)
	}
}

// A pick in the panel's Glass dropdown applies at once and is saved.
func TestGlassRowPickSaves(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u, _, r := panelUI(t)
	p := &u.dp
	p.glass.btn.Click()
	drawRouted(u, r)
	drawRouted(u, r)
	if !p.glass.open {
		t.Fatal("the Glass dropdown did not open")
	}
	p.glass.items[5].Click() // Whole window, hard edges
	drawRouted(u, r)
	drawRouted(u, r)
	if u.settings.Glass != glassWhole || !u.settings.HardEdges {
		t.Fatalf("pick: (%q, %v)", u.settings.Glass, u.settings.HardEdges)
	}
	u.settings.saveIfDirty() // what the frame loop does
	if got := loadSettings(); got.Glass != glassWhole || !got.HardEdges {
		t.Fatalf("saved: (%q, %v)", got.Glass, got.HardEdges)
	}
}

// The text and menu font dropdowns hold face and weight in one entry, both ways.
func TestFontRowsMapping(t *testing.T) {
	for _, c := range []struct {
		font, weight, key string
	}{{"", "", "plex"}, {"Roboto", "light", "roboto|light"}, {"Noto Sans", "regular", "noto"}, {"System", "light", "system"}} {
		st := settings{Font: c.font, Weight: c.weight}
		if got := faceKey(st.face()); got != c.key {
			t.Errorf("%q/%q shows %q, want %q", c.font, c.weight, got, c.key)
		}
	}
	st := settings{Font: "Roboto", Weight: "light", MenuFont: "Noto Sans", MenuWeight: "light"}
	st.setFace("system", false)
	if st.Font != "System" || st.Weight != "light" {
		t.Errorf("System font: (%q, %q), want the weight kept", st.Font, st.Weight)
	}
	st.setFace("noto|light", false)
	if st.Font != "Noto Sans" || st.Weight != "light" {
		t.Errorf("Noto Light: (%q, %q)", st.Font, st.Weight)
	}
	st.setFace("", true)
	if st.MenuFont != "" || st.MenuWeight != "" {
		t.Errorf("As text: (%q, %q)", st.MenuFont, st.MenuWeight)
	}
	if k := faceKey(st.menuFace()); k != "noto|light" {
		t.Errorf("menu follows the text: %q", k)
	}
	st.setFace("system", true) // the menu in System font: the weight stays stored, no effect
	if st.MenuFont != "System" || st.MenuWeight != "" || faceKey(st.menuFace()) != "system" {
		t.Errorf("menu System: (%q, %q) shows %q", st.MenuFont, st.MenuWeight, faceKey(st.menuFace()))
	}
	st = settings{Font: "Noto Sans", MenuWeight: "light"} // a stored menu weight with the font following the text
	if k := faceKey(st.menuFace()); k != "noto|light" {
		t.Errorf("menu weight alone shows %q, want noto|light", k)
	}
	st.setFace("roboto", true)
	if st.MenuFont != "Roboto" || st.MenuWeight != "regular" || faceKey(st.menuFace()) != "roboto" {
		t.Errorf("menu Roboto: (%q, %q)", st.MenuFont, st.MenuWeight)
	}
}

// The Glass row's tooltip shows only after the hover delay over the row, and at 150 % it lies inside the window: its
// pixels (the frame with it against the frame without) stay within the window and are as tall as its wrapped text.
func TestGlassTipShowsAndFits(t *testing.T) {
	const scale = 1.5
	size := image.Pt(1920, 1048)
	w, err := headless.NewWindow(size.X, size.Y)
	if err != nil {
		t.Skipf("no headless renderer: %v", err)
	}
	defer w.Release()
	u, _, r := panelUI(t)
	p := &u.dp
	t0 := time.Now()
	frame := func(at time.Time) *image.RGBA {
		var ops op.Ops
		u.layout(layout.Context{Ops: &ops, Now: at, Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale}, Constraints: layout.Exact(size), Source: r.Source()})
		r.Frame(&ops)
		if err := w.Frame(&ops); err != nil {
			t.Fatal(err)
		}
		img := image.NewRGBA(image.Rectangle{Max: size})
		if err := w.Screenshot(img); err != nil {
			t.Fatal(err)
		}
		return img
	}
	frame(t0)
	frame(t0)
	dp := func(v int) int { return int(float32(v)*scale + 0.5) }
	if slices.Contains(p.drawn, glassText) {
		t.Fatal("the tip is laid out before any hover")
	}
	// the row's place on screen: the first point, scanning up from the panel's bottom, where a hover starts the tip's timer
	x := size.X - dp(4) - dp(displayPanelDp) + dp(12) + dp(10)
	for y := size.Y - dp(60); y > 0 && !p.glassTip.Hover.Active; y -= 4 {
		r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(x), float32(y))})
		frame(t0)
		frame(t0)
	}
	if !p.glassTip.Hover.Active {
		t.Fatal("hovering the panel never reached the Glass row's tip area")
	}
	before := frame(t0.Add(599 * time.Millisecond)) // same pointer, tip not yet shown
	if slices.Contains(p.drawn, glassText) {
		t.Fatal("the tip showed before the hover delay")
	}
	frame(t0.Add(600 * time.Millisecond))
	after := frame(t0.Add(time.Second)) // past the fade
	if !slices.Contains(p.drawn, glassText) {
		t.Fatal("no tip after the hover delay: the row's TipArea is not wired")
	}
	// The tip is a filled box: each of its rows is one long run of changed pixels. Elsewhere the live charts move, in
	// shorter runs apart from it. The scan covers the whole window, so a tip moved off the panel is found.
	box := image.Rectangle{}
	for y := 0; y < size.Y; y++ {
		x0, x1, from, last := 0, 0, -1, -1 // the row's longest run; a gap under dp(12) (a glyph alike in both) joins it
		for x := 0; x <= size.X; x++ {
			if o := y*before.Stride + x*4; x < size.X && !slices.Equal(before.Pix[o:o+4], after.Pix[o:o+4]) {
				if from < 0 || x-last > dp(12) {
					from = x
				}
				last = x
			}
			if from >= 0 && (x == size.X || x-last > dp(12)) {
				if last+1-from > x1-x0 {
					x0, x1 = from, last+1
				}
				from = -1
			}
		}
		if x1-x0 >= dp(100) {
			box = box.Union(image.Rect(x0, y, x1, y+1))
		}
	}
	// Pixels past the window's edge are never drawn, so a clipped tip ends on the edge: a whole tip keeps off all four.
	if inner := image.Rect(1, 1, size.X-1, size.Y-1); box.Empty() || !box.In(inner) {
		t.Fatalf("the tip's pixels %v reach the window's edge or are none (window %v): clipped", box, size)
	}
	if box.Dx() > dp(displayPanelDp) || box.Dy() > dp(200) {
		t.Errorf("the tip's box %v is not tip-sized: the scan caught more than the tip", box)
	}
	// the panel's own bottom edge: the rows clip the tip there if it ran past
	panelBottom := size.Y - dp(4)
	if box.Max.Y > panelBottom {
		t.Errorf("the tip reaches y=%d, past the panel's bottom %d", box.Max.Y, panelBottom)
	}
	t.Logf("tip box %v, panel bottom %d", box, panelBottom)
}
