// Package mask hides secrets in process command lines before they are stored.
//
// Best effort only: the rules match common shapes (flags, URL userinfo, auth headers, key=value pairs,
// JSON pairs, a few token formats), not every secret. A rule change is not retroactive: lines already
// masked in the store keep their old masking. The UI must say so.
package mask

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	Token  = "[masked]"
	Window = 64 << 10 // at most this many bytes are masked; the rest is dropped before masking
)

// Rule describes one masking rule for the maskrules request. Pattern is blank on an extra rule (see Rules).
type Rule struct {
	Name, Desc string
	Pattern    string `json:",omitzero"`
	Builtin    bool
}

const (
	// A quoted part may be followed by glued text (-p"a"b); all of it is the value.
	val   = `(?:"[^"]*"|'[^']*')\S*|\S+`
	names = `(?:password|passwd|pwd|pass|token|secret|api[-_]?key|access[-_]?key|secret[-_]?key|client[-_]?secret|auth[-_]?token|private[-_]?key)`
	kvKey = `(?i)((?:key|secret|token|password|passwd|pwd|\bauth)=`
	gKV   = "pass pwd token secret key auth"
)

var mysqlFamily = map[string]bool{"mysql": true, "mysqldump": true, "mysqladmin": true, "mysqlimport": true, "mysqlcheck": true,
	"mysqlshow": true, "mysqlpump": true, "mariadb": true, "mariadb-dump": true, "mariadb-admin": true}

type builtin struct {
	Rule
	re   *regexp.Regexp
	gate []string           // lower-case literals: the rule can only match if the line holds one of them (cheap skip)
	from func(s string) int // offset where the rule starts to apply; negative: not at all; nil: 0
}

func b(name, desc, pat, gate string, from func(string) int) builtin {
	return builtin{Rule{name, desc, pat, true}, regexp.MustCompile(pat), strings.Fields(gate), from}
}

// Applied in this order. Group 1 (when present) is kept; the rest of the match becomes Token.
var builtins = []builtin{
	b("flag-eq", "--password=VALUE and similar secret flags", `(?i)(--?`+names+`=)(?:`+val+`)`, "pass pwd token secret key", nil),
	b("flag-sep", "--password VALUE: the next token, even if it starts with -", `(?i)(--?`+names+`\s+)(?:`+val+`)`, "pass pwd token secret key", nil),
	b("mysql-p", "-pVALUE after a MySQL-family client token (not before it)", `(\s-p)(?:`+val+`)`, "-p", mysqlFrom),
	b("sshpass-p", "-pVALUE and -p VALUE for sshpass", `(\s-p\s*)(?:`+val+`)`, "-p", func(s string) int {
		if _, t := tokenAt(s, skipSpace(s, 0)); base(t) == "sshpass" {
			return 0
		}
		return -1
	}),
	b("url-userinfo", "scheme://[user]:PASSWORD@host (through the last @ of the authority)", `([A-Za-z][A-Za-z0-9+.-]*://[^\s:/@]*:)[^\s/]+(@)`, "://", nil),
	b("auth-header", "Authorization: Bearer|Basic|Token CREDENTIAL", `(?i)(authorization:\s*(?:bearer|basic|token)\s+)[^\s"']+`, "authorization", nil),
	b("bearer", "bare Bearer CREDENTIAL", `(?i)(\bbearer\s+)[A-Za-z0-9._~+/=-]{8,}`, "bearer", nil),
	b("key-value-dq", `NAME="VALUE with spaces"`, kvKey+`")[^"]*(")`, `="`, nil),
	b("key-value-sq", `NAME='VALUE with spaces'`, kvKey+`')[^']*(')`, `='`, nil),
	b("key-value", "NAME=VALUE where NAME ends in key, secret, token, password, passwd, pwd, or is auth",
		kvKey+`["']?)[^\s&"']+`, gKV, nil), // name prefix stays outside the match
	b("json-pair", `"password"|"secret"|"token"|"api_key"|"access_token"|"client_secret"|"auth_token": "VALUE", also backslash-escaped`,
		`(?i)(\\?"(?:password|secret|token|api_?key|access_token|client_secret|auth_token)\\?"\s*:\s*\\?")[^"]+?(\\?")`, "password secret token key", nil),
	b("aws-key", "AWS access key IDs", `()\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`, "akia asia", nil),
	b("github-token", "GitHub tokens", `()\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,})\b`, "ghp_ gho_ ghu_ ghs_ ghr_ github_pat_", nil),
}

