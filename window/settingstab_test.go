package main

import (
	"encoding/json"
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/x/explorer"
)

func pipeBW(st *store) map[string]any {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.pipe.BW
}

// settingsUI is the window on the Settings tab, drawn once through a router; no host tab has been shown.
func settingsUI(t *testing.T) (*ui, *input.Router) {
	t.Helper()
	stubKeys(t)
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	r := new(input.Router)
	drawRouted(u, r)
	u.tabBtn[3].Click()
	drawRouted(u, r)
	drawRouted(u, r)
	r.WakeupTime() // the Network tab's first frame asked for one more (its chart gutter settling)
	return u, r
}

// The 4th tab draws the Settings tab; the remote stream stops and the local flags keep evaluating while it shows.
// Its Display link opens the panel on a host tab (this computer, when none was shown yet), and the panel links back.
func TestSettingsTabExists(t *testing.T) {
	u, r := settingsUI(t)
	if tabNames[3] != tabSettings || u.tab != tabSettings || len(u.stg.tags) == 0 {
		t.Fatalf("tab %q, %d controls drawn", u.tab, len(u.stg.tags))
	}
	if st := u.hosts[0].client.Status().State; st != "stopped" {
		t.Fatalf("remote client %q while Settings shows", st)
	}
	u.hosts[1].flags.Store(nil)
	u.evalFlags(time.Now().Unix())
	if u.hosts[1].flags.Load() == nil {
		t.Fatal("the local flags were not evaluated while Settings shows")
	}

	u.stg.secBtn[0].Click() // "Display (live) →"
	drawRouted(u, r)
	drawRouted(u, r)
	if u.tab != tabLocal || !u.dp.open {
		t.Fatalf("Display link: tab %q, panel open %v; want local and open", u.tab, u.dp.open)
	}
	u.dp.all.Click() // "All settings →"
	drawRouted(u, r)
	drawRouted(u, r)
	if u.tab != tabSettings || u.dp.open {
		t.Fatalf("All settings: tab %q, panel open %v", u.tab, u.dp.open)
	}
}

// typeLogDays focuses the log-days field, replaces its text with s and presses Enter.
func typeLogDays(u *ui, r *input.Router, s string) {
	f := &u.stg.logDays
	r.Source().Execute(key.FocusCmd{Tag: &f.ed})
	drawRouted(u, r)
	f.ed.SetText("")
	r.Queue(key.EditEvent{Text: s})
	drawRouted(u, r)
	pressKey(r, key.NameReturn, 0)
	drawRouted(u, r)
}

func TestActionsLogDaysRejects(t *testing.T) {
	old := logDays.Load()
	t.Cleanup(func() { logDays.Store(old) })
	u, r := settingsUI(t)
	u.setLogDays(60)
	u.stg.seeded = false // re-seed from the settings, as on entering the tab
	drawRouted(u, r)
	for _, bad := range []string{"0", "400"} {
		u.settings.dirty = false
		typeLogDays(u, r, bad)
		if logDays.Load() != 60 || u.settings.ActionLogDays != 60 || u.settings.dirty || u.stg.logDays.err == "" {
			t.Fatalf("%s: logDays %d, setting %d, dirty %v, reason %q", bad, logDays.Load(), u.settings.ActionLogDays,
				u.settings.dirty, u.stg.logDays.err)
		}
	}
	typeLogDays(u, r, "30")
	if logDays.Load() != 30 || u.settings.ActionLogDays != 30 || !u.settings.dirty || u.stg.logDays.err != "" {
		t.Fatalf("30: logDays %d, setting %d, dirty %v, reason %q", logDays.Load(), u.settings.ActionLogDays, u.settings.dirty, u.stg.logDays.err)
	}
}

// pipeRig counts the poll's folder reads, without an add-on (its own tests cover it); the real poll runs.
func pipeRig(t *testing.T) (reads *atomic.Int32, exited chan struct{}) {
	t.Helper()
	oldBase, oldQueue, oldAddon, oldRun, oldFiles := base, queueDir, addon, runSlowFn, slowFiles
	t.Cleanup(func() {
		base, queueDir, addon, runSlowFn, slowFiles = oldBase, oldQueue, oldAddon, oldRun, oldFiles
	})
	addon = pipeAddon{}
	reads, exited = new(atomic.Int32), make(chan struct{}, 4)
	slowFiles = func(s *store, p *pipeline, pp pipePaths, stop <-chan struct{}) {
		reads.Add(1)
		oldFiles(s, p, pp, stop)
	}
	runSlowFn = func(s *store, stop <-chan struct{}) { s.runSlow(stop); exited <- struct{}{} }
	return reads, exited
}

