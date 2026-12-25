package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gioui.org/layout"
)

// serverBlock writes a settings file holding json as the whole file, in a fresh LOCALAPPDATA, and clears the tests'
// default remote so the file alone decides.
func serverBlock(t *testing.T, json string) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(settingsPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath(), []byte(json), 0o644); err != nil {
		t.Fatal(err)
	}
	old, oldCfg := testRemoteDefault, remoteCfg
	testRemoteDefault = nil
	t.Cleanup(func() { testRemoteDefault, remoteCfg = old, oldCfg })
}

// No server block: the tab row reads Network, This computer, Settings, a saved tabRemote tab is not restored, and the remote's
// launcher is never called, however many frames draw.
func TestNoServerTabWhenUnconfigured(t *testing.T) {
	serverBlock(t, `{"tab":"remote"}`)
	var launched atomic.Int32
	count := func(context.Context) (io.WriteCloser, io.Reader, func() error, error) {
		launched.Add(1)
		return nil, nil, nil, io.ErrClosedPipe
	}
	u := testUI(t, newServerClientWith(count, ""), newServerClientWith(noLaunch, ""))
	var names []string
	for _, n := range tabNames {
		if tabShown(n) {
			names = append(names, n)
		}
	}
	if !slices.Equal(names, []string{tabNetwork, tabLocal, tabSettings}) {
		t.Fatalf("tab row %v", names)
	}
	if u.tab == tabRemote || len(u.hosts) != 2 || u.hosts[0].name != tabRemote {
		t.Fatalf("tab %q, hosts %d: the remote entry must stay in u.hosts and the saved tab must not show", u.tab, len(u.hosts))
	}
	u.showTab(layout.Context{}, tabRemote)
	u.pendingTab = tabRemote
	drawFrames(u, 3)
	if u.tab == tabRemote || launched.Load() != 0 {
		t.Fatalf("tab %q, launcher called %d times", u.tab, launched.Load())
	}
	u.tab = tabSettings
	drawFrames(u, 2)
	if !drawnHas(u, "Remote: not configured (see README, `remote` keys)") {
		t.Fatalf("Settings does not say the remote is not configured: %q", u.stg.drawn)
	}
}

// With name box1 no label the remote tab, its commands, menus, details or Settings draw says the server; box1 shows instead.
func TestServerLabelsFromSettings(t *testing.T) {
	serverBlock(t, `{"remote":{"name":"box1","address":"192.0.2.10"}}`)
	var seen []string
	textSink = func(s string) { seen = append(seen, s) }
	t.Cleanup(func() { textSink = nil })
	u, s := remoteLive(t, 30<<20)
	v := selectTech(t, u, s, "daybook")
	drawFrames(u, 2)
	seen = append(seen, s.proc.det.drawn...)
	seen = append(seen, s.cmds.shown...)
	for _, m := range u.rowMenu(u.hosts[0], v.ID, v, false) {
		seen = append(seen, m.Label)
		if m.Preview != nil {
			seen = append(seen, m.Preview())
		}
	}
	seen = append(seen, claudePointer(pointerInput{Host: "remote", From: 1, To: 60, Loc: time.UTC}), rowAIText(v, "remote"))
	s.lview = lvCommands
	drawFrames(u, 2)
	s.lview = lvOverview
	drawFrames(u, 2)
	u.tab = tabSettings
	drawFrames(u, 2)
	seen = append(seen, u.stg.drawn...)
	seen = append(seen, pointerFields...)
	all := strings.Join(seen, "\n")
	for _, want := range []string{"On box1 (bash):", "Runs as root on box1; no sudo needed.", "Command line: not sent by box1; run the command below",
		"Commands verified on Ubuntu 26.04 with docker. Read each line before you run it.", "Remote: run on box1 yourself"} {
		if !strings.Contains(all, want) {
			t.Errorf("never drawn: %q", want)
		}
	}
	if strings.Contains(all, "whole server. Copy a line") {
		t.Error("the old catalogue heading is still drawn")
	}
}

