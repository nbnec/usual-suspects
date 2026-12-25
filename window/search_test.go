package main

import (
	"errors"
	"image"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/io/key"
)

// Only the name and company reach the address, escaped as one query value: no character of them can end the query,
// start a fragment or add a parameter, and nothing else (a path, a command line) is sent.
func TestSearchURLOnlyNameAndCompany(t *testing.T) {
	tmpl := "https://duckduckgo.com/?q=%s"
	for _, c := range []struct{ name, company string }{
		{"a&b=c.exe", "Tom & Jerry #1"},
		{`100% "quoted" 'x'`, ""},
		{"Проводник", "Корпорация Майкрософт"},
		{`C:\Program Files\x\y.exe`, "../etc/passwd?z=1"},
		{"  spaced  ", ""},
	} {
		got := searchURL(tmpl, c.name, c.company)
		p, err := url.Parse(got)
		if err != nil || p.Host != "duckduckgo.com" || p.Fragment != "" || p.RawFragment != "" {
			t.Fatalf("%q: %q parsed %+v, %v", c.name, got, p, err)
		}
		q := p.Query()
		want := strings.TrimSpace(c.name + " " + c.company)
		if len(q) != 1 || len(q["q"]) != 1 || q.Get("q") != want {
			t.Fatalf("%q: query %v, want only q=%q", c.name, q, want)
		}
	}
	// a template's own text stays as typed, and only its one %s is replaced
	if got := searchURL("https://s.example/find?lang=en&q=%s", "a b", "c"); got != "https://s.example/find?lang=en&q=a+b+c" {
		t.Fatalf("custom: %q", got)
	}
}

func TestSearchTemplateRules(t *testing.T) {
	for _, c := range []struct{ engine, base, want string }{
		{"", "", "https://duckduckgo.com/?q=%s"},
		{"ddg", "ignored", "https://duckduckgo.com/?q=%s"},
		{"startpage", "", "https://www.startpage.com/sp/search?query=%s"},
		{"brave", "", "https://search.brave.com/search?q=%s"},
		{"searxng", "https://searx.example/", "https://searx.example/search?q=%s"},
		{"searxng", " https://searx.example/sub ", "https://searx.example/sub/search?q=%s"},
		{"custom", "https://s.example/?q=%s&x=1", "https://s.example/?q=%s&x=1"},
	} {
		if got, err := searchTemplate(c.engine, c.base); err != nil || got != c.want {
			t.Errorf("%s %q: %q %v, want %q", c.engine, c.base, got, err, c.want)
		}
	}
	for _, c := range []struct{ engine, base string }{
		{"google", ""},
		{"searxng", ""},
		{"searxng", "http://searx.example"},
		{"searxng", "searx.example"},
		{"searxng", "https://searx.example/?q=%s"}, // a second %s
		{"custom", "http://s.example/?q=%s"},
		{"custom", "https://s.example/?q="},
		{"custom", "https://s.example/?q=%s&r=%s"},
		{"custom", "javascript:alert(1)//%s"},
		{"custom", "https:///?q=%s"},
		{"custom", ""},
		{"custom", `https://s.example/?q=%s" -new-window "https://e`}, // would split the browser's "%1"
		{"custom", "https://s.example/?q=%s x"},
		{"custom", "https://s.example/?a=<b>&q=%s"},
		{"custom", "https://s.example/?q=%s\t&a=1"}, // inside: a trailing one is trimmed
		{"custom", "https://s.example/?q=%s\u0085&a=1"},
		{"searxng", "https://searx.example/ x"},
		{"custom", "https://%s/"}, // not in the query
		{"custom", "https://s.example/%s?q=1"},
		{"custom", "https://s.example/#%s"},
		{"custom", "https://s.example/?a=1#q=%s"},
	} {
		if got, err := searchTemplate(c.engine, c.base); err == nil {
			t.Errorf("%s %q: accepted as %q", c.engine, c.base, got)
		}
	}
}

func TestOpenURLRefusesNonHTTPS(t *testing.T) {
	var opened []string
	stubShell(t, &opened)
	for _, u := range []string{"http://duckduckgo.com/?q=x", "file:///C:/Windows/System32/calc.exe", `C:\Windows\notepad.exe`,
		"javascript:alert(1)", "ms-settings:", "", "https://", `https://s.example/?q=x" -new-window "https://e`,
		"https://s.example/?q=a b", "https://s.example/?q=<x>", "https://s.example/?q=x\n", "https://s.example/?q=x\x7f"} {
		if err := openURL(u); err == nil {
			t.Errorf("%q: not refused", u)
		}
	}
	if len(opened) != 0 {
		t.Fatalf("opened %v", opened)
	}
	if err := openURL("https://duckduckgo.com/?q=x"); err != nil || !slices.Equal(opened, []string{"https://duckduckgo.com/?q=x"}) {
		t.Fatalf("https: %v, opened %v", err, opened)
	}
}

