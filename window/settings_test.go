package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// holdFile opens p as AV or a backup would: share 0 blocks every open, FILE_SHARE_READ blocks writes, renames and deletes.
func holdFile(t *testing.T, p string, share uint32) (release func()) {
	h, err := windows.CreateFile(windows.StringToUTF16Ptr(p), windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() { once.Do(func() { windows.CloseHandle(h) }) }
	t.Cleanup(release)
	return release
}

func tmpFiles(t *testing.T) []string {
	m, _ := filepath.Glob(filepath.Join(filepath.Dir(settingsPath()), "*.tmp"))
	return m
}

var testRemote = remoteSettings{Name: "box1", Address: "192.0.2.10", StreamKey: `C:\ssh\stream`, KnownHosts: `C:\ssh\kh`,
	HostKeyAlias: "box1.example", AdminKey: `C:\ssh\admin`}

// No test may read, rename or write the user's real settings.json: tests that build a ui load settings.
func TestMain(m *testing.M) {
	if os.Getenv(mainEnv) == "1" && len(os.Args) > 1 && os.Args[1] == "-act" { // a re-exec of the real main (elevate_windows_test.go)
		main()
		os.Exit(99) // main's -act dispatch always exits
	}
	if os.Getenv(mainEnv) == "held" { // a second live start of the real main (instance_test.go)
		instanceMutex = func() (windows.Handle, error) { return 0, windows.ERROR_ALREADY_EXISTS } // 0: the close must not hit a real handle
		bringForward = func() { os.Stdout.WriteString("forward\n") }
		setMemoryLimit = func(int64) int64 { os.Stdout.WriteString("past the guard\n"); os.Exit(97); return 0 }
		main()
		os.Exit(98)
	}
	if os.Getenv(mainEnv) == "hook" { // what the real main runs before it loads anything (beforeload_test.go)
		instanceMutex = func() (windows.Handle, error) { return 7, nil } // only stored
		beforeLoad = []func(){func() {                                   // replaces whatever a build added
			ents, _ := os.ReadDir(os.Getenv("LOCALAPPDATA"))
			fmt.Println("hook", len(ents))
		}}
		setMemoryLimit = func(int64) int64 { fmt.Println("limit"); os.Exit(97); return 0 }
		main()
		os.Exit(98)
	}
	dir, err := os.MkdirTemp("", "usualsuspects-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("LOCALAPPDATA", dir)
	testRemoteDefault = &testRemote // every ui built from a settings file without a server block gets this one
	remoteCfg = resolveRemote(testRemote)
	refuse := func(string) error { return errors.New("tests open no browser or Explorer") } // stubShell records instead
	browse, showFile = refuse, refuse
	noToast := errors.New("tests write no registry or shortcut and show no toast or message box") // toast_test.go swaps in fakes
	registerAUMID, unregisterAUMID = func(string) error { return noToast }, func() error { return noToast }
	createShortcut, removeShortcut = func(string) error { return noToast }, func() error { return noToast }
	showToast, messageBox = func(string, string) error { return noToast }, func(string, bool) { panic(noToast) }
	instanceMutex = func() (windows.Handle, error) { return 0, errors.New("tests take no single-instance name") } // instance_test.go fakes it
	bringForward = func() { panic("tests never raise the owner's window") }
	listMonitors = func() []monitorInfo { return nil } // monitors_test.go fakes a list; no test reads the real displays
	applyPlacement = func(uintptr, *image.Rectangle) { panic("tests never move a real window") }
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// A file torn by a kill mid-write is kept as .bad, and the defaults' next save does not overwrite it.
func TestTornSettingsKeptAsBad(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	os.MkdirAll(filepath.Dir(settingsPath()), 0o755)
	torn := []byte(`{"window_sec":600,"notes":[{"host":"remote","fr`)
	os.WriteFile(settingsPath(), torn, 0o644)
	s := loadSettings()
	if s.WindowSec != 900 {
		t.Fatalf("torn file: WindowSec %v, want the default 900", s.WindowSec)
	}
	s.save()
	if b, err := os.ReadFile(settingsPath() + ".bad"); err != nil || string(b) != string(torn) {
		t.Fatalf(".bad = %q, %v; want the torn contents", b, err)
	}
}

// save writes a temporary file and renames it: a failed rename leaves the old file whole, no temporary file behind,
// and the settings dirty so the saver retries; a good save clears dirty.
func TestSaveAtomic(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	fullSettings().save()
	old, _ := os.ReadFile(settingsPath())
	s := fullSettings()
	release := holdFile(t, settingsPath(), windows.FILE_SHARE_READ) // the rename over it fails
	s.set(func(st *settings) { st.WindowSec = 300 })
	s.save()
	release()
	if b, _ := os.ReadFile(settingsPath()); string(b) != string(old) {
		t.Fatalf("a failed save changed the file:\n%s", b)
	}
	if m := tmpFiles(t); len(m) != 0 {
		t.Fatalf("temporary files left behind: %v", m)
	}
	if !s.dirty {
		t.Fatal("a failed save left the settings clean: the saver would never retry")
	}
	s.saveIfDirty()
	if s.dirty {
		t.Fatal("a good save left the settings dirty")
	}
	if loadSettings().WindowSec != 300 {
		t.Fatal("the retry did not land")
	}
}

// A read error other than a missing file (AV or backup holding it) must not let the defaults replace a good file.
func TestLockedSettingsNotOverwritten(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	fullSettings().save()
	old, _ := os.ReadFile(settingsPath())
	release := holdFile(t, settingsPath(), 0)
	s := loadSettings()
	release()
	s.set(func(st *settings) { st.Tab = tabLocal })
	s.save()
	if b, _ := os.ReadFile(settingsPath()); string(b) != string(old) {
		t.Fatalf("defaults replaced a file that could not be read:\n%s", b)
	}
}

// A torn file that cannot be moved to .bad (held without delete sharing) is never overwritten.
func TestTornUnmovableNotOverwritten(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	os.MkdirAll(filepath.Dir(settingsPath()), 0o755)
	torn := []byte(`{"window_sec":600,"no`)
	os.WriteFile(settingsPath(), torn, 0o644)
	release := holdFile(t, settingsPath(), windows.FILE_SHARE_READ)
	s := loadSettings()
	release()
	s.set(func(st *settings) { st.Tab = tabLocal })
	s.save()
	if b, _ := os.ReadFile(settingsPath()); string(b) != string(torn) {
		t.Fatalf("a torn file was overwritten:\n%s", b)
	}
}

// A -shot run never renames or writes the live settings file.
func TestShotSettingsReadOnly(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	settingsReadOnly = true
	t.Cleanup(func() { settingsReadOnly = false })
	os.MkdirAll(filepath.Dir(settingsPath()), 0o755)
	torn := []byte(`{"window_sec":600,"no`)
	os.WriteFile(settingsPath(), torn, 0o644)
	s := loadSettings()
	s.set(func(st *settings) { st.Tab = tabLocal })
	s.save()
	if b, _ := os.ReadFile(settingsPath()); string(b) != string(torn) {
		t.Fatalf("a shot changed the file:\n%s", b)
	}
	if _, err := os.Stat(settingsPath() + ".bad"); err == nil {
		t.Fatal("a shot moved the file to .bad")
	}
}

// A shot with a good file never writes it either, and leaves temp files alone; a normal start removes stale temp files.
func TestShotValidSettingsUntouchedAndStaleTmpCleared(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	os.MkdirAll(filepath.Dir(settingsPath()), 0o755)
	good := []byte(`{"window_sec":600}`)
	os.WriteFile(settingsPath(), good, 0o644)
	stale := filepath.Join(filepath.Dir(settingsPath()), "settings-123.tmp")
	os.WriteFile(stale, []byte("cut off"), 0o644)
	settingsReadOnly = true
	t.Cleanup(func() { settingsReadOnly = false })
	s := loadSettings()
	s.set(func(st *settings) { st.Tab = tabLocal })
	s.save()
	settingsReadOnly = false
	if b, _ := os.ReadFile(settingsPath()); string(b) != string(good) {
		t.Fatalf("a shot rewrote a good file:\n%s", b)
	}
	if _, err := os.Stat(stale); err != nil {
		t.Fatal("a shot removed a temp file")
	}
	loadSettings()
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("a normal start left a stale temp file")
	}
}

// A table-header click (onSave) while the saver marshals: "concurrent map iteration and map write" before the fix.
func TestTableSaveDuringMarshal(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	u := newUI(newStore())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			u.settings.save()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200000; i++ {
			u.queue.widths[0] = i
			u.queue.onSave()
			u.programs.onSave()
		}
	}()
	wg.Wait()
}

func fullSettings() *settings {
	off, layers, motion := false, 3, "on"
	now := time.Now().Unix()
	return &settings{
		WindowSec: 600, Tab: tabRemote, AlertName: "Desk", Remote: testRemote, RemoteRange: 300, LocalRange: 900,
		Tables:     map[string]tableSettings{"net": {Widths: []int{10, 20}, SortBy: 1, Asc: true}},
		ChartLines: map[string]bool{"local:proc.io": true},
		Notes:      []rangeNote{{Host: tabRemote, From: now - 60, To: now, Text: "deploy"}},
		PowerView:  &off,
		Proc: procSettings{Columns: []string{"pid", "cpu"}, Widths: map[string]int{"cpu": 80}, Group: "group", Names: "technical", Sort: "mem", Asc: true, Highlight: &off,
			Rules: &[]nameRule{{"a+", "b"}}, Short: []shortEntry{{"Windows Update", "Updates"}}, Expand: "hover"},
		Font: "Roboto", Weight: "light", Lines: "normal", NamedLayers: &layers, Stacks: "lines", Crosshair: &off, Units: "GB", Clock: "12h", ReduceMotion: &motion, SmoothScroll: true, SidePanelDp: 420, SidePanelCollapsed: true, Glass: "whole", HardEdges: true,
		Search: "custom", SearchURL: "https://s.example/?q=%s", SearchOK: []string{"https://s.example/?q=%s"},
		Protected: []string{"Example App", "example.exe"},
	}
}

// Every key survives save then load; a renamed json tag or a dropped field fails here.
func TestSettingsRoundTrip(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	want := fullSettings()
	want.save()
	b, err := os.ReadFile(settingsPath()) // save() has no error return: a failed write shows as a missing file
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	json.Unmarshal(b, &raw)
	for _, k := range []string{"chart_lines", "notes", "proc", "tab", "power_view", "remote", "alert_name", "remote_range", "local_range", "tables", "window_sec",
		"font", "weight", "lines", "named_layers", "stacks", "crosshair", "units", "clock", "reduce_motion", "search", "search_url", "search_ok", "protected", "smooth_scroll", "side_panel_dp", "side_panel_collapsed", "glass", "hard_edges"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("file lacks key %q", k)
		}
	}
	proc, _ := raw["proc"].(map[string]any)
	for _, k := range []string{"name_rules", "short_names", "name_expand"} {
		if _, ok := proc[k]; !ok {
			t.Errorf("proc lacks key %q", k)
		}
	}
	got := loadSettings()
	if !reflect.DeepEqual(got.ChartLines, want.ChartLines) ||
		!reflect.DeepEqual(got.Notes, want.Notes) || !reflect.DeepEqual(got.Proc, want.Proc) || got.PowerView == nil || *got.PowerView {
		t.Fatalf("new keys: got %+v %+v %+v", got.ChartLines, got.Notes, got.Proc)
	}
	if got.Font != "Roboto" || got.Weight != "light" || got.Lines != "normal" || got.NamedLayers == nil || *got.NamedLayers != 3 ||
		got.Stacks != "lines" || got.Crosshair == nil || *got.Crosshair || got.Units != "GB" || got.Clock != "12h" || got.ReduceMotion == nil || *got.ReduceMotion != "on" || !got.SmoothScroll || got.SidePanelDp != 420 || !got.SidePanelCollapsed || got.Glass != "whole" || !got.HardEdges {
		t.Fatalf("display keys: %+v", got)
	}
	if got.Search != want.Search || got.SearchURL != want.SearchURL || !reflect.DeepEqual(got.SearchOK, want.SearchOK) ||
		!reflect.DeepEqual(got.Protected, want.Protected) {
		t.Fatalf("search and protected keys: %q %q %q %q", got.Search, got.SearchURL, got.SearchOK, got.Protected)
	}
	if got.Tab != tabRemote || got.AlertName != "Desk" || got.Remote != testRemote || got.RemoteRange != 300 || got.LocalRange != 900 || got.WindowSec != 600 || !reflect.DeepEqual(got.Tables, want.Tables) {
		t.Fatalf("old keys: %+v", got)
	}
}
