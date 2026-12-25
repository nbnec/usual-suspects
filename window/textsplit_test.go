package main

import (
	"image"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"gioui.org/io/event"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
)

// splitSizes are measured sizes on either side of the Text/Interface split.
type splitSizes struct {
	// Interface
	settingsY  int         // the Settings body: the last section's top
	toggleRow  image.Point // the Settings body's first toggle row (switch and label)
	panelY     int         // the Display panel's rows: the lowest row's bottom
	stacksRow  image.Point // the Display panel's Stacks row
	barCaption image.Point // the top bar's "View" caption
	tabCell    image.Point // the top bar's tabLocal tab
	button     image.Point // a dialog's "Cancel" button
	// Text
	legend image.Point // the local CPU chart's first legend entry
	status image.Point // a status-bar item: its natural width, and the strip's height
	tableH int         // the Processes table's rows, in total
}

// measureSplit draws a demo window with the display settings set by mod (as the panel sets them) and measures it.
func measureSplit(t *testing.T, mod func(*settings)) splitSizes {
	t.Helper()
	size, now := image.Pt(1920, 1048), time.Now().Unix()
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	u.setDisplay(mod)
	for _, h := range u.hosts {
		demoHost(h, now)
	}
	var m splitSizes
	u.tab = tabLocal
	s := u.hosts[1].tab
	u.openDisplay()
	drawAt(u, size, 1)
	drawAt(u, size, 1)
	if len(s.legend[ovCPU]) == 0 {
		t.Fatal("no CPU legend drawn")
	}
	m.legend = s.legend[ovCPU][0].r.Size()
	for i, sp := range u.dp.spans {
		m.panelY = max(m.panelY, sp.Max.Y)
		if u.dp.tags[i] == event.Tag(&u.dp.stacks.btns[0]) {
			m.stacksRow = sp.Size()
		}
	}
	if m.stacksRow == (image.Point{}) {
		t.Fatal("no Stacks row in the Display panel")
	}

	g := layout.Context{Ops: new(op.Ops), Metric: unit.Metric{PxPerDp: 1, PxPerSp: u.settings.textScale()},
		Constraints: layout.Constraints{Max: image.Pt(4000, 4000)}}
	item := hdrItem{"daybook data 0 s old", darkTok.Text2}
	m.status = image.Pt(natural(u, g, item), u.statusStrip(g, []hdrItem{item}).Size.Y)
	m.barCaption = u.barCaption(g, "View").Size
	m.tabCell = u.tabCell(g, 2).Size
	var b widget.Clickable
	d, _ := u.button(g, &b, "Cancel", false)
	m.button = d.Size

	s.lview = lvProcs
	blockPoll(t, s)
	setList(s, demoProcs(true, now).Rows)
	drawAt(u, size, 1)
	drawAt(u, size, 1)
	if m.tableH = s.proc.tbl.list.Position.Length; m.tableH == 0 {
		t.Fatal("no process table drawn")
	}

	u.tab = tabSettings
	drawAt(u, size, 1)
	drawAt(u, size, 1)
	m.settingsY = u.stg.secY[len(u.stg.secY)-1]
	for i, tag := range u.stg.tags {
		if _, ok := tag.(*widget.Bool); ok {
			m.toggleRow = u.stg.spans[i].Size()
			break
		}
	}
	if m.toggleRow == (image.Point{}) {
		t.Fatal("no toggle row in the Settings body")
	}
	return m
}

// Text is the dashboard (charts, tables, the status bar); Interface is everything else (the Settings tab, the top
// bar, buttons and dialogs, the Display panel). Each side's font and size leave the other's sizes alone.
func TestTextInterfaceSplit(t *testing.T) {
	ifaceSame := func(a, b splitSizes) bool {
		return a.settingsY == b.settingsY && a.toggleRow == b.toggleRow && a.panelY == b.panelY && a.stacksRow == b.stacksRow &&
			a.barCaption == b.barCaption && a.tabCell == b.tabCell && a.button == b.button
	}
	// ifaceAllDiffer reports, one error each, the single-control interface sizes that did not change.
	ifaceAllDiffer := func(what string, a, b splitSizes) {
		t.Helper()
		for _, c := range []struct {
			name string
			x, y image.Point
		}{{"Settings toggle row", a.toggleRow, b.toggleRow}, {"Display panel Stacks row", a.stacksRow, b.stacksRow},
			{"top-bar caption", a.barCaption, b.barCaption}, {"tab", a.tabCell, b.tabCell}, {"dialog button", a.button, b.button}} {
			if c.x == c.y {
				t.Errorf("%s: the %s stayed %v", what, c.name, c.x)
			}
		}
	}
	textSame := func(a, b splitSizes) bool {
		return a.legend == b.legend && a.status == b.status && a.tableH == b.tableH
	}
	textAllDiffer := func(a, b splitSizes) bool {
		return a.legend != b.legend && a.status != b.status && a.tableH != b.tableH
	}

	// Interface to Roboto 14 sp: the interface grows, the dashboard does not.
	base := measureSplit(t, func(*settings) {})
	iface := measureSplit(t, func(st *settings) { st.setFace("roboto", true); st.MenuSize = 14 })
	ifaceAllDiffer("Interface Roboto 14", base, iface)
	if !textSame(base, iface) {
		t.Errorf("Interface Roboto 14: the dashboard changed\n%+v\n%+v", base, iface)
	}

	// The reverse: with Interface set on its own (Plex 13 sp), Text to Noto Sans at 125 % changes only the dashboard.
	own := func(st *settings) { st.setFace("plex", true); st.MenuSize = 13 }
	pinned := measureSplit(t, own)
	if !ifaceSame(base, pinned) { // Plex 13 sp is what "As text" gives at the defaults
		t.Errorf("Interface Plex 13 differs from As text at the defaults\n%+v\n%+v", base, pinned)
	}
	text := measureSplit(t, func(st *settings) { own(st); st.setFace("noto", false); st.TextSize = 125 })
	if !textAllDiffer(pinned, text) {
		t.Errorf("Text Noto 125 %%: some dashboard size did not change\n%+v\n%+v", pinned, text)
	}
	if !ifaceSame(pinned, text) {
		t.Errorf("Text Noto 125 %%: the interface changed\n%+v\n%+v", pinned, text)
	}

	// "As text" follows the Text size and its % scaling.
	follow := measureSplit(t, func(st *settings) { st.TextSize = 125 })
	ifaceAllDiffer("As text at 125 %", base, follow)
}