// Setting the folder starts the poll; clearing it stops the poll at once, with no read after, and saves.
func TestPipelineDirLive(t *testing.T) {
	reads, exited := pipeRig(t)
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "bw-state.json"), []byte(`{"remote_at":"x"}`), 0o644)
	u.setPipelineDir(dir)
	for i := 0; i < 200 && reads.Load() == 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if reads.Load() == 0 || u.settings.PipelineDir != dir || !u.settings.dirty || base != dir {
		t.Fatalf("set: %d reads, setting %q, dirty %v, base %q", reads.Load(), u.settings.PipelineDir, u.settings.dirty, base)
	}
	for i := 0; i < 200 && pipeBW(u.st) == nil; i++ {
		time.Sleep(10 * time.Millisecond)
	}

	u.settings.dirty = false
	u.setPipelineDir("")
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("the poll did not stop when the folder was cleared")
	}
	n := reads.Load()
	time.Sleep(50 * time.Millisecond)
	if reads.Load() != n || u.settings.PipelineDir != "" || !u.settings.dirty || base != "" || queueDir != "" {
		t.Fatalf("cleared: reads %d -> %d, setting %q, dirty %v, base %q queueDir %q", n, reads.Load(), u.settings.PipelineDir,
			u.settings.dirty, base, queueDir)
	}
	if bw := pipeBW(u.st); bw != nil {
		t.Fatalf("the old folder's sample stayed: %v", bw)
	}

	u.setPipelineDir(dir) // a switch from one folder to another leaves one poll
	u.setPipelineDir(t.TempDir())
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("switching folders left the first poll running")
	}
	u.setPipelineDir("")
	<-exited
}

// Clearing the alerts folder: the next raised flag writes nothing (the folder had one file from before).
func TestAlertsDirLive(t *testing.T) {
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	dir := t.TempDir()
	u.setAlertsDir(dir)
	if u.settings.AlertsDir != dir || !u.settings.dirty {
		t.Fatalf("set: setting %q dirty %v", u.settings.AlertsDir, u.settings.dirty)
	}
	f := critFlag()
	u.notify.update(tabLocal, []redFlag{f}, flagSettings{}, time.Now(), "15:04", false)
	u.notify.wait()
	if m, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(m) != 1 {
		t.Fatalf("set: %d alert files, want 1", len(m))
	}
	u.setAlertsDir("")
	f.ID = "disk.C"
	u.notify.update(tabLocal, []redFlag{f}, flagSettings{}, time.Now(), "15:04", false)
	u.notify.wait()
	if m, _ := filepath.Glob(filepath.Join(dir, "*")); len(m) != 1 || u.settings.AlertsDir != "" {
		t.Fatalf("cleared: %d files in the old folder, setting %q", len(m), u.settings.AlertsDir)
	}
}

// A typed folder must be an existing, absolute folder; empty is off.
func TestFolderRefused(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f.txt")
	os.WriteFile(file, nil, 0o644)
	for in, want := range map[string]string{"": "", dir: "", "rel\\dir": "not a full path", file: "not a folder",
		filepath.Join(dir, "missing"): "not a folder"} {
		if got := folderErr(in); got != want {
			t.Errorf("folderErr(%q) = %q, want %q", in, got, want)
		}
	}
}

