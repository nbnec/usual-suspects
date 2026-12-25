package mask

import (
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

var ghp = "ghp_" + strings.Repeat("a", 36)

var lineCases = []struct{ in, want string }{
	{`app --password=hunter2 -v`, `app --password=[masked] -v`},
	{`app --PASSWORD hunter2`, `app --PASSWORD [masked]`},
	{`app --token "a b c" run`, `app --token [masked] run`},
	{`app --token --verbose`, `app --token [masked]`},
	{`mysql -uroot -psecret db`, `mysql -uroot -p[masked] db`},
	{`C:\Tools\MySQL\bin\mysqldump.exe -pS3cret x`, `C:\Tools\MySQL\bin\mysqldump.exe -p[masked] x`},
	{`mysql -p db`, `mysql -p db`},
	{`ssh -p2222 host.example`, `ssh -p2222 host.example`},
	{`docker run -p8080:80 img`, `docker run -p8080:80 img`},
	{`sshpass -p secret ssh h`, `sshpass -p [masked] ssh h`},
	{`rclone sync https://user:pa55@host.example/x`, `rclone sync https://user:[masked]@host.example/x`},
	{`curl -H "Authorization: Bearer ` + `abc.def.ghi" u`, `curl -H "Authorization: Bearer [masked]" u`},
	{`app api_key=XYZ&x=1`, `app api_key=[masked]&x=1`},
	{`cmd /c set SECRET=xyz`, `cmd /c set SECRET=[masked]`},
	{`app {"password":"x1"}`, `app {"password":"[masked]"}`},
	{`aws AKIA` + `ABCDEFGHIJKLMNOP`, `aws [masked]`},
	{`git clone https://` + ghp + `@github.com/o/r`, `git clone https://[masked]@github.com/o/r`},
	{`x github_pat_11ABCDEFGH0123456789_abcdef`, `x [masked]`},
	{`app --password=`, `app --password=`},
	{`pwsh -File C:\x\Run-Job.ps1 -Name "Sample Job"`, `pwsh -File C:\x\Run-Job.ps1 -Name "Sample Job"`},
	{`python -m http.server 8000`, `python -m http.server 8000`},
	{`x github_pat_` + strings.Repeat("c", 30), `x [masked]`},
	{`"C:\Program Files\MySQL\MySQL Server 8.0\bin\mysql.exe" -uroot -pSYNTHsecret db`, `"C:\Program Files\MySQL\MySQL Server 8.0\bin\mysql.exe" -uroot -p[masked] db`},
	{`"C:\Program Files\MariaDB\bin\mariadb-dump.exe" -pSYNTHsecret x`, `"C:\Program Files\MariaDB\bin\mariadb-dump.exe" -p[masked] x`},
	{`"C:\Program Files\sshpass.exe" -p SYNTHsecret ssh h`, `"C:\Program Files\sshpass.exe" -p [masked] ssh h`},
	{`app --token "a"b`, `app --token [masked]`},
	{`mysql -p"a"b db`, `mysql -p[masked] db`},
	{`sshpass -p "a"b ssh h`, `sshpass -p [masked] ssh h`},
	{`redis://:SYNTHsecret@host:6379/0`, `redis://:[masked]@host:6379/0`},
	{`https://user:SYNTH@secret@host/x`, `https://user:[masked]@host/x`},
	{`app PASSWORD="my SYNTHsecret phrase" run`, `app PASSWORD="[masked]" run`},
	{`app TOKEN='my SYNTHsecret phrase' run`, `app TOKEN='[masked]' run`},
	{`app {\"password\":\"X\"}`, `app {\"password\":\"[masked]\"}`},
	{`app {"access_token":"abc","client_secret":"d e","auth_token":"f"}`, `app {"access_token":"[masked]","client_secret":"[masked]","auth_token":"[masked]"}`},
	{`cmd /c mysql -pX`, `cmd /c mysql -p[masked]`},
	{`docker exec db mysql -pX`, `docker exec db mysql -p[masked]`},
	{`sudo mysql -pX`, `sudo mysql -p[masked]`},
	{`docker run -p8080:80 mysql`, `docker run -p8080:80 mysql`},
	{`{"token":" "} "C:\Program Files\x\mysql.exe" -pX`, `{"token":"[masked]"} "C:\Program Files\x\mysql.exe" -p[masked]`},
	{`https://u:{"password":"'c d'@host {\"token\":\"pw@`, `https://u:[masked]@`},
}

func TestLine(t *testing.T) {
	for _, c := range lineCases {
		if got := Line(c.in); got != c.want {
			t.Errorf("Line(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestLineIdempotent(t *testing.T) {
	for _, c := range lineCases {
		once := Line(c.in)
		if twice := Line(once); twice != once {
			t.Errorf("Line not idempotent on %q: %q then %q", c.in, once, twice)
		}
	}
}

// pad is exactly n bytes of "a " filler that ends in a space, so a secret appended after it keeps its word boundary.
func pad(n int) string {
	return strings.Repeat(" ", n%2) + strings.Repeat("a ", n/2)
}

func TestIngestMasksBeforeCut(t *testing.T) {
	const limit = 512
	cases := []struct{ secret, beforeCut, fragment string }{
		{"AKIA" + "ABCDEFGHIJKLMNOP", "AKIAABCDEFGHIJ", "AKIAABCDEF"},
		{"ghp_" + strings.Repeat("b", 36), "ghp_" + strings.Repeat("b", 20), "ghp_bbbb"},
		{"https://user:pa55wordxyz@host.example", "https://user:pa55wordxyz", "pa55word"},
		{`{"password":"s3cretvalue"}`, `{"password":"s3cretvalue`, "s3cret"},
	}
	for _, c := range cases {
		raw := pad(limit-len(c.beforeCut)) + c.secret + " tail"
		if i := strings.Index(raw, c.secret) + len(c.beforeCut); i != limit {
			t.Fatalf("%q: cut lands at %d, want %d", c.secret, i, limit)
		}
		if control := Line(raw[:limit]); !strings.Contains(control, c.fragment) {
			t.Errorf("%q: control (cut first) lost the fragment %q, so the case does not test the order", c.secret, c.fragment)
		}
		got := Ingest(raw, limit)
		if strings.Contains(got, c.fragment) {
			t.Errorf("%q: fragment %q leaked: %q", c.secret, c.fragment, got[len(got)-40:])
		}
		if len(got) > limit {
			t.Errorf("%q: len %d > %d", c.secret, len(got), limit)
		}
	}
}

func TestIngestBounds(t *testing.T) {
	if got := Ingest(strings.Repeat("x", 200<<10), 512); len(got) > 512 {
		t.Fatalf("len %d", len(got))
	}
	// A 3-byte rune straddling the cut is dropped whole; invalid bytes are dropped.
	got := Ingest(strings.Repeat("a", 510)+"€€", 512)
	if got != strings.Repeat("a", 510) || !utf8.ValidString(got) {
		t.Errorf("rune cut: len %d valid %v", len(got), utf8.ValidString(got))
	}
	if got := Ingest("ab\xffcd\xc3", 512); got != "abcd" {
		t.Errorf("invalid utf8: %q", got)
	}
	if got := Ingest("  x  ", 512); got != "x" {
		t.Errorf("trim: %q", got)
	}
	// Bytes past Window are dropped before masking.
	if got := Ingest(strings.Repeat("a ", Window)+"AKIA"+"ABCDEFGHIJKLMNOP", 1<<20); strings.Contains(got, "AKIA") || len(got) > Window {
		t.Errorf("window: len %d", len(got))
	}
}

func TestExtraRules(t *testing.T) {
	defer SetExtra(nil)
	p := filepath.Join(t.TempDir(), "extra.conf")
	body := "# comment\n" +
		"corp-ticket\tinternal ticket ids\tTKT-[0-9]{6}\n" +
		"bad\tbroken\t(unclosed\n" +
		"\n" +
		"wrapped\tgroup one only\tid=([0-9]+);\n" +
		"onlytwo\tfields\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	rules, err := LoadExtra(p)
	if len(rules) != 2 || rules[0].Name != "corp-ticket" || rules[1].Name != "wrapped" || rules[0].Builtin {
		t.Fatalf("rules %+v", rules)
	}
	if err == nil || !strings.Contains(err.Error(), p+":3:") || !strings.Contains(err.Error(), p+":6:") {
		t.Fatalf("want errors naming lines 3 and 6, got %v", err)
	}
	SetExtra(rules)
	if got := Line("see TKT-123456 now"); got != "see [masked] now" {
		t.Errorf("extra: %q", got)
	}
	if got := Line("x id=42; y"); got != "x id=[masked]; y" {
		t.Errorf("group 1 only: %q", got)
	}
	// An extra rule cannot unmask what a built-in masked.
	SetExtra([]Rule{{Name: "greedy", Pattern: `hunter2`}, {Name: "wide", Pattern: `--password=(\S+)`}})
	if got := Line("app --password=hunter2"); strings.Contains(got, "hunter2") {
		t.Errorf("unmasked: %q", got)
	}
	// Rules(): built-ins first, then extras.
	SetExtra(rules)
	all := Rules()
	nb := len(all) - len(rules)
	if nb < 8 || all[nb].Name != "corp-ticket" || all[nb+1].Name != "wrapped" {
		t.Fatalf("extras not last: %d rules", len(all))
	}
	for i, r := range all {
		if r.Builtin != (i < nb) || r.Name == "" || r.Desc == "" || (r.Pattern != "") != r.Builtin {
			t.Errorf("rule %d: %+v", i, r)
		}
	}
	// Missing file: no extras, no error. Caps: 32 rules, 256-byte patterns.
	if r, err := LoadExtra(filepath.Join(t.TempDir(), "none")); r != nil || err != nil {
		t.Errorf("missing: %v %v", r, err)
	}
	var sb strings.Builder
	for i := range 40 {
		sb.WriteString("r" + strings.Repeat("x", i) + "\td\tz+\n")
	}
	sb.WriteString("long\td\t" + strings.Repeat("a", 257) + "\n")
	os.WriteFile(p, []byte(sb.String()), 0o600)
	if r, err := LoadExtra(p); len(r) != 32 || err == nil {
		t.Errorf("caps: %d rules, err %v", len(r), err)
	}
}

func BenchmarkIngest512(b *testing.B) {
	raw := `C:\Program Files\App\app.exe --config C:\x\y.json --password=hunter2 -v https://user:pa55@host.example/x ` +
		strings.Repeat("--flag value ", 40)
	raw = raw[:512]
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		Ingest(raw, 512)
	}
}

func BenchmarkIngest512Clean(b *testing.B) {
	raw := (`C:\Program Files\App\app.exe --config C:\x\y.json -v --name "Sample Job" ` + strings.Repeat("--flag value ", 40))[:512]
	for b.Loop() {
		Ingest(raw, 512)
	}
}

// Every built-in rule has a matching sample, and the sample holds one of the rule's gate literals, so a wrong
// gate can never again silently disable a rule.
func TestGatesMatchSamples(t *testing.T) {
	samples := map[string][]string{
		"flag-eq":      {"--password=x"},
		"flag-sep":     {"--secret x"},
		"mysql-p":      {"mysql -pX"},
		"sshpass-p":    {"sshpass -p X"},
		"url-userinfo": {"http://u:p@h"},
		"auth-header":  {"Authorization: Bearer abcdefgh"},
		"bearer":       {"Bearer abcdefgh12"},
		"key-value":    {"a_key=x", "auth=x"},
		"key-value-dq": {`a_key="x y"`},
		"key-value-sq": {`a_key='x y'`},
		"json-pair":    {`{"password":"x"}`, `{\"api_key\":\"x\"}`, `{"access_token":"x"}`},
		"aws-key":      {"AKIA" + "ABCDEFGHIJKLMNOP", "ASIA" + "ABCDEFGHIJKLMNOP"},
		"github-token": {"ghp_" + strings.Repeat("c", 36), "gho_" + strings.Repeat("c", 36), "ghu_" + strings.Repeat("c", 36),
			"ghs_" + strings.Repeat("c", 36), "ghr_" + strings.Repeat("c", 36), "github_pat_" + strings.Repeat("c", 30)},
	}
	for _, r := range builtins {
		if len(samples[r.Name]) == 0 {
			t.Errorf("rule %s has no sample", r.Name)
		}
		for _, s := range samples[r.Name] {
			if !contains(strings.ToLower(s), r.gate) {
				t.Errorf("rule %s: gate %v misses its own sample %q", r.Name, r.gate, s)
			}
			if Line(s) == s {
				t.Errorf("rule %s: sample %q not masked by Line", r.Name, s)
			}
		}
	}
}

// Random joins of rule-shaped fragments: Line must stay idempotent. Failures print the shape.
func TestLineIdempotentRandom(t *testing.T) {
	frags := []string{`app`, `mysql`, `sshpass`, `"C:\Program Files\x\mysql.exe"`, `--token`, `--password=`, `--password`, `-p`, `-pX`, `-p"a"b`,
		`"a b"`, `'c d'`, `"a"b`, `x`, `PASSWORD=`, `api_key=`, `?k=`, `&`, `https://u:`, `https://:`, `pw@`, `@host`, `://`, `Bearer`,
		`Authorization:`, `abcdefgh12`, `{"password":"`, `{"token":"`, `{\"token\":\"`, `\"`, `"}`, `"`, `'`, `[masked]`, `AKIA` + `ABCDEFGHIJKLMNOP`,
		`ghp_` + strings.Repeat("a", 36), `docker`, `exec`, `cmd`, `/c`, `=`, `-`, `--`}
	rng := rand.New(rand.NewSource(1))
	bad := 0
	for range 100000 {
		var sb strings.Builder
		for range 1 + rng.Intn(7) {
			sb.WriteString(frags[rng.Intn(len(frags))])
			sb.WriteString([]string{" ", " ", "", "\t"}[rng.Intn(4)])
		}
		in := sb.String()
		once := Line(in)
		if twice := Line(once); twice != once {
			if bad++; bad <= 25 {
				t.Errorf("not idempotent: %q -> %q -> %q", in, once, twice)
			}
		}
	}
	if bad > 0 {
		t.Errorf("%d non-idempotent inputs", bad)
	}
}

func TestExtraRejectsEmptyMatch(t *testing.T) {
	defer SetExtra(nil)
	p := filepath.Join(t.TempDir(), "extra.conf")
	os.WriteFile(p, []byte("star\td\tz*\nok\td\tz+\n"), 0o600)
	rules, err := LoadExtra(p)
	if len(rules) != 1 || rules[0].Name != "ok" || err == nil || !strings.Contains(err.Error(), p+":1:") {
		t.Fatalf("%+v %v", rules, err)
	}
	SetExtra([]Rule{{Name: "star", Pattern: "z*"}})
	if got := Line("abc"); got != "abc" {
		t.Errorf("empty-matching rule installed: %q", got)
	}
}

// TestExtraRejectsCostlyRules: a rule that matches Token re-expands its own output, and a large program runs on the tick.
func TestExtraRejectsCostlyRules(t *testing.T) {
	defer SetExtra(nil)
	p := filepath.Join(t.TempDir(), "extra.conf")
	body := "lower\td\t[a-z]\nword\td\tmasked\nbig\td\t.{1,1000}Q\nok\td\tTKT-[0-9]{6}\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	rules, err := LoadExtra(p)
	if len(rules) != 1 || rules[0].Name != "ok" {
		t.Fatalf("%+v", rules)
	}
	for _, l := range []string{p + ":1:", p + ":2:", p + ":3:"} {
		if err == nil || !strings.Contains(err.Error(), l) {
			t.Fatalf("want an error naming %s, got %v", l, err)
		}
	}
	SetExtra([]Rule{{Name: "lower", Pattern: "[a-z]"}, {Name: "big", Pattern: ".{1,1000}Q"}})
	if got := Line("plain"); got != "plain" {
		t.Errorf("a rejected rule was installed: %q", got)
	}
}

// TestExtraKeepsPatternPrivate: a pattern may be a literal secret, so neither a compile error nor Rules carries it.
func TestExtraKeepsPatternPrivate(t *testing.T) {
	defer SetExtra(nil)
	p := filepath.Join(t.TempDir(), "extra.conf")
	if err := os.WriteFile(p, []byte("bad\td\thunter2(\ngood\tmy value\thunter3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rules, err := LoadExtra(p)
	if err == nil || !strings.Contains(err.Error(), p+":1: not a valid pattern") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("%v", err)
	}
	SetExtra(rules)
	if got := Line("say hunter3"); got != "say [masked]" {
		t.Errorf("the rule stopped working: %q", got)
	}
	last := Rules()[len(Rules())-1]
	if last.Name != "good" || last.Desc != "my value" || last.Pattern != "" {
		t.Errorf("%+v", last)
	}
	if b, _ := json.Marshal(last); strings.Contains(string(b), "Pattern") {
		t.Errorf("%s", b)
	}
}
