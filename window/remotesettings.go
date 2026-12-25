// The remote host as settings configure it: there is no compiled-in server. remoteSettings is what settings.json holds
// under "remote"; resolveRemote validates it and fills the defaults. An unconfigured or invalid remote has no tab, never
// starts ssh and says why in Settings.
package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type remoteSettings struct {
	Name         string `json:"name,omitzero"`           // tab heading and labels; "" = no remote tab, no ssh
	Address      string `json:"address,omitzero"`        // host or IP for ssh
	StreamUser   string `json:"stream_user,omitzero"`    // "" = "daybook"
	StreamKey    string `json:"stream_key,omitzero"`     // path; "" = %USERPROFILE%\.ssh\daybook_stream
	KnownHosts   string `json:"known_hosts,omitzero"`    // path; "" = ssh's default
	HostKeyAlias string `json:"host_key_alias,omitzero"` // optional
	AdminUser    string `json:"admin_user,omitzero"`     // copy-only constructor lines; "" = "root"
	AdminKey     string `json:"admin_key,omitzero"`      // copy-only constructor lines; "" = no -i
}

// remoteConf is remoteSettings after resolveRemote: defaults filled in. Why is the reason a set value was refused; the
// remote is then not configured.
type remoteConf struct {
	remoteSettings
	Why string
}

// testRemoteDefault stands in for a missing server block; only tests set it, so their windows have a remote tab without
// every test writing a settings file.
var testRemoteDefault *remoteSettings

// remoteCfg is the active remote, set by newUI from the settings (once, before any goroutine reads it).
var remoteCfg remoteConf

const notConfigured = "Remote: not configured (see README, `remote` keys)"

var (
	reRemoteHost = regexp.MustCompile(`^[A-Za-z0-9.:-]+$`)
	reRemoteUser = regexp.MustCompile(`^[a-z_][a-z0-9_.-]*$`)
	// A path ends up in a line the user pastes into PowerShell: no quote, expansion, separator or newline characters.
	reRemotePath = regexp.MustCompile("^[^\"'`$;&|<>()\r\n]+$")
)

// ok: the remote has a tab and a stream.
func (c remoteConf) ok() bool { return c.Name != "" && c.Address != "" && c.Why == "" }

// label is the remote's name wherever the window says it, "Remote" before one is set.
func (c remoteConf) label() string {
	if c.Name == "" {
		return "Remote"
	}
	return c.Name
}

// state is the Settings line: empty when the remote works.
func (c remoteConf) state() string {
	switch {
	case c.ok():
		return ""
	case c.Why != "":
		return notConfigured + ": " + c.Why
	}
	return notConfigured
}

// resolveRemote validates s. Nothing set is simply not configured; a set value that fails leaves Why.
func resolveRemote(s remoteSettings) remoteConf {
	c := remoteConf{remoteSettings: s}
	if s == (remoteSettings{}) {
		return c
	}
	if c.StreamUser == "" {
		c.StreamUser = DefaultStreamUser
	}
	if c.AdminUser == "" {
		c.AdminUser = "root"
	}
	if c.StreamKey == "" {
		c.StreamKey = filepath.Join(os.Getenv("USERPROFILE"), ".ssh", DefaultStreamKey)
	}
	bad := func(why string) remoteConf { c.Why = why; return c }
	switch {
	case strings.TrimSpace(c.Name) == "":
		return bad("remote.name is empty")
	case c.Address == "":
		return bad("remote.address is empty")
	case !reRemoteHost.MatchString(c.Address) || strings.HasPrefix(c.Address, "-"):
		return bad("remote.address must be a host name or IP address")
	case !reRemoteUser.MatchString(c.StreamUser):
		return bad("remote.stream_user is not a valid user name")
	case !reRemoteUser.MatchString(c.AdminUser):
		return bad("remote.admin_user is not a valid user name")
	case c.HostKeyAlias != "" && (!reRemoteHost.MatchString(c.HostKeyAlias) || strings.HasPrefix(c.HostKeyAlias, "-")):
		return bad("remote.host_key_alias must be a host name or IP address")
	}
	for _, p := range []struct{ key, v string }{{"stream_key", c.StreamKey}, {"known_hosts", c.KnownHosts}, {"admin_key", c.AdminKey}} {
		if p.v != "" && (!filepath.IsAbs(p.v) || !reRemotePath.MatchString(p.v)) {
			return bad("remote." + p.key + " must be an absolute path without quotes or shell characters")
		}
	}
	return c
}

// sshOpts is the -i and -o options both ssh calls share, in the order the constructor line shows them.
func (c remoteConf) sshOpts(key string) []string {
	var a []string
	if key != "" {
		a = append(a, "-i", key)
	}
	if c.KnownHosts != "" {
		a = append(a, "-o", "UserKnownHostsFile="+c.KnownHosts)
	}
	if c.HostKeyAlias != "" {
		a = append(a, "-o", "HostKeyAlias="+c.HostKeyAlias)
	}
	return a
}

// streamArgv is the argv of the hidden stream ssh (after ssh.exe): "--" ends the options before the destination.
func (c remoteConf) streamArgv() []string {
	return append(append(c.sshOpts(c.StreamKey), "-o", "BatchMode=yes", "-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3"), "--", c.StreamUser+"@"+c.Address)
}

// psArg quotes a path with a space for the PowerShell line the user pastes (the bash string around it is single-quoted).
func psArg(s string) string {
	if strings.Contains(s, " ") {
		return `"` + s + `"`
	}
	return s
}

// adminSSH is the root ssh call the constructor's lines start with; the window never runs it.
func (c remoteConf) adminSSH() string {
	opts := c.sshOpts(c.AdminKey)
	for i := range opts {
		opts[i] = psArg(opts[i])
	}
	return strings.Join(append(append([]string{sshExe}, opts...), c.AdminUser+"@"+c.Address), " ")
}