// A chosen folder applies; Cancel changes nothing.
func TestChooseFolder(t *testing.T) {
	u, r := settingsUI(t)
	dir := t.TempDir()
	next := make(chan struct{})
	ans := dir
	var err error
	u.chooseFolder = func() (string, error) { <-next; return ans, err }
	u.stg.alertsBtn.Click()
	drawRouted(u, r)
	next <- struct{}{}
	for i := 0; i < 200 && u.settings.AlertsDir == ""; i++ {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if u.settings.AlertsDir != dir || u.stg.alertsDir.ed.Text() != dir || u.notify.dir != dir {
		t.Fatalf("chosen: setting %q field %q notifier %q", u.settings.AlertsDir, u.stg.alertsDir.ed.Text(), u.notify.dir)
	}
	ans, err = "", explorer.ErrUserDecline
	u.stg.alertsBtn.Click()
	drawRouted(u, r)
	next <- struct{}{}
	for i := 0; i < 20; i++ {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if u.settings.AlertsDir != dir || u.stg.choosing {
		t.Fatalf("cancel: setting %q, choosing %v", u.settings.AlertsDir, u.stg.choosing)
	}
}

// At 1366x768 and 150 %: each section scrolls to the top of the body, Tab brings every control into view and none
// lies past the window's right edge, and the grouping dropdown near the bottom opens upward, inside the window.
func TestSettingsFitsSmallScreen(t *testing.T) {
	u, r := settingsUI(t)
	u.settings.Proc.Group = "group"
	u.settings.Proc.Short = []shortEntry{{"Example App", "Ex"}} // a Remove in the path
	size, scale := image.Pt(1366, 768), float32(1.5)
	s, pad := &u.stg, 18 // the body's inset
	draw := func() { drawScaled(u, r, size, scale); drawScaled(u, r, size, scale) }
	draw()
	for i := 1; i < len(settingsSections); i++ {
		s.secBtn[i].Click()
		draw()
		off := s.list.Position.Offset
		if y := s.secY[i]; y < off || y >= off+s.view.Dy()/2 {
			t.Errorf("section %q: top %d, offset %d, view %d px", settingsSections[i], y, off, s.view.Dy())
		}
		if s.sel != i {
			t.Errorf("section %q: highlighted %d", settingsSections[i], s.sel)
		}
	}
	visible := func(i int) bool {
		sp, off := s.spans[i], s.list.Position.Offset
		return sp.Empty() || sp.Min.Y >= off && sp.Max.Y <= off+s.view.Dy()-pad
	}
	r.Source().Execute(key.FocusCmd{Tag: s.tags[0]})
	draw()
	for i := range s.tags {
		if !r.Source().Focused(s.tags[i]) || !visible(i) {
			t.Fatalf("Tab step %d: focused %v visible %v (span %v offset %d)", i, r.Source().Focused(s.tags[i]), visible(i),
				s.spans[i], s.list.Position.Offset)
		}
		if sp := s.spans[i]; s.view.Min.X+pad+sp.Max.X > size.X {
			t.Fatalf("control %d ends at x %d, past the window's %d", i, s.view.Min.X+pad+sp.Max.X, size.X)
		}
		if s.tags[i] == &s.group.btn {
			break
		}
		pressKey(r, key.NameTab, 0)
		draw()
	}
	if !r.Source().Focused(&s.group.btn) {
		t.Fatal("Tab never reached the grouping dropdown")
	}
	i := len(s.tags) - 1
	for s.tags[i] != &s.group.btn {
		i--
	}
	fh := s.spans[i].Dy()
	var ops op.Ops // the tab bar's height: the body's view is in the area under it
	bar := u.tabBar(layout.Context{Ops: &ops, Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale},
		Constraints: layout.Constraints{Max: size}}).Size.Y
	top := bar + s.view.Min.Y + pad + s.spans[i].Min.Y - s.list.Position.Offset // the field's top in the window
	if bottom := top + fh; bottom+3*fh <= size.Y {
		t.Fatalf("the grouping field (bottom %d) is not near the window's bottom (%d): the test does not exercise it", bottom, size.Y)
	}
	pressKey(r, key.NameSpace, 0)
	draw()
	if !s.group.open {
		t.Fatal("Space did not open the grouping dropdown")
	}
	// Upward, the list's first item sits 3 rows above the field: a click there picks it, so it lies in the window.
	clickAt(r, image.Pt(s.view.Min.X+pad+s.spans[i].Max.X-4, top-3*fh+fh/2)) // the field and its list end at the row's right
	draw()
	if s.group.open || u.settings.Proc.Group != groupKeys[0] {
		t.Fatalf("click on the first item: open %v, group %q", s.group.open, u.settings.Proc.Group)
	}
	// On from Grouping through Expand short names and the Short names and Name rules rows to Restore default rules.
	r.Source().Execute(key.FocusCmd{Tag: &s.group.btn})
	draw()
	for i++; i < len(s.tags); i++ {
		pressKey(r, key.NameTab, 0)
		draw()
		if !r.Source().Focused(s.tags[i]) || !visible(i) {
			t.Fatalf("Tab step %d: focused %v visible %v (span %v offset %d)", i, r.Source().Focused(s.tags[i]), visible(i),
				s.spans[i], s.list.Position.Offset)
		}
		if sp := s.spans[i]; s.view.Min.X+pad+sp.Max.X > size.X {
			t.Fatalf("control %d ends at x %d, past the window's %d", i, s.view.Min.X+pad+sp.Max.X, size.X)
		}
		if s.tags[i] == &s.ruleReset {
			break
		}
	}
	if i == len(s.tags) {
		t.Fatal("Tab never reached Restore default rules")
	}
	for _, tg := range []any{&s.expand.btn, &s.shortDel[0], &s.shortAdd[1].ed, &s.ruleDel[0], &s.ruleAdd[1].ed} {
		if j := slices.Index(s.tags, tg); j < 0 || j > i {
			t.Fatalf("Tab from Grouping to Restore default rules skipped a control (at %d)", j)
		}
	}
}

// A folder change never waits for the poll's file reads (a slow disk or network share): the pass in flight finishes,
// stores nothing, and no new pass starts.
func TestPipelineDirChangeDoesNotWait(t *testing.T) {
	_, exited := pipeRig(t)
	inPass, release := make(chan struct{}, 1), make(chan struct{})
	slowFiles = func(*store, *pipeline, pipePaths, <-chan struct{}) { inPass <- struct{}{}; <-release }
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	u.setPipelineDir(t.TempDir())
	<-inPass
	returned := make(chan struct{})
	go func() { u.setPipelineDir(""); close(returned) }()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		close(release) // unblock the pass so the test can end
		<-returned
		t.Fatal("setPipelineDir waited for a pass in flight")
	}
	close(release)
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("the poll did not stop after its pass")
	}
	if bw := pipeBW(u.st); bw != nil {
		t.Fatalf("the stopped pass stored a sample: %v", bw)
	}
}

