package main

import (
	"fmt"
	"image"
	"strings"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/unit"
)

// plainCtx measures at 1 px per dp, as drawRouted draws.
func plainCtx() layout.Context { return layout.Context{Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}} }

// On the 1920x1048 test frame the divider's left edge is 4 (inset) + 300 (the panel, divider included) dp from the right.
const (
	divX0 = 1920 - 4 - sidePanelDp
	divY  = 500
)

func sideEvUI(t *testing.T) (*ui, *srvTab, *input.Router) {
	t.Helper()
	stubKeys(t)
	var evs []serverEvent
	for i := range 12 {
		evs = append(evs, serverEvent{T: wallNow().Unix() - 10 - int64(i), Kind: "reboot", Text: fmt.Sprint("e", i)})
	}
	u, s := evLapUI(t, lvOverview, evs)
	r := new(input.Router)
	drawRouted(u, r)
	drawRouted(u, r)
	return u, s, r
}

// dragDivider presses the divider where it stands at the default width, moves the pointer by dx (negative: left, wider
// panel) and releases, drawing a frame after each step.
func dragDivider(u *ui, r *input.Router, from image.Point, dx int) {
	pos := func(p image.Point) f32.Point { return f32.Pt(float32(p.X), float32(p.Y)) }
	r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pos(from)})
	drawRouted(u, r)
	to := from.Add(image.Pt(dx, 0))
	r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pos(to)})
	drawRouted(u, r)
	r.Queue(pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: pos(to)})
	drawRouted(u, r)
	drawRouted(u, r)
}

// A drag and a collapse move only the charts' width: the stream's range and step, and the data behind them, stay.
func TestSidePanelResizeKeepsStream(t *testing.T) {
	u, s, r := sideEvUI(t)
	plot0, key0, gen0 := s.axis.X1-s.axis.X0, s.demoKey, s.demoGen
	nominal := serverPlotW(1920, plainCtx())
	dragDivider(u, r, image.Pt(divX0+3, divY), -150) // 300 -> 450
	if got := u.settings.SidePanelDp; got != 450 {
		t.Fatalf("SidePanelDp %d after the drag, want 450", got)
	}
	if plot := s.axis.X1 - s.axis.X0; plot != plot0-150 {
		t.Fatalf("plot width %d after a 150-dp drag, was %d", plot, plot0)
	}
	u.settings.SidePanelCollapsed = true
	drawRouted(u, r)
	drawRouted(u, r)
	if plot := s.axis.X1 - s.axis.X0; plot <= plot0 {
		t.Fatalf("plot width %d collapsed, want more than %d at 300", plot, plot0)
	}
	if s.demoKey != key0 || s.demoGen != gen0 || serverPlotW(1920, plainCtx()) != nominal {
		t.Fatalf("stream key %v gen %d plotW %d, want %v %d %d", s.demoKey, s.demoGen, serverPlotW(1920, plainCtx()), key0, gen0, nominal)
	}
	if u.cur.name != tabLocal || u.sv != s {
		t.Fatal("the tab changed")
	}
}

// The width is clamped to [220, min(600, a third of the body)] dp at drag and at use.
func TestSidePanelWidthClamped(t *testing.T) {
	for _, c := range []struct {
		set  int
		body float32
		want int
	}{{0, 1912, 300}, {450, 1912, 450}, {100, 1912, 220}, {5000, 1912, 600}, {600, 900, 300}, {450, 300, 220}, {-3, 1912, 220}} {
		if got := sideWidthDp(c.set, c.body); got != c.want {
			t.Errorf("sideWidthDp(%d, %v) = %d, want %d", c.set, c.body, got, c.want)
		}
	}
	u, _, r := sideEvUI(t)
	dragDivider(u, r, image.Pt(divX0+3, divY), -1000)
	if got := u.settings.SidePanelDp; got != 600 {
		t.Fatalf("a drag far left set %d, want 600", got)
	}
	dragDivider(u, r, image.Pt(1920-4-600+3, divY), 1000)
	if got := u.settings.SidePanelDp; got != 220 {
		t.Fatalf("a drag far right set %d, want 220", got)
	}
	clickAt(r, image.Pt(1920-4-220+3, divY))
	clickAt(r, image.Pt(1920-4-220+3, divY)) // a double-click resets to 300
	drawRouted(u, r)
	drawRouted(u, r)
	if got := u.settings.SidePanelDp; got != 0 {
		t.Fatalf("a double-click left %d, want 0 (the default 300)", got)
	}
}

