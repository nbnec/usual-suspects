package main

import (
	"image"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

var fakeMonitors = []monitorInfo{
	{ID: `MONITOR\ABC1234\{4d36e96e}\0001`, Name: "Laptop Panel", Work: image.Rect(0, 0, 1920, 1040)},
	{ID: `MONITOR\EXM0001\{4d36e96e}\0002`, Name: "Example Display 24", Work: image.Rect(1920, 0, 3840, 1040)},
}

// fakePlacement swaps both seams: listMonitors returns fakeMonitors (counting calls) and applyPlacement records the
// requested rectangle, or nil for "maximize where it is".
func fakePlacement(t *testing.T) (lists *int, moved **image.Rectangle) {
	t.Helper()
	ol, oa := listMonitors, applyPlacement
	t.Cleanup(func() { listMonitors, applyPlacement = ol, oa })
	lists, moved = new(int), new(*image.Rectangle)
	listMonitors = func() []monitorInfo { *lists++; return fakeMonitors }
	applyPlacement = func(_ uintptr, r *image.Rectangle) { *moved = r }
	return lists, moved
}

// The flag wins over settings.monitor; "" asks for the primary monitor and no move (the monitors are not even listed);
// a device ID or a friendly name matches case-insensitively; no match is the primary monitor too.
func TestMonitorSettingAndFlag(t *testing.T) {
	s := &settings{Monitor: "example"}
	for _, c := range []struct{ flag, want string }{{"", "example"}, {"ABC1234", "ABC1234"}, {" x ", "x"}} {
		if got := effectiveMonitor(c.flag, s); got != c.want {
			t.Errorf("flag %q: effective %q, want %q", c.flag, got, c.want)
		}
	}
	if got := effectiveMonitor("", &settings{}); got != "" {
		t.Errorf("neither set: %q", got)
	}

	lists, moved := fakePlacement(t)
	placeOnPanel(1, "")
	if *lists != 0 || *moved != nil {
		t.Errorf(`"": listed %d times, moved %v; want neither`, *lists, *moved)
	}
	for _, c := range []struct {
		want string
		to   *image.Rectangle
	}{
		{"example display", &fakeMonitors[1].Work}, // friendly name, any case
		{"abc1234", &fakeMonitors[0].Work},         // device ID
		{"exm0001", &fakeMonitors[1].Work},
		{"no such monitor", nil},
	} {
		*moved = &image.Rectangle{}
		placeOnPanel(1, c.want)
		if (c.to == nil) != (*moved == nil) || c.to != nil && **moved != *c.to {
			t.Errorf("%q: moved to %v, want %v", c.want, *moved, c.to)
		}
	}
}

// The structs are the SDK's sizes: a wrong one would make QueryDisplayConfig write past the buffer.
func TestDisplayConfigStructSizes(t *testing.T) {
	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"DISPLAYCONFIG_PATH_INFO", unsafe.Sizeof(dcPath{}), 72},
		{"DISPLAYCONFIG_MODE_INFO", unsafe.Sizeof(dcMode{}), 64},
		{"DISPLAYCONFIG_DEVICE_INFO_HEADER", unsafe.Sizeof(dcHeader{}), 20},
		{"DISPLAYCONFIG_SOURCE_DEVICE_NAME", unsafe.Sizeof(dcSourceName{}), 84},
		{"DISPLAYCONFIG_TARGET_DEVICE_NAME", unsafe.Sizeof(dcTargetName{}), 420},
	} {
		if c.got != c.want {
			t.Errorf("%s is %d bytes, want %d", c.name, c.got, c.want)
		}
	}
}

// Settings › Display lists the detected monitors' friendly names (the device ID when there is none), read-only; with
// no monitor listed the section is absent. The list is read when the panel opens, not on every frame.
func TestDisplayPanelListsMonitors(t *testing.T) {
	ol := listMonitors
	t.Cleanup(func() { listMonitors = ol })
	calls := 0
	listMonitors = func() []monitorInfo {
		calls++
		return append(slices.Clone(fakeMonitors), monitorInfo{ID: `MONITOR\XYZ0001\{1}`})
	}
	u, _, r := panelUI(t)
	for range 3 {
		drawRouted(u, r)
	}
	if calls != 1 {
		t.Errorf("monitors listed %d times, want once at open", calls)
	}
	shown := strings.Join(u.dp.drawn, "\n")
	for _, w := range []string{"Laptop Panel", "Example Display 24", `MONITOR\XYZ0001\{1}`} {
		if !strings.Contains(shown, w) {
			t.Errorf("panel lacks %q:\n%s", w, shown)
		}
	}
}
