package mask

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"regexp/syntax"
	"strings"
)

const (
	maxExtraRules   = 32
	maxExtraPattern = 256
	maxExtraInsts   = 2000 // compiled instructions: 32 rules of .{1,1000}Q cost 604 ms on 2 KB, on the tick
)

type extraRule struct {
	Rule
	re *regexp.Regexp
}

// apply replaces each match with Token, or only group 1 when the pattern has one.
func (r extraRule) apply(s string) string {
	if r.re.NumSubexp() == 0 {
		return r.re.ReplaceAllLiteralString(s, Token)
	}
	var sb strings.Builder
	last := 0
	for _, m := range r.re.FindAllStringSubmatchIndex(s, -1) {
		lo, hi := m[0], m[1]
		if m[2] >= 0 {
			lo, hi = m[2], m[3]
		}
		sb.WriteString(s[last:lo])
		sb.WriteString(Token)
		last = hi
	}
	sb.WriteString(s[last:])
	return sb.String()
}

var extra []extraRule // read without a lock by Line

// SetExtra installs the extra rules, skipping those compileExtra rejects. It keeps no pattern text (see Rules). Call it
// once, in serve, before Run and before any sampler runs: Line reads the set without a lock, so a later call is a data
// race.
func SetExtra(rules []Rule) {
	extra = nil
	for _, r := range rules {
		if re, why := compileExtra(r.Pattern); why == "" {
			r.Builtin, r.Pattern = false, ""
			extra = append(extra, extraRule{r, re})
		}
	}
}

// LoadExtra reads path: one rule per line, "name<TAB>description<TAB>regexp"; '#' starts a comment. Extras only
// add to the built-ins. A missing file means no extras. A bad line is skipped and reported as "path:line: reason"
// in the returned error, and the good lines still load. At most 32 rules, patterns up to 256 bytes. No error carries
// pattern text. A pattern may be a literal secret; a name or description reaches every stream client, so needs none.
func LoadExtra(path string) ([]Rule, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rules []Rule
	var errs []error
	for n, line := range strings.Split(string(data), "\n") {
		n++
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		f := strings.SplitN(line, "\t", 3)
		var why string
		switch {
		case len(f) != 3 || f[0] == "" || f[2] == "":
			why = "want name<TAB>description<TAB>regexp"
		case len(f[2]) > maxExtraPattern:
			why = fmt.Sprintf("pattern is %d bytes, the limit is %d", len(f[2]), maxExtraPattern)
		case len(rules) >= maxExtraRules:
			why = fmt.Sprintf("more than %d rules", maxExtraRules)
		default:
			if _, w := compileExtra(f[2]); w != "" {
				why = w
			}
		}
		if why != "" {
			errs = append(errs, fmt.Errorf("%s:%d: %s", path, n, why))
			continue
		}
		rules = append(rules, Rule{Name: f[0], Desc: f[1], Pattern: f[2]})
	}
	return rules, errors.Join(errs...)
}

// compileExtra rejects a pattern that does not compile (Go's error quotes the pattern, so the reason here does not) or that matches the empty
// string or Token: z* would scramble every line, and the grouping done on masked text depends on it staying readable,
// while [a-z] re-masks each Token it writes (16 KiB became 213 MiB). It also rejects a program over maxExtraInsts.
func compileExtra(p string) (*regexp.Regexp, string) {
	re, err := regexp.Compile(p)
	if err != nil {
		return nil, "not a valid pattern"
	}
	switch {
	case re.MatchString(""):
		return nil, "pattern matches the empty string"
	case re.MatchString(Token):
		return nil, "pattern matches the mask token " + Token
	}
	parsed, err := syntax.Parse(p, syntax.Perl)
	if err != nil {
		return nil, "not a valid pattern"
	}
	prog, err := syntax.Compile(parsed.Simplify())
	if err != nil {
		return nil, "not a valid pattern"
	}
	if n := len(prog.Inst); n > maxExtraInsts {
		return nil, fmt.Sprintf("pattern compiles to %d instructions, the limit is %d", n, maxExtraInsts)
	}
	return re, ""
}