// The constructor's ssh line comes from the admin settings, in this order and with these options only.
func TestConstructorPrefixFromSettings(t *testing.T) {
	c := resolveRemote(remoteSettings{Name: "box1", Address: "192.0.2.10", AdminUser: "ops", AdminKey: `C:\k`, KnownHosts: `C:\kh`, HostKeyAlias: "a"})
	if c.Why != "" {
		t.Fatal(c.Why)
	}
	want := sshExe + ` -i C:\k -o UserKnownHostsFile=C:\kh -o HostKeyAlias=a ops@192.0.2.10`
	if got := c.adminSSH(); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	bare := resolveRemote(remoteSettings{Name: "box1", Address: "192.0.2.10"})
	if got := bare.adminSSH(); got != sshExe+" root@192.0.2.10" {
		t.Fatalf("defaults: %s", got)
	}
	spaced := resolveRemote(remoteSettings{Name: "box1", Address: "192.0.2.10", AdminKey: `C:\my keys\k`})
	if got := spaced.adminSSH(); got != sshExe+` -i "C:\my keys\k" root@192.0.2.10` {
		t.Fatalf("a path with a space: %s", got)
	}
	old := remoteCfg
	remoteCfg = c
	t.Cleanup(func() { remoteCfg = old })
	if got := psLine("true"); got != want+" 'true'" {
		t.Fatalf("psLine %s", got)
	}
}

// A bad address or user name is Not configured (with the reason); the stream's ssh argv ends "--", user@address.
func TestServerSettingsValidated(t *testing.T) {
	good := remoteSettings{Name: "box1", Address: "192.0.2.10"}
	for name, bad := range map[string]remoteSettings{
		"option as address":  {Name: "box1", Address: "-oProxyCommand=x"},
		"shell in user":      {Name: "box1", Address: "192.0.2.10", StreamUser: "root;x"},
		"shell in admin":     {Name: "box1", Address: "192.0.2.10", AdminUser: "$(x)"},
		"space in address":   {Name: "box1", Address: "a b"},
		"relative key":       {Name: "box1", Address: "192.0.2.10", StreamKey: `keys\k`},
		"quote in admin key": {Name: "box1", Address: "192.0.2.10", AdminKey: `C:\k' ; x`},
		"relative hosts":     {Name: "box1", Address: "192.0.2.10", KnownHosts: "kh"},
		"alias option":       {Name: "box1", Address: "192.0.2.10", HostKeyAlias: "-oX"},
		"no address":         {Name: "box1"},
		"no name":            {Address: "192.0.2.10"},
	} {
		c := resolveRemote(bad)
		if c.ok() || c.Why == "" || !strings.HasPrefix(c.state(), notConfigured) {
			t.Errorf("%s: ok %v, why %q", name, c.ok(), c.Why)
		}
	}
	if c := resolveRemote(remoteSettings{}); c.ok() || c.Why != "" || c.state() != notConfigured {
		t.Errorf("nothing set: %+v", c)
	}
	c := resolveRemote(good)
	if !c.ok() {
		t.Fatal(c.Why)
	}
	a := c.streamArgv()
	if n := len(a); n < 2 || a[n-2] != "--" || a[n-1] != "daybook@192.0.2.10" {
		t.Fatalf("argv %v", a)
	}
	if !slices.Contains(a, filepath.Join(os.Getenv("USERPROFILE"), `.ssh\daybook_stream`)) {
		t.Fatalf("the default stream key is missing from %v", a)
	}
	// A settings file with a bad address leaves the window without the remote tab, and says why.
	serverBlock(t, `{"remote":{"name":"box1","address":"-oProxyCommand=x"}}`)
	var launched atomic.Int32
	u := testUI(t, newServerClientWith(func(context.Context) (io.WriteCloser, io.Reader, func() error, error) {
		launched.Add(1)
		return nil, nil, nil, io.ErrClosedPipe
	}, ""), newServerClientWith(noLaunch, ""))
	u.tab = tabSettings
	drawFrames(u, 2)
	if tabShown(tabRemote) || launched.Load() != 0 || !drawnHas(u, "remote.address must be a host name or IP address") {
		t.Fatalf("shown %v, launched %d, settings %q", tabShown(tabRemote), launched.Load(), u.stg.drawn)
	}
}

