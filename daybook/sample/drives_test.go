package sample

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeOS is the Windows surface of a disk-map run. Paths: a disk's interface path is "if:"+ID, a volume's is its device.
type fakeOS struct {
	disks    []diskDev
	disksErr error
	nums     map[string]int      // interface path -> disk number
	buses    map[string]uint32   // interface path -> bus type
	busErr   map[string]error    // interface path -> bus query failure
	rels     map[string][]string // disk ID -> volume instance IDs
	vols     map[string]string   // upper-case instance ID -> device
	letters  []letterDev
	extents  map[string][]int // volume device -> disk numbers
	extErr   map[string]error
	notFixed map[string]bool
	block    chan struct{} // Disks waits on it when set

	opened, closed, fixed, related []string
	byHandle                       map[uintptr]string
	next                           uintptr
}

func (o *fakeOS) Disks() ([]diskDev, error) {
	if o.block != nil {
		<-o.block
	}
	return o.disks, o.disksErr
}
func (o *fakeOS) Interface(id string) (string, error) { return "if:" + id, nil }
func (o *fakeOS) Open(path string) (uintptr, error) {
	o.opened = append(o.opened, path)
	if o.byHandle == nil {
		o.byHandle = map[uintptr]string{}
	}
	o.next++
	o.byHandle[o.next] = path
	return o.next, nil
}
func (o *fakeOS) Close(h uintptr) { o.closed = append(o.closed, o.byHandle[h]) }
func (o *fakeOS) Number(h uintptr) (int, error) {
	if n, ok := o.nums[o.byHandle[h]]; ok {
		return n, nil
	}
	return 0, errors.New("no number")
}
func (o *fakeOS) Bus(h uintptr) (uint32, error) {
	p := o.byHandle[h]
	if err := o.busErr[p]; err != nil {
		return 0, err
	}
	return o.buses[p], nil
}
func (o *fakeOS) Relations(id string) ([]string, error) {
	o.related = append(o.related, id)
	return o.rels[id], nil
}
func (o *fakeOS) Volumes() (map[string]string, error) { return o.vols, nil }
func (o *fakeOS) Letters() ([]letterDev, error)       { return o.letters, nil }
func (o *fakeOS) Fixed(path string) bool {
	o.fixed = append(o.fixed, path)
	return !o.notFixed[path]
}
func (o *fakeOS) Extents(h uintptr) ([]int, error) {
	p := o.byHandle[h]
	if err := o.extErr[p]; err != nil {
		return nil, err
	}
	return o.extents[p], nil
}

const (
	devC = `\Device\HarddiskVolume1`
	devD = `\Device\HarddiskVolume2`
	devE = `\Device\HarddiskVolume3`
)

