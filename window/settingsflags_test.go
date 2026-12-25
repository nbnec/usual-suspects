package main

import (
	"image"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
)

func flagRowOf(u *ui, id string) *flagRow { return &u.stg.flags[slices.Index(flagBases, id)] }

// typeInto focuses ed, replaces its text with s and presses Enter.
func typeInto(u *ui, r *input.Router, ed *widget.Editor, s string) {
	r.Source().Execute(key.FocusCmd{Tag: ed})
	drawRouted(u, r)
	ed.SetText("")
	r.Queue(key.EditEvent{Text: s})
	drawRouted(u, r)
	pressKey(r, key.NameReturn, 0)
	drawRouted(u, r)
}

// flagsUI is the Settings tab seeded from fs.
func flagsUI(t *testing.T, fs flagSettings) (*ui, *input.Router) {
	t.Helper()
	u, r := settingsUI(t)
	u.settings.Flags = fs
	u.stg.seeded = false
	drawRouted(u, r)
	u.settings.dirty = false
	return u, r
}

// disk is lower-is-worse: warn 5 under crit 10 is refused with the note and nothing is saved, also when typed again;
// leaving the tab drops the refused text; the same values entered in the other order (crit first) save.
func TestFlagThresholdPairRejected(t *testing.T) {
	u, r := flagsUI(t, flagSettings{Warn: map[string]float64{"disk": 20}, Crit: map[string]float64{"disk": 10}})
	row := flagRowOf(u, "disk")
	for range 2 {
		typeInto(u, r, &row.warn.ed, "5")
		if u.settings.dirty || u.settings.Flags.Warn["disk"] != 20 || !strings.Contains(row.warn.err, "contradict") ||
			strings.Contains(row.warn.err, "reset") { // a refused edit resets nothing
			t.Fatalf("warn 5: dirty %v, warn %v, reason %q", u.settings.dirty, u.settings.Flags.Warn, row.warn.err)
		}
	}
	u.leaveSettings() // a refused, half-typed value is dropped: the next visit shows the saved one
	drawRouted(u, r)
	if row.warn.ed.Text() != "20" || row.warn.err != "" {
		t.Fatalf("after leaving: field %q, reason %q", row.warn.ed.Text(), row.warn.err)
	}
	typeInto(u, r, &row.crit.ed, "25") // refused: crit over warn 20
	typeInto(u, r, &row.warn.ed, "30") // saves; the crit field drops its refused text and shows the saved 10
	if f := u.settings.Flags; f.Warn["disk"] != 30 || f.Crit["disk"] != 10 || row.crit.ed.Text() != "10" || row.crit.err != "" {
		t.Fatalf("warn 30: warn %v crit %v, crit field %q reason %q", f.Warn, f.Crit, row.crit.ed.Text(), row.crit.err)
	}
	typeInto(u, r, &row.crit.ed, "4")
	typeInto(u, r, &row.warn.ed, "5")
	if f := u.settings.Flags; f.Warn["disk"] != 5 || f.Crit["disk"] != 4 || row.warn.err != "" || row.crit.err != "" {
		t.Fatalf("crit 4 then warn 5: warn %v crit %v, reasons %q %q", f.Warn, f.Crit, row.warn.err, row.crit.err)
	}
}

// Turning job off with Space writes Off ["job"]; on again removes it. A click in the row's gap between the switch's
// label and Notify changes nothing.
func TestFlagToggleWrites(t *testing.T) {
	u, r := flagsUI(t, flagSettings{})
	row := flagRowOf(u, "job")
	s := &u.stg
	s.secBtn[slices.Index(settingsSections[:], "Red flags & notifications")].Click() // the section at the top of the body
	drawRouted(u, r)
	drawRouted(u, r)
	i := slices.Index(s.tags, event.Tag(&row.on))
	var ops op.Ops
	bar := u.tabBar(layout.Context{Ops: &ops, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Constraints{Max: image.Pt(1920, 1048)}}).Size.Y
	at := image.Pt(s.view.Min.X+12+400, bar+s.view.Min.Y+12+s.spans[i].Min.Y-s.list.Position.Offset+s.spans[i].Dy()/2)
	if at.Y >= 1048 {
		t.Fatalf("job's row at y %d is below the window", at.Y)
	}
	clickAt(r, at)
	drawRouted(u, r)
	if len(u.settings.Flags.Off) != 0 || u.settings.dirty {
		t.Fatalf("a click in the gap at %v: off %q, dirty %v", at, u.settings.Flags.Off, u.settings.dirty)
	}
	r.Source().Execute(key.FocusCmd{Tag: &row.on})
	drawRouted(u, r)
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	if got := u.settings.Flags.Off; !slices.Equal(got, []string{"job"}) || !u.settings.dirty {
		t.Fatalf("off: %q, dirty %v", got, u.settings.dirty)
	}
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	if got := u.settings.Flags.Off; len(got) != 0 {
		t.Fatalf("on again: %q", got)
	}
}