// repl keeps group 1 (and a trailing group 2 for the userinfo and JSON rules) around Token.
func repl(re *regexp.Regexp, s string) string {
	return re.ReplaceAllString(s, "${1}"+Token+tail(re))
}

func tail(re *regexp.Regexp) string {
	if re.NumSubexp() > 1 {
		return "${2}"
	}
	return ""
}

func skipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

// tokenAt returns the end and text of the whitespace-separated token starting at i. A token that starts with a
// quote runs to the closing quote (so a path with spaces stays one token) and its text excludes the quotes.
func tokenAt(s string, i int) (end int, text string) {
	if i < len(s) && (s[i] == '"' || s[i] == '\'') {
		if j := strings.IndexByte(s[i+1:], s[i]); j >= 0 {
			return i + 2 + j, s[i+1 : i+1+j]
		}
	}
	end = i
	for end < len(s) && s[end] != ' ' && s[end] != '\t' {
		end++
	}
	return end, s[i:end]
}

// base is the lower-cased basename of a token's text, without ".exe".
func base(t string) string {
	if i := strings.LastIndexAny(t, `/\`); i >= 0 {
		t = t[i+1:]
	}
	return strings.TrimSuffix(strings.ToLower(t), ".exe")
}

// mysqlFrom returns the offset just after the first MySQL-family token, or -1 when there is none.
func mysqlFrom(s string) int {
	for i := skipSpace(s, 0); i < len(s); i = skipSpace(s, i) {
		end, t := tokenAt(s, i)
		if mysqlFamily[base(t)] {
			return end
		}
		i = end
	}
	return -1
}

func contains(s string, any []string) bool {
	for _, g := range any {
		if strings.Contains(s, g) {
			return true
		}
	}
	return false
}

// Line masks secrets in one command line, best effort (see the package doc). It repeats the rule pass until the
// output stops changing, so Line(Line(s)) == Line(s) even where one rule's output changes what another sees (quotes
// eaten by a JSON match, a URL password inside a JSON span). The cap of 4 passes bounds the cost on hostile input;
// a line still changing after 4 passes is returned as is.
func Line(s string) string {
	for range 4 {
		n := pass(s)
		if n == s {
			break
		}
		s = n
	}
	return s
}

func pass(s string) string {
	lo := strings.ToLower(s) // masking only removes text, so gates on the input stay valid for every rule
	for _, r := range builtins {
		if !contains(lo, r.gate) {
			continue
		}
		at := 0
		if r.from != nil {
			if at = r.from(s); at < 0 {
				continue
			}
		}
		s = s[:at] + repl(r.re, s[at:])
	}
	for _, r := range extra {
		s = r.apply(s)
	}
	return s
}

// Ingest is the samplers' one entry point: drop bytes past Window, drop invalid UTF-8, mask, cut to limit
// bytes on a rune boundary, trim. Masking comes before the cut, so a cut never leaves a secret's fragment.
func Ingest(raw string, limit int) string {
	if len(raw) > Window {
		raw = raw[:Window]
	}
	s := Line(strings.ToValidUTF8(raw, ""))
	if len(s) > limit {
		for limit > 0 && !utf8.RuneStart(s[limit]) {
			limit--
		}
		s = s[:limit]
	}
	return strings.TrimSpace(s)
}

// Rules lists the built-in rules, then the extras, for the maskrules request. Extras have a name and a description and
// no pattern: a literal secret is the natural way to mask one value, and that reply crosses the server's stream key.
func Rules() []Rule {
	out := make([]Rule, 0, len(builtins)+len(extra))
	for _, r := range builtins {
		out = append(out, r.Rule)
	}
	for _, r := range extra {
		out = append(out, r.Rule)
	}
	return out
}