func TestOpenFileLocationRefusesUNC(t *testing.T) {
	var opened []string
	stubShell(t, &opened)
	for _, p := range []string{`\\server\share\x.exe`, `//server/share/x.exe`, `\/server\share\x.exe`, `\\?\C:\x.exe`,
		`\\.\C:\x.exe`, `\\?\UNC\server\share\x.exe`, `\??\UNC\server\share\x.exe`, `\??\C:\x.exe`, `x.exe`, `..\x.exe`, `\Windows\x.exe`, `C:x.exe`, ""} {
		if err := openFileLocation(p); err == nil {
			t.Errorf("%q: not refused", p)
		}
	}
	if len(opened) != 0 {
		t.Fatalf("opened %v", opened)
	}
	if err := openFileLocation(`C:\Windows\notepad.exe`); err != nil || !slices.Equal(opened, []string{`select C:\Windows\notepad.exe`}) {
		t.Fatalf("full path: %v, opened %v", err, opened)
	}
}

// stubShell records the shell calls in *opened instead of opening a browser or Explorer.
func stubShell(t *testing.T, opened *[]string) {
	t.Helper()
	b, r := browse, showFile
	t.Cleanup(func() { browse, showFile = b, r })
	ch := make(chan string, 8)
	browse = func(u string) error { *opened = append(*opened, u); ch <- u; return nil }
	showFile = func(p string) error { *opened = append(*opened, "select "+p); ch <- p; return nil }
	shellDone = ch
	t.Cleanup(func() { shellDone = nil })
}

var errExample = errors.New("example failure")

// shellDone receives each stubbed shell call (the search opens on a goroutine).
var shellDone chan string

// waitShell waits for the next stubbed shell call (the search opens on a goroutine), at most 2 s.
func waitShell(t *testing.T) string {
	t.Helper()
	select {
	case u := <-shellDone:
		return u
	case <-time.After(2 * time.Second):
		t.Fatal("nothing opened")
	}
	return ""
}

// The first search with a template asks, showing the exact address it then opens; Cancel stores and opens nothing;
// Search stores the template, and the next search with it opens at once. An edited custom template asks again.
func TestSearchAsksForNewTemplate(t *testing.T) {
	var opened []string
	stubShell(t, &opened)
	u, r := settingsUI(t)
	st := u.settings
	st.Search, st.SearchURL = "custom", "https://s.example/?q=%s"
	answer := func(btn int) {
		t.Helper()
		m := &u.sh.mdl
		if u.mdl != m || !m.open {
			t.Fatal("no approval dialog")
		}
		drawRouted(u, r) // focus opens on Cancel
		drawRouted(u, r)
		m.openedAt = m.openedAt.Add(-time.Second) // past the 300 ms guard
		if btn == 1 {
			pressKey(r, key.NameTab, 0)
			drawRouted(u, r)
		}
		pressKey(r, key.NameReturn, 0)
		drawRouted(u, r)
	}

	u.searchWeb("Foo & Co.exe", "Foo Ltd")
	want := "https://s.example/?q=Foo+%26+Co.exe+Foo+Ltd"
	if u.sh.url != want {
		t.Fatalf("dialog shows %q, want %q", u.sh.url, want)
	}
	answer(0) // Cancel
	time.Sleep(50 * time.Millisecond)
	if len(opened) != 0 || len(st.SearchOK) != 0 || u.sh.mdl.open {
		t.Fatalf("cancel: opened %v, approved %v", opened, st.SearchOK)
	}

	u.searchWeb("Foo & Co.exe", "Foo Ltd")
	answer(1) // Search
	if got := waitShell(t); got != want || !slices.Equal(st.SearchOK, []string{"https://s.example/?q=%s"}) {
		t.Fatalf("search: opened %q, approved %v", got, st.SearchOK)
	}

	u.searchWeb("Bar", "")
	if u.mdl != nil && u.mdl.open {
		t.Fatal("an approved template asked again")
	}
	if got := waitShell(t); got != "https://s.example/?q=Bar" {
		t.Fatalf("approved: opened %q", got)
	}

	st.SearchURL = "https://s.example/?lang=en&q=%s" // edited
	u.searchWeb("Bar", "")
	if u.mdl != &u.sh.mdl || !u.sh.mdl.open || u.sh.url != "https://s.example/?lang=en&q=Bar" {
		t.Fatalf("edited template: dialog open %v, url %q", u.sh.mdl.open, u.sh.url)
	}
	answer(1)
	waitShell(t)
	if len(st.SearchOK) != 2 {
		t.Fatalf("approved %v", st.SearchOK)
	}

	st.Search = "brave" // another engine asks too
	u.searchWeb("Bar", "")
	if !u.sh.mdl.open || u.sh.url != "https://search.brave.com/search?q=Bar" {
		t.Fatalf("brave: dialog open %v, url %q", u.sh.mdl.open, u.sh.url)
	}
}