// One notifier for the window's life: re-applying the same folder raises nothing new, and after a folder change the
// raised flag's recovery goes to the new folder.
func TestAlertsDirKeepsRecords(t *testing.T) {
	u := testUI(t, newServerClientWith(noLaunch, filepath.Join(t.TempDir(), "no-key")), newServerClientWith(noLaunch, ""))
	a, b := t.TempDir(), t.TempDir()
	n := u.notify
	count := func(dir string) int { m, _ := filepath.Glob(filepath.Join(dir, "*.json")); return len(m) }
	now := time.Now()
	u.setAlertsDir(a)
	u.notify.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, now, "15:04", false)
	u.setAlertsDir(a)
	u.notify.update(tabLocal, []redFlag{critFlag()}, flagSettings{}, now.Add(time.Second), "15:04", false)
	u.notify.wait()
	if count(a) != 1 {
		t.Fatalf("%d alert files after re-applying the same folder, want 1", count(a))
	}
	u.setAlertsDir(b)
	for i := range 210 { // gone past the 200-s recovery hold
		u.notify.update(tabLocal, nil, flagSettings{}, now.Add(time.Duration(2+i)*time.Second), "15:04", false)
	}
	u.notify.wait()
	if u.notify != n || count(a) != 1 || count(b) != 1 {
		t.Fatalf("same notifier %v, files: old folder %d, new folder %d (want 1 and the recovery)", u.notify == n, count(a), count(b))
	}
}

// A folder row's Tab order is its field, then its [Choose…] button.
func TestFolderRowTabOrder(t *testing.T) {
	u, _ := settingsUI(t)
	s := &u.stg
	for _, row := range []struct {
		ed  *textField
		btn any
	}{{&s.pipeDir, &s.pipeBtn}, {&s.alertsDir, &s.alertsBtn}} {
		fi, bi := -1, -1
		for i, tg := range s.tags {
			if tg == &row.ed.ed {
				fi = i
			}
			if tg == row.btn {
				bi = i
			}
		}
		if fi < 0 || bi != fi+1 {
			t.Fatalf("field at %d, button at %d", fi, bi)
		}
	}
}