// Copy for Claude points at the installed whodunit.exe, never at the source tree; only the server host carries remote flags.
func TestCopyForClaudeUsesWhodunitExe(t *testing.T) {
	old := remoteCfg
	remoteCfg = resolveRemote(remoteSettings{Name: "box1", Address: "192.0.2.10", StreamUser: "mon", StreamKey: `C:\ssh\stream`,
		KnownHosts: `C:\ssh\kh`, HostKeyAlias: "a"})
	t.Cleanup(func() { remoteCfg = old })
	in := testPointer()
	lap := claudePointer(in)
	in.Host = "remote"
	srv := claudePointer(in)
	for name, p := range map[string]string{"local": lap, "remote": srv} {
		if !strings.Contains(p, `& 'C:\Program Files\usualsuspects\whodunit.exe' -timeout 60s -host `) || strings.Contains(p, "go -C") || strings.Contains(p, " run ./cmd") {
			t.Errorf("%s pointer:\n%s", name, p)
		}
	}
	if strings.Contains(lap, "-remote") || strings.Contains(lap, "-key") {
		t.Errorf("the local pointer carries remote flags:\n%s", lap)
	}
	for _, want := range []string{"-host remote -remote mon@192.0.2.10 -key 'C:\\ssh\\stream' -known-hosts 'C:\\ssh\\kh' -host-key-alias a range -from"} {
		if !strings.Contains(srv, want) {
			t.Errorf("server pointer lacks %q:\n%s", want, srv)
		}
	}
	if !strings.HasPrefix(srv, "Usual Suspects pointer: box1\n") {
		t.Errorf("the pointer names the host by the server's name:\n%s", srv)
	}
}

// The media pipeline view's labels name the remote by server.name too: "via box1", "box1 state ...", "box1 and disks",
// the remux phase; "the server" when none is set.
func TestPipelineLabelsFromSettings(t *testing.T) {
	serverBlock(t, `{"remote":{"name":"box1","address":"192.0.2.10"}}`)
	var seen []string
	textSink = func(s string) { seen = append(seen, s) }
	t.Cleanup(func() { textSink = nil })
	u := newUI(newStore())
	u.settings.PipelineDir, u.settings.NetView = t.TempDir(), "media"
	layoutOnce(u)
	cur := &struct {
		Name, Started string
		Bytes         float64
	}{"Some Film (2020).mkv", "2026-11-13T10:00:00", 10 << 30}
	fresh := time.Now().Add(-5 * time.Second).Format("2006-01-02T15:04:05")
	for _, p := range []pipeline{
		{Cur: cur, RcOK: true, RcSent: 5 << 30, Disks: map[string]uint64{}},
		{Cur: cur, Via: map[string]any{"stage": "uploading"}, BW: map[string]any{}, Disks: map[string]uint64{}},
		{Cur: cur, BW: map[string]any{"remote_at": fresh, "remux": "", "var_tmp_free": 1e9}, Disks: map[string]uint64{}},
	} {
		seen = append(seen, pipelineLines(p, 1e6, 0, "15:04")...)
		_, _, how := uploadProgress(p, 0)
		seen = append(seen, how)
	}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "done"), 0o755)
	os.WriteFile(filepath.Join(dir, "done", "j.out.txt"), []byte("box-remux started\n"), 0o644)
	seen = append(seen, jobPhase(dir, "j"))
	all := strings.Join(seen, "\n")
	for _, want := range []string{"via box1: uploading", "box1 and disks", "box1 state: not read yet", "box1 state from the bandwidth controller", "box1 remux"} {
		if !strings.Contains(all, want) {
			t.Errorf("never shown: %q in\n%s", want, all)
		}
	}
}
