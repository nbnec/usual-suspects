package main

import (
	"image"
	"slices"
	"strings"
	"testing"

	"gioui.org/io/key"
	"gioui.org/layout"
)

// A shortened legend name shows in full on the sticky entry (click) or the entry under the pointer (hover); the value
// stays, and the mode changes nothing but the text.
func TestLegendExpand(t *testing.T) {
	const short = "Defender Antivirus"
	text := func(t *testing.T, s *srvTab) string { // without the mark of the layer under the pointer
		t.Helper()
		return strings.TrimPrefix(entryOf(t, s, ovCPU, defKey).text, "▸ ")
	}
	expanded := func(t *testing.T, s *srvTab) bool {
		t.Helper()
		return strings.HasPrefix(text(t, s), "■ "+defName+" ")
	}
	rectOf := func(t *testing.T, s *srvTab) image.Rectangle {
		t.Helper()
		for _, l := range s.legend[ovCPU] {
			if l.name == defKey {
				return l.r
			}
		}
		t.Fatalf("no legend rect %q", defKey)
		return image.Rectangle{}
	}
	mid := func(r image.Rectangle) (int, int) { return (r.Min.X + r.Max.X) / 2, (r.Min.Y + r.Max.Y) / 2 }

	t.Run("click", func(t *testing.T) {
		u, s := defLapUI(t)
		at := func(x, y int) { s.hoverX, s.hoverY, s.hoverChart = x, y, ovCPU }
		u.settings.Proc.Names = "friendly"
		drawFrames(u, 2)
		short0 := text(t, s)
		if !strings.HasPrefix(short0, "■ "+short+" ") {
			t.Fatalf("not shortened: %q", short0)
		}
		at(mid(rectOf(t, s))) // hovering does not expand in click mode
		drawFrames(u, 2)
		if expanded(t, s) {
			t.Fatal("click mode: a hovered entry expanded")
		}
		x, y := mid(rectOf(t, s))
		s.pressX, s.pressY, s.pressChart = x, y, ovCPU
		s.release(layout.Context{}, x, 0)
		s.hoverX = -1
		drawFrames(u, 1)
		if got := text(t, s); s.sticky != defKey || got != strings.Replace(short0, short, defName, 1) {
			t.Fatalf("sticky %q: text %q, want %q", s.sticky, got, strings.Replace(short0, short, defName, 1))
		}
		s.toggleSticky(defKey, focusProc)
		drawFrames(u, 1)
		if expanded(t, s) {
			t.Fatal("unsticky entry still expanded")
		}
		s.pinT = 0 // a plot click on the layer pins it: sticky from the plot expands too
		px, py := pixelOf(t, s, ovCPU, defKey)
		s.pressX, s.pressY, s.pressChart = px, py, ovCPU
		s.release(layout.Context{}, px, 0)
		drawFrames(u, 1)
		if s.sticky != defKey || !expanded(t, s) {
			t.Fatalf("plot click: sticky %q, legend %q", s.sticky, text(t, s))
		}

		// The mode switch changes the text only: sticky, the pin, the box and every colour stay.
		d0, sticky, pin := drawnOf(s, ovCPU), s.sticky, s.pinT
		u.settings.Proc.Expand = "hover"
		drawFrames(u, 1)
		d1 := drawnOf(s, ovCPU)
		if expanded(t, s) || s.sticky != sticky || s.pinT != pin || d1.pinned != d0.pinned || !slices.Equal(d1.cols, d0.cols) {
			t.Fatalf("hover mode: expanded %v sticky %q/%q pin %d/%d boxed %q/%q cols %v/%v", expanded(t, s), s.sticky, sticky,
				s.pinT, pin, d1.pinned, d0.pinned, d1.cols, d0.cols)
		}
		u.settings.Proc.Expand = "anything" // not validated at load: read as click
		drawFrames(u, 1)
		if !expanded(t, s) {
			t.Fatal("an unknown Expand value is not click")
		}
	})

	t.Run("hover", func(t *testing.T) {
		u, s := defLapUI(t)
		at := func(x, y int) { s.hoverX, s.hoverY, s.hoverChart = x, y, ovCPU }
		u.settings.Proc.Names = "friendly"
		u.settings.Proc.Expand = "hover"
		pin := s.pinT
		drawFrames(u, 2)
		r0 := rectOf(t, s)
		at(pixelOf(t, s, ovCPU, defKey)) // the layer in the plot: no legend entry expands
		drawFrames(u, 2)
		if expanded(t, s) {
			t.Fatal("a pointer in the plot expanded the legend")
		}
		hx, _ := mid(r0)
		at(hx, r0.Max.Y+1) // under the legend row at the x the hover below uses: the same values, so the same widths
		drawFrames(u, 2)
		short0, r0 := text(t, s), rectOf(t, s)
		if !strings.HasPrefix(short0, "■ "+short+" ") || hx < r0.Min.X || hx >= r0.Max.X || expanded(t, s) {
			t.Fatalf("not shortened: %q, rect %v, x %d", short0, r0, hx)
		}
		at(hx, (r0.Min.Y+r0.Max.Y)/2)
		drawFrames(u, 2)
		r1 := rectOf(t, s)
		if got := text(t, s); got != strings.Replace(short0, short, defName, 1) || r1.Max.X <= r0.Max.X {
			t.Fatalf("hovered: text %q, rect %v (short %v)", got, r1, r0)
		}
		// A press on the expanded tail keeps the entry expanded and toggles sticky; no moment is pinned.
		x, y := r1.Max.X-2, (r1.Min.Y+r1.Max.Y)/2
		if x < r0.Max.X {
			t.Fatalf("tail %d is inside the short entry %v", x, r0)
		}
		at(x, y)
		s.pressing, s.pressX, s.pressY, s.pressChart, s.dragX = true, x, y, ovCPU, x
		drawFrames(u, 1)
		if !expanded(t, s) {
			t.Fatal("the press frame shrank the entry")
		}
		s.release(layout.Context{}, x, 0)
		s.pressing = false
		if s.sticky != defKey || s.pinT != pin {
			t.Fatalf("press on the tail: sticky %q, pin %d (was %d)", s.sticky, s.pinT, pin)
		}
		s.hoverX = -1
		drawFrames(u, 1)
		if expanded(t, s) {
			t.Fatal("hover mode: the sticky entry expanded with the pointer away")
		}
		// Hover expands what a click would: a Network program entry (another chart) matches the process by comm.
		s.toggleSticky(defKey, focusProc)
		s.legend[chStorage] = []rect{{r: image.Rect(0, 0, 10, 10), name: "msmpeng", kind: focusNet}} // a chart this view does not draw
		s.hoverX, s.hoverY, s.hoverChart = 5, 5, chStorage
		drawFrames(u, 1)
		if !expanded(t, s) {
			t.Fatalf("a hovered net entry did not expand the process entry: %q", text(t, s))
		}
	})
}