// typeFolder types s into the alerts field, presses Enter and draws until the check's answer is applied.
func typeFolder(u *ui, r *input.Router, s string) {
	f := &u.stg.alertsDir
	r.Source().Execute(key.FocusCmd{Tag: &f.ed})
	drawRouted(u, r)
	f.ed.SetText("")
	r.Queue(key.EditEvent{Text: s})
	drawRouted(u, r)
	pressKey(r, key.NameReturn, 0)
	drawRouted(u, r)
	for i := 0; i < 400 && len(u.stg.picked) == 0 && u.settings.AlertsDir != s && u.stg.alertsErr == ""; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	drawRouted(u, r)
}

// A typed folder: an existing one applies on Enter; a missing one is refused with its reason and changes nothing.
func TestFolderTyped(t *testing.T) {
	u, r := settingsUI(t)
	dir := t.TempDir()
	typeFolder(u, r, dir)
	if u.settings.AlertsDir != dir || u.notify.dir != dir || u.stg.alertsErr != "" {
		t.Fatalf("valid: setting %q notifier %q reason %q", u.settings.AlertsDir, u.notify.dir, u.stg.alertsErr)
	}
	typeFolder(u, r, filepath.Join(dir, "missing"))
	if u.settings.AlertsDir != dir || u.notify.dir != dir || u.stg.alertsErr != "not a folder" {
		t.Fatalf("missing: setting %q notifier %q reason %q", u.settings.AlertsDir, u.notify.dir, u.stg.alertsErr)
	}
}

// A refused typed folder can be retried with the same text once the folder exists.
func TestFolderRetrySameText(t *testing.T) {
	u, r := settingsUI(t)
	dir := filepath.Join(t.TempDir(), "later")
	typeFolder(u, r, dir)
	if u.stg.alertsErr != "not a folder" {
		t.Fatalf("reason %q, want not a folder", u.stg.alertsErr)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	typeFolder(u, r, dir)
	for end := time.Now().Add(2 * time.Second); u.settings.AlertsDir != dir && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
		drawRouted(u, r)
	}
	if u.settings.AlertsDir != dir || u.stg.alertsErr != "" {
		t.Fatalf("retry: setting %q reason %q, want %q and no reason", u.settings.AlertsDir, u.stg.alertsErr, dir)
	}
}

// The window draws the toast: without one it asks for no frame; a toast asks for its 3 s frame.
func TestToastInWindow(t *testing.T) {
	u, r := settingsUI(t)
	drawRouted(u, r)
	if at, ok := r.WakeupTime(); ok {
		t.Fatalf("no toast: a wakeup at %v", at)
	}
	u.toast("Copied")
	drawRouted(u, r)
	if _, ok := r.WakeupTime(); !ok || u.tst.start.IsZero() {
		t.Fatalf("the layout did not draw the toast (wakeup %v)", ok)
	}
}

