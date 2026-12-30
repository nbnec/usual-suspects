package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// unitKeys parses a systemd unit into "Section.Key" -> values (a key may repeat).
func unitKeys(t *testing.T, name string) map[string][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("deploy", name))
	if err != nil {
		t.Fatal(err)
	}
	m, sec := map[string][]string{}, ""
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || line[0] == '#' || line[0] == ';':
		case line[0] == '[':
			sec = strings.Trim(line, "[]")
		default:
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				t.Fatalf("%s: bad line %q", name, line)
			}
			m[sec+"."+k] = append(m[sec+"."+k], v)
		}
	}
	return m
}

func wantKeys(t *testing.T, name string, m map[string][]string, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got := m[k]; len(got) != 1 || got[0] != v {
			t.Errorf("%s: %s = %q, want exactly %q", name, k, got, v)
		}
	}
}

func TestDeployDaybookUnit(t *testing.T) {
	m := unitKeys(t, "daybook.service")
	wantKeys(t, "daybook.service", m, map[string]string{
		"Unit.After":                       "network-online.target time-sync.target tailscaled.service",
		"Unit.Wants":                       "network-online.target time-sync.target",
		"Unit.StartLimitIntervalSec":       "0",
		"Service.User":                     "daybook",
		"Service.Group":                    "daybook",
		"Service.ExecStart":                "/usr/local/bin/daybook run",
		"Service.LoadCredential":           "media:/etc/daybook/credentials",
		"Service.Restart":                  "always",
		"Service.RestartSec":               "5",
		"Service.CPUQuota":                 "10%",
		"Service.MemoryMax":                "200M",
		"Service.OOMScoreAdjust":           "500",
		"Service.Nice":                     "10",
		"Service.IOWeight":                 "10",
		"Service.Environment":              "GOMEMLIMIT=150MiB", // the GC works harder before MemoryMax kills
		"Service.StateDirectory":           "daybook",
		"Service.StateDirectoryMode":       "0700",
		"Service.RuntimeDirectory":         "daybook",
		"Service.RuntimeDirectoryMode":     "0700",
		"Service.RuntimeDirectoryPreserve": "no",
		"Service.UMask":                    "0077",
		"Service.CapabilityBoundingSet":    "",
		"Service.AmbientCapabilities":      "",
		"Service.NoNewPrivileges":          "yes",
		"Service.ProtectSystem":            "strict",
		"Service.ProtectHome":              "yes",
		"Service.PrivateTmp":               "yes",
		"Service.RestrictAddressFamilies":  "AF_UNIX AF_INET AF_INET6",
		"Install.WantedBy":                 "multi-user.target",
	})
	// Requires= on the mount or tailscaled would stop daybook with them; the rest hide what the samplers read.
	for _, k := range []string{"Unit.Requires", "Unit.BindsTo", "Unit.Requisite", "Service.ProtectProc", "Service.ProcSubset",
		"Unit.OnFailure", "Service.PrivateDevices", "Service.ProtectKernelTunables", "Service.ProtectKernelModules",
		"Service.ProtectKernelLogs", "Service.ProtectControlGroups", "Service.ReadWritePaths", "Service.PrivateNetwork"} {
		if _, ok := m[k]; ok {
			t.Errorf("daybook.service sets %s", k)
		}
	}
}

func TestDeployHelperUnits(t *testing.T) {
	for _, h := range []struct {
		name  string
		timer map[string]string
	}{
		{"daybook-names", map[string]string{"Timer.OnBootSec": "1min", "Timer.OnUnitActiveSec": "1min", "Timer.AccuracySec": "5s"}},
		{"daybook-space", map[string]string{"Timer.OnBootSec": "2min", "Timer.OnUnitActiveSec": "15min", "Timer.RandomizedDelaySec": "60"}},
	} {
		s := unitKeys(t, h.name+".service")
		wantKeys(t, h.name+".service", s, map[string]string{
			"Service.Type":      "oneshot",
			"Service.ExecStart": "/usr/local/sbin/" + h.name,
		})
		if _, ok := s["Unit.OnFailure"]; ok {
			t.Errorf("%s.service sets OnFailure= (the server adds it through its drop-in)", h.name)
		}
		if h.name == "daybook-names" { // docker down: skip, don't fail every minute
			wantKeys(t, h.name+".service", s, map[string]string{"Service.ExecCondition": "/usr/bin/systemctl is-active --quiet docker.service"})
		}
		if _, ok := s["Service.User"]; ok {
			t.Errorf("%s.service sets User=, want root", h.name)
		}
		h.timer["Install.WantedBy"] = "timers.target"
		wantKeys(t, h.name+".timer", unitKeys(t, h.name+".timer"), h.timer)
	}
}

func TestDeploySSHBlock(t *testing.T) {
	b, err := os.ReadFile("deploy/52-daybook.conf")
	if err != nil {
		t.Fatal(err)
	}
	var block []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && l[0] != '#' {
			block = append(block, l)
		}
	}
	want := []string{"Match User daybook", "AuthorizedKeysFile /etc/ssh/authorized_keys.d/%u",
		"ForceCommand /usr/local/bin/daybook stream", "DisableForwarding yes", "PermitTTY no", "PermitUserRC no",
		"X11Forwarding no", "ClientAliveInterval 15", "ClientAliveCountMax 3"}
	if !slices.Equal(block, want) {
		t.Fatalf("52-daybook.conf directives\n%q\nwant\n%q", block, want)
	}
	k, err := os.ReadFile("deploy/authorized_keys.daybook.example")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^restrict,from="100\.64\.0\.0/10,fd7a:115c:a1e0::/48",command="/usr/local/bin/daybook stream" ssh-ed25519 \S+ daybook-window@host\n$`)
	if !re.Match(k) {
		t.Fatalf("authorized_keys.daybook.example = %q", k)
	}
}

// The example config, uncommented, must parse and equal the built-in Linux defaults (the off-by-default probe keys show example values), with one line per config key
// (the Windows-only keys have no Linux default and are named in a prose line instead).
func TestDeployConfExample(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the server's example; Linux defaults")
	}
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	b, err := os.ReadFile("deploy/daybook.conf.example")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	key := regexp.MustCompile(`^#([a-z0-9_]+ = \S.*)$`) // a commented-out setting, not prose
	for _, l := range strings.Split(string(b), "\n") {
		if m := key.FindStringSubmatch(l); m != nil {
			lines = append(lines, m[1])
		}
	}
	p := filepath.Join(t.TempDir(), "daybook.conf")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, off := range []*string{&got.InternetAddr, &got.WatcherIP, &got.CIFSShare, &got.MountPath, &got.MountHost, &got.SpaceRemote, &got.TailscaleSocket} {
		if *off == "" {
			t.Fatal("an off-by-default probe key has no example value")
		}
		*off = "" // the example shows a value; the built-in is empty (probe off)
	}
	got.MountPort = 0
	if def := defaultConfig(); !reflect.DeepEqual(got, def) {
		t.Fatalf("example values\n%+v\ndiffer from the defaults\n%+v", got, def)
	}
	if n := reflect.TypeFor[Config]().NumField() - 15; len(lines) != n { // all fields but StartSeq, Limits, SetRate, Cap, MaskErr and the 10 Windows-only keys
		t.Fatalf("%d keys in daybook.conf.example, want %d", len(lines), n)
	}
}

func TestDeployCredentialsExample(t *testing.T) {
	b, err := os.ReadFile("deploy/credentials.example")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok && !strings.HasPrefix(l, "#") {
			keys = append(keys, k)
			if v != "" { // URLs too: an unfilled file must poll nothing
				t.Errorf("credentials.example has a value for %s", k)
			}
		}
	}
	want := []string{"JELLYFIN_URL", "JELLYFIN_KEY", "NAVIDROME_URL", "NAVIDROME_USER", "NAVIDROME_PASS",
		"GONIC_URL", "GONIC_USER", "GONIC_PASS", "ABS_URL", "ABS_TOKEN"}
	if !slices.Equal(keys, want) {
		t.Fatalf("keys %v, want %v", keys, want)
	}
}

