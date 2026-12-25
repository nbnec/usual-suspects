package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// nameRule is one user-editable shortening rule: Pattern is an RE2 regexp, Repl its ReplaceAllString template.
type nameRule struct {
	Pattern string `json:"p"`
	Repl    string `json:"r"`
}

// shortEntry is an own short name for one full program name.
type shortEntry struct {
	Name  string `json:"n"`
	Short string `json:"s"`
}

// defaultRules apply while the Rules setting is nil. "Windows " stays: it tells a Windows service from a vendor's.
var defaultRules = []nameRule{
	{`(?i)_[0-9a-f]{5,8}$`, ""},
	{`\s*(\((R|TM)\)|[®™])`, ""},
	{`(?i)^Microsoft\s+`, ""},
	{`(?i)\s+Service$`, ""},
}

const maxRuleLen = 200

// checkRule compiles r and refuses what would eat or pad every name: an empty or over-long pattern, or one with a
// zero-length match in "a b" (x*, \b, ^, $) or a match of "" (.*, (a b)?), which would pad or replace every name.
func checkRule(r nameRule) (*regexp.Regexp, error) {
	if r.Pattern == "" {
		return nil, errors.New("the pattern is empty")
	}
	if len(r.Pattern) > maxRuleLen {
		return nil, fmt.Errorf("the pattern is over %d bytes", maxRuleLen)
	}
	re, err := regexp.Compile(r.Pattern)
	if err != nil {
		return nil, err
	}
	for _, m := range re.FindAllStringIndex("a b", -1) {
		if m[0] == m[1] {
			return nil, errors.New("the pattern matches an empty string")
		}
	}
	if re.MatchString("") {
		return nil, errors.New("the pattern matches an empty string")
	}
	return re, nil
}

// shortener is the display-only shortening of program names. Built on load and on every change to the rules or own
// names (ver counts the builds), never per frame; the memo is for the UI goroutine only.
type shortener struct {
	rules []*regexp.Regexp
	repl  []string
	own   map[string]string // lower-cased full name -> short name
	memo  map[string]string
	ver   int
}

// newShortener compiles st's rules (the defaults when nil); the notes name each refused rule, which is skipped.
func newShortener(st procSettings, ver int) (*shortener, []string) {
	s := &shortener{own: map[string]string{}, memo: map[string]string{}, ver: ver}
	var notes []string
	for _, r := range st.rules() {
		re, err := checkRule(r)
		if err != nil {
			notes = append(notes, fmt.Sprintf("name rule %q: %v; skipped", r.Pattern, err))
			continue
		}
		s.rules, s.repl = append(s.rules, re), append(s.repl, r.Repl)
	}
	for _, e := range st.Short {
		if n := strings.ToLower(strings.TrimSpace(e.Name)); n != "" && strings.TrimSpace(e.Short) != "" {
			s.own[n] = strings.TrimSpace(e.Short)
		}
	}
	return s, notes
}

// shortName is name's short form, keeping a trailing " +N". An own short name wins; otherwise the rules run in order
// unless fallback (the caller wants the least change). A rule set that empties the name gives the name back.
func (s *shortener) shortName(name string, fallback bool) string {
	if s == nil {
		return name
	}
	if fallback && len(s.own) == 0 { // rules are skipped for a fallback: nothing else can change the name
		return name
	}
	key := name
	if fallback {
		key = "\x00" + name
	}
	if v, ok := s.memo[key]; ok {
		return v
	}
	base := cutCount(name, " +")
	out := base
	if o, ok := s.own[strings.ToLower(strings.TrimSpace(base))]; ok {
		out = o
	} else if !fallback {
		for i, re := range s.rules {
			out = re.ReplaceAllString(out, s.repl[i])
		}
		if out = strings.TrimSpace(out); out == "" {
			out = base
		}
	}
	out += name[len(base):]
	if len(s.memo) >= progCacheMax {
		clear(s.memo)
	}
	s.memo[key] = out
	return out
}

// rules is the rules in force: the stored ones, else the defaults (shared: callers clone before changing).
func (st procSettings) rules() []nameRule {
	if st.Rules != nil {
		return *st.Rules
	}
	return defaultRules
}

// validNames drops stored rules checkRule refuses and own names with a blank half, one note each. An emptied rule list
// stays non-nil: "no rules" is not "the defaults".
func validNames(s *settings) (notes []string) {
	if r := s.Proc.Rules; r != nil {
		kept := make([]nameRule, 0, len(*r))
		for _, x := range *r {
			if _, err := checkRule(x); err != nil {
				notes = append(notes, fmt.Sprintf("name rule %q: %v; dropped", x.Pattern, err))
				continue
			}
			kept = append(kept, x)
		}
		s.Proc.Rules = &kept
	}
	var kept []shortEntry
	for _, e := range s.Proc.Short {
		if strings.TrimSpace(e.Name) == "" || strings.TrimSpace(e.Short) == "" {
			notes = append(notes, fmt.Sprintf("short name %q -> %q has a blank side; dropped", e.Name, e.Short))
			continue
		}
		kept = append(kept, e)
	}
	s.Proc.Short = kept
	return notes
}

// setNames applies f to the settings and rebuilds the shortener from the result, so the rules compile once per change.
func (u *ui) setNames(f func(*settings)) {
	u.settings.set(f)
	u.rebuildShort()
}

// rebuildShort builds the shortener from the settings without marking them changed (newUI: a launch never rewrites the file).
func (u *ui) rebuildShort() {
	u.settings.mu.Lock()
	st, ver := u.settings.Proc, 1
	u.settings.mu.Unlock()
	if u.short != nil {
		ver = u.short.ver + 1
	}
	var notes []string
	u.short, notes = newShortener(st, ver)
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "settings: "+n)
	}
}
