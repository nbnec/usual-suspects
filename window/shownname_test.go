package main

import "testing"

var lap = map[string]string{} // a local tab's service table: non-nil, even when empty

func TestShownNameModes(t *testing.T) {
	src := nameSrc{names: map[string]string{"firefox/firefox.exe": "Firefox"}, svc: lap}
	k := "firefox/firefox.exe"
	for _, c := range []struct{ mode, want string }{
		{"friendly", "Firefox"}, {"technical", k}, {"both", "Firefox"}, {"", "Firefox"},
	} {
		if got := shownName(c.mode, k, nameProc, src, placeLegend); got != c.want {
			t.Errorf("%q legend = %q, want %q", c.mode, got, c.want)
		}
	}
	if got := shownName("both", k, nameProc, src, placeFull); got != "Firefox (firefox.exe)" {
		t.Errorf("both full = %q", got)
	}
	if got := shownName("friendly", k, nameProc, nameSrc{svc: lap}, placeLegend); got != "firefox.exe" {
		t.Errorf("empty cache = %q, want the comm, not the group", got)
	}
}

func TestShownNameTechnicalUnchanged(t *testing.T) {
	src := nameSrc{names: map[string]string{"app/x": "X", "x/x.exe": "X"}, svc: lap}
	for _, c := range []struct {
		key  string
		kind nameKind
		want string
	}{
		{"x/x.exe", nameProc, "x/x.exe"}, {"app/x", nameGroup, "x"}, {"x", nameNet, "x"}, {"unlisted/node", nameProc, "node (not listed)"},
	} {
		for _, p := range []namePlace{placeLegend, placeFull} {
			if got := shownName("technical", c.key, c.kind, src, p); got != c.want {
				t.Errorf("%q = %q, want %q", c.key, got, c.want)
			}
		}
	}
}

func TestShownNameSynthetic(t *testing.T) {
	src := nameSrc{names: map[string]string{"other/other": "Z", "unattributed/x": "Z"}, svc: lap}
	for _, k := range []string{"other", "exited", "unattributed/x", "unlisted/x"} {
		for _, kind := range []nameKind{nameProc, nameGroup, nameNet} {
			for _, m := range []string{"friendly", "technical", "both", ""} {
				for _, p := range []namePlace{placeLegend, placeFull} {
					if got, want := shownName(m, k, kind, src, p), techOf(k, kind); got != want {
						t.Errorf("%q kind %d mode %q = %q, want %q", k, kind, m, got, want)
					}
				}
			}
		}
	}
}

func TestShownNameGroup(t *testing.T) {
	src := nameSrc{svc: map[string]string{"wuauserv": "Windows Update"}, names: map[string]string{
		"a+b+c+2/svchost.exe":    "Svc A +4",
		"firefox/firefox.exe":    "Firefox",
		"Sample Bot/firefox.exe": "Sample Bot", // not the program's own name
	}}
	for _, c := range []struct{ key, want string }{
		{"winsvc/wuauserv", "Windows Update"}, {"winsvc/a+b+c+2", "Svc A +4"}, {"winsvc/other1", "other1"},
		{"task/Sample Bot", "Sample Bot"}, {"unattributed/x", "x"},
	} {
		if got := shownName("friendly", c.key, nameGroup, src, placeLegend); got != c.want {
			t.Errorf("%q = %q, want %q", c.key, got, c.want)
		}
	}
	one := nameSrc{names: map[string]string{"firefox/firefox.exe": "Firefox"}, svc: lap}
	if got := shownName("friendly", "app/firefox", nameGroup, one, placeLegend); got != "Firefox" {
		t.Errorf("app with a cached name = %q", got)
	}
	bot := nameSrc{names: map[string]string{"Sample Bot/firefox.exe": "Sample Bot"}, svc: lap}
	if got := shownName("friendly", "app/firefox", nameGroup, bot, placeLegend); got != "firefox" {
		t.Errorf("app with only a task's entry = %q", got)
	}
}

func TestShownNameNet(t *testing.T) {
	src := nameSrc{names: map[string]string{"firefox/firefox.exe": "Firefox"}, svc: lap}
	if got := shownName("friendly", "firefox", nameNet, src, placeLegend); got != "Firefox" {
		t.Errorf("= %q", got)
	}
	if got := shownName("both", "firefox", nameNet, src, placeFull); got != "Firefox" {
		t.Errorf("full = %q", got)
	}
	if got := shownName("both", "jellyfin", nameNet, nameSrc{svc: lap}, placeFull); got != "jellyfin" {
		t.Errorf("identity = %q", got)
	}
	if got := shownName("friendly", "chrome", nameNet, src, placeLegend); got != "chrome" {
		t.Errorf("uncached = %q", got)
	}
}

func TestShownNameNetAmbiguous(t *testing.T) {
	src := nameSrc{names: map[string]string{"svchost/svchost.exe": "A", "svchost/SvcHost.exe": "B"}, svc: lap}
	if got := shownName("friendly", "svchost", nameNet, src, placeLegend); got != "svchost" {
		t.Errorf("= %q", got)
	}
}

func TestShownNameNetTaskOnly(t *testing.T) {
	src := nameSrc{names: map[string]string{"Sample Bot/python.exe": "Sample Bot"}, svc: lap}
	if got := shownName("friendly", "python", nameNet, src, placeLegend); got != "python" {
		t.Errorf("= %q", got)
	}
}

func TestShownNameSrv(t *testing.T) {
	src := nameSrc{names: map[string]string{}}
	if got := shownName("friendly", "system.slice/sshd", nameProc, src, placeLegend); got != "system.slice" {
		t.Errorf("proc = %q", got)
	}
	if got := shownName("both", "cgroup/system.slice", nameGroup, src, placeFull); got != "system.slice" {
		t.Errorf("group = %q", got)
	}
}

func TestShownNameServiceSuffix(t *testing.T) {
	src := nameSrc{names: map[string]string{"wuauserv+a+b/svchost.exe": "Windows Update +2"}, svc: lap}
	if got := shownName("both", "wuauserv+a+b/svchost.exe", nameProc, src, placeFull); got != "Windows Update +2 (svchost.exe)" {
		t.Errorf("= %q", got)
	}
}

func TestNameMissing(t *testing.T) {
	src := nameSrc{names: map[string]string{"firefox/firefox.exe": "Firefox", "Sample Bot/python.exe": "B"}, svc: map[string]string{"wuauserv": "WU"}}
	hel := nameSrc{names: map[string]string{}}
	for _, c := range []struct {
		key  string
		kind nameKind
		src  nameSrc
		want bool
	}{
		{"firefox/firefox.exe", nameProc, src, false}, {"x/x.exe", nameProc, src, true}, {"x/x.exe", nameProc, hel, false},
		{"firefox", nameNet, src, false}, {"python", nameNet, src, false}, {"chrome", nameNet, src, true},
		{"winsvc/wuauserv", nameGroup, src, false}, {"winsvc/zzz", nameGroup, src, true}, {"winsvc/zzz", nameGroup, hel, false},
		{"app/firefox", nameGroup, src, false}, {"app/chrome", nameGroup, src, true},
		{"task/Sample Bot", nameGroup, src, false}, {"unattributed/x", nameGroup, src, false},
		{"other", nameProc, src, false}, {"exited", nameNet, src, false}, {"unattributed/x", nameProc, src, false},
	} {
		if got := nameMissing(c.key, c.kind, c.src); got != c.want {
			t.Errorf("%q kind %d = %v, want %v", c.key, c.kind, got, c.want)
		}
	}
}