// A refused template or a failed shell call shows a toast; nothing opens.
func TestSearchErrorToast(t *testing.T) {
	var opened []string
	stubShell(t, &opened)
	u, r := settingsUI(t)
	u.settings.Search, u.settings.SearchURL = "custom", "http://s.example/?q=%s"
	u.searchWeb("x", "")
	if !strings.HasPrefix(u.tst.text, "Web search: ") || u.mdl != nil && u.mdl.open || len(opened) != 0 {
		t.Fatalf("toast %q, opened %v", u.tst.text, opened)
	}
	u.tst = toastState{}
	browse = func(string) error { return errExample }
	u.settings.Search, u.settings.SearchOK = "", []string{"https://duckduckgo.com/?q=%s"}
	u.searchWeb("x", "")
	for end := time.Now().Add(2 * time.Second); u.tst.text == "" && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if u.tst.text != "Web search: "+errExample.Error() {
		t.Fatalf("toast %q", u.tst.text)
	}
}

// One wrong-typed element of search_ok is dropped with one note; the rest of the list and the other keys stay.
func TestSearchOKBadElement(t *testing.T) {
	s, n := loadQuiet(t, `{"tab":"remote","search":"brave","search_ok":["https://a.example/?q=%s",5,"https://b.example/?q=%s"]}`)
	if n != 1 || !slices.Equal(s.SearchOK, []string{"https://a.example/?q=%s", "https://b.example/?q=%s"}) || s.Tab != tabRemote ||
		s.Search != "brave" {
		t.Fatalf("%d notes, search_ok %q, tab %q, search %q", n, s.SearchOK, s.Tab, s.Search)
	}
	s, n = loadQuiet(t, `{"search":"google","search_ok":"x"}`) // a wrong engine and a non-list: a note each, the defaults
	if n != 2 || s.Search != "" || s.SearchOK != nil {
		t.Fatalf("%d notes, search %q, search_ok %q", n, s.Search, s.SearchOK)
	}
}

// Settings › General comes first in the body: Tab reaches the engine dropdown, then the address field, and both lie
// in view and inside the window at 1366x768 and 150 %.
func TestGeneralSectionKeyboard(t *testing.T) {
	u, r := settingsUI(t)
	u.settings.Search = "custom"
	size, scale := image.Pt(1366, 768), float32(1.5)
	s, pad := &u.stg, 18
	draw := func() { drawScaled(u, r, size, scale); drawScaled(u, r, size, scale) }
	draw()
	if settingsSections[1] != "General" || s.secY[1] >= s.secY[2] {
		t.Fatalf("sections %q, General at %d, Processes at %d", settingsSections, s.secY[1], s.secY[2])
	}
	first := len(u.tabBtn) + len(settingsSections) // the body's first control
	if s.tags[first] != &s.search.btn || s.tags[first+1] != &s.searchURL.ed {
		t.Fatalf("the body's first controls are not the engine and its address")
	}
	r.Source().Execute(key.FocusCmd{Tag: s.tags[first-1]})
	draw()
	for i := first; i <= first+1; i++ {
		pressKey(r, key.NameTab, 0)
		draw()
		sp, off := s.spans[i], s.list.Position.Offset
		if !r.Source().Focused(s.tags[i]) || sp.Min.Y < off || sp.Max.Y > off+s.view.Dy()-pad || s.view.Min.X+pad+sp.Max.X > size.X {
			t.Fatalf("control %d: focused %v, span %v, offset %d, view %v", i, r.Source().Focused(s.tags[i]), sp, off, s.view)
		}
	}
	u.stg.searchURL.ed.SetText("")
	r.Queue(key.EditEvent{Text: "http://s.example/?q=%s"})
	draw()
	pressKey(r, key.NameReturn, 0)
	draw()
	if u.settings.SearchURL != "http://s.example/?q=%s" || !slices.ContainsFunc(s.drawn, func(t string) bool { return strings.Contains(t, "https") }) {
		t.Fatalf("typed template %q, drawn %q", u.settings.SearchURL, s.drawn)
	}
}
