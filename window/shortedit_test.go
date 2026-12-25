package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/key"
)

// typeShort types name and short into the Short names add row and presses Enter in the short field.
func typeShort(u *ui, r *input.Router, name, short string) {
	s := &u.stg
	s.shortAdd[0].ed.SetText(name)
	typeInto(u, r, &s.shortAdd[1].ed, short)
}

// typeRule types pattern and repl into the Name rules add row and presses Enter in the pattern field.
func typeRule(u *ui, r *input.Router, pattern, repl string) {
	s := &u.stg
	s.ruleAdd[1].ed.SetText(repl)
	typeInto(u, r, &s.ruleAdd[0].ed, pattern)
}

// Settings › Processes › Short names: Enter or Add adds a trimmed pair; a blank side adds nothing and keeps the typed
// text; a name already listed (any case) gets the new short name in its place; Remove takes an entry out and keeps the
// focus as the Protected programs do. Every change replaces the slice, and the shortener follows.
func TestShortNamesEditor(t *testing.T) {
	u, r := settingsUI(t)
	s := &u.stg
	if !slices.Contains(s.drawn, "Short names") || !slices.Contains(s.tags, any(&s.shortAdd[0].ed)) ||
		!slices.Contains(s.tags, any(&s.shortAdd[1].ed)) || !slices.Contains(s.tags, any(&s.shortAddBtn)) {
		t.Fatalf("no Short names controls: %q", s.drawn)
	}
	typeShort(u, r, " Example App ", " Ex ")
	want := []shortEntry{{"Example App", "Ex"}}
	if !slices.Equal(u.settings.Proc.Short, want) || s.shortAdd[0].ed.Text() != "" || s.shortAdd[1].ed.Text() != "" {
		t.Fatalf("Enter: short %q, fields %q %q", u.settings.Proc.Short, s.shortAdd[0].ed.Text(), s.shortAdd[1].ed.Text())
	}
	if got := u.short.shortName("Example App", false); got != "Ex" {
		t.Fatalf("the shortener gives %q", got)
	}
	drawRouted(u, r)
	if !slices.Contains(s.drawn, "Example App → Ex") {
		t.Fatalf("entry not drawn: %q", s.drawn)
	}

	u.settings.dirty = false
	for _, c := range [][2]string{{"Other", "  "}, {"  ", "O"}} {
		typeShort(u, r, c[0], c[1])
		if !slices.Equal(u.settings.Proc.Short, want) || u.settings.dirty || s.shortAdd[0].ed.Text() != c[0] {
			t.Fatalf("blank %q: short %q, dirty %v, name field %q", c, u.settings.Proc.Short, u.settings.dirty, s.shortAdd[0].ed.Text())
		}
	}

	old := u.settings.Proc.Short
	typeShort(u, r, "EXAMPLE APP", "EA")
	if want := []shortEntry{{"Example App", "EA"}}; !slices.Equal(u.settings.Proc.Short, want) || old[0].Short != "Ex" {
		t.Fatalf("duplicate: short %q, old slice %q", u.settings.Proc.Short, old)
	}
	if got := u.short.shortName("example app", false); got != "EA" {
		t.Fatalf("after the duplicate the shortener gives %q", got)
	}

	s.shortAdd[0].ed.SetText("Other")
	s.shortAdd[1].ed.SetText("O")
	r.Source().Execute(key.FocusCmd{Tag: &s.shortAddBtn})
	drawRouted(u, r)
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if want := []shortEntry{{"Example App", "EA"}, {"Other", "O"}}; !slices.Equal(u.settings.Proc.Short, want) {
		t.Fatalf("Add: short %q", u.settings.Proc.Short)
	}

	old = u.settings.Proc.Short
	r.Source().Execute(key.FocusCmd{Tag: &s.shortDel[1]})
	drawRouted(u, r)
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	if _, ok := r.WakeupTime(); !ok || !slices.Equal(u.settings.Proc.Short, []shortEntry{{"Example App", "EA"}}) || old[1].Name != "Other" {
		t.Fatalf("Remove: short %q, old slice %q, next frame asked %v", u.settings.Proc.Short, old, ok)
	}
	drawRouted(u, r)
	if !r.Source().Focused(&s.shortDel[0]) || slices.Contains(s.drawn, "Other → O") {
		t.Fatalf("after removing the last: focus on the previous Remove %v, drawn %q", r.Source().Focused(&s.shortDel[0]), s.drawn)
	}
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if len(u.settings.Proc.Short) != 0 || !r.Source().Focused(&s.shortAdd[0].ed) {
		t.Fatalf("after removing the only one: short %q, focus on the name field %v", u.settings.Proc.Short, r.Source().Focused(&s.shortAdd[0].ed))
	}
	if got := u.short.shortName("Example App", false); got != "Example App" {
		t.Fatalf("after Remove the shortener gives %q", got)
	}
}

