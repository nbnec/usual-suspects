package main

import (
	"image"
	"path/filepath"
	"testing"
	"time"

	"gioui.org/gpu/headless"
	"gioui.org/op"
)

// BenchmarkLayoutLocal times one layout pass (no GPU frame) of the local tab's overview at 100 %, 1920x1048, on the
// goldens' fixed clock: the per-frame cost the chart-drawing move must not raise.
func BenchmarkLayoutLocal(b *testing.B) {
	b.Setenv("LOCALAPPDATA", b.TempDir())
	oldNow, oldLoc, oldScale := wallNow, time.Local, shotScale
	b.Cleanup(func() { wallNow, time.Local, shotScale = oldNow, oldLoc, oldScale })
	wallNow, time.Local, shotScale = func() time.Time { return goldenNow }, time.UTC, 1
	size := image.Pt(1920, 1048)
	remote, local := newServerClientWith(noLaunch, filepath.Join(b.TempDir(), "no-key")), newServerClientWith(noLaunch, "")
	u := newUI(newStore())
	u.hosts[0].client, u.hosts[1].client = remote, local
	b.Cleanup(func() { remote.Stop(); local.Stop() })
	seedNetStore(u.st, goldenNow)
	u.settings.Net.Ping2 = "server"
	for _, h := range u.hosts {
		demoHost(h, goldenNow.Unix())
	}
	u.tab = tabLocal
	pickView(u.hosts[0].tab, u.hosts[1].tab, "overview")
	var ops op.Ops
	u.layout(shotContext(&ops, size)) // settle
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ops.Reset()
		u.layout(shotContext(&ops, size))
	}
}

// BenchmarkFrameLocal is BenchmarkLayoutLocal plus the GPU frame on a headless window: Gio's path processing (stroking,
// filling, curve splitting) runs inside Frame, which layout alone never reaches.
func BenchmarkFrameLocal(b *testing.B) { benchFrame(b, func(*ui, *time.Time) {}) }

// BenchmarkFrameLocalIdle is BenchmarkFrameLocal with the clock 500 ms on per frame, the idle redraw tick on host tabs:
// the bins close and the time axis moves as in the live window.
func BenchmarkFrameLocalIdle(b *testing.B) {
	benchFrame(b, func(_ *ui, now *time.Time) { *now = now.Add(500 * time.Millisecond) })
}

// BenchmarkFrameLocalHover is BenchmarkFrameLocal with only the pointer moving (10 px each frame) over the CPU chart.
func BenchmarkFrameLocalHover(b *testing.B) {
	benchFrame(b, func(u *ui, _ *time.Time) {
		sv := u.hosts[1].tab
		sv.hoverX = 2410 - sv.hoverX // 1200, 1210, 1200, ...
	})
}

// BenchmarkFrameLocalGlass is BenchmarkFrameLocalIdle over a fake Acrylic window in each Glass mode (soft edges
// on); BenchmarkFrameLocalGlassStatic the same with nothing changing, the frame replay alone.
func BenchmarkFrameLocalGlass(b *testing.B) {
	benchGlass(b, func(_ *ui, now *time.Time) { *now = now.Add(500 * time.Millisecond) })
}

func BenchmarkFrameLocalGlassStatic(b *testing.B) { benchGlass(b, func(*ui, *time.Time) {}) }

func benchGlass(b *testing.B, step func(u *ui, now *time.Time)) {
	want := map[string]int{glassSolid: lvlSolid, glassChrome: lvlChrome, "": lvlPanels, glassWhole: lvlWhole}
	for _, m := range glassModes {
		b.Run(m.name, func(b *testing.B) {
			benchFrameWith(b, func(u *ui) {
				fakeAcrylic(b)
				u.settings.Glass = m.key
				layoutOnce(u)
				layoutOnce(u)
				if u.glassLvl != want[m.key] {
					b.Fatalf("glass level %d, want %d", u.glassLvl, want[m.key])
				}
			}, step)
		})
	}
}

func benchFrame(b *testing.B, step func(u *ui, now *time.Time)) {
	benchFrameWith(b, func(*ui) {}, step)
}

func benchFrameWith(b *testing.B, setup func(u *ui), step func(u *ui, now *time.Time)) {
	size := image.Pt(1920, 1048)
	w, err := headless.NewWindow(size.X, size.Y)
	if err != nil {
		b.Skipf("no headless renderer: %v", err)
	}
	defer w.Release()
	u, now := localDemoUI(b)
	setup(u)
	var ops op.Ops
	u.layout(shotContext(&ops, size)) // settle
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		step(u, now)
		ops.Reset()
		u.layout(shotContext(&ops, size))
		if err := w.Frame(&ops); err != nil {
			b.Fatal(err)
		}
	}
}

// localDemoUI is the goldens' setup on the local tab's overview: temp settings, demo data, the seeded Network store, at
// 100 % in UTC, on a clock that stands at goldenNow until the caller moves *now.
func localDemoUI(tb testing.TB) (*ui, *time.Time) {
	tb.Setenv("LOCALAPPDATA", tb.TempDir())
	oldNow, oldLoc, oldScale := wallNow, time.Local, shotScale
	tb.Cleanup(func() { wallNow, time.Local, shotScale = oldNow, oldLoc, oldScale })
	now := goldenNow
	wallNow, time.Local, shotScale = func() time.Time { return now }, time.UTC, 1
	remote, local := newServerClientWith(noLaunch, filepath.Join(tb.TempDir(), "no-key")), newServerClientWith(noLaunch, "")
	u := newUI(newStore())
	u.hosts[0].client, u.hosts[1].client = remote, local
	tb.Cleanup(func() { remote.Stop(); local.Stop() })
	seedNetStore(u.st, goldenNow)
	u.settings.Net.Ping2 = "server"
	for _, h := range u.hosts {
		demoHost(h, goldenNow.Unix())
	}
	u.tab = tabLocal
	pickView(u.hosts[0].tab, u.hosts[1].tab, "overview")
	return u, &now
}