// Settings › Actions edits the Protected programs from the keyboard: Enter or the Add button adds a trimmed name once
// (a blank or an already listed name, any case, adds nothing; leaving the field for the button adds once), and each
// entry's Remove takes it out.
func TestProtectedSettingsAddRemove(t *testing.T) {
	u, r := settingsUI(t)
	s := &u.stg
	if !slices.Contains(s.drawn, "Protected programs") || !slices.Contains(s.tags, any(&s.protAdd.ed)) || !slices.Contains(s.tags, any(&s.protAddBtn)) {
		t.Fatalf("no Protected programs controls: %q", s.drawn)
	}
	typeInto(u, r, &s.protAdd.ed, " Tailscale ")
	typeInto(u, r, &s.protAdd.ed, "TAILSCALE")
	typeInto(u, r, &s.protAdd.ed, "  ")
	if !slices.Equal(u.settings.Protected, []string{"Tailscale"}) || !u.settings.dirty || s.protAdd.ed.Text() != "" {
		t.Fatalf("Enter: protected %q, dirty %v, field %q", u.settings.Protected, u.settings.dirty, s.protAdd.ed.Text())
	}
	r.Source().Execute(key.FocusCmd{Tag: &s.protAdd.ed})
	drawRouted(u, r)
	r.Queue(key.EditEvent{Text: "Jellyfin"})
	drawRouted(u, r)
	r.Source().Execute(key.FocusCmd{Tag: &s.protAddBtn}) // Tab to the button: the field's commit alone adds nothing
	drawRouted(u, r)
	if len(u.settings.Protected) != 1 {
		t.Fatalf("leaving the field added: %q", u.settings.Protected)
	}
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if !slices.Equal(u.settings.Protected, []string{"Tailscale", "Jellyfin"}) || !slices.Contains(s.tags, any(&s.protDel[1])) {
		t.Fatalf("Add: protected %q", u.settings.Protected)
	}
	r.Source().Execute(key.FocusCmd{Tag: &s.logDays.ed}) // a real Tab from the control before reaches the first Remove
	drawRouted(u, r)
	pressKey(r, key.NameTab, 0)
	drawRouted(u, r)
	if !r.Source().Focused(&s.protDel[0]) {
		t.Fatal("Tab from the log field did not reach the first Remove")
	}
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	if !slices.Equal(u.settings.Protected, []string{"Jellyfin"}) {
		t.Fatalf("Remove: protected %q", u.settings.Protected)
	}
}

// An Add or Remove asks for the next frame (the frame that took the click drew the old rows), and removing the last
// entry moves focus to the Remove before it, or to the add field when none is left.
func TestProtectedChangeRedrawsAndKeepsFocus(t *testing.T) {
	u, r := settingsUI(t)
	s := &u.stg
	u.settings.Protected = []string{"Alpha", "Beta"}
	drawRouted(u, r)
	drawRouted(u, r)
	if _, ok := r.WakeupTime(); ok {
		t.Fatal("an idle Settings tab asks for frames")
	}
	r.Source().Execute(key.FocusCmd{Tag: &s.protDel[1]})
	drawRouted(u, r)
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	if _, ok := r.WakeupTime(); !ok || !slices.Equal(u.settings.Protected, []string{"Alpha"}) {
		t.Fatalf("Remove: protected %q, next frame asked %v", u.settings.Protected, ok)
	}
	drawRouted(u, r)
	if !r.Source().Focused(&s.protDel[0]) || slices.Contains(s.drawn, "Beta") {
		t.Fatalf("after removing the last: focus on the previous Remove %v, drawn %q", r.Source().Focused(&s.protDel[0]), s.drawn)
	}
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	drawRouted(u, r)
	if len(u.settings.Protected) != 0 || !r.Source().Focused(&s.protAdd.ed) {
		t.Fatalf("after removing the only one: protected %q, focus on the add field %v", u.settings.Protected, r.Source().Focused(&s.protAdd.ed))
	}
	s.protAdd.ed.SetText("Gamma")
	r.Source().Execute(key.FocusCmd{Tag: &s.protAddBtn})
	drawRouted(u, r)
	pressKey(r, key.NameSpace, 0)
	drawRouted(u, r)
	if _, ok := r.WakeupTime(); !ok || !slices.Equal(u.settings.Protected, []string{"Gamma"}) {
		t.Fatalf("Add: protected %q, next frame asked %v", u.settings.Protected, ok)
	}
}

// protRowsFixture is a local list with a service host, its tray app, an app and a host of two services, and the
// service names that list was read with.
func protRowsFixture() ([]procRow, map[string]string) {
	return []procRow{
		{PID: 11, Start: 1, Comm: "tailscaled.exe", Services: []string{"TailscaleSvc"}},
		{PID: 12, Start: 1, Comm: "tailscale-ipn.exe", Desc: "Tailscale"},
		{PID: 13, Start: 1, Comm: "Example.exe", Desc: "Example App"},
		{PID: 14, Start: 1, Comm: "svchost.exe", Services: []string{"ExampleSvc", "OtherSvc"}},
	}, map[string]string{"TailscaleSvc": "Tailscale", "ExampleSvc": "Example Service", "OtherSvc": "Other Service"}
}