// Settings › Processes › Name rules: the rules in force are listed (the defaults while none are stored); Add appends a
// rule checkRule accepts, storing the full list on the first edit; a refused rule shows checkRule's reason and changes
// nothing; removing the last rule stores none ([]); Restore default rules stores nil, and does nothing when nil.
func TestRulesEditor(t *testing.T) {
	u, r := settingsUI(t)
	s := &u.stg
	defs := slices.Clone(defaultRules)
	for _, l := range []string{"Name rules", `(?i)^Microsoft\s+ → (remove)`, "Go regular expressions; ${1} inserts group 1, $$ a literal $."} {
		if !slices.Contains(s.drawn, l) {
			t.Fatalf("%q not drawn: %q", l, s.drawn)
		}
	}

	u.settings.dirty = false
	for _, c := range []struct{ pattern, why string }{
		{"", "the pattern is empty"},
		{"x*", "the pattern matches an empty string"},
		{"(", "error parsing regexp: missing closing ): `(`"},
		{strings.Repeat("a", 201), "the pattern is over 200 bytes"},
	} {
		typeRule(u, r, c.pattern, "")
		drawRouted(u, r)
		if u.settings.Proc.Rules != nil || u.settings.dirty || s.ruleErr != c.why || !slices.Contains(s.drawn, c.why) ||
			s.ruleAdd[0].ed.Text() != c.pattern {
			t.Fatalf("%q: rules %v, dirty %v, reason %q, field %q", c.pattern, u.settings.Proc.Rules, u.settings.dirty, s.ruleErr, s.ruleAdd[0].ed.Text())
		}
	}

	typeRule(u, r, `\s+Helper$`, "")
	drawRouted(u, r)
	want := append(slices.Clone(defs), nameRule{`\s+Helper$`, ""})
	if rs := u.settings.Proc.Rules; rs == nil || !slices.Equal(*rs, want) || s.ruleErr != "" || s.ruleAdd[0].ed.Text() != "" ||
		!slices.Equal(defaultRules, defs) {
		t.Fatalf("Add: rules %v, reason %q, defaults %v", rs, s.ruleErr, defaultRules)
	}
	if got := u.short.shortName("Example Helper", false); got != "Example" {
		t.Fatalf("the new rule gives %q", got)
	}
	s.ruleAdd[1].ed.SetText("${1}!")
	typeInto(u, r, &s.ruleAdd[0].ed, `^(\w+) Tool$`)
	drawRouted(u, r)
	if !slices.Contains(s.drawn, `^(\w+) Tool$ → ${1}!`) || u.short.shortName("Paint Tool", false) != "Paint!" {
		t.Fatalf("replacement: drawn %q, short %q", s.drawn, u.short.shortName("Paint Tool", false))
	}
	want = append(want, nameRule{`^(\w+) Tool$`, "${1}!"})

	for len(*u.settings.Proc.Rules) > 0 {
		old := *u.settings.Proc.Rules
		r.Source().Execute(key.FocusCmd{Tag: &s.ruleDel[0]})
		drawRouted(u, r)
		pressKey(r, key.NameSpace, 0)
		drawRouted(u, r)
		drawRouted(u, r)
		if n := len(*u.settings.Proc.Rules); n != len(old)-1 || old[0] != want[len(want)-len(old)] {
			t.Fatalf("Remove: %d rules left of %d, old slice %v", n, len(old), old)
		}
	}
	if rs := u.settings.Proc.Rules; rs == nil || len(*rs) != 0 || u.short.shortName("Microsoft Edge", false) != "Microsoft Edge" {
		t.Fatalf("all removed: rules %v, short %q", rs, u.short.shortName("Microsoft Edge", false))
	}

	r.Source().Execute(key.FocusCmd{Tag: &s.ruleReset})
	drawRouted(u, r)
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	if u.settings.Proc.Rules != nil || u.short.shortName("Microsoft Edge", false) != "Edge" {
		t.Fatalf("restore: rules %v, short %q", u.settings.Proc.Rules, u.short.shortName("Microsoft Edge", false))
	}
	u.settings.dirty = false
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	if u.settings.dirty {
		t.Fatal("restoring the defaults when they are in force marked the settings changed")
	}
	r.Source().Execute(key.FocusCmd{Tag: &s.ruleDel[0]}) // a Remove of a default stores the others
	drawRouted(u, r)
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	if rs := u.settings.Proc.Rules; rs == nil || !slices.Equal(*rs, defs[1:]) || !slices.Equal(defaultRules, defs) {
		t.Fatalf("Remove from the defaults: rules %v, defaults %v", rs, defaultRules)
	}
}