func TestSidePanelWidthSaved(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u, _, r := sideEvUI(t)
	u.settings.noSave = false
	dragDivider(u, r, image.Pt(divX0+3, divY), -100)
	u.settings.SidePanelCollapsed = true
	u.settings.save()
	got := loadSettings()
	if got.SidePanelDp != 400 || !got.SidePanelCollapsed {
		t.Fatalf("loaded %d collapsed %v, want 400 true", got.SidePanelDp, got.SidePanelCollapsed)
	}
}

// Collapsed, the panel is a 34-dp strip with the range's event count (the number the panel would list).
func TestSidePanelCollapsedShowsCount(t *testing.T) {
	u, s, r := sideEvUI(t)
	if !strings.Contains(strings.Join(s.sideLines, "\n"), "of 12 events") {
		t.Fatalf("the open panel does not list 12 events:\n%v", s.sideLines)
	}
	open := s.axis.X1
	u.settings.SidePanelCollapsed = true
	drawRouted(u, r)
	drawRouted(u, r)
	if strings.Join(s.sideLines, "\n") != "12 events" {
		t.Fatalf("strip lines %q, want just the count", s.sideLines)
	}
	if got := s.axis.X1 - open; got != 300-34 {
		t.Fatalf("charts gained %d px, want %d: the strip is exactly 34 dp, no dead space", got, 300-34)
	}
	s.data.Events = s.data.Events[:1]
	drawRouted(u, r)
	if strings.Join(s.sideLines, "\n") != "1 event" {
		t.Fatalf("strip lines %q, want 1 event", s.sideLines)
	}
}

// The collapse control is a Tab stop and Enter works it; focus follows to the control that replaces it; the ring
// shows for keyboard focus only.
func TestSidePanelKeyboard(t *testing.T) {
	u, s, r := sideEvUI(t)
	tab := func() {
		r.WakeupTime()
		r.Queue(input.SystemEvent{Event: key.Event{Name: key.NameTab, State: key.Press}})
		if _, handled := r.WakeupTime(); !handled {
			r.MoveFocus(key.FocusForward)
		}
		drawRouted(u, r)
	}
	focus := func(tag event.Tag) {
		t.Helper()
		for k := 0; k < 200 && !r.Source().Focused(tag); k++ {
			tab()
		}
		if !r.Source().Focused(tag) {
			t.Fatal("Tab never reached the control")
		}
	}
	focus(&s.side.collapse)
	drawRouted(u, r)
	if !s.side.ring {
		t.Fatal("no focus ring on the keyboard-focused collapse control")
	}
	pressKey(r, key.NameReturn, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if !u.settings.SidePanelCollapsed || !r.Source().Focused(&s.side.expand) {
		t.Fatalf("Enter: collapsed %v, expand control focused %v", u.settings.SidePanelCollapsed, r.Source().Focused(&s.side.expand))
	}
	pressKey(r, key.NameReturn, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if u.settings.SidePanelCollapsed || !r.Source().Focused(&s.side.collapse) {
		t.Fatalf("Enter on the strip: collapsed %v, collapse control focused %v", u.settings.SidePanelCollapsed, r.Source().Focused(&s.side.collapse))
	}
	// a mouse click on the strip expands it and leaves no ring
	u.settings.SidePanelCollapsed = true
	drawRouted(u, r)
	drawRouted(u, r)
	clickAt(r, image.Pt(1920-4-17, divY))
	drawRouted(u, r)
	drawRouted(u, r)
	if u.settings.SidePanelCollapsed || s.side.ring {
		t.Fatalf("a click on the strip: collapsed %v, ring %v", u.settings.SidePanelCollapsed, s.side.ring)
	}
}

// After a drag and after a collapse the pointer still maps through the new axis: the plot's last pixel is the axis's.
func TestSidePanelHoverFollowsAxis(t *testing.T) {
	u, s, r := sideEvUI(t)
	check := func(what string) {
		t.Helper()
		o := chartOrigin(t, u, s, r, ovCPU)
		x := s.axis.X1 - 2
		r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(o.X+x), float32(o.Y+s.hoverY))})
		drawRouted(u, r)
		if s.hoverX != x {
			t.Fatalf("%s: hover %d at the plot's right edge %d (axis %d..%d)", what, s.hoverX, x, s.axis.X0, s.axis.X1)
		}
	}
	dragDivider(u, r, image.Pt(divX0+3, divY), -150)
	check("after a drag")
	u.settings.SidePanelCollapsed = true
	drawRouted(u, r)
	drawRouted(u, r)
	check("collapsed")
}