// twoDisks: an internal NVMe disk with C:, an internal SATA disk with D:, and a USB disk with E:.
func twoDisks() *fakeOS {
	return &fakeOS{
		disks: []diskDev{
			{ID: "nvme0", Model: "Nv", Enum: "SCSI", Policy: 1, Local: true, Ancestors: []string{"PCI", "HTREE"}},
			{ID: "sata0", Model: "Sa", Enum: "SCSI", Policy: 1, Local: true, Ancestors: []string{"PCI", "HTREE"}},
			{ID: "usb0", Model: "Us", Enum: "USBSTOR", Policy: 3, Ancestors: []string{"USB", "USB", "PCI", "HTREE"}},
		},
		nums:    map[string]int{"if:nvme0": 0, "if:sata0": 1, "if:usb0": 2},
		buses:   map[string]uint32{"if:nvme0": busNVMe, "if:sata0": busSATA, "if:usb0": busUSB},
		busErr:  map[string]error{},
		rels:    map[string][]string{"nvme0": {`storage\volume\c`}, "sata0": {`storage\volume\d`}, "usb0": {`storage\volume\e`}},
		vols:    map[string]string{`STORAGE\VOLUME\C`: devC, `STORAGE\VOLUME\D`: devD, `STORAGE\VOLUME\E`: devE},
		letters: []letterDev{{`C:\`, devC}, {`D:\`, devD}, {`E:\`, devE}},
		extents: map[string][]int{globalRoot + devC: {0}, globalRoot + devD: {1}, globalRoot + devE: {2}},
		extErr:  map[string]error{},
	}
}

func roots(r diskResult) []string {
	var out []string
	for _, d := range r.drives {
		out = append(out, d.Root)
	}
	return out
}

func TestDrivesFailClosed(t *testing.T) {
	t.Run("USB disk is never opened or queried", func(t *testing.T) {
		o := twoDisks()
		m := &DiskMap{OS: o}
		r := m.build()
		if got := roots(r); !slices.Equal(got, []string{`C:\`, `D:\`}) {
			t.Fatalf("roots %v", got)
		}
		for _, p := range slices.Concat(o.opened, o.fixed, o.related) {
			if strings.Contains(p, "usb0") || strings.Contains(p, devE) {
				t.Errorf("touched the USB disk or its volume: %s", p)
			}
		}
		if r.err != "" {
			t.Errorf("err %q: a USB disk is an exclusion, not an error", r.err)
		}
	})
	t.Run("USBSTOR with policy 1 is still excluded", func(t *testing.T) {
		o := twoDisks()
		o.disks[2].Policy, o.disks[2].Local = 1, true
		m := &DiskMap{OS: o}
		m.build()
		if slices.Contains(o.opened, "if:usb0") {
			t.Fatal("opened a USBSTOR disk")
		}
	})
	t.Run("every failed proof excludes before any open", func(t *testing.T) {
		pci := []string{"PCI", "HTREE"}
		if !(diskDev{ID: "x", Enum: "SCSI", Policy: 1, Local: true, Ancestors: pci}).internal() {
			t.Fatal("the control case must pass")
		}
		for _, d := range []diskDev{
			{ID: "x", Enum: "UASPSTOR", Policy: 1, Local: true, Ancestors: pci},
			{ID: "x", Enum: "uaspstor", Policy: 1, Local: true, Ancestors: pci},
			{ID: "x", Enum: "", Policy: 1, Local: true, Ancestors: pci},
			{ID: "x", Enum: "SCSI", Policy: 0, Local: true, Ancestors: pci},
			{ID: "x", Enum: "SCSI", Policy: 2, Local: true, Ancestors: pci},
			{ID: "x", Enum: "SCSI", Policy: 1, Local: false, Ancestors: pci},                            // external container
			{ID: "x", Enum: "SCSI", Policy: 1, Local: true, Ancestors: []string{"USB", "PCI", "HTREE"}}, // UASP sits under SCSI
			{ID: "x", Enum: "SCSI", Policy: 1, Local: true, Ancestors: []string{"usb4", "HTREE"}},
			{ID: "x", Enum: "SCSI", Policy: 1, Local: true}, // parent walk failed
		} {
			if d.internal() {
				t.Errorf("%+v counted as internal", d)
			}
			o := twoDisks()
			o.disks = []diskDev{d}
			(&DiskMap{OS: o}).build()
			if len(o.opened) != 0 {
				t.Errorf("%+v: opened %v", d, o.opened)
			}
		}
	})
	t.Run("bus query failure excludes the disk", func(t *testing.T) {
		o := twoDisks()
		o.busErr["if:sata0"] = errors.New("no bus")
		m := &DiskMap{OS: o}
		r := m.build()
		if got := roots(r); !slices.Equal(got, []string{`C:\`}) {
			t.Fatalf("roots %v", got)
		}
		if !strings.Contains(r.err, "no bus") {
			t.Errorf("err %q", r.err)
		}
	})
	t.Run("a bus that is not a known internal one excludes the disk", func(t *testing.T) {
		for _, bus := range []uint32{busUSB, 4, 12, 13, 0, 14, 15, 16, 99} { // USB, 1394, SD, MMC, unknown, virtual, file-backed, spaces, future
			o := twoDisks()
			o.buses["if:sata0"] = bus
			m := &DiskMap{OS: o}
			if got := roots(m.build()); !slices.Equal(got, []string{`C:\`}) {
				t.Errorf("bus %d: roots %v", bus, got)
			}
		}
	})
	t.Run("extents query failure excludes the volume", func(t *testing.T) {
		o := twoDisks()
		o.extErr[globalRoot+devD] = errors.New("no extents")
		m := &DiskMap{OS: o}
		r := m.build()
		if got := roots(r); !slices.Equal(got, []string{`C:\`}) {
			t.Fatalf("roots %v", got)
		}
		if !strings.Contains(r.err, "no extents") {
			t.Errorf("err %q", r.err)
		}
	})
	t.Run("a volume with an extent off the internal disks is excluded", func(t *testing.T) {
		o := twoDisks()
		o.extents[globalRoot+devD] = []int{1, 2}
		m := &DiskMap{OS: o}
		if got := roots(m.build()); !slices.Equal(got, []string{`C:\`}) {
			t.Fatalf("roots %v", got)
		}
		if slices.Contains(o.fixed, globalRoot+devD+`\`) {
			t.Fatal("GetDriveType ran on a volume with an extent off the internal disks")
		}
	})
	t.Run("a volume reporting no extents is excluded", func(t *testing.T) {
		o := twoDisks()
		o.extents[globalRoot+devD] = nil
		m := &DiskMap{OS: o}
		if got := roots(m.build()); !slices.Equal(got, []string{`C:\`}) {
			t.Fatalf("roots %v", got)
		}
	})
	t.Run("a letter with no volume devnode is excluded untouched", func(t *testing.T) {
		o := twoDisks()
		o.letters = append(o.letters, letterDev{`G:\`, `\Device\Volume{x}`})
		m := &DiskMap{OS: o}
		if got := roots(m.build()); !slices.Equal(got, []string{`C:\`, `D:\`}) {
			t.Fatalf("roots %v", got)
		}
		if slices.Contains(o.fixed, globalRoot+`\Device\Volume{x}\`) {
			t.Fatal("touched a volume with no proven disk")
		}
	})
	t.Run("not a fixed drive is excluded", func(t *testing.T) {
		o := twoDisks()
		o.notFixed = map[string]bool{globalRoot + devD + `\`: true}
		m := &DiskMap{OS: o}
		if got := roots(m.build()); !slices.Equal(got, []string{`C:\`}) {
			t.Fatalf("roots %v", got)
		}
	})
	t.Run("non-NVMe handles are closed, NVMe ones kept", func(t *testing.T) {
		o := twoDisks()
		m := &DiskMap{OS: o}
		m.build()
		if open := len(o.opened) - len(o.closed); open != 1 {
			t.Fatalf("open minus close = %d, want 1 (opened %v, closed %v)", open, o.opened, o.closed)
		}
		got := nvmeOf(m)
		if len(got) != 1 || got[0].Index != 0 || got[0].Model != "Nv" || o.byHandle[got[0].h] != "if:nvme0" {
			t.Fatalf("NVMe %+v", got)
		}
	})
	t.Run("the kept handle is reused, and closed when its disk leaves", func(t *testing.T) {
		o := twoDisks()
		m := &DiskMap{OS: o}
		m.build()
		m.build()
		if n := strings.Count(strings.Join(o.opened, " "), "if:nvme0"); n != 1 {
			t.Fatalf("NVMe disk opened %d times", n)
		}
		o.disks = o.disks[1:]
		m.build()
		if !slices.Contains(o.closed, "if:nvme0") || len(nvmeOf(m)) != 0 {
			t.Fatalf("closed %v, NVMe %v", o.closed, nvmeOf(m))
		}
		if open := len(o.opened) - len(o.closed); open != 0 {
			t.Fatalf("open minus close = %d", open)
		}
	})
	t.Run("an enumeration failure excludes everything and closes every handle", func(t *testing.T) {
		o := twoDisks()
		m := &DiskMap{OS: o}
		m.build()
		o.disks, o.disksErr = nil, errors.New("setupapi down")
		r := m.build()
		if len(r.drives) != 0 || r.drives == nil || !strings.Contains(r.err, "setupapi down") {
			t.Fatalf("result %+v", r)
		}
		if open := len(o.opened) - len(o.closed); open != 0 || len(nvmeOf(m)) != 0 {
			t.Fatalf("open minus close = %d, NVMe %v", open, nvmeOf(m))
		}
	})
	t.Run("a kept handle whose bus read fails is closed once", func(t *testing.T) {
		o := twoDisks()
		m := &DiskMap{OS: o}
		m.build()
		o.busErr["if:nvme0"] = errors.New("no bus")
		m.build()
		if n := strings.Count(strings.Join(o.closed, " "), "if:nvme0"); n != 1 || len(nvmeOf(m)) != 0 {
			t.Fatalf("closed %d times, NVMe %v", n, nvmeOf(m))
		}
	})
}

func nvmeOf(m *DiskMap) []NVMeDisk {
	var out []NVMeDisk
	m.WithNVMe(func(d []NVMeDisk) { out = slices.Clone(d) })
	return out
}

func TestAncestorEnums(t *testing.T) {
	ids := map[uint32]string{1: `USB\VID_1`, 2: `USB\ROOT_HUB`, 3: `PCI\VEN_1`, 4: `HTREE\ROOT\0`}
	parent := func(d uint32) (uint32, bool, error) {
		if d == 4 {
			return 0, false, nil
		}
		return d + 1, true, nil
	}
	id := func(d uint32) (string, error) { return ids[d], nil }
	got, err := ancestorEnums(0, parent, id)
	if err != nil || !slices.Equal(got, []string{"USB", "USB", "PCI", "HTREE"}) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := ancestorEnums(0, func(uint32) (uint32, bool, error) { return 0, false, errors.New("cr") }, id); err == nil {
		t.Fatal("a failed parent read accepted")
	}
	if _, err := ancestorEnums(0, parent, func(d uint32) (string, error) {
		if d == 2 {
			return "", errors.New("cr")
		}
		return ids[d], nil
	}); err == nil {
		t.Fatal("a failed ID read accepted")
	}
	if _, err := ancestorEnums(0, func(d uint32) (uint32, bool, error) { return d + 1, d < 2, nil }, id); err == nil {
		t.Fatal("a walk that stops short of the tree root accepted") // a devnode vanished mid-walk
	}
	if _, err := ancestorEnums(0, func(d uint32) (uint32, bool, error) { return 1, true, nil }, id); err == nil {
		t.Fatal("an endless chain accepted")
	}
}

func TestDriveSamplerStaleMap(t *testing.T) {
	o := twoDisks()
	m := &DiskMap{OS: o}
	s := &DriveSampler{Map: m, Free: func(string) (uint64, uint64, error) { return 1, 2, nil }}
	m.slot.kick(0, m.build)
	for m.drives() == nil {
		time.Sleep(time.Millisecond)
	}
	f := Frame{Win: &Win{}}
	s.Extra(time.Now(), &f)
	waitDrives(s)
	if len(f.Win.Drives) != 2 || len(f.Events) != 0 {
		t.Fatalf("fresh map: %+v %+v", f.Win.Drives, f.Events)
	}
	o.block = make(chan struct{})
	defer close(o.block)
	m.slot.mu.Lock()
	m.slot.at = time.Time{} // due: the next kick starts a run that blocks
	m.slot.mu.Unlock()
	now := time.Now()
	f = Frame{Win: &Win{}}
	s.Extra(now.Add(3*diskMapEvery-time.Second), &f)
	if len(f.Win.Drives) != 2 {
		t.Fatalf("within the limit: %+v", f.Win.Drives)
	}
	for i, want := range []int{1, 0} {
		f = Frame{Win: &Win{}}
		s.Extra(now.Add(3*diskMapEvery+time.Duration(i+2)*time.Second), &f)
		if len(f.Win.Drives) != 0 || len(f.Events) != want {
			t.Fatalf("tick %d: %+v %+v", i, f.Win.Drives, f.Events)
		}
	}
	if m.current(time.Now().Add(4*diskMapEvery)).drives != nil {
		t.Fatal("a stale proof reached the known sizes")
	}
}

func TestOnDrives(t *testing.T) {
	proven := []fixedDrive{{`C:\`, devC}, {`D:\`, devD}}
	for exe, want := range map[string]bool{
		`C:\Windows\notepad.exe`:        true,
		`d:\tools\a.exe`:                true,
		`E:\run-from-usb.exe`:           false, // not in the map: a USB disk
		`\\server\share\a.exe`:          false, // UNC
		`\\?\C:\Windows\notepad.exe`:    false, // device paths
		`\\.\C:\Windows\notepad.exe`:    false,
		`\\?\UNC\server\share\a.exe`:    false,
		`\??\C:\Windows\notepad.exe`:    false,
		`\Device\HarddiskVolume3\a.exe`: false,
		`C:a.exe`:                       false, // drive-relative
		`C:/Windows/notepad.exe`:        false,
		`C:\`:                           false,
		``:                              false,
	} {
		if got := onDrives(exe, proven); got != want {
			t.Errorf("%q: %v, want %v", exe, got, want)
		}
	}
	if onDrives(`C:\a.exe`, nil) {
		t.Error("no proof yet, but a path passed")
	}
}

// TestProvenExe: the map decides, so the USB letter of the fake system never passes.
func TestProvenExe(t *testing.T) {
	m := &DiskMap{OS: twoDisks()}
	if m.ProvenExe(`C:\a.exe`) {
		t.Fatal("passed before the first run")
	}
	m.slot.kick(0, m.build)
	for m.drives() == nil {
		time.Sleep(time.Millisecond)
	}
	if !m.ProvenExe(`C:\a.exe`) || m.ProvenExe(`E:\a.exe`) {
		t.Fatalf("C: %v, E: %v", m.ProvenExe(`C:\a.exe`), m.ProvenExe(`E:\a.exe`))
	}
}

// TestDiskMapAfterSleep: the monotonic clock counts sleep on Windows, so the first tick after a long sleep sees the
// last run as old while the run it just kicked is in flight. That is no failure, and a stale proof still goes.
func TestDiskMapAfterSleep(t *testing.T) {
	wake := time.Unix(100_000, 0)
	for _, tc := range []struct {
		name    string
		running bool
		kicked  time.Duration // before wake
		err     bool
	}{
		{"kicked by this tick", true, 0, false},
		{"kicked just under a period ago", true, diskMapEvery - time.Second, false},
		{"hung for a period", true, diskMapEvery, true},
		{"nothing in flight", false, 0, true},
	} {
		m := &DiskMap{}
		m.slot.v = diskResult{drives: []fixedDrive{{`C:\`, devC}}}
		m.slot.ended = wake.Add(-time.Hour)
		m.slot.running, m.slot.at = tc.running, wake.Add(-tc.kicked)
		if r := m.current(wake); (r.err != "") != tc.err || r.drives != nil {
			t.Errorf("%s: %+v", tc.name, r)
		}
	}
}

func TestWithNVMeHoldsOffClose(t *testing.T) {
	o := twoDisks()
	m := &DiskMap{OS: o}
	m.build()
	inFn, release := make(chan struct{}), make(chan struct{})
	go m.WithNVMe(func(d []NVMeDisk) {
		if len(d) != 1 {
			t.Errorf("NVMe %+v", d)
		}
		close(inFn)
		<-release
	})
	<-inFn
	o.disks = o.disks[1:] // the NVMe disk leaves
	done := make(chan struct{})
	go func() {
		m.build()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the handle closed while fn was running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-done
	if !slices.Contains(o.closed, "if:nvme0") {
		t.Fatalf("closed %v", o.closed)
	}
}

func TestDrivesSurviveVanishedDrive(t *testing.T) {
	m := &DiskMap{OS: &fakeOS{}}
	m.slot.at = time.Now() // not due: the map stays as seeded
	m.slot.v = diskResult{drives: []fixedDrive{{`C:\`, "devC"}, {`E:\`, "devE"}}}
	gone := true
	s := &DriveSampler{Map: m, Every: -1, Free: func(path string) (uint64, uint64, error) {
		if path == `devE\` && gone {
			return 0, 0, errors.New("device not ready")
		}
		return 10, 20, nil
	}}
	f := Frame{Win: &Win{}}
	s.Extra(time.Now(), &f)
	waitDrives(s)
	s.Every = time.Hour // from here a read starts only where the test says
	f = Frame{T: 1, Win: &Win{}}
	s.Extra(time.Now(), &f)
	want := []Drive{{Root: `C:\`, Free: 10, Total: 20}, {Root: `E:\`, State: "unavailable: device not ready"}}
	if !slices.Equal(f.Win.Drives, want) {
		t.Fatalf("drives %+v", f.Win.Drives)
	}
	if len(f.Events) != 1 || f.Events[0].Kind != "probe-error" || !strings.Contains(f.Events[0].Text, "device not ready") {
		t.Fatalf("events %+v", f.Events)
	}
	if f.Host.RootFree != 10 || f.Host.RootTotal != 20 {
		t.Fatalf("root space from drive C: %+v", f.Host)
	}
	f = Frame{T: 2, Win: &Win{}}
	s.Extra(time.Now(), &f)
	if len(f.Events) != 0 {
		t.Fatalf("reported twice: %+v", f.Events)
	}
	gone = false
	s.Every = -1
	f = Frame{Win: &Win{}}
	s.Extra(time.Now(), &f)
	waitDrives(s)
	f = Frame{T: 3, Win: &Win{}}
	s.Extra(time.Now(), &f)
	if f.Win.Drives[1] != (Drive{Root: `E:\`, Free: 10, Total: 20}) {
		t.Fatalf("next tick %+v", f.Win.Drives)
	}
	f = Frame{T: 4}
	s.Extra(time.Now(), &f) // no Win: left alone
}

func waitDrives(s *DriveSampler) {
	for _, sl := range s.slots {
		waitIdle(&sl.bgSlot)
	}
}

// A drive whose read hangs costs its own row. Its slot outlives a moment without a disk map, so the drive's return does
// not start a second read, and a sleep during the read is not a stuck drive.
func TestDriveHungOnlyItsRow(t *testing.T) {
	m := &DiskMap{OS: &fakeOS{}}
	m.slot.at = time.Now() // not due: the map stays as seeded
	both := []fixedDrive{{`C:\`, "devC"}, {`E:\`, "devE"}}
	setMap := func(d []fixedDrive) {
		m.slot.mu.Lock()
		m.slot.v = diskResult{drives: d}
		m.slot.mu.Unlock()
	}
	setMap(both)
	release := make(chan struct{})
	var hung atomic.Int32
	s := &DriveSampler{Map: m, Every: -1, Free: func(path string) (uint64, uint64, error) {
		if path == `devC\` {
			hung.Add(1)
			<-release
		}
		return 10, 20, nil
	}}
	tick := func() Frame {
		f := Frame{Win: &Win{}}
		s.Extra(time.Now(), &f)
		if sl := s.slots["devE"]; sl != nil {
			waitIdle(&sl.bgSlot)
		}
		return f
	}
	good := Drive{Root: `E:\`, Free: 10, Total: 20}
	tick()
	f := tick()
	if !slices.Equal(f.Win.Drives, []Drive{{Root: `C:\`, State: "pending"}, good}) || f.Host.RootTotal != 0 || len(f.Events) != 0 {
		t.Fatalf("waiting: %+v %+v %+v", f.Win.Drives, f.Host, f.Events)
	}
	backdate(&s.slots["devC"].bgSlot, freeStale+time.Second)
	s.Resume()
	if f = tick(); f.Win.Drives[0].State != "pending" || len(f.Events) != 0 {
		t.Fatalf("after a sleep: %+v %+v", f.Win.Drives, f.Events)
	}
	s.slots["devC"].resumed = time.Time{}
	f = tick()
	if !strings.HasPrefix(f.Win.Drives[0].State, "stuck since ") || f.Win.Drives[1] != good || len(f.Events) != 1 || f.Events[0].Kind != "probe-stuck" {
		t.Fatalf("stuck: %+v %+v", f.Win.Drives, f.Events)
	}
	if f = tick(); len(f.Events) != 0 {
		t.Fatalf("reported twice: %+v", f.Events)
	}
	setMap(nil)
	tick()
	setMap(both)
	tick()
	if n := hung.Load(); n != 1 || len(s.slots) != 2 {
		t.Fatalf("%d reads of the hung drive, %d slots", n, len(s.slots))
	}
	setMap(nil)
	close(release)
	waitDrives(s)
	if tick(); len(s.slots) != 0 {
		t.Fatalf("slots of drives that left: %v", s.slots)
	}
}

// A read that fails only after the stale limit still says why, and the failure that repeats is reported once.
func TestDriveSlowFailureReported(t *testing.T) {
	m := &DiskMap{OS: &fakeOS{}}
	m.slot.at = time.Now()
	m.slot.v = diskResult{drives: []fixedDrive{{`E:\`, "devE"}}}
	gate := make(chan struct{})
	s := &DriveSampler{Map: m, Every: -1, Free: func(string) (uint64, uint64, error) {
		<-gate
		return 0, 0, errors.New("bad sector")
	}}
	var events []Event
	tick := func() string {
		f := Frame{Win: &Win{}}
		s.Extra(time.Now(), &f)
		events = append(events, f.Events...)
		return f.Win.Drives[0].State
	}
	for range 3 {
		tick() // starts a read
		sl := &s.slots["devE"].bgSlot
		backdate(sl, freeStale+time.Second)
		if st := tick(); !strings.HasPrefix(st, "stuck since ") {
			t.Fatalf("state %q", st)
		}
		gate <- struct{}{}
		waitIdle(sl)
		if st := tick(); st != "unavailable: bad sector" {
			t.Fatalf("state %q", st)
		}
		gate <- struct{}{}
		waitIdle(sl)
	}
	if len(events) != 2 || events[0].Kind != "probe-stuck" || events[1].Kind != "probe-error" {
		t.Fatalf("events %+v", events)
	}
}

func TestDriveSamplerReportsMapError(t *testing.T) {
	m := &DiskMap{OS: &fakeOS{}}
	m.slot.at = time.Now()
	m.slot.v = diskResult{drives: []fixedDrive{}, err: "disks: nope"}
	s := &DriveSampler{Map: m, Free: func(string) (uint64, uint64, error) { return 0, 0, nil }}
	for i, want := range []int{1, 0} {
		f := Frame{T: int64(i), Win: &Win{}}
		s.Extra(time.Now(), &f)
		if len(f.Events) != want {
			t.Fatalf("tick %d events %+v", i, f.Events)
		}
	}
}

func TestDiskMapOffTick(t *testing.T) {
	o := twoDisks()
	o.block = make(chan struct{})
	m := &DiskMap{OS: o}
	s := &DriveSampler{Map: m, Free: func(string) (uint64, uint64, error) { return 1, 2, nil }}
	done := make(chan struct{})
	go func() {
		f := Frame{Win: &Win{}}
		s.Extra(time.Now(), &f)
		if len(f.Win.Drives) != 0 {
			t.Errorf("drives before the first map: %+v", f.Win.Drives)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Extra blocked on the disk-map run")
	}
	close(o.block)
	deadline := time.Now().Add(5 * time.Second)
	for m.drives() == nil {
		if time.Now().After(deadline) {
			t.Fatal("the map never finished")
		}
		time.Sleep(time.Millisecond)
	}
	f := Frame{Win: &Win{}}
	s.Extra(time.Now(), &f)
	if len(f.Win.Drives) != 2 {
		t.Fatalf("drives %+v", f.Win.Drives)
	}
}

func TestParseExtents(t *testing.T) {
	b := make([]byte, 8+2*24)
	b[0] = 2      // NumberOfDiskExtents
	b[8] = 3      // first DiskNumber
	b[8+24] = 200 // second
	got, err := parseExtents(b)
	if err != nil || !slices.Equal(got, []int{3, 200}) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := parseExtents(b[:8+24]); err == nil {
		t.Fatal("truncated list accepted")
	}
	if _, err := parseExtents(b[:4]); err == nil {
		t.Fatal("short header accepted")
	}
}