// The new rows' Tab order: each list's Removes, then its add fields and Add; then Restore default rules.
func TestShortEditorsTabOrder(t *testing.T) {
	u, r := settingsUI(t)
	s := &u.stg
	u.settings.Proc.Short = []shortEntry{{"A", "a"}}
	drawRouted(u, r)
	drawRouted(u, r)
	want := []any{&s.shortDel[0], &s.shortAdd[0].ed, &s.shortAdd[1].ed, &s.shortAddBtn}
	for i := range defaultRules {
		want = append(want, &s.ruleDel[i])
	}
	want = append(want, &s.ruleAdd[0].ed, &s.ruleAdd[1].ed, &s.ruleAddBtn, &s.ruleReset)
	i := slices.Index(s.tags, any(&s.shortDel[0]))
	if i < 0 || i+len(want) > len(s.tags) {
		t.Fatalf("Short names' first Remove at %d of %d tags", i, len(s.tags))
	}
	for j, w := range want {
		if s.tags[i+j] != w {
			t.Fatalf("tag %d after the first Remove is not the expected control", j)
		}
	}
}

// prefilled draws the frames after a "Set a short name…" pick: Settings at Processes with want in the name field
// (that frame asks for the next), then the short field focused and in view; typing there adds want's short name.
func prefilled(t *testing.T, u *ui, r *input.Router, want string) {
	t.Helper()
	s := &u.stg
	drawRouted(u, r)
	if _, ok := r.WakeupTime(); u.tab != tabSettings || s.shortAdd[0].ed.Text() != want || u.pendingShort != "" || !ok {
		t.Fatalf("seeding frame: tab %q, name field %q (want %q), pending %q, next frame asked %v",
			u.tab, s.shortAdd[0].ed.Text(), want, u.pendingShort, ok)
	}
	drawRouted(u, r)
	i := slices.Index(s.tags, any(&s.shortAdd[1].ed))
	sp, off := s.spans[i], s.list.Position.Offset
	if !r.Source().Focused(&s.shortAdd[1].ed) || sp.Min.Y < off || sp.Max.Y > off+s.view.Dy() || s.sel != 2 || off != s.shortY {
		t.Fatalf("focus frame: short field focused %v, span %v, offset %d (title %d), view %d, section %d",
			r.Source().Focused(&s.shortAdd[1].ed), sp, off, s.shortY, s.view.Dy(), s.sel)
	}
	drawRouted(u, r)
	if at, ok := r.WakeupTime(); ok && time.Until(at) < 100*time.Millisecond { // the caret's blink asks for later ones
		t.Fatalf("after the focus frame a wakeup at %v", at)
	}
	r.Queue(key.EditEvent{Text: "Short"})
	drawRouted(u, r)
	pressKey(r, key.NameReturn, 0)
	drawRouted(u, r)
	if !slices.Equal(u.settings.Proc.Short, []shortEntry{{want, "Short"}}) {
		t.Fatalf("typed: short %q", u.settings.Proc.Short)
	}
}