// Each Protected entry says what it matches in this computer's list: how many run (friendly or technical name, any case,
// ".exe" or not, a service by its name or the display name the loaded map gives), none (a warning), or only processes
// an earlier entry covers (a warning naming it). A fresh Processes list is read as is: nothing is asked.
func TestProtectedEntryState(t *testing.T) {
	u, r := settingsUI(t)
	p := &u.hosts[1].tab.proc
	rows, svc := protRowsFixture()
	at := time.Now().Add(-3 * time.Second)
	p.cur, p.listAt = rows, at
	p.mu.Lock()
	p.svc = svc
	p.mu.Unlock()
	u.settings.Protected = []string{"Tailscale", "tailscal", "TAILSCALED", "example.EXE", "Example Service", "OtherSvc"}
	drawRouted(u, r)
	drawRouted(u, r)
	hhmm := at.Format(u.clock(false))
	want := []string{"2 running at " + hhmm, "▲ no running process matches", "▲ also covered by 'Tailscale'", // the flag line's Warning mark
		"1 running at " + hhmm, "1 running at " + hhmm, "▲ also covered by 'Example Service'"}
	i := slices.Index(u.stg.drawn, "Their action confirmations also show their connections and traffic now.") + 1
	if i == 0 || i+len(want) > len(u.stg.drawn) || !slices.Equal(u.stg.drawn[i:i+len(want)], want) {
		t.Errorf("states under the entries: want %q in %q", want, u.stg.drawn)
	}
	var warn []bool // the warnings are the highlighted ones (Warn); the counts are Text2
	for _, st := range protStates(u.settings.Protected, rows, svc) {
		warn = append(warn, st.warn)
	}
	if !slices.Equal(warn, []bool{false, true, true, false, false, true}) {
		t.Errorf("warnings %v", warn)
	}
	if st := protStates([]string{"Example Service"}, rows, map[string]string{}); st[0].text != "no running process matches" {
		t.Errorf("a display name without the service map: %+v", st) // the map is what names the service host
	}

	u.leaveSettings() // a list older than 10 s is not read; with this computer not live nothing is asked either
	p.listAt = time.Now().Add(-11 * time.Second)
	drawRouted(u, r)
	if !slices.Contains(u.stg.drawn, "This computer's daybook is not connected") || slices.Contains(u.stg.drawn, "2 running at "+hhmm) {
		t.Errorf("stale list, local not live: %q", u.stg.drawn)
	}
}

// This computer's list is asked for once per Settings visit, from this computer's client, only with entries to match and
// never in -demo; an Add matches against the held list, and an idle tab asks for no frames.
func TestProtectedStateFetchOncePerVisit(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	rows, svc := protRowsFixture()
	old := svcNames
	svcNames = func() (map[string]string, error) { return svc, nil }
	t.Cleanup(func() { svcNames = old })
	u, lc, ch := settingsLocal(t)
	u.hosts[1].rules.Store(&maskRead{at: time.Now()}) // held: no maskrules request
	r := new(input.Router)
	lc.Start(0, 1)
	h := goLive(t, lc, ch)
	drawRouted(u, r)
	drawRouted(u, r)
	noRequest(t, h, 100*time.Millisecond) // no entries: nothing to match, nothing asked

	u.settings.Protected = []string{"Tailscale"}
	drawRouted(u, r)
	if !slices.Contains(u.stg.drawn, "checking…") {
		t.Errorf("while asking: %q", u.stg.drawn)
	}
	q := nextReq(t, h)
	if q.Kind != "procs" {
		t.Fatalf("request %+v, want procs", q)
	}
	b, _ := json.Marshal(rows)
	replyTo(h, q.ID, `,"op":"procs","procs":`+string(b))
	for i := 0; i < 300 && !slices.ContainsFunc(u.stg.drawn, func(s string) bool { return strings.HasPrefix(s, "2 running at ") }); i++ {
		time.Sleep(10 * time.Millisecond)
		drawRouted(u, r)
	}
	if !slices.ContainsFunc(u.stg.drawn, func(s string) bool { return strings.HasPrefix(s, "2 running at ") }) {
		t.Fatalf("after the reply: %q", u.stg.drawn)
	}
	u.settings.set(func(st *settings) { st.Protected = append(st.Protected, "Example Service") }) // matched on the held list
	drawRouted(u, r)
	drawRouted(u, r)
	if _, ok := r.WakeupTime(); ok {
		t.Error("an idle Settings tab asks for frames")
	}
	if !slices.ContainsFunc(u.stg.drawn, func(s string) bool { return strings.HasPrefix(s, "1 running at ") }) {
		t.Errorf("the added entry: %q", u.stg.drawn)
	}
	noRequest(t, h, 100*time.Millisecond) // one request per visit

	u.leaveSettings() // the next visit asks again
	drawRouted(u, r)
	if q := nextReq(t, h); q.Kind != "procs" {
		t.Fatalf("second visit: request %+v, want procs", q)
	}

	u.leaveSettings()
	u.hosts[1].tab.demo = &ServerView{} // -demo: never asked
	drawRouted(u, r)
	drawRouted(u, r)
	noRequest(t, h, 100*time.Millisecond)
}

