//go:build linux

package main

import "testing"

// A probe whose key is empty is not started: its dep stays nil, so run.go never kicks it.
func TestGenericLinuxDefaultsStartNoProbe(t *testing.T) {
	t.Setenv("CREDENTIALS_DIRECTORY", t.TempDir())
	d := prodDeps(defaultConfig())
	for name, set := range map[string]bool{"cifs": d.cifs != nil, "pingInternet": d.pingInternet != nil, "pingWatcher": d.pingWatcher != nil,
		"peer": d.peer != nil, "mountLatency": d.mountLatency != nil, "mountSpace": d.mountSpace != nil} {
		if set {
			t.Errorf("default config starts the %s probe", name)
		}
	}
	c := defaultConfig()
	c.InternetAddr, c.WatcherIP, c.CIFSShare, c.TailscaleSocket, c.MountHost, c.MountPath, c.MountPort = "192.0.2.1", "192.0.2.2", "box", "/run/ts.sock", "box.example.net", "/mnt/box", 445
	d = prodDeps(c)
	for name, set := range map[string]bool{"cifs": d.cifs != nil, "pingInternet": d.pingInternet != nil, "pingWatcher": d.pingWatcher != nil,
		"peer": d.peer != nil, "mountLatency": d.mountLatency != nil, "mountSpace": d.mountSpace != nil} {
		if !set {
			t.Errorf("a fully configured Linux host lacks the %s probe", name)
		}
	}
}