// The helpers run as root inside daybook's dir: owner and mode go by fd, never by a path daybook could swap.
func TestDeployHelpersChmodByFD(t *testing.T) {
	for _, name := range []string{"daybook-names", "daybook-space"} {
		b, err := os.ReadFile(filepath.Join("deploy", name))
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		for _, bad := range []string{"os.chmod(", "os.chown(tmp", "os.lchown(", "shutil.chown("} {
			if strings.Contains(s, bad) {
				t.Errorf("%s calls %s", name, bad)
			}
		}
		for _, want := range []string{"tempfile.mkstemp(", "os.fchmod(f.fileno(), 0o644)", "os.fchown(f.fileno(), pw.pw_uid, pw.pw_gid)"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s lacks %s", name, want)
			}
		}
	}
}

func TestDeployInstallGuards(t *testing.T) {
	b, err := os.ReadFile("deploy/install-daybook.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		`install -d -m 0750 -o root -g daybook /etc/daybook`,
		`KEY_RE='^restrict,from="[0-9A-Fa-f:.]+(/[0-9]+)?(,[0-9A-Fa-f:.]+(/[0-9]+)?)*",command="/usr/local/bin/daybook stream" ssh-ed25519 `,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("install-daybook.sh lacks %s", want)
		}
	}
}

// install-daybook.sh refuses CR bytes; this catches them before a copy reaches the server.
func TestDeployNoCR(t *testing.T) {
	ents, err := os.ReadDir("deploy")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.IsDir() || e.Name() == "daybook" { // the built binary, if present
			continue
		}
		b, err := os.ReadFile(filepath.Join("deploy", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.IndexByte(b, '\r') >= 0 {
			t.Errorf("deploy/%s contains CR bytes", e.Name())
		}
	}
}

func readOrSkip(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skipf("%s is not checked out next to this repo", p)
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// psFunc returns a PowerShell function's text, from "function name" up to the next top-level function.
func psFunc(t *testing.T, s, name string) string {
	t.Helper()
	i := strings.Index(s, "\nfunction "+name+"(")
	if i < 0 {
		i = strings.Index(s, "\nfunction "+name+" {")
	}
	if i < 0 {
		t.Fatalf("no function %s", name)
	}
	f := s[i+1:]
	if j := strings.Index(f, "\n}\n"); j >= 0 { // the closing brace at column 0
		f = f[:j+2]
	}
	return f
}

// before reports whether every want appears in f, each after the one before it.
func before(f string, want ...string) bool {
	at := 0
	for _, w := range want {
		i := strings.Index(f[at:], w)
		if i < 0 {
			return false
		}
		at += i + len(w)
	}
	return true
}

func TestDeployPowerShellParses(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		if runtime.GOOS == "windows" {
			t.Fatal("pwsh not found")
		}
		t.Skip("no pwsh here")
	}
	for _, p := range []string{newInstall, newUninstall, newCommon} {
		abs, err := filepath.Abs(p)
		if err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(pwsh, "-NoProfile", "-Command", "[ScriptBlock]::Create((Get-Content -Raw '"+abs+"')) | Out-Null").CombinedOutput()
		if err != nil {
			t.Errorf("%s does not parse: %v\n%s", p, err, out)
		}
	}
}

// daybook-flags: the generic units (no OnFailure=), the generic conf and the installer wiring.
func TestDeployFlags(t *testing.T) {
	s := unitKeys(t, "daybook-flags.service")
	wantKeys(t, "daybook-flags.service", s, map[string]string{
		"Service.Type": "oneshot", "Service.TimeoutStartSec": "90", "Service.ExecStart": "/usr/local/sbin/daybook-flags",
		"Service.StateDirectory": "daybook-flags",
	})
	for _, k := range []string{"Unit.OnFailure", "Service.User"} {
		if _, ok := s[k]; ok {
			t.Errorf("daybook-flags.service sets %s (the drop-in has OnFailure; the service runs as root)", k)
		}
	}
	wantKeys(t, "daybook-flags.timer", unitKeys(t, "daybook-flags.timer"), map[string]string{
		"Timer.OnBootSec": "3min", "Timer.OnUnitActiveSec": "5min", "Timer.RandomizedDelaySec": "30", "Install.WantedBy": "timers.target"})

	want := []string{"MOUNT_PATH=", "MOUNT_TIMEOUT_SEC=20", "MOUNT_WARN_PCT=10", "MOUNT_CRIT_PCT=5", "SPACE_FILE=", "SPACE_WARN_PCT=10",
		"SPACE_CRIT_PCT=5", "HEALTH_STALE_SEC=120", "DAYBOOK_MEM_WARN_PCT=90", "ALERT_CMD=", "ALERT_NAME=", "LOOK_PREFIX="}
	var got []string
	for _, l := range strings.Split(mustRead(t, "deploy/daybook-flags.conf"), "\n") {
		if l != "" && l[0] != '#' {
			got = append(got, l)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("daybook-flags.conf lines\n%q\nwant\n%q", got, want)
	}

	inst := mustRead(t, "deploy/install-daybook.sh")
	for _, w := range []string{"daybook-flags.service daybook-flags.timer", "HELPERS=(daybook-names daybook-space daybook-flags)",
		`keep "$FLAGS_SRC" /etc/daybook/daybook-flags.conf 644`, `sysd enable --now "${TIMERS[@]}"`,
		"sysd enable --now daybook-flags.timer\n", "--flags-conf)", "--dropin)", "--flags-dropin)",
		`WARNING: ALERT_CMD=$acmd in $fc is not an executable file`} {
		if !strings.Contains(inst, w) {
			t.Errorf("install-daybook.sh lacks %q", w)
		}
	}
	// the flags timer fires at once: it must start after the collector's restart, not read the old one
	if r, f := strings.Index(inst, "sysd restart daybook\n"), strings.Index(inst, "sysd enable --now daybook-flags.timer\n"); r < 0 || f < r {
		t.Errorf("daybook-flags.timer is enabled at %d, before the daybook restart at %d", f, r)
	}
	un := mustRead(t, "deploy/uninstall-daybook.sh")
	for _, w := range []string{"daybook-flags.timer", "/usr/local/sbin/daybook-flags", "/var/lib/daybook-flags"} {
		if !strings.Contains(un, w) {
			t.Errorf("uninstall-daybook.sh lacks %s", w)
		}
	}
}

// daybook-space takes its rclone remote from space_remote in the collector conf, and refuses an empty or flag-like one.
func TestSpaceReadsRemote(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("runs the helper under python3; the Linux gate runs it")
	}
	helper, _ := filepath.Abs("deploy/daybook-space")
	const code = "import importlib.machinery as m, importlib.util as u, sys\n" +
		"s = u.spec_from_loader('bs', m.SourceFileLoader('bs', sys.argv[1]))\n" +
		"b = u.module_from_spec(s); s.loader.exec_module(b)\n" +
		"print(b.read_remote(sys.argv[2]))"
	read := func(conf string) (string, error) {
		p := filepath.Join(t.TempDir(), "daybook.conf")
		if err := os.WriteFile(p, []byte(conf), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("python3", "-I", "-B", "-c", code, helper, p).CombinedOutput()
		return string(out), err
	}
	if out, err := read("# c\nmount_host = x\n  space_remote = storage: \n"); err != nil || strings.TrimSpace(out) != "storage:" {
		t.Errorf("space_remote = storage: gave %q, %v", out, err)
	}
	if out, err := read("mount_host = x\n"); err == nil || !strings.Contains(out, "daybook-space: space_remote is not set in ") {
		t.Errorf("no key: want a non-zero exit with the not-set message, got %q, %v", out, err)
	}
	if out, err := read("space_remote = -x\n"); err == nil || !strings.Contains(out, "daybook-space: space_remote must not start with -") {
		t.Errorf("-x: want a non-zero exit with the flag message, got %q, %v", out, err)
	}
}

// Both scripts reload the sshd unit the system has: ssh, or sshd where only that exists; ssh where systemctl can't tell.
func TestSSHUnit(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("runs the scripts' ssh_unit under bash; the Linux gate runs it")
	}
	for _, script := range []string{"deploy/install-daybook.sh", "deploy/uninstall-daybook.sh"} {
		for units, want := range map[string]string{"ssh.service": "ssh", "sshd.service": "sshd", "ssh.service sshd.service": "ssh", "": "ssh"} {
			bin := t.TempDir()
			fake := "#!/bin/sh\n[ \"$1\" = cat ] || exit 9\ncase ' " + units + " ' in *\" $2 \"*) exit 0 ;; esac\nexit 1\n"
			if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "-c", `eval "$(grep '^ssh_unit()' "$1")" && ssh_unit`, "bash", script)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			if got := strings.TrimSpace(string(out)); err != nil || got != want {
				t.Errorf("%s with units %q: reloads %q (%v), want %s", script, units, got, err, want)
			}
		}
	}
}