// Expand short names: "On click" by default, sits in Settings › Processes with its caption, and survives a reload.
func TestExpandSetting(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u, r := settingsUI(t)
	const want = "A shortened or cut legend name shows in full when you click it (or hover over it, if chosen). The hover label always shows the full name."
	if got := strings.Join(expandCaption[:], " "); got != want {
		t.Fatalf("caption %q", got)
	}
	pu, _, pr := panelUI(t) // Settings only, not the Display panel
	drawRouted(pu, pr)
	for _, l := range expandCaption {
		if !slices.Contains(u.stg.drawn, l) || slices.Contains(pu.dp.drawn, l) {
			t.Fatalf("caption line %q: in Settings %v, in the Display panel %v", l, slices.Contains(u.stg.drawn, l), slices.Contains(pu.dp.drawn, l))
		}
	}
	d := &u.stg.expand
	r.Source().Execute(key.FocusCmd{Tag: &d.btn})
	drawRouted(u, r)
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	if !d.open || d.hi != 0 || u.settings.Proc.Expand != "" {
		t.Fatalf("default: open %v highlighted %d expand %q", d.open, d.hi, u.settings.Proc.Expand)
	}
	pressKey(r, key.NameDownArrow, 0)
	drawRouted(u, r)
	pressKey(r, key.NameReturn, 0)
	drawRouted(u, r)
	if u.settings.Proc.Expand != "hover" {
		t.Fatalf("picked On hover: expand %q", u.settings.Proc.Expand)
	}
	u.settings.save()
	if got := newUI(newStore()).settings.Proc.Expand; got != "hover" {
		t.Fatalf("reloaded %q", got)
	}
}