// An edit never writes into the maps or slice the evaluator may hold: the old copy keeps its contents and the new
// settings hold different maps.
func TestFlagEditDoesNotShareMaps(t *testing.T) {
	u, r := flagsUI(t, flagSettings{Off: append(make([]string, 0, 4), "root"), Warn: map[string]float64{"commit": 70},
		Notify: map[string]string{"disk": "none"}})
	held := u.settings.Flags // what evalFlags copied under the lock
	warn, notify := maps.Clone(held.Warn), maps.Clone(held.Notify)
	u.editFlags(func(f *flagSettings) { f.Off = append(f.Off, "job"); f.Notify["disk"] = "folder" })
	typeInto(u, r, &flagRowOf(u, "commit").warn.ed, "75")
	now := u.settings.Flags
	if now.Warn["commit"] != 75 || !slices.Equal(now.Off, []string{"root", "job"}) || now.Notify["disk"] != "folder" {
		t.Fatalf("edits not saved: %+v", now)
	}
	if !maps.Equal(held.Warn, warn) || !maps.Equal(held.Notify, notify) || !slices.Equal(held.Off, []string{"root"}) ||
		held.Off[:2][1] != "" {
		t.Fatalf("the held copy changed: %+v (backing %q)", held, held.Off[:2])
	}
	if reflect.ValueOf(now.Warn).UnsafePointer() == reflect.ValueOf(held.Warn).UnsafePointer() ||
		reflect.ValueOf(now.Notify).UnsafePointer() == reflect.ValueOf(held.Notify).UnsafePointer() {
		t.Fatal("the new settings share a map with the held copy")
	}
}

// Quiet hours: 23:00-07:00 saves; 25:00, a sign, trailing junk or a space is refused with the note; empty turns them off.
func TestQuietHoursFormat(t *testing.T) {
	u, r := flagsUI(t, flagSettings{})
	ed := &u.stg.quiet.ed
	typeInto(u, r, ed, "23:00-07:00")
	if u.settings.Flags.Quiet != "23:00-07:00" || u.stg.quietErr != "" {
		t.Fatalf("23:00-07:00: saved %q, reason %q", u.settings.Flags.Quiet, u.stg.quietErr)
	}
	u.settings.dirty = false
	typeInto(u, r, ed, "25:00-07:00")
	if u.settings.Flags.Quiet != "23:00-07:00" || u.settings.dirty || !strings.Contains(u.stg.quietErr, "HH:MM") {
		t.Fatalf("25:00: saved %q, dirty %v, reason %q", u.settings.Flags.Quiet, u.settings.dirty, u.stg.quietErr)
	}
	for _, bad := range []string{"+1:00-07:00", "23:00-07:0x", "23:00- 7:00"} { // signs, trailing junk, spaces
		typeInto(u, r, ed, bad)
		if u.settings.Flags.Quiet != "23:00-07:00" || u.settings.dirty || !strings.Contains(u.stg.quietErr, "HH:MM") {
			t.Fatalf("%s: saved %q, dirty %v, reason %q", bad, u.settings.Flags.Quiet, u.settings.dirty, u.stg.quietErr)
		}
	}
	typeInto(u, r, ed, "25:00-07:00") // the same refused text again keeps the note
	if u.stg.quietErr == "" {
		t.Fatal("retyped 25:00: the note went")
	}
	typeInto(u, r, ed, "23:00-07:00") // the saved value again clears the note
	if u.settings.Flags.Quiet != "23:00-07:00" || u.stg.quietErr != "" {
		t.Fatalf("23:00 again: saved %q, reason %q", u.settings.Flags.Quiet, u.stg.quietErr)
	}
	typeInto(u, r, ed, "")
	if u.settings.Flags.Quiet != "" || u.stg.quietErr != "" {
		t.Fatalf("empty: saved %q, reason %q", u.settings.Flags.Quiet, u.stg.quietErr)
	}
}