// shortItemOf is items' "Set a short name…", or nil.
func shortItemOf(items []menuItem) *menuItem {
	if i := slices.IndexFunc(items, func(it menuItem) bool { return it.Label == "Set a short name…" }); i >= 0 {
		return &items[i]
	}
	return nil
}

// "Set a short name…" opens Settings › Processes with the program's unshortened friendly name (no " +N") in the Short
// names field and the short field focused on the next frame: from a local row (keyboard pick), a legend entry (mouse
// pick) and a server row. It is offered only for a named program, greyed on merged rows, and writes no setting.
func TestSetShortNameFromMenu(t *testing.T) {
	t.Run("Laptop row", func(t *testing.T) {
		f, a, _ := twoProcs()
		a.Services = []string{"ExampleSvc", "OtherSvc"}
		u, s, r := rowsUI(t, f, []procRow{a})
		s.proc.mu.Lock()
		s.proc.svc = map[string]string{"ExampleSvc": "Example Service"}
		s.proc.mu.Unlock()
		setList(s, []procRow{a})
		drawRouted(u, r)
		drawRouted(u, r)
		menuOn(t, u, s, r, idOf(a))
		lv := u.mn.levels[0]
		i := slices.IndexFunc(lv.items, func(it menuItem) bool { return it.Label == "Set a short name…" })
		if i < 0 || lv.items[i].Disabled != "" {
			t.Fatalf("row menu %q", labelsOf(lv.items))
		}
		lv.hi = i
		pressKey(r, key.NameReturn, 0)
		prefilled(t, u, r, "Example Service")
	})
	t.Run("legend entry", func(t *testing.T) {
		u, s, r := chartUI(t, lapView(t, 300, nil))
		s.proc.names = map[string]string{"firefox/firefox.exe": "Firefox"}
		s.byProc = true
		drawRouted(u, r)
		drawRouted(u, r)
		openLegend(t, u, s, r, ovIO, "firefox/firefox.exe")
		pickItem(t, u, r, "Set a short name…")
		prefilled(t, u, r, "Firefox")
	})
	t.Run("server row", func(t *testing.T) {
		u, s := remoteViewUI(t, spanFrames(procRow{PID: 9, Start: 1, Comm: "a.exe", Group: "g"}), lvProcs)
		t.Cleanup(s.proc.stopPoll)
		r := new(input.Router)
		for i := 0; i < 200 && len(s.proc.views) == 0; i++ {
			drawRouted(u, r)
			time.Sleep(10 * time.Millisecond)
		}
		// The server has no service names: a real row's friendly name is its group or comm, never offered.
		if len(s.proc.views) == 0 {
			t.Fatal("no the server rows")
		}
		for _, v := range s.proc.views {
			if shortItemOf(u.rowMenu(u.hosts[0], v.ID, v, false)) != nil {
				t.Errorf("server row %+v offers the item", v)
			}
		}
		it := shortItemOf(u.rowMenu(u.hosts[0], procID{9, 1}, procRowView{ID: procID{9, 1}, Count: 1, Friendly: "Jellyfin", Tech: "jellyfin", Group: "jellyfin.service"}, false))
		if it == nil || it.Disabled != "" {
			t.Fatal("server row menu: no enabled Set a short name…")
		}
		it.Do()
		prefilled(t, u, r, "Jellyfin")
	})
	t.Run("offered only for named programs", func(t *testing.T) {
		u, s, _ := chartUI(t, lapView(t, 300, nil))
		lap, srv := u.hosts[1], u.hosts[0]
		for _, c := range []struct {
			what string
			h    *hostTab
			row  procRowView
			want string // the prefill; "" not offered
			why  string
		}{
			{"comm-named", lap, procRowView{Count: 1, Friendly: "a.exe", Tech: "a.exe", Group: "a"}, "", ""},
			{"group-named", lap, procRowView{Count: 1, Friendly: "a", Tech: "a.exe", Group: "a"}, "", ""},
			{"server cgroup fallback", srv, procRowView{Count: 1, Friendly: "ssh.service", Tech: "sshd", Group: "ssh.service"}, "", ""},
			{"merged comm-named", lap, procRowView{Count: 3, Friendly: "a.exe", Tech: "a.exe ×3", Group: "a"}, "", ""},
			{"merged", lap, procRowView{Count: 2, Friendly: "Example App", Tech: "example.exe ×2", Group: "x"}, "Example App", mergedText},
			{"services", lap, procRowView{Count: 1, Friendly: "Example Service +1", Tech: "svchost.exe", Group: "svc"}, "Example Service", ""},
		} {
			it := shortItemOf(u.rowMenu(c.h, procID{1, 1}, c.row, false))
			switch {
			case c.want == "" && it != nil:
				t.Errorf("%s: offered", c.what)
			case c.want != "" && (it == nil || it.Disabled != c.why):
				t.Errorf("%s: item %+v, want disabled %q", c.what, it, c.why)
			case it != nil && it.Disabled == "":
				u.settings.dirty = false
				it.Do()
				if u.settings.dirty || u.settings.Proc.Short != nil || u.settings.Proc.Rules != nil {
					t.Errorf("%s: the pick wrote a setting", c.what)
				}
				if u.pendingShort != c.want || u.pendingTab != tabSettings {
					t.Errorf("%s: pending %q %q, want %q", c.what, u.pendingShort, u.pendingTab, c.want)
				}
				u.pendingShort, u.pendingTab = "", ""
			}
		}
		for _, c := range []struct {
			n    procName
			want string
			why  string
		}{
			{procName{Group: "a", Comm: "a.exe", Friendly: "a.exe"}, "", ""},
			{procName{Group: "g", Comm: "a.exe", Friendly: "g"}, "", ""},
			{procName{Group: "x", Comm: "example.exe", Friendly: "Example App +2"}, "Example App", ""},
			{procName{Group: "x", Comm: "example.exe ×2", Friendly: "Example App"}, "Example App", mergedText},
		} {
			for _, h := range []*hostTab{lap, srv} {
				it := shortItemOf(u.nameMenu(h, c.n))
				if (it == nil) != (c.want == "") || it != nil && it.Disabled != c.why {
					t.Errorf("%s name %+v: item %+v", h.name, c.n, it)
				}
				if it != nil && it.Disabled == "" {
					it.Do()
					if u.pendingShort != c.want {
						t.Errorf("%s name %+v: pending %q", h.name, c.n, u.pendingShort)
					}
					u.pendingShort, u.pendingTab = "", ""
				}
			}
		}
		var q *legendAsk
		for i := range s.legend {
			for _, l := range s.legend[i] {
				if q == nil && l.entry != nil && synthetic(l.name) {
					q = &legendAsk{idx: i, l: l}
				}
			}
		}
		if q == nil {
			t.Fatal("no synthetic legend entry")
		}
		if shortItemOf(u.legendItems(q)) != nil {
			t.Errorf("synthetic legend entry %q offers the item", q.l.name)
		}
	})
	t.Run("hidden in Technical", func(t *testing.T) {
		u, s, r := chartUI(t, lapView(t, 300, nil))
		s.proc.names = map[string]string{"firefox/firefox.exe": "Firefox"}
		s.byProc = true
		drawRouted(u, r)
		drawRouted(u, r)
		row := procRowView{Count: 1, Friendly: "Example App", Tech: "example.exe", Group: "x"}
		n := procName{Group: "x", Comm: "example.exe", Friendly: "Example App"}
		if shortItemOf(u.rowMenu(u.hosts[1], procID{1, 1}, row, false)) == nil || shortItemOf(u.nameMenu(u.hosts[1], n)) == nil {
			t.Fatal("not offered in Both: the Technical case below proves nothing")
		}
		u.settings.Proc.Names = "technical"
		drawRouted(u, r)
		for _, h := range u.hosts {
			if shortItemOf(u.rowMenu(h, procID{1, 1}, row, false)) != nil || shortItemOf(u.nameMenu(h, n)) != nil {
				t.Errorf("%s: offered in Technical", h.name)
			}
		}
		found := false
		for i := range s.legend {
			for _, l := range s.legend[i] {
				if l.entry != nil && l.name == "firefox/firefox.exe" {
					found = true
					if shortItemOf(u.legendItems(&legendAsk{idx: i, l: l})) != nil {
						t.Errorf("legend entry %q offers the item in Technical", l.name)
					}
				}
			}
		}
		if !found {
			t.Fatal("no firefox legend entry in Technical")
		}
	})
}
