package main

import (
	"image"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"usualsuspects/ui/theme"
)

// ctl lays out just the controls under test through an input.Router.
type ctl struct {
	u *ui
	r *input.Router
}

func newCtl() *ctl {
	th := material.NewTheme()
	th.Shaper, th.Face = theme.Shaper(theme.PlexSans, theme.Regular)
	mth := *th
	return &ctl{u: &ui{th: th, mth: &mth, tok: theme.Dark(), settings: &settings{}}, r: new(input.Router)}
}

// draw runs one frame of w, as a column of controls 300 dp wide.
func (c *ctl) draw(w layout.Widget) { c.drawAt(time.Now(), w) }

// drawAt is draw with a simulated frame time.
func (c *ctl) drawAt(now time.Time, w layout.Widget) {
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: now, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Constraints{Max: image.Pt(300, 400)}, Source: c.r.Source()}
	w(gtx)
	c.r.Frame(&ops)
}

func (c *ctl) click(at image.Point) {
	p := f32.Pt(float32(at.X), float32(at.Y))
	c.r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: p})
}

func (c *ctl) press(name key.Name) {
	c.r.Queue(key.Event{Name: name, State: key.Press}, key.Event{Name: name, State: key.Release})
}

func TestSegmentedPicks(t *testing.T) {
	c := newCtl()
	var s segmented
	sel := 0
	var width int
	w := func(gtx layout.Context) layout.Dimensions {
		d, n := c.u.segmented(gtx, &s, []string{"A", "B"}, sel)
		sel, width = n, d.Size.X
		return d
	}
	c.draw(w)
	c.click(image.Pt(width-10, 5)) // inside the second segment, left of its 4 dp gap
	c.draw(w)
	c.draw(w)
	if sel != 1 {
		t.Fatalf("selection %d after clicking the second segment, want 1", sel)
	}
}

func TestSegmentedDisabledIgnoresInput(t *testing.T) {
	c := newCtl()
	var s segmented
	s.disabled = true
	sel, width := 0, 0
	w := func(gtx layout.Context) layout.Dimensions {
		d, n := c.u.segmented(gtx, &s, []string{"A", "B"}, sel)
		sel, width = n, d.Size.X
		return d
	}
	c.draw(w)
	c.click(image.Pt(width-10, 5))
	c.r.MoveFocus(key.FocusForward)
	c.press(key.NameSpace)
	c.draw(w)
	c.draw(w)
	if sel != 0 {
		t.Fatalf("selection %d on a disabled control, want 0", sel)
	}
}

func TestToggleFlips(t *testing.T) {
	c := newCtl()
	var b widget.Bool
	w := func(gtx layout.Context) layout.Dimensions { return c.u.toggle(gtx, &b, "on") }
	c.draw(w)
	c.click(image.Pt(5, 5))
	c.draw(w)
	c.draw(w)
	if !b.Value {
		t.Fatal("a click did not flip the toggle")
	}
}

// typeText types s into the focused editor.
func (c *ctl) typeText(s string) {
	if s != "" {
		c.r.Queue(key.EditEvent{Text: s})
	}
}

// numCtl is a number field on a harness, focused, with the last result kept.
func numCtl(f *numberField) (c *ctl, draw func(), res func() (float64, bool)) {
	c = newCtl()
	var got float64
	var ok bool
	w := func(gtx layout.Context) layout.Dimensions {
		d, v, k := c.u.numberInput(gtx, f, "s")
		got, ok = v, k
		return d
	}
	draw = func() { c.draw(w) }
	draw()
	c.r.MoveFocus(key.FocusForward)
	draw()
	return c, draw, func() (float64, bool) { return got, ok }
}

func TestNumberFieldRejects(t *testing.T) {
	f := &numberField{min: 1, max: 100}
	f.set(7)
	c, draw, res := numCtl(f)
	for _, tc := range []struct{ in, err string }{
		{"abc", "not a number"}, {"", "not a number"}, {"NaN", "not a number"}, {"Inf", "not a number"},
		{"1e2", "not a number"}, {"0x1p3", "not a number"}, {"-5", "minimum 1"}, {"150", "maximum 100"},
	} {
		f.ed.SetText("")
		c.typeText(tc.in)
		c.press(key.NameReturn)
		draw()
		if got, ok := res(); ok || got != 7 || f.err != tc.err {
			t.Errorf("%q: got (%v, %v) err %q, want (7, false) err %q", tc.in, got, ok, f.err, tc.err)
		}
	}
	f.ed.SetText("")
	c.typeText(" 042")
	c.press(key.NameReturn)
	draw()
	if got, ok := res(); !ok || got != 42 || f.err != "" || f.ed.Text() != "42" {
		t.Fatalf("42: got (%v, %v) err %q text %q, want (42, true), no error, text 42", got, ok, f.err, f.ed.Text())
	}
	c.press(key.NameReturn) // the same value again is not a change
	draw()
	if _, ok := res(); ok {
		t.Fatal("committing the same value reported a change")
	}
}

func TestNumberFieldWhole(t *testing.T) {
	f := &numberField{min: 1, max: 8, whole: true}
	f.set(3)
	c, draw, res := numCtl(f)
	f.ed.SetText("")
	c.typeText("2.5")
	c.press(key.NameReturn)
	draw()
	if got, ok := res(); ok || got != 3 || f.err != "whole number" {
		t.Fatalf("2.5: got (%v, %v) err %q, want (3, false) whole number", got, ok, f.err)
	}
	f.ed.SetText("")
	c.typeText("5")
	c.press(key.NameReturn)
	draw()
	if got, ok := res(); !ok || got != 5 {
		t.Fatalf("5: got (%v, %v), want (5, true)", got, ok)
	}
}