// menu_size 0 is "As text" (the Interface theme's TextSize 16, Body2's own); an explicit size ignores the Text size.
func TestInterfaceSizeSetting(t *testing.T) {
	for _, c := range []struct {
		menu, text int
		want       unit.Sp // a 13-sp interface text, in Sp at 1 px per Sp before the Text scale
	}{{0, 0, 13}, {0, 125, 13}, {11, 0, 11}, {14, 0, 14}, {11, 125, 11 / 1.25}, {14, 90, 14 / 0.9}} {
		s := &settings{MenuSize: c.menu, TextSize: c.text}
		if got := 13 * s.ifaceTextSize() / 16; got < c.want-1e-4 || got > c.want+1e-4 {
			t.Errorf("menu_size %d at text %d: 13 sp is %v, want %v", c.menu, c.text, got, c.want)
		}
	}
	if s, n := loadQuiet(t, `{"menu_size":0}`); n != 0 || s.ifaceTextSize() != 16 {
		t.Fatalf("menu_size 0: %d notes, TextSize %v", n, s.ifaceTextSize())
	}
}

// At 150 % with 125 % text and a Light font in both rows, the Text and Interface rows wrap instead of squeezing: each
// dropdown keeps its natural width inside the panel, and each size dropdown goes under its font (label, font, size).
func TestDisplayFontRowsWrap(t *testing.T) {
	scale := float32(1.5)
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	for _, h := range u.hosts {
		demoHost(h, time.Now().Unix())
	}
	u.setDisplay(func(st *settings) { st.TextSize = 125; st.setFace("plex|light", false); st.setFace("plex|light", true) })
	u.tab = tabLocal
	u.openDisplay()
	drawAt(u, image.Pt(1920, 1048), scale)
	drawAt(u, image.Pt(1920, 1048), scale)
	p := &u.dp
	g := layout.Context{Ops: new(op.Ops), Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale * 1.25},
		Constraints: layout.Constraints{Max: image.Pt(4000, 4000)}}
	room := g.Dp(displayPanelDp - 24) // the rows' width inside the 12-dp inset
	natural := func(label string) image.Point {
		d, _ := u.dropdown(g, &dropdown{}, []string{label}, 0)
		return d.Size
	}
	labelH := u.ctlText(g, "Text", darkTok.Text1).Size.Y
	for _, c := range []struct {
		name       string
		font, size *dropdown
		fl, sl     string
	}{{"Text", &p.font, &p.size, "IBM Plex Sans Light", "125 %"}, {"Interface", &p.menuFont, &p.menuSize, "IBM Plex Sans Light", "As text"}} {
		fn, sn := natural(c.fl), natural(c.sl)
		if c.font.size != fn || c.size.size != sn {
			t.Errorf("%s row: font field %v (natural %v), size field %v (natural %v)", c.name, c.font.size, fn, c.size.size, sn)
		}
		if fn.X > room || sn.X > room || fn.X+g.Dp(4)+sn.X <= room {
			t.Fatalf("%s row: font %d and size %d px in %d px: the case no longer needs the size under the font", c.name, fn.X, sn.X, room)
		}
		i := slices.Index(p.tags, event.Tag(&c.size.btn))
		if i < 0 {
			t.Fatalf("%s row: no size dropdown tag", c.name)
		}
		if h, want := p.spans[i].Dy(), labelH+fn.Y+sn.Y+2*g.Dp(4); h != want {
			t.Errorf("%s row %d px high, want label, font and size stacked: %d (label %d, font %v, size %v, fields %v %v)", c.name, h, want, labelH, fn, sn, c.font.size, c.size.size)
		}
	}
}

// pairRow keeps both widgets at their natural size: side by side when they fit, else b under a; never wider than w.
func TestPairRow(t *testing.T) {
	g := layout.Context{Ops: new(op.Ops), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Constraints{Max: image.Pt(4000, 4000)}}
	box := func(w, h int) layout.Widget {
		return func(layout.Context) layout.Dimensions { return layout.Dimensions{Size: image.Pt(w, h)} }
	}
	for _, c := range []struct {
		w      int
		spread bool
		want   image.Point
	}{{100, false, image.Pt(74, 20)}, {100, true, image.Pt(100, 20)}, {60, true, image.Pt(40, 34)}} {
		if d, _ := pairRow(g, c.w, 4, c.spread, box(40, 20), box(30, 10)); d.Size != c.want {
			t.Errorf("w %d spread %v: %v, want %v", c.w, c.spread, d.Size, c.want)
		}
	}
}