// Rows for every flag id; threshold fields only where flagThr has the id, a critical field only where it has a
// critical level; the notify choice offers "Critical only" (the unset default) only where a Critical can be raised.
func TestFlagRowsFields(t *testing.T) {
	u, r := flagsUI(t, flagSettings{Notify: map[string]string{"job": "folder"}})
	in := func(tag event.Tag) bool { return slices.Contains(u.stg.tags, tag) }
	for _, id := range flagBases {
		row, sp := flagRowOf(u, id), flagThr[id]
		if !in(&row.on) || !in(&row.notify.btn) || in(&row.warn.ed) != (sp.max > 0) || in(&row.crit.ed) != sp.crit {
			t.Errorf("%s: toggle %v notify %v warn %v crit %v", id, in(&row.on), in(&row.notify.btn), in(&row.warn.ed), in(&row.crit.ed))
		}
	}
	if got := flagNotifyVals("disk"); !slices.Equal(got, []string{"", "none", "folder"}) {
		t.Errorf("disk notify values %q", got)
	}
	if got := flagNotifyVals("job"); !slices.Equal(got, []string{"none", "folder"}) {
		t.Errorf("job notify values %q", got)
	}
	// "Critical only" removes the key: the default applies again.
	d := &flagRowOf(u, "disk").notify
	u.editFlags(func(f *flagSettings) { f.Notify["disk"] = "none" })
	r.Source().Execute(key.FocusCmd{Tag: &d.btn})
	drawRouted(u, r)
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	pressKey(r, key.NameUpArrow, 0)
	drawRouted(u, r)
	pressKey(r, key.NameReturn, 0)
	drawRouted(u, r)
	if _, ok := u.settings.Flags.Notify["disk"]; ok || u.settings.Flags.Notify["job"] != "folder" {
		t.Fatalf("Critical only: notify %v", u.settings.Flags.Notify)
	}
}

// At 1366x768 and 150 %, Tab walks every control of the tab in visual order and brings each into the body.
func TestSettingsTabWalkSmallScreen(t *testing.T) {
	u, r := settingsUI(t)
	size, scale := image.Pt(1366, 768), float32(1.5)
	s, pad := &u.stg, 18
	draw := func() { drawScaled(u, r, size, scale); drawScaled(u, r, size, scale) }
	draw()
	r.Source().Execute(key.FocusCmd{Tag: s.tags[0]})
	draw()
	n, last := len(s.tags), image.Rectangle{}
	for i := range n {
		sp, off := s.spans[i], s.list.Position.Offset
		if !r.Source().Focused(s.tags[i]) || !sp.Empty() && (sp.Min.Y < off || sp.Max.Y > off+s.view.Dy()-pad) {
			t.Fatalf("Tab step %d: focused %v, span %v, offset %d, view %d", i, r.Source().Focused(s.tags[i]), sp, off, s.view.Dy())
		}
		if s.view.Min.X+pad+sp.Max.X > size.X {
			t.Fatalf("control %d ends at x %d, past the window's %d", i, s.view.Min.X+pad+sp.Max.X, size.X)
		}
		if !sp.Empty() && !last.Empty() && sp.Min.Y < last.Min.Y {
			t.Fatalf("Tab step %d goes up: span %v after %v", i, sp, last)
		}
		if !sp.Empty() {
			last = sp
		}
		pressKey(r, key.NameTab, 0)
		draw()
	}
	if !slices.Contains(s.tags, event.Tag(&s.quiet.ed)) || !slices.Contains(s.tags, event.Tag(&flagRowOf(u, "root").crit.ed)) {
		t.Fatal("the Red flags controls are not in the Tab order")
	}
}
