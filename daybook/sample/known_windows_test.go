package sample

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestKnownWalkSkipsJunction(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "f"), []byte("abc"), 0o644)
	link := filepath.Join(root, "loop")
	cmd := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	if out, err := exec.Command(cmd, "/c", "mklink", "/J", link, root).CombinedOutput(); err != nil {
		t.Skip("no junction:", err, string(out))
	}
	w := &knownWalker{CPU: fakeClock(), Max: time.Second, Now: time.Now, walks: []*tempWalk{{Name: "temp.x", Roots: oneRoot(root)}}}
	t.Cleanup(w.releaseAll)
	w.run()
	if got := w.rows()[0]; got.State != "" || got.Bytes != 3 {
		t.Fatalf("%+v", got)
	}
}

// TestKnownWalkDeletableAndGone: the cut directory stays deletable, and deleting it does not wedge the walk.
func TestKnownWalkDeletableAndGone(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "x")
	os.Mkdir(dir, 0o755)
	for i := range 3000 {
		os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), []byte("x"), 0o644)
	}
	tw := &tempWalk{Name: "temp.x", Roots: oneRoot(dir), Open: openDirShared}
	w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: time.Now, walks: []*tempWalk{tw}}
	t.Cleanup(w.releaseAll)
	w.run()
	if tw.cur == nil {
		t.Fatal("no directory held")
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal("the held folder could not be deleted: ", err)
	}
	w.Max = time.Hour
	w.run()
	if tw.cur != nil || tw.done.Name == "" {
		t.Fatalf("wedged: %+v", tw.row())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the folder is still there after the handle closed: ", err)
	}
}

// TestOpenDirShared: os.File over a FILE_LIST_DIRECTORY handle enumerates in batches.
func TestOpenDirShared(t *testing.T) {
	root := t.TempDir()
	for i := range 25 {
		os.WriteFile(filepath.Join(root, fmt.Sprint(i)), []byte("abcd"), 0o644)
	}
	d, err := openDirShared(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	n := 0
	for {
		ents, err := d.ReadDir(10)
		n += len(ents)
		for _, e := range ents {
			if fi, err := e.Info(); err != nil || fi.Size() != 4 {
				t.Fatalf("%v %v", fi, err)
			}
		}
		if err != nil {
			if err != io.EOF {
				t.Fatal(err)
			}
			break
		}
	}
	if n != 25 {
		t.Fatalf("%d entries", n)
	}
}

// TestKnownJunctionRoot: a junction anywhere on a temp root's path, as a user could plant toward a USB volume, is not walked.
func TestKnownJunctionRoot(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "elsewhere")
	os.Mkdir(target, 0o755)
	os.WriteFile(filepath.Join(target, "f"), []byte("abc"), 0o644)
	link := filepath.Join(root, "AppData")
	cmd := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	if out, err := exec.Command(cmd, "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skip("no junction:", err, string(out))
	}
	os.Mkdir(filepath.Join(target, "Temp"), 0o755)
	for _, p := range []string{link, filepath.Join(link, "Temp")} {
		tw := &tempWalk{Name: "temp.x", Roots: oneRoot(p), Open: openDirShared}
		w := &knownWalker{CPU: fakeClock(), Max: time.Second, Now: time.Now, walks: []*tempWalk{tw}}
		t.Cleanup(w.releaseAll)
		w.run()
		if got := w.rows()[0]; !strings.HasPrefix(got.State, "unavailable: ") {
			t.Fatalf("%s: %+v", p, got)
		}
	}
}

// TestParentSwapNotFollowed: a queued folder's parent replaced by a junction between two runs is not read through.
func TestParentSwapNotFollowed(t *testing.T) {
	root := t.TempDir()
	walked := filepath.Join(root, "walked")
	a := filepath.Join(walked, "a")
	os.MkdirAll(filepath.Join(a, "b"), 0o755)
	big := filepath.Join(walked, "z")
	os.MkdirAll(big, 0o755)
	for i := range 100 {
		os.WriteFile(filepath.Join(big, fmt.Sprint(i)), []byte("x"), 0o644)
	}
	elsewhere := filepath.Join(root, "elsewhere")
	os.MkdirAll(filepath.Join(elsewhere, "b"), 0o755)
	os.WriteFile(filepath.Join(elsewhere, "b", "outside"), make([]byte, 7000), 0o644)
	tw := &tempWalk{Name: "temp.x", Roots: oneRoot(walked), Open: openDirShared}
	w := &knownWalker{CPU: fakeClock(), Max: 50 * time.Millisecond, Now: time.Now, walks: []*tempWalk{tw}}
	t.Cleanup(w.releaseAll)
	w.run()
	if !slices.Contains(tw.dirs, filepath.Join(a, "b")) {
		t.Fatalf("a\\b is not queued: %v", tw.dirs)
	}
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}
	cmd := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	if out, err := exec.Command(cmd, "/c", "mklink", "/J", a, elsewhere).CombinedOutput(); err != nil {
		t.Skip("no junction:", err, string(out))
	}
	w.Max = time.Hour
	w.run()
	if got := w.rows()[0]; got.State != "" || got.Bytes != 100 {
		t.Fatalf("%+v: 7100 bytes means the junction was followed", got)
	}
}

// TestCutSmallFolderParentRenames: nothing is held between runs for a small folder, so another program can rename its parent.
func TestCutSmallFolderParentRenames(t *testing.T) {
	root := t.TempDir()
	p, c := filepath.Join(root, "p"), filepath.Join(root, "p", "c")
	os.MkdirAll(c, 0o755)
	for i := range 50 {
		os.WriteFile(filepath.Join(c, fmt.Sprint(i)), []byte("x"), 0o644)
	}
	tw := &tempWalk{Name: "temp.x", Roots: oneRoot(p), Open: openDirShared}
	t.Cleanup(tw.release)
	calls := 0
	if tw.step(time.Unix(1, 0), func() bool { calls++; return calls > 10 }) {
		t.Fatal("not cut")
	}
	if tw.cur != nil || tw.curPath != c || len(tw.pending) == 0 {
		t.Fatalf("held %v, at %s, %d buffered", tw.cur != nil, tw.curPath, len(tw.pending))
	}
	if err := os.Rename(p, filepath.Join(root, "q")); err != nil {
		t.Fatal(err)
	}
	if !tw.step(time.Unix(2, 0), func() bool { return false }) {
		t.Fatal("not finished")
	}
	if got := tw.row(); got.State != "" || got.Bytes != 50 {
		t.Fatalf("%+v", got)
	}
}