// A reply that comes in after its visit ended never shows in the next visit (an error from the last visit does not read
// "This computer's daybook is not connected" while this visit's request waits); this visit's failed request does; -shot asks nothing.
func TestProtectedStateLateReplyAndErrors(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	_, svc := protRowsFixture()
	old := svcNames
	svcNames = func() (map[string]string, error) { return svc, nil }
	t.Cleanup(func() { svcNames = old })
	u, lc, ch := settingsLocal(t)
	u.hosts[1].rules.Store(&maskRead{at: time.Now()})
	u.settings.Protected = []string{"Tailscale"}
	r := new(input.Router)
	lc.Start(0, 1)
	h := goLive(t, lc, ch)
	drawRouted(u, r)
	q1 := nextReq(t, h)
	u.leaveSettings()
	drawRouted(u, r) // visit 2: its request waits for the client's one call at a time
	replyTo(h, q1.ID, `,"op":"procs","err":"collector gone"`)
	for i := 0; i < 300 && u.stg.procs.Load() == nil; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	drawRouted(u, r)
	if !slices.Contains(u.stg.drawn, "checking…") || slices.Contains(u.stg.drawn, "This computer's daybook is not connected") {
		t.Fatalf("the last visit's error shows: %q", u.stg.drawn)
	}
	q2 := nextReq(t, h)
	if q2.Kind != "procs" {
		t.Fatalf("visit 2: request %+v", q2)
	}
	replyTo(h, q2.ID, `,"op":"procs","err":"collector gone"`)
	const failed = "could not read this computer's processes" // connected: not "This computer's daybook is not connected"
	for i := 0; i < 300 && !slices.Contains(u.stg.drawn, failed); i++ {
		time.Sleep(10 * time.Millisecond)
		drawRouted(u, r)
	}
	if !slices.Contains(u.stg.drawn, failed) || slices.Contains(u.stg.drawn, "This computer's daybook is not connected") {
		t.Fatalf("this visit's error: %q", u.stg.drawn)
	}

	settingsReadOnly = true // -shot
	t.Cleanup(func() { settingsReadOnly = false })
	u.leaveSettings()
	drawRouted(u, r)
	drawRouted(u, r)
	noRequest(t, h, 100*time.Millisecond)
	if !slices.Contains(u.stg.drawn, "This computer's daybook is not connected") {
		t.Errorf("-shot: %q", u.stg.drawn)
	}
}

// Glass and Soft edges moved to the Display panel (TestGlassRowMapping, TestGlassRowPickSaves): the Settings tab
// draws neither, in the General section (texts are in drawn, row labels in labels; "Web search" proves General is read).
func TestSettingsTabHasNoGlass(t *testing.T) {
	u, r := settingsUI(t)
	drawRouted(u, r)
	drawRouted(u, r)
	if !slices.Contains(u.stg.labels, "Web search") || !slices.Contains(u.stg.labels, "Highlight new and exiting processes") { // a toggle's label too
		t.Fatalf("the General section was not laid out: %q", u.stg.labels)
	}
	for _, d := range append(slices.Clone(u.stg.drawn), u.stg.labels...) {
		if strings.Contains(d, "Glass") || strings.Contains(d, "Soft edges") || strings.Contains(d, "Acrylic") {
			t.Errorf("the Settings tab draws %q", d)
		}
	}
}