// uninstall-daybook.sh looks paths up only in the --backup-list files it is given; a named file that is missing refuses.
func TestUninstallBackupLists(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("runs the uninstaller; the Linux gate runs it")
	}
	script, _ := filepath.Abs("deploy/uninstall-daybook.sh")
	dir := t.TempDir()
	list := filepath.Join(dir, "includes")
	if err := os.WriteFile(list, []byte("/usr/local/bin/daybook\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, int) {
		cmd := exec.Command("bash", append([]string{script, "--dry-run"}, args...)...)
		cmd.Env = append(os.Environ(), "NO_SYSTEMD=1")
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	if out, code := run("--backup-list", list); code != 1 || !strings.Contains(out, "REFERENCED") {
		t.Errorf("a list naming /usr/local/bin/daybook: want exit 1 and REFERENCED, got %d\n%s", code, out)
	}
	if out, code := run(); code != 0 || !strings.Contains(out, "note: no --backup-list given, nothing to check") {
		t.Errorf("no option: want exit 0 and the note, got %d\n%s", code, out)
	}
	if out, code := run("--backup-list", filepath.Join(dir, "missing")); code != 1 || !strings.Contains(out, "not found; nothing changed") {
		t.Errorf("a missing list: want exit 1 and \"not found; nothing changed\", got %d\n%s", code, out)
	}
}

// install-daybook.sh --dry-run: the names timer needs docker, the space timer needs a space_remote in the conf that will be in use.
func TestInstallTimersConditional(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("runs the installer; the Linux gate runs it")
	}
	dir := t.TempDir()
	dep := filepath.Join(dir, "deploy")
	if err := os.Mkdir(dep, 0o755); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir("deploy")
	for _, e := range ents {
		if e.IsDir() || e.Name() == "daybook" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dep, e.Name()), []byte(mustRead(t, "deploy/"+e.Name())), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dep, "daybook"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin") // a PATH of its own, so the host's docker (or lack of it) cannot decide the test
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"bash", "id", "dirname", "basename", "grep", "sed", "tail", "wc", "cmp", "stat", "cat", "mktemp", "chown", "chmod", "install", "cp", "mv", "rm", "tr"} {
		if p, err := exec.LookPath(tool); err == nil {
			os.Symlink(p, filepath.Join(bin, tool))
		}
	}
	withSpace := filepath.Join(dir, "with-space.conf")
	if err := os.WriteFile(withSpace, []byte("space_remote = storage:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	onlyMount := filepath.Join(dir, "only-box.conf")
	if err := os.WriteFile(onlyMount, []byte("mount_host = box.example.net\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(docker bool, extra ...string) string {
		os.Remove(filepath.Join(bin, "docker"))
		if docker {
			os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\n"), 0o755)
		}
		cmd := exec.Command(filepath.Join(bin, "bash"), append([]string{filepath.Join(dep, "install-daybook.sh"), "--dry-run"}, extra...)...)
		cmd.Env = []string{"PATH=" + bin, "NO_SYSTEMD=1", "DAYBOOK_CONF_DST=" + filepath.Join(dir, "absent.conf")}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("dry run failed: %v\n%s", err, out)
		}
		return string(out)
	}
	enabled := func(out, timer string) bool { // the enable line names every timer it turns on
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "systemctl enable") && strings.Contains(l, timer) {
				return true
			}
		}
		return false
	}
	if out := run(false); enabled(out, "daybook-names.timer") || enabled(out, "daybook-space.timer") {
		t.Errorf("no docker and no space_remote: a timer is enabled\n%s", out)
	}
	if out := run(true); !enabled(out, "daybook-names.timer") || enabled(out, "daybook-space.timer") {
		t.Errorf("docker, no space_remote: want only the names timer\n%s", out)
	}
	if out := run(true, "--conf", withSpace); !enabled(out, "daybook-names.timer") || !enabled(out, "daybook-space.timer") {
		t.Errorf("docker and space_remote: want both timers\n%s", out)
	}
	if out := run(false, "--conf", withSpace); enabled(out, "daybook-names.timer") || !enabled(out, "daybook-space.timer") {
		t.Errorf("space_remote, no docker: want only the space timer\n%s", out)
	}
	if out := run(false, "--conf", onlyMount); enabled(out, "daybook-space.timer") {
		t.Errorf("only mount_host: the space timer is enabled\n%s", out)
	}
	// DAYBOOK_CONF_DST must never redirect a real run: it is read only after the --dry-run flag is known to be set.
	inst := mustRead(t, "deploy/install-daybook.sh")
	if strings.Count(inst, "DAYBOOK_CONF_DST") != 2 || !strings.Contains(inst, `[ "$DRY" = 1 ] && CONF_DST=${DAYBOOK_CONF_DST:-$CONF_DST}`) ||
		!strings.Contains(inst, "CONF_DST=/etc/daybook/daybook.conf\n") {
		t.Error("install-daybook.sh reads DAYBOOK_CONF_DST outside a dry run")
	}
}

// ---- standalone installer (install.ps1, uninstall.ps1, usualsuspects-common.ps1) ----

const (
	newInstall   = "../install.ps1"
	newUninstall = "../uninstall.ps1"
	newCommon    = "../usualsuspects-common.ps1" // the hardening functions both scripts dot-source
)

