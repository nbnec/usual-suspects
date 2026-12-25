package main

import (
	"reflect"
	"strings"
	"testing"
)

func shortOf(t *testing.T, st procSettings) *shortener {
	t.Helper()
	s, notes := newShortener(st, 1)
	if len(notes) != 0 {
		t.Fatalf("notes: %v", notes)
	}
	return s
}

func TestShortNameDefaults(t *testing.T) {
	s := shortOf(t, procSettings{})
	for in, want := range map[string]string{
		"Microsoft Defender Antivirus Service":                 "Defender Antivirus",
		"Intel(R) Management Engine WMI Provider Registration": "Intel Management Engine WMI Provider Registration",
		"Microsoft® Windows® Operating System":                 "Windows Operating System",
		"Intel® Graphics Command Center":                       "Intel Graphics Command Center",
		"Windows Push Notifications User Service_1a2b3c":       "Windows Push Notifications User",
		"Sync Host_1a2b3c":                                     "Sync Host",
		"Report_2024":                                          "Report_2024",
		"Windows Update":                                       "Windows Update",
		"Thunderbolt(TM) Peer to Peer Shortcut":                "Thunderbolt Peer to Peer Shortcut",
	} {
		if got := s.shortName(in, false); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestShortNameCount(t *testing.T) {
	s := shortOf(t, procSettings{Short: []shortEntry{{"Windows Update", "Updates"}}})
	if got := s.shortName("Windows Update +2", false); got != "Updates +2" {
		t.Errorf("got %q", got)
	}
}

func TestShortNameOwnFirst(t *testing.T) {
	s := shortOf(t, procSettings{Short: []shortEntry{{"MICROSOFT defender antivirus service", "Microsoft AV"}}})
	if got := s.shortName("Microsoft Defender Antivirus Service", false); got != "Microsoft AV" {
		t.Errorf("got %q", got)
	}
}

func TestShortNameFallback(t *testing.T) {
	s := shortOf(t, procSettings{Short: []shortEntry{{"Sync Host_1a2b3c", "SH"}}})
	if got := s.shortName("Microsoft Defender Antivirus Service", true); got != "Microsoft Defender Antivirus Service" {
		t.Errorf("rules applied: %q", got)
	}
	if got := s.shortName("Sync Host_1a2b3c", true); got != "SH" {
		t.Errorf("own skipped: %q", got)
	}
}

func TestShortNameEmptyFallsBack(t *testing.T) {
	s := shortOf(t, procSettings{Rules: &[]nameRule{{".+", ""}}})
	for _, in := range []string{"Windows Update", "Windows Update +2"} {
		if got := s.shortName(in, false); got != in {
			t.Errorf("%q: got %q", in, got)
		}
	}
}

func TestShortNameNoRules(t *testing.T) {
	s := shortOf(t, procSettings{Rules: &[]nameRule{}})
	if got := s.shortName("Microsoft Defender Antivirus Service", false); got != "Microsoft Defender Antivirus Service" {
		t.Errorf("got %q", got)
	}
}

func TestRuleRefused(t *testing.T) {
	for _, p := range []string{"", "x*", `\b`, "^", "$", "(", ".*", `\w*`, "(a b)?", strings.Repeat("a", 201)} {
		if _, err := checkRule(nameRule{Pattern: p}); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
	if _, err := checkRule(nameRule{Pattern: strings.Repeat("a", 200)}); err != nil {
		t.Errorf("200 bytes refused: %v", err)
	}
	for _, r := range defaultRules {
		if _, err := checkRule(r); err != nil {
			t.Errorf("default %q: %v", r.Pattern, err)
		}
	}
	if len(defaultRules) != 4 {
		t.Errorf("%d default rules", len(defaultRules))
	}
}

func TestShortNameMemoCleared(t *testing.T) {
	s, _ := newShortener(procSettings{}, 1)
	for i := range progCacheMax + 1 {
		s.shortName(strings.Repeat("a", i%7+1)+string(rune('A'+i%50))+strings.Repeat("b", i/50), false)
	}
	if len(s.memo) > progCacheMax {
		t.Errorf("memo %d", len(s.memo))
	}
}

func TestRulesDefaultAndRoundTrip(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	for _, c := range []struct {
		name  string
		rules *[]nameRule
	}{{"nil", nil}, {"empty", &[]nameRule{}}, {"own", &[]nameRule{{"a+", "b"}}}} {
		s := fullSettings()
		s.Proc.Rules, s.Proc.Short, s.Proc.Expand = c.rules, []shortEntry{{"Windows Update", "Updates"}}, "hover"
		s.save()
		got := loadSettings().Proc
		if !reflect.DeepEqual(got.Rules, c.rules) || !reflect.DeepEqual(got.Short, s.Proc.Short) || got.Expand != "hover" {
			t.Errorf("%s: rules %v short %v expand %q", c.name, got.Rules, got.Short, got.Expand)
		}
	}
	s := fullSettings()
	s.Proc.Rules = &[]nameRule{{"a+", "b"}, {"x*", ""}, {"(", ""}}
	s.Proc.Short = []shortEntry{{"A", "a"}, {"", "x"}, {"y", " "}}
	notes := validNames(s)
	if !reflect.DeepEqual(*s.Proc.Rules, []nameRule{{"a+", "b"}}) || !reflect.DeepEqual(s.Proc.Short, []shortEntry{{"A", "a"}}) || len(notes) != 4 {
		t.Errorf("rules %v short %v notes %v", *s.Proc.Rules, s.Proc.Short, notes)
	}
	s.Proc.Rules = &[]nameRule{{"", ""}}
	validNames(s)
	if s.Proc.Rules == nil || len(*s.Proc.Rules) != 0 {
		t.Errorf("all-invalid rules must stay non-nil empty: %v", s.Proc.Rules)
	}
}

func TestSetNamesRebuilds(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u := &ui{settings: &settings{}}
	u.setNames(func(*settings) {})
	v := u.short.ver
	u.setNames(func(s *settings) { s.Proc.Short = []shortEntry{{"Windows Update", "Updates"}} })
	if u.short.ver != v+1 || u.short.shortName("Windows Update", false) != "Updates" {
		t.Errorf("ver %d -> %d", v, u.short.ver)
	}
}

// A normal launch builds the shortener without marking the settings changed (the saver would rewrite the file).
func TestNewUIKeepsSettingsClean(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u := newUI(newStore())
	if u.short == nil || u.settings.dirty {
		t.Errorf("short %v dirty %v", u.short, u.settings.dirty)
	}
}

func TestLoadDropsBadStoredRule(t *testing.T) {
	file := `{"proc":{"name_rules":[{"p":"a+","r":"b"},{"p":"x*","r":""}],"short_names":[{"n":"","s":"x"}]}}`
	s, n := loadQuiet(t, file)
	if r := s.Proc.Rules; r == nil || !reflect.DeepEqual(*r, []nameRule{{"a+", "b"}}) || len(s.Proc.Short) != 0 || n != 2 || s.dirty {
		t.Errorf("rules %v short %v, %d notes, dirty %v", s.Proc.Rules, s.Proc.Short, n, s.dirty)
	}
}