func TestSetKeepsTypingWhileFocused(t *testing.T) {
	f := &numberField{min: 1, max: 100}
	c, draw, _ := numCtl(f) // focused after numCtl
	f.ed.SetText("")
	c.typeText("12")
	draw()
	f.set(50)
	if f.ed.Text() != "12" {
		t.Fatalf("set overwrote typing: %q", f.ed.Text())
	}
	tf := &textField{}
	c2 := newCtl()
	w := func(gtx layout.Context) layout.Dimensions { d, _, _ := c2.u.textField(gtx, tf, ""); return d }
	c2.draw(w)
	c2.r.MoveFocus(key.FocusForward)
	c2.draw(w)
	c2.typeText("ab")
	c2.draw(w)
	tf.set("zzz")
	if tf.ed.Text() != "ab" {
		t.Fatalf("set overwrote typing: %q", tf.ed.Text())
	}
}

func TestNumberFieldCommitsOnFocusLoss(t *testing.T) {
	c := newCtl()
	f := &numberField{min: 1, max: 100}
	f.set(7)
	var other widget.Clickable
	var got float64
	var ok bool
	w := func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				d, v, k := c.u.numberInput(gtx, f, "")
				got, ok = v, ok || k
				return d
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions { d, _ := c.u.button(gtx, &other, "x", false); return d }))
	}
	c.draw(w)
	c.r.MoveFocus(key.FocusForward) // the field
	c.draw(w)
	f.ed.SetText("9")
	c.r.MoveFocus(key.FocusForward) // the button
	c.draw(w)
	c.draw(w)
	if !ok || got != 9 {
		t.Fatalf("after focus loss got (%v, %v), want (9, true)", got, ok)
	}
}

func TestTextFieldCommits(t *testing.T) {
	c := newCtl()
	f := &textField{}
	var got string
	var ok bool
	w := func(gtx layout.Context) layout.Dimensions {
		d, v, k := c.u.textField(gtx, f, "folder")
		got, ok = v, k
		return d
	}
	c.draw(w)
	c.r.MoveFocus(key.FocusForward)
	c.draw(w)
	c.typeText("C:/x")
	c.press(key.NameReturn)
	c.draw(w)
	if !ok || got != "C:/x" {
		t.Fatalf("got (%q, %v), want (C:/x, true)", got, ok)
	}
	c.press(key.NameReturn)
	c.draw(w)
	if ok {
		t.Fatal("committing the same text reported a change")
	}
}

func TestTextFieldSeedIsNotACommit(t *testing.T) {
	c := newCtl()
	f := &textField{}
	f.set("C:/seed")
	var ok bool
	w := func(gtx layout.Context) layout.Dimensions {
		d, _, k := c.u.textField(gtx, f, "")
		ok = ok || k
		return d
	}
	c.draw(w)
	c.r.MoveFocus(key.FocusForward) // Tab in
	c.draw(w)
	c.r.MoveFocus(key.FocusForward) // Tab out
	c.draw(w)
	c.draw(w)
	if ok {
		t.Fatal("seeding then tabbing through committed")
	}
}

func TestControlsKeyboard(t *testing.T) {
	c := newCtl()
	var btn widget.Clickable
	var seg segmented
	var tog widget.Bool
	num := &numberField{min: 1, max: 100}
	num.set(7)
	txt := &textField{}
	var clicked, numOK bool
	w := func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				d, k := c.u.button(gtx, &btn, "Go", true)
				clicked = clicked || k
				return d
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				d, _ := c.u.segmented(gtx, &seg, []string{"A", "B"}, 0)
				return d
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions { return c.u.toggle(gtx, &tog, "t") }),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				d, _, k := c.u.numberInput(gtx, num, "")
				numOK = numOK || k
				return d
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions { d, _, _ := c.u.textField(gtx, txt, ""); return d }),
		)
	}
	c.draw(w)
	order := []any{&btn, &seg.btns[0], &seg.btns[1], &tog, &num.ed, &txt.ed}
	for i, tag := range order {
		c.r.MoveFocus(key.FocusForward)
		c.draw(w)
		if !c.r.Source().Focused(tag) {
			t.Fatalf("Tab stop %d is not the control it should be", i)
		}
		switch i {
		case 0:
			c.press(key.NameSpace)
			c.draw(w)
			if !clicked {
				t.Error("Space did not press the button")
			}
		case 3:
			c.press(key.NameSpace)
			c.draw(w)
			if !tog.Value {
				t.Error("Space did not flip the toggle")
			}
		case 4:
			num.ed.SetText("42")
			c.press(key.NameReturn)
			c.draw(w)
			if !numOK {
				t.Error("Enter did not commit the number")
			}
		}
	}
}

// A disabled dropdown neither opens on a click nor takes the keyboard focus, as a disabled segmented.
func TestDropdownDisabledIgnoresInput(t *testing.T) {
	stubKeys(t)
	c := newCtl()
	d := dropdown{disabled: true}
	sel := 0
	w := func(gtx layout.Context) layout.Dimensions {
		dims, n := c.u.dropdown(gtx, &d, []string{"A", "B"}, sel)
		sel = n
		return dims
	}
	c.draw(w)
	c.click(image.Pt(5, 5))
	c.draw(w)
	if d.open {
		t.Fatal("a click opened a disabled dropdown")
	}
	c.r.MoveFocus(key.FocusForward)
	c.draw(w)
	c.press(key.NameSpace)
	c.draw(w)
	if d.open || sel != 0 || c.r.Source().Focused(&d.btn) {
		t.Fatalf("disabled dropdown: open %v, selection %d, focused %v", d.open, sel, c.r.Source().Focused(&d.btn))
	}
}