// The scripts name nothing personal (no job list, no drive path) and carry the layout of layout_windows.go literally: one
// layout, written in the Go modules and in both scripts.
func TestInstallStandalone(t *testing.T) {
	lay := layoutConsts(t, "layout_windows.go")
	var resolve func(string) string
	resolve = func(expr string) string {
		var sb strings.Builder
		for _, tok := range strings.Split(expr, " + ") {
			tok = strings.TrimSpace(tok)
			if strings.HasPrefix(tok, "`") {
				sb.WriteString(strings.Trim(tok, "`"))
				continue
			}
			if lay[tok] == "" {
				t.Fatalf("layout_windows.go: cannot resolve %q", tok)
			}
			sb.WriteString(resolve(lay[tok]))
		}
		return sb.String()
	}
	sock := resolve(lay["SocketPath"])
	sockDir := sock[:strings.LastIndex(sock, `\`)]
	files := map[string]string{newInstall: mustRead(t, newInstall), newUninstall: mustRead(t, newUninstall), newCommon: mustRead(t, newCommon)}
	for name, s := range files {
		for _, bad := range []string{"jobs.psd1", `D:\`} {
			if strings.Contains(s, bad) {
				t.Errorf("%s contains %q", name, bad)
			}
		}
	}
	want := []string{resolve(lay["ProgramDir"]), resolve(lay["DataRoot"]), resolve(lay["DaybookDir"]), resolve(lay["ConstableDir"]), sockDir, resolve(lay["TaskFolder"])}
	for _, name := range []string{newInstall, newUninstall} {
		for _, w := range want {
			if !strings.Contains(files[name], w) {
				t.Errorf("%s does not contain the layout string %q", name, w)
			}
		}
	}
	if !strings.Contains(files[newInstall], sock) { // the uninstaller never touches the socket file itself
		t.Errorf("install.ps1 does not contain the socket path %q", sock)
	}
}

// -JobsFile replaces an existing jobs_file line (comments are not keys), else appends, and refuses a repeated key (LoadConfig
// does) before writing anything. Run for real on temp files.
func TestJobsFileReplaces(t *testing.T) {
	s := mustRead(t, newInstall)
	f := psFunc(t, s, "Get-JobsFileLines") + psFunc(t, s, "Set-JobsFile")
	for _, w := range []string{`'^\s*jobs_file\s*='`, "set twice", "ReadAllLines", "WriteAllLines"} {
		if !strings.Contains(f, w) {
			t.Errorf("Set-JobsFile lacks %q", w)
		}
	}
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("no pwsh here")
	}
	dir := t.TempDir()
	run := func(initial *string, path string) (string, error) {
		conf := filepath.Join(dir, "daybook.conf")
		os.Remove(conf)
		if initial != nil {
			if err := os.WriteFile(conf, []byte(*initial), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		script := filepath.Join(dir, "run.ps1")
		body := "$ErrorActionPreference = 'Stop'\n" + f + "\nSet-JobsFile '" + conf + "' '" + path + "' | Out-Null\n"
		if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := exec.Command(pwsh, "-NoProfile", "-File", script).CombinedOutput()
		b, _ := os.ReadFile(conf)
		return strings.ReplaceAll(string(b), "\r\n", "\n"), err
	}
	str := func(s string) *string { return &s }
	if got, err := run(str("top_n=5\njobs_file=C:\\old.psd1\nt1_days=3\n"), `C:\new jobs.psd1`); err != nil || got != "top_n=5\njobs_file=C:\\new jobs.psd1\nt1_days=3\n" {
		t.Errorf("replace: %q, %v", got, err)
	}
	if got, err := run(str("# jobs_file=zzz\ntop_n=5\n"), `C:\j.psd1`); err != nil || got != "# jobs_file=zzz\ntop_n=5\njobs_file=C:\\j.psd1\n" {
		t.Errorf("append beside a comment: %q, %v", got, err)
	}
	if got, err := run(nil, `C:\j.psd1`); err != nil || got != "jobs_file=C:\\j.psd1\n" {
		t.Errorf("create: %q, %v", got, err)
	}
	if got, err := run(str("top_n=1\ntop_n=2\n"), `C:\j.psd1`); err == nil || got != "top_n=1\ntop_n=2\n" {
		t.Errorf("repeated key: want a refusal and an unchanged file, got %q, %v", got, err)
	}
	if _, err := run(str(""), `relative\j.psd1`); err == nil {
		t.Error("a relative path must be refused")
	}
}

// Windows PowerShell 5.1 parses the whole file before running it, so both scripts must parse there and stop at the version check.
func TestInstallRefuses51(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("WSL interop exposes powershell.exe here, but the refusal is a Windows-host check")
	}
	ps, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("no Windows PowerShell 5.1 here")
	}
	for _, p := range []string{newInstall, newUninstall} {
		abs, _ := filepath.Abs(p)
		out, err := exec.Command(ps, "-NoProfile", "-NonInteractive", "-File", abs, "-WhatIf").CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 1 {
			t.Errorf("%s -WhatIf under 5.1: want exit 1, got %v\n%s", p, err, out)
		}
		for _, w := range []string{"winget install Microsoft.PowerShell", "https://github.com/PowerShell/PowerShell/releases", abs} {
			if !strings.Contains(string(out), w) {
				t.Errorf("%s under 5.1 does not print %q\n%s", p, w, out)
			}
		}
	}
}

// The running window is found before anything is changed, in the installer and in the uninstaller.
func TestInstallStopsOnRunningWindow(t *testing.T) {
	s := mustRead(t, newInstall)
	main := s[strings.Index(s, "\nif ($WhatIf) { Show-InstallPlan; return }"):]
	if !before(main, "$win = Get-WindowProcess", "Set-DataRoot", "Install-Files") {
		t.Error("install.ps1 must check for a running usualsuspects before it changes a folder or copies files")
	}
	if strings.Count(s, "Copy-Item") != 1 || !strings.Contains(psFunc(t, s, "Install-Files"), "Copy-Item") {
		t.Error("Copy-Item must appear only in Install-Files")
	}
	if !strings.Contains(s, "close Usual Suspects and rerun") {
		t.Error("install.ps1 must tell the user to close Usual Suspects and rerun")
	}
	u := mustRead(t, newUninstall)
	umain := u[strings.Index(u, "\nif ($WhatIf) { Show-UninstallPlan; return }"):]
	if !before(umain, "$win = Get-WindowProcess", "Unregister-ScheduledTask") {
		t.Error("uninstall.ps1 must check for a running usualsuspects before unregistering anything")
	}
}

// Every icacls grant names a SID (or the owner SID in a variable), never a name that Windows localises.
func TestIcaclsUsesSIDs(t *testing.T) {
	grant := regexp.MustCompile(`["']\*([^"':]*):\(`)
	byName := regexp.MustCompile(`(?i)\b(administrators|users|system|everyone|authenticated users)\s*:\s*\(`)
	n := 0
	for _, p := range []string{newInstall, newUninstall, newCommon} {
		for i, line := range strings.Split(mustRead(t, p), "\n") {
			if byName.MatchString(line) {
				t.Errorf("%s:%d grants by name: %s", p, i+1, line)
			}
			for _, m := range grant.FindAllStringSubmatch(line, -1) {
				n++
				if !strings.HasPrefix(m[1], "S-1-") && m[1] != "${owner}" && m[1] != "$owner" {
					t.Errorf("%s:%d: icacls grant to %q is not a SID", p, i+1, m[1])
				}
			}
		}
	}
	if n == 0 {
		t.Error("found no icacls grants at all; the test's pattern is stale")
	}
}

// uninstall.ps1 -WhatIf (read-only, no elevation) lists exactly the two tasks, the program folder and the data root as
// elevated steps, then the one unelevated command for the per-user items.
func TestUninstallWhatIfLists(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("no pwsh here")
	}
	abs, _ := filepath.Abs(newUninstall)
	out, err := exec.Command(pwsh, "-NoProfile", "-NonInteractive", "-File", abs, "-WhatIf").CombinedOutput()
	if err != nil {
		t.Fatalf("uninstall.ps1 -WhatIf: %v\n%s", err, out)
	}
	var steps []string
	step := regexp.MustCompile(`^\[WhatIf\] (unregister task|delete folder) (.+?)(?: \(.*)?$`)
	for _, l := range strings.Split(string(out), "\n") {
		if m := step.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			steps = append(steps, m[1]+" "+m[2])
		}
	}
	want := []string{`unregister task \usualsuspects\daybook`, `unregister task \usualsuspects\constable`, `delete folder C:\Program Files\usualsuspects`, `delete folder C:\ProgramData\usualsuspects`}
	if !reflect.DeepEqual(steps, want) {
		t.Errorf("steps = %q, want %q\n%s", steps, want, out)
	}
	for _, w := range []string{"Usual Suspects.lnk", `Software\Classes\AppUserModelId\usualsuspects.window`, `%LOCALAPPDATA%\usualsuspects`, "unelevated"} {
		if !strings.Contains(string(out), w) {
			t.Errorf("the WhatIf output does not name %q\n%s", w, out)
		}
	}
	// The window's own two registry keys and nothing else.
	keys := `'Software\Classes\AppUserModelId\usualsuspects.window', 'Software\Microsoft\Windows\CurrentVersion\Notifications\Settings\usualsuspects.window'`
	if m := regexp.MustCompile(`foreach \(\$k in (.*?)\) \{`).FindStringSubmatch(string(out)); m == nil || m[1] != keys {
		t.Errorf("the per-user cleanup must delete exactly %s, got %q\n%s", keys, m, out)
	}
}

// The owner's own SID as the one extra ACE on the history folder is accepted only when a scan finds no link and every
// entry owned by SYSTEM or Administrators; then the folder and every child are reset. Anything else refuses with "move it aside".
func TestHistoryAcceptsOwnerAceOnlyWhenClean(t *testing.T) {
	s := mustRead(t, newInstall)
	f := psFunc(t, s, "Test-HistoryFolder")
	if !before(f, `-eq "it grants access to $owner"`, "Get-TreeProblem", "$reset = $true") || !strings.Contains(f, "$why = $null; $reset = $true") {
		t.Errorf("Test-HistoryFolder must accept the owner ACE only as the sole problem, and only after a clean scan:\n%s", f)
	}
	if !strings.Contains(f, `Get-FolderProblem $h $daybookData @('S-1-5-18', 'S-1-5-32-544')`) {
		t.Errorf("Test-HistoryFolder must accept SYSTEM and Administrators, and no other account:\n%s", f)
	}
	if rs := psFunc(t, s, "Reset-OwnerAce"); !before(rs, "/inheritance:r", "/grant:r", "Get-TreeProblem $path", "'/setowner', '*S-1-5-32-544', '/T', '/L'", "Reset-ChildAcl $path", "Get-TreeProblem $path -Acl") {
		t.Errorf("the ACL reset must run on the folder, then its children, then be checked:\n%s", rs)
	}
	// The children inherit; they never get /inheritance:r (that left every file with an empty access list, seen in a VM test).
	if c := psFunc(t, s, "Reset-ChildAcl"); !before(c, "@('/reset', '/T', '/L')", `& $icacls "$path\*" @a`) || strings.Contains(c, "/inheritance") || strings.Contains(c, "/grant") {
		t.Errorf("Reset-ChildAcl must reset every child to its inherited access list, and only that:\n%s", c)
	}
	r := psFunc(t, s, "Get-HistoryRefusal")
	if !strings.Contains(r, "move it aside") || !strings.Contains(r, "Rename-Item") {
		t.Error("a refused history folder must print a move-aside (rename) fix, never a delete")
	}
	if strings.Contains(r, "Directory]::Delete") {
		t.Error("Get-HistoryRefusal must not print a delete")
	}
	// Get-TreeProblem on real folders: empty is clean, a junction is a link.
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("no pwsh here")
	}
	dir := t.TempDir()
	clean, junc := filepath.Join(dir, "clean"), filepath.Join(dir, "junc")
	for _, d := range []string{clean, junc, filepath.Join(dir, "target")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(dir, "run.ps1")
	body := "$ErrorActionPreference = 'Stop'\n" + psFunc(t, mustRead(t, newCommon), "Test-Present") + psFunc(t, s, "Get-TreeProblem") +
		"\nNew-Item -ItemType Junction -Path '" + filepath.Join(junc, "j") + "' -Target '" + filepath.Join(dir, "target") + "' | Out-Null\n" +
		"'clean=' + [string](Get-TreeProblem '" + clean + "')\n'junction=' + (Get-TreeProblem '" + junc + "')\n"
	if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(pwsh, "-NoProfile", "-File", script).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !regexp.MustCompile(`(?m)^clean=\r?$`).Match(out) {
		t.Errorf("an empty folder must be clean:\n%s", out)
	}
	if !regexp.MustCompile(`(?m)^junction=.*is a link`).Match(out) {
		t.Errorf("a junction must be reported as a link:\n%s", out)
	}
}

// A data file written before the tasks started (left from the last install) must never count as proof that the new collectors
// run. Run for real on temp files.
func TestCollectorCheckRejectsStaleData(t *testing.T) {
	s := mustRead(t, newInstall)
	if !strings.Contains(s, "Assert-CollectorsProduce $rerun $script:StartedAt") || !strings.Contains(psFunc(t, s, "Register-Tasks"), "$script:StartedAt = ") {
		t.Fatal("the main flow must pass the start time that Register-Tasks records to Assert-CollectorsProduce")
	}
	// On a PC just switched on after weeks, Defender and updates kept constable from its first file for 83 s (test VM, 2026-12-23).
	if !strings.Contains(psFunc(t, s, "Assert-CollectorsProduce"), "[int]$wait = 180)") || !strings.Contains(psFunc(t, s, "Show-InstallPlan"), "up to 3 minutes for fresh") {
		t.Error("the collectors get 3 minutes for their first data, and -WhatIf says so")
	}
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("no pwsh here")
	}
	dir := t.TempDir()
	hm, nm := filepath.Join(dir, "daybook"), filepath.Join(dir, "constable")
	for _, d := range []string{hm, nm} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// run writes the two files with times relative to the check's own start second (inside the script), then runs the check.
	run := func(daybookOff, constableOff int) error {
		body := "$ErrorActionPreference = 'Stop'\n$daybookData = '" + hm + "'\n$constableData = '" + nm + "'\n$taskPath = '\\usualsuspects\\'\n" +
			psFunc(t, s, "Get-JsonTime") + psFunc(t, s, "Assert-CollectorsProduce") +
			"\n$since = [DateTimeOffset]::UtcNow.ToUnixTimeSeconds()\n" +
			"Set-Content '" + filepath.Join(hm, "health.json") + "' ('{\"t\":' + ($since + " + strconv.Itoa(daybookOff) + ") + '}')\n" +
			"Set-Content '" + filepath.Join(nm, "constable.json") + "' ('{\"t\":' + ($since + " + strconv.Itoa(constableOff) + ") + '}')\n" +
			"Assert-CollectorsProduce 'rerun-line' $since 0 2 | Out-Null\n"
		script := filepath.Join(dir, "run.ps1")
		if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(pwsh, "-NoProfile", "-File", script).CombinedOutput()
		if err != nil && !strings.Contains(string(out), "rerun-line") {
			t.Fatalf("the refusal must carry the rerun line:\n%s", out)
		}
		return err
	}
	if err := run(-10, -10); err == nil {
		t.Error("data written before the start must fail the check")
	}
	if err := run(5, -10); err == nil {
		t.Error("one stale file must fail the check")
	}
	if err := run(-10, 5); err == nil {
		t.Error("one stale file must fail the check")
	}
	if err := run(5, 5); err != nil {
		t.Errorf("data written after the start must pass: %v", err)
	}
}

