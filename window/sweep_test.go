package main

import (
	"fmt"
	"image"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

var sw0 = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

func running(s *sweeper, key string, now time.Time) bool { _, ok := s.phase(key, now); return ok }

// A raised flag sweeps once, over 1.6 s; the evaluations that go on listing it start nothing; a window that is shown
// again (tab switch, bring to front) feeds the sweeper nothing, so nothing sweeps.
func TestSweepOnNewFlagOnly(t *testing.T) {
	var s sweeper
	s.newFlags([]string{"local/commit"}, sw0)
	if p, ok := s.phase("local/commit", sw0.Add(800*time.Millisecond)); !ok || p < 0.49 || p > 0.51 {
		t.Fatalf("phase at 0.8 s: %v %v", p, ok)
	}
	for i := 1; i <= 5; i++ { // listed again every second
		s.newFlags([]string{"local/commit"}, sw0.Add(time.Duration(i)*time.Second))
	}
	if running(&s, "local/commit", sw0.Add(1700*time.Millisecond)) {
		t.Fatal("still sweeping after 1.6 s")
	}
	if p, _ := s.phase("local/commit", sw0); p != 0 {
		t.Fatalf("phase at the start %v", p)
	}
	if running(&s, "local/other", sw0.Add(time.Second)) {
		t.Fatal("a sweep for a key never raised")
	}
}

func TestSweepFlapGuard(t *testing.T) {
	var s sweeper
	k := []string{"local/disk.D"}
	s.newFlags(k, sw0)
	s.newFlags(nil, sw0.Add(30*time.Second))
	at := sw0.Add(5 * time.Minute) // cleared and raised again within 10 min
	s.newFlags(k, at)
	if running(&s, k[0], at) {
		t.Fatal("a flag that flapped within 10 min swept again")
	}
	s.newFlags(nil, at.Add(time.Minute))
	at = at.Add(11 * time.Minute) // 11 min after it was last raised
	s.newFlags(k, at)
	if !running(&s, k[0], at) {
		t.Fatal("a flag back after 10 min did not sweep")
	}
}

func TestSweepWindowRate(t *testing.T) {
	var s sweeper
	s.newFlags([]string{"a", "b", "c"}, sw0)
	n := 0
	for _, k := range []string{"a", "b", "c"} {
		if running(&s, k, sw0) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d sweeps from three new flags in one minute, want 1", n)
	}
	s.newFlags([]string{"a", "b", "c", "d"}, sw0.Add(30*time.Second))
	if running(&s, "d", sw0.Add(30*time.Second)) {
		t.Fatal("a second sweep inside a minute")
	}
	s.newFlags([]string{"a", "b", "c", "d", "e"}, sw0.Add(61*time.Second))
	if !running(&s, "e", sw0.Add(61*time.Second)) {
		t.Fatal("no sweep for a new flag after the minute")
	}
}

// Frames are asked for only while a sweep runs, and a chip is drawn at all times; with Reduce motion on, never.
func TestSweepFramesOnlyWhileRunning(t *testing.T) {
	saved := reducedMotion
	t.Cleanup(func() { reducedMotion = saved })
	reducedMotion = func() bool { return false }
	u, _ := lapUI(t, ServerView{}, lvOverview)
	lap := u.hosts[1]
	u.cur = lap
	lap.flags.Store(&[]redFlag{{ID: "commit", Level: flagWarn, What: "commit 84 % of limit"}})
	u.sweep.newFlags([]string{flagKey(tabLocal, "commit")}, sw0)
	r := new(input.Router)
	frame := func(now time.Time) bool {
		r.WakeupTime()
		ops := new(op.Ops)
		gtx := layout.Context{Ops: ops, Now: now, Source: r.Source(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Constraints{Max: image.Pt(1900, 1000)}}
		if d := u.flagRow(gtx); d.Size.Y == 0 {
			t.Fatal("no chip drawn")
		}
		r.Frame(ops)
		_, ok := r.WakeupTime()
		return ok
	}
	if !frame(sw0.Add(500 * time.Millisecond)) {
		t.Error("no frame requested while the sweep runs")
	}
	if frame(sw0.Add(1700 * time.Millisecond)) {
		t.Error("a frame requested after 1.6 s")
	}
	on := "on"
	u.settings.ReduceMotion = &on
	if frame(sw0.Add(500 * time.Millisecond)) {
		t.Error("a frame requested with Reduce motion on")
	}
}

func TestChipTextAndIcon(t *testing.T) {
	for _, c := range []struct {
		lv         flagLevel
		text, full string
	}{{flagWarn, "▲ WARN commit 84 % of limit", "▲ Warning commit 84 % of limit"},
		{flagCrit, "◆ CRIT commit 84 % of limit", "◆ Critical commit 84 % of limit"},
		{flagInfo, "● INFO commit 84 % of limit", "● Info commit 84 % of limit"}} {
		ch := flagChip(tabLocal, redFlag{ID: "commit", Level: c.lv, What: "commit 84 % of limit"}, darkTok)
		if ch.text != c.text || ch.full != c.full || ch.key != "local/commit" {
			t.Errorf("level %v: %+v", c.lv, ch)
		}
	}
	w, c, i := flagChip("L", redFlag{Level: flagWarn}, darkTok), flagChip("L", redFlag{Level: flagCrit}, darkTok), flagChip("L", redFlag{Level: flagInfo}, darkTok)
	if w.col != darkTok.Warn || c.col != darkTok.Crit || i.col != darkTok.Text2 {
		t.Errorf("colours %v %v %v", w.col, c.col, i.col)
	}
}

func TestReduceMotionSetting(t *testing.T) {
	saved := reducedMotion
	t.Cleanup(func() { reducedMotion = saved })
	for _, c := range []struct {
		in         string
		system     bool
		want       bool
		notes      int
		stillValid bool // the value is kept
	}{{`{}`, false, false, 0, false}, {`{}`, true, true, 0, false}, {`{"reduce_motion":""}`, true, true, 0, true},
		{`{"reduce_motion":"on"}`, false, true, 0, true}, {`{"reduce_motion":"off"}`, true, false, 0, true},
		{`{"reduce_motion":"maybe"}`, true, true, 1, false}} {
		reducedMotion = func() bool { return c.system }
		s, n := loadQuiet(t, c.in)
		u := &ui{settings: s}
		if got := u.reduceMotion(); got != c.want || n != c.notes || (s.ReduceMotion != nil) != c.stillValid {
			t.Errorf("%s with system %v: reduce %v, %d notes, kept %v", c.in, c.system, got, n, s.ReduceMotion != nil)
		}
	}
	// the toast fade follows it: no fade, so it is gone at the end of the hold
	reducedMotion = func() bool { return false }
	on := "on"
	u := &ui{settings: &settings{ReduceMotion: &on}}
	u.toast("x")
	u.tst.start = sw0
	u.toastLayer(layout.Context{Ops: new(op.Ops), Now: sw0.Add(3*time.Second + time.Millisecond)})
	if u.tst.text != "" {
		t.Error("the toast still fades with Reduce motion on")
	}
}

// Chips that do not all fit leave room for a "+N" chip: N is the hidden count, its icon the most severe hidden flag's,
// its tooltip the full text of every hidden flag.
func TestChipsOverflowShowsCount(t *testing.T) {
	u, _ := lapUI(t, ServerView{}, lvOverview)
	lap := u.hosts[1]
	u.cur = lap
	fs := []redFlag{
		{ID: "disk.C", Level: flagCrit, What: "disk C: 2 % free"}, {ID: "disk.D", Level: flagCrit, What: "disk D: 3 % free"},
		{ID: "disk.E", Level: flagCrit, What: "disk E: 4 % free"}, {ID: "commit", Level: flagWarn, What: "commit 84 % of limit"},
		{ID: "hardfaults", Level: flagWarn, What: "hard faults 900/s"}}
	lap.flags.Store(&fs)
	var seen []string
	textSink = func(s string) { seen = append(seen, s) }
	t.Cleanup(func() { textSink = nil })
	gtx := layout.Context{Ops: new(op.Ops), Now: sw0, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Constraints{Max: image.Pt(330, 100)}}
	u.flagRow(gtx)
	cs := u.chips(lap)
	shown, plus := u.chipsFit(gtx, cs, 330)
	if plus == nil || shown < 1 || shown >= len(cs) {
		t.Fatalf("shown %d of %d, plus %v", shown, len(cs), plus)
	}
	hidden := len(cs) - shown
	if want := fmt.Sprintf("+%d", hidden); !strings.HasSuffix(plus.text, want) || !strings.HasPrefix(plus.text, "◆") {
		t.Errorf("plus chip %q, want ◆ …%s (hidden %v)", plus.text, want, cs[shown:])
	}
	for _, c := range cs[shown:] {
		if !strings.Contains(plus.full, c.full) {
			t.Errorf("tooltip %q lacks %q", plus.full, c.full)
		}
	}
	if !slices.Contains(seen, plus.text) {
		t.Errorf("plus chip not drawn; drawn %q", seen)
	}
	if !slices.Contains(seen, cs[0].text) {
		t.Errorf("the first chip is not drawn; drawn %q", seen)
	}
	if _, plus := u.chipsFit(gtx, cs, 4000); plus != nil {
		t.Error("a +N chip with room for every flag")
	}
	// only Warnings hidden: ▲
	if p := plusChip(cs[3:]); !strings.HasPrefix(p.text, "▲ +2") {
		t.Errorf("warnings only: %q", p.text)
	}
}