// pwshScript runs a PowerShell script text (written to a temp file) and returns its output.
func pwshScript(t *testing.T, body string) (string, error) {
	t.Helper()
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("no pwsh here")
	}
	script := filepath.Join(t.TempDir(), "run.ps1")
	if err := os.WriteFile(script, []byte("$ErrorActionPreference = 'Stop'\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(pwsh, "-NoProfile", "-File", script).CombinedOutput()
	return string(out), err
}

// The owner-entry path locks the folder itself before it scans, scans (links, hard links, foreign owners) before the recursive
// reset, and passes /L to every /T call, so a planted entry cannot be raced and no link is followed.
func TestResetLocksBeforeScanning(t *testing.T) {
	s := mustRead(t, newInstall)
	mv := psFunc(t, s, "Reset-OwnerAce")
	if !before(mv, "'/setowner', '*S-1-5-32-544')", `'/remove:g', "*$owner", '/grant:r'`, `"*${owner}:(S)"`, "Get-TreeProblem $path", "'/setowner', '*S-1-5-32-544', '/T', '/L'", "Reset-ChildAcl $path", "Get-TreeProblem $path -Acl", `& $icacls $path /remove:g "*$owner"`) {
		t.Errorf("Reset-OwnerAce must lock the folder (no /T), scan, run the /T reset, re-scan, then take the owner's last entry off:\n%s", mv)
	}
	for name, want := range map[string]int{"Reset-OwnerAce": 1, "Reset-ChildAcl": 1} {
		f := psFunc(t, s, name)
		if strings.Count(f, "'/T'") != strings.Count(f, "'/T', '/L'") || strings.Count(f, "'/T', '/L'") != want {
			t.Errorf("every icacls /T call in %s must also pass /L (%d such calls):\n%s", name, want, f)
		}
	}
	if !strings.Contains(psFunc(t, s, "Get-TreeProblem"), "hard links") {
		t.Error("Get-TreeProblem must refuse a file with more than one hard link")
	}
	// Get-TreeProblem on a real file with a second name, and on a plain one.
	dir := t.TempDir()
	hl, plain := filepath.Join(dir, "hl"), filepath.Join(dir, "plain")
	for _, d := range []string{hl, plain} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(hl, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plain, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(hl, "a.txt"), filepath.Join(dir, "second-name.txt")); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	out, err := pwshScript(t, psFunc(t, mustRead(t, newCommon), "Test-Present")+psFunc(t, s, "Get-TreeProblem")+"\n'hl='+ (Get-TreeProblem '"+hl+"')\n'plain=' + (Get-TreeProblem '"+plain+"')\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !regexp.MustCompile(`(?m)^hl=.*is a file with 2 hard links`).MatchString(out) {
		t.Errorf("a file with a second name must be refused:\n%s", out)
	}
	if regexp.MustCompile(`(?m)^plain=.*hard link`).MatchString(out) {
		t.Errorf("a file with one name must not be flagged as a hard link:\n%s", out)
	}
}

// -JobsFile is validated in step 1, before anything is stopped, and the dry run states the real rule of the data check.
func TestJobsFileValidatedFirstAndDataCheckText(t *testing.T) {
	s := mustRead(t, newInstall)
	main := s[strings.Index(s, "\nif ($WhatIf) { Show-InstallPlan; return }"):]
	if !before(main, "Assert-Owner", "Get-JobsFileLines \"$daybookData\\daybook.conf\" $JobsFile", "$win = Get-WindowProcess", "Set-DataRoot") {
		t.Error("-JobsFile must be validated in step 1, before the window check and before any folder is changed")
	}
	if strings.Contains(s, "(t within 60") || !strings.Contains(s, "data written after the tasks start") {
		t.Error("the dry run's data-check text must state the real rule: data written after the tasks start")
	}
}

// The key-line check accepts any address or CIDR list in from=, and nothing without restrict, command= or a from= list.
func TestInstallKeyLineFormat(t *testing.T) {
	b, err := os.ReadFile("deploy/install-daybook.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^KEY_RE='(.*)'$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("no KEY_RE in install-daybook.sh")
	}
	re := regexp.MustCompile(string(m[1]))
	const tail = `,command="/usr/local/bin/daybook stream" ssh-ed25519 AAAAC3Nz daybook-window@host`
	for _, from := range []string{"100.64.0.0/10,fd7a:115c:a1e0::/48", "192.0.2.10", "198.51.100.0/24,2001:db8::/32"} {
		if !re.MatchString(`restrict,from="` + from + `"` + tail) {
			t.Errorf("from=%q refused", from)
		}
	}
	for _, bad := range []string{
		`restrict` + tail,
		`restrict,from=""` + tail,
		`restrict,from="*"` + tail,
		`restrict,from="192.0.2.10, 192.0.2.11"` + tail,
		`from="192.0.2.10"` + tail,
		`restrict,from="192.0.2.10",command="/bin/sh" ssh-ed25519 AAAAC3Nz`,
	} {
		if re.MatchString(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

// A live collector writes and renames files in its folder (daybook: .health-*.tmp every 10 s), so the read-only pre-check must
// skip an entry that is gone between the listing and the read instead of refusing the folder (a refusal there would send the
// owner to move the history aside, which strands it). Run for real on a temp tree while files are created, renamed and removed.
func TestTreeScanSkipsVanishedEntries(t *testing.T) {
	s := mustRead(t, newInstall)
	tree := psFunc(t, s, "Get-TreeProblem")
	own := "$ok = @('S-1-5-18', 'S-1-5-32-544')"
	if !strings.Contains(tree, own) || strings.Count(tree, "Test-Present") < 3 {
		t.Fatalf("Get-TreeProblem must skip an entry that no longer exists (Test-Present) when counting links, reading the ACL and listing:\n%s", tree)
	}
	// The temp files are owned by this test's account, not SYSTEM: let the scan accept that one account, so only vanishing is under test.
	tree = strings.Replace(tree, own, "$ok = @('S-1-5-18', 'S-1-5-32-544', [Security.Principal.WindowsIdentity]::GetCurrent().User.Value)", 1)
	if _, err := exec.LookPath("pwsh"); err != nil {
		t.Skip("no pwsh here")
	}
	dir := t.TempDir()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			tmp := filepath.Join(dir, ".health-"+strconv.Itoa(i)+".tmp")
			if os.WriteFile(tmp, []byte("{}"), 0o644) == nil {
				if i%2 == 0 {
					os.Rename(tmp, filepath.Join(dir, "health.json"))
				} else {
					os.Remove(tmp)
				}
			}
		}
	}()
	out, err := pwshScript(t, psFunc(t, mustRead(t, newCommon), "Test-Present")+tree+
		"\n$bad = 0; $last = ''\nfor ($i = 0; $i -lt 150; $i++) { $r = Get-TreeProblem '"+dir+"'; if ($r) { $bad++; $last = $r } }\n'bad=' + $bad\n'last=' + $last\n")
	close(stop)
	<-done
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !regexp.MustCompile(`(?m)^bad=0\r?$`).MatchString(out) {
		t.Errorf("a file that vanishes mid-scan must not be a problem:\n%s", out)
	}
	// What the refusal for the history folder says: a folder moved aside is not used.
	r := psFunc(t, s, "Get-HistoryRefusal")
	if !strings.Contains(r, "NOT used") || !strings.Contains(r, "empty history") {
		t.Error("the history folder's move-aside advice must say that a folder moved aside is NOT used, and how to bring it back")
	}
}

// A collector replaces health.json by renaming a new file over it, and a read at that moment can fail although the name is there
// again when the scan looks. Such a read is tried again; one that keeps failing, or returns nothing, is still a refusal.
func TestTreeScanReadsReplacedFileAgain(t *testing.T) {
	tree := strings.Replace(psFunc(t, mustRead(t, newInstall), "Get-TreeProblem"), "$ok = @('S-1-5-18', 'S-1-5-32-544')",
		"$ok = @('S-1-5-18', 'S-1-5-32-544', [Security.Principal.WindowsIdentity]::GetCurrent().User.Value)", 1)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "health.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Stand-ins for the two reads: each fails as often as told, then works.
	out, err := pwshScript(t, "Add-Type -Namespace DaybookLinks -Name Native -MemberDefinition 'public static int Fails; public static int Count(string p) { return Fails-- > 0 ? -1 : 1; }'\n"+
		"function Get-Acl([string]$LiteralPath) { if ($script:aclFails-- -gt 0) { throw \"Cannot find path '$LiteralPath' because it does not exist.\" }; if ($script:aclFails -lt -50) { return }; Microsoft.PowerShell.Security\\Get-Acl -LiteralPath $LiteralPath }\n"+
		psFunc(t, mustRead(t, newCommon), "Test-Present")+tree+
		"\nforeach ($c in @(1, 0), @(0, 1), @(99, 0), @(0, 99), @(0, -99)) { [DaybookLinks.Native]::Fails = $c[0]; $script:aclFails = $c[1]; \"links $($c[0]), acl $($c[1]): $(Get-TreeProblem '"+dir+"')\" }\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, w := range []string{`links 1, acl 0: `, `links 0, acl 1: `, `links 99, acl 0: .*could not be opened.*`, `links 0, acl 99: .*could not be read.*`, `links 0, acl -99: .*no access list was returned.*`} {
		if !regexp.MustCompile(`(?m)^` + w + `\r?$`).MatchString(out) {
			t.Errorf("want %q in:\n%s", w, out)
		}
	}
}

// Owner account rules: a local, domain or Entra ID account SID, the very account of the elevated shell; with no console user
// (a Remote Desktop session) the shell's own account only when this session's desktop runs as it. Run for real on a table.
func TestOwnerAccountRules(t *testing.T) {
	c := mustRead(t, newCommon)
	if !strings.Contains(psFunc(t, c, "Get-OwnerSid"), "Get-OwnerRefusal") {
		t.Fatal("Get-OwnerSid must decide through Get-OwnerRefusal")
	}
	const local, local2, entra, entra2 = "S-1-5-21-1-2-3-1001", "S-1-5-21-1-2-3-1002", "S-1-12-1-1-2-3-4", "S-1-12-1-5-6-7-8"
	rows := []struct{ user, sid, me, session, want string }{
		{"pc\\a", local, local, "", ""},
		{"AzureAD\\A", entra, entra, "", ""},
		{"pc\\a", local, local2, "", "is not the account this shell runs as"},
		{"pc\\a", "S-1-5-32-544", "S-1-5-32-544", "", "not an account SID"},
		{"pc\\a", "S-1-5-18", "S-1-5-18", "", "not an account SID"},
		{"", local, local, local, ""},
		{"", entra, entra, entra, ""},
		{"", local, local, "", "could not be read"},
		{"", local, local, local2, "not as the account this shell runs as"},
		{"", entra, entra, entra2, "not as the account this shell runs as"},
		{"", "S-1-5-18", "S-1-5-18", "S-1-5-18", "not an account SID"},
	}
	var b strings.Builder
	b.WriteString(psFunc(t, c, "Get-OwnerRefusal") + "\n")
	for _, r := range rows {
		b.WriteString("'ROW ' + (Get-OwnerRefusal '" + r.user + "' '" + r.sid + "' '" + r.me + "' '" + r.session + "')\n")
	}
	out, err := pwshScript(t, b.String())
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := regexp.MustCompile(`(?m)^ROW ?(.*)\r?$`).FindAllStringSubmatch(out, -1)
	if len(got) != len(rows) {
		t.Fatalf("%d rows answered, want %d:\n%s", len(got), len(rows), out)
	}
	for i, r := range rows {
		g := strings.TrimSpace(got[i][1])
		if (r.want == "") != (g == "") || !strings.Contains(g, r.want) {
			t.Errorf("row %+v: refusal %q, want one containing %q", r, g, r.want)
		}
	}
	for _, w := range []string{"Entra", "Remote Desktop"} {
		if !strings.Contains(mustRead(t, "../README.md"), w) {
			t.Errorf("the README requirements do not state %q", w)
		}
	}
}

// Uninstall stops constable's kernel trace session (it outlives the process) after the collectors are stopped, ignores "not found",
// removes the then empty Task Scheduler folder, and lists both in -WhatIf.
func TestUninstallStopsTraceSessionAndTaskFolder(t *testing.T) {
	s := mustRead(t, newUninstall)
	main := s[strings.Index(s, "\nif ($WhatIf) { Show-UninstallPlan; return }"):]
	if !before(main, "Unregister-ScheduledTask", "Get-UsualSuspectsProcess", "& $logman stop $traceSession -ets", "DeleteFolder($taskPath.Trim('\\'), 0)", "'[4/5] program folder'") {
		t.Errorf("uninstall must stop the trace session after the processes, then remove the task folder, before the program folder:\n%s", main)
	}
	if !strings.Contains(s, `$logman     = "$env:SystemRoot\System32\logman.exe"`) || !strings.Contains(s, "$traceSession = 'usualsuspects-kernel-network'") {
		t.Error("the trace session is stopped by the full path of logman.exe and the session's name")
	}
	if !regexp.MustCompile(`(?m)^\s*session\s*=\s*TraceSession\b`).MatchString(mustRead(t, "../constable/main.go")) {
		t.Error("the session name in uninstall.ps1 must be the one constable starts")
	}
	if !strings.Contains(s, "Notifications\\Settings\\usualsuspects.window") {
		t.Error("the printed unelevated cleanup must also remove the notification-settings key of the window")
	}
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("no pwsh here")
	}
	abs, _ := filepath.Abs(newUninstall)
	out, err := exec.Command(pwsh, "-NoProfile", "-NonInteractive", "-File", abs, "-WhatIf").CombinedOutput()
	if err != nil {
		t.Fatalf("uninstall.ps1 -WhatIf: %v\n%s", err, out)
	}
	for _, w := range []string{"stop the kernel trace session usualsuspects-kernel-network", "logman.exe' stop usualsuspects-kernel-network -ets", `Task Scheduler folder \usualsuspects\`, `Notifications\Settings\usualsuspects.window`} {
		if !strings.Contains(string(out), w) {
			t.Errorf("the WhatIf output does not name %q\n%s", w, out)
		}
	}
}

// An update run whose history folder has gained the owner's own entry again resets it, with the collectors stopped first;
// any other problem prints the move-aside text, never a delete. Run for real with the effects stubbed.
func TestUpdateRunResetsOwnerAce(t *testing.T) {
	s := mustRead(t, newInstall)
	f := psFunc(t, s, "Repair-DaybookOwnerAce")
	if strings.Contains(f, "Directory]::Delete") || strings.Contains(f, "Get-FolderRefusal") {
		t.Error("Repair-DaybookOwnerAce must never print or run a delete of the history folder")
	}
	if !before(f, "Test-HistoryFolder", "Get-HistoryRefusal", "Stop-Collectors", "Open-PinnedFolder", "Reset-OwnerAce") {
		t.Errorf("it must check with Test-HistoryFolder, refuse by moving aside, stop the collectors, pin, then reset:\n%s", f)
	}
	main := s[strings.Index(s, "\nif ($WhatIf) { Show-InstallPlan; return }"):]
	if !before(main, "Set-DataRoot", "Repair-DaybookOwnerAce $o.Sid", "Get-FolderPlan $o.Sid") {
		t.Error("the main flow must repair the history folder after the data root is locked and before the folders are checked")
	}
	if !strings.Contains(psFunc(t, s, "Register-Tasks"), "-UserId 'S-1-5-18'") {
		t.Error("the tasks run as SYSTEM, named by its SID")
	}
	stubs := `$daybookData = 'C:\fake\daybook'; $taskPath = '\usualsuspects\'
$script:log = [Collections.Generic.List[string]]::new()
function Test-Present([string]$p) { $script:present }
function Test-HistoryFolder($owner, $rerun) { $script:log.Add('check'); [pscustomobject]@{ Why = $script:why; Reset = $script:reset } }
function Get-HistoryRefusal($p, $why, $rerun) { "MOVE-ASIDE: $why" }
function Stop-Collectors($r) { $script:log.Add('stop') }
function Open-PinnedFolder($p, $r) { $script:log.Add('pin'); $o = [pscustomobject]@{}; $o | Add-Member ScriptMethod Dispose { $script:log.Add('unpin') }; $o }
function Reset-OwnerAce($p, $o, $r) { $script:log.Add('reset'); if ($script:failReset) { throw 'icacls failed' } }
function Get-FolderProblem($h, $p, $sids) { $script:after }
` + f + `
function Run($present, $why, $reset, $failReset = $false, $after = $null) {
    $script:after = $after; $script:present = $present; $script:why = $why; $script:reset = $reset; $script:failReset = $failReset; $script:log.Clear()
    $r = try { Repair-DaybookOwnerAce 'S-1-5-21-1-2-3-1001' 'RERUN'; 'ok' } catch { "threw: $($_.Exception.Message)" }
    "$r | " + ($script:log -join ',')
}
'absent: ' + (Run $false $null $false)
'clean: ' + (Run $true $null $false)
'reset: ' + (Run $true $null $true)
'problem: ' + (Run $true 'it grants access to X' $false)
'failed: ' + (Run $true $null $true $true)
'still: ' + (Run $true $null $true $false 'it grants access to Y')
`
	out, err := pwshScript(t, stubs)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, w := range []string{
		"absent: ok | ",
		"clean: ok | check",
		"reset: ok | check,stop,pin,reset,unpin",
		"problem: threw: MOVE-ASIDE: it grants access to X | check",
		"failed: threw: icacls failed | check,stop,pin,reset,unpin",
		"still: threw: MOVE-ASIDE: it grants access to Y | check,stop,pin,reset,unpin",
	} {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(w) + `\r?$`).MatchString(out) {
			t.Errorf("missing line %q in:\n%s", w, out)
		}
	}
}

// A run that fails or is interrupted after it disabled the collectors' tasks enables them again, wherever it stops; once they are
// registered again it leaves them alone. The main flow is run for real, with Stop-Collectors, Repair-DaybookOwnerAce and
// Register-Tasks, on stubbed tasks and steps.
func TestFailedRunEnablesTasks(t *testing.T) {
	s := mustRead(t, newInstall)
	main := s[strings.Index(s, "\ntry {\n    '[1/6]"):]
	main = main[:strings.Index(main, "\n}\n")+3] // up to the end of its finally
	flow := `param([string]$at, [bool]$reset, [bool]$hang)
$rerun = 'RERUN'; $JobsFile = 'x'; $daybookData = 'x'; $taskPath = 'x'; $daybookTask = 'daybook'; $constableTask = 'constable'
$script:DisabledByUs = @(); $script:calls = @{}; $global:enables = 0; $global:on = @{ daybook = $true; constable = $true }
function Step([string]$n) {
    if ($n -ne $at) { return }
    if ($hang) { $global:reached.Set(); Microsoft.PowerShell.Utility\Start-Sleep 60 }
    throw "$n failed"
}
function Count([string]$n) { $script:calls[$n]++; Step "$n $($script:calls[$n])" }
function Get-OwnerSid { [pscustomobject]@{ Sid = 'S' } }
function Test-Source { [pscustomobject]@{ Want = @{}; Bad = @() } }
function Test-Present { $true }
function Test-HistoryFolder { [pscustomobject]@{ Why = $null; Reset = $reset } }
function Open-PinnedFolder { [IO.MemoryStream]::new() }
function Get-FolderPlan { 'x' }
function New-ScheduledTaskTrigger { [pscustomobject]@{ Repetition = [pscustomobject]@{ Duration = 'x' } } }
function Get-ScheduledTask([string]$TaskPath, [string]$TaskName) { $TaskName }
function Disable-ScheduledTask([string]$TaskPath, [string]$TaskName) { Count 'disable'; $global:on[$TaskName] = $false }
function Enable-ScheduledTask([string]$TaskPath, [string]$TaskName) { $global:enables++; $global:on[$TaskName] = $true }
function Register-ScheduledTask([string]$TaskPath, [string]$TaskName) { Count 'register'; $global:on[$TaskName] = $true }
function Start-ScheduledTask { Count 'start' }
`
	for _, n := range []string{"Assert-Elevated", "Assert-Owner", "Get-JobsFileLines", "Get-WindowProcess", "Set-DataRoot", "Get-FolderProblem", "Stop-ScheduledTask", "Get-UsualSuspectsProcess", "Start-Sleep",
		"New-ScheduledTaskPrincipal", "New-ScheduledTaskSettingsSet", "New-ScheduledTaskAction", "New-ScheduledTask",
		"Reset-OwnerAce", "Set-DaybookFolder", "Set-ConstableFolder", "Set-JobsFile", "Set-ProgramDir", "Install-Files", "Assert-CollectorsProduce"} {
		flow += "function " + n + " { Step '" + n + "' }\n"
	}
	flow += psFunc(t, s, "Stop-Collectors") + psFunc(t, s, "Repair-DaybookOwnerAce") + psFunc(t, s, "Register-Tasks") + main
	file := filepath.Join(t.TempDir(), "flow.ps1")
	if err := os.WriteFile(file, []byte(flow), 0o644); err != nil {
		t.Fatal(err)
	}
	// "disable 3" is the first task of the second stop, after a reset has already disabled both. A hanging step is interrupted as
	// Ctrl+C does it: the pipeline is stopped, which skips the catch.
	out, err := pwshScript(t, `foreach ($reset in $true, $false) {
    foreach ($f in 'Reset-OwnerAce', 'Set-DaybookFolder', 'Set-ConstableFolder', 'Set-JobsFile', 'Set-ProgramDir', 'disable 2', 'disable 3', 'Install-Files', 'register 1', 'register 2', 'start 2', 'Assert-CollectorsProduce', 'nothing') {
        if (-not $reset -and $f -in 'Reset-OwnerAce', 'disable 3') { continue }   # not reached without a reset
        $global:LASTEXITCODE = 0
        $text = & '`+file+`' $f $reset 6>&1 | Out-String
        "$f/${reset}: exit=$LASTEXITCODE failed=$($text.Contains("$f failed")) daybook=$($on.daybook) constable=$($on.constable) enables=$enables"
    }
}
foreach ($f in 'Reset-OwnerAce', 'Install-Files', 'register 2', 'Assert-CollectorsProduce') {
    $rs = [RunspaceFactory]::CreateRunspace(); $rs.Open()
    $reached = [Threading.ManualResetEventSlim]::new(); $rs.SessionStateProxy.SetVariable('global:reached', $reached)
    $ps = [PowerShell]::Create($rs); [void]$ps.AddCommand('`+file+`').AddArgument($f).AddArgument($true).AddArgument($true)
    [void]$ps.BeginInvoke()
    $hit = $reached.Wait(30000); $ps.Stop()
    $on = $rs.SessionStateProxy.GetVariable('on')
    "interrupted at ${f}: reached=$hit state=$($ps.InvocationStateInfo.State) daybook=$($on.daybook) constable=$($on.constable)"
    $rs.Dispose()
}
`)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := strings.Count(out, ": exit=1 failed=True daybook=True constable=True"); n != 22 {
		t.Errorf("each of the 22 failed runs must exit 1 with both tasks enabled, got %d:\n%s", n, out)
	}
	if n := strings.Count(out, ": reached=True state=Stopped daybook=True constable=True"); n != 4 {
		t.Errorf("each of the 4 interrupted runs must leave both tasks enabled, got %d:\n%s", n, out)
	}
	for _, w := range []string{"start 2/True: exit=1 failed=True", "Assert-CollectorsProduce/True: exit=1 failed=True", "nothing/True: exit=0 failed=False", "nothing/False: exit=0 failed=False"} {
		if !strings.Contains(out, w+" daybook=True constable=True enables=0") {
			t.Errorf("once both tasks are registered again they are left alone; missing %q:\n%s", w, out)
		}
	}
}
