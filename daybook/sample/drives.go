package sample

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	diskMapEvery = 60 * time.Second
	diskMapStale = 3 * diskMapEvery
)

const (
	removalExpectNoRemoval = 1 // CM_REMOVAL_POLICY_EXPECT_NO_REMOVAL

	// STORAGE_BUS_TYPE
	busSCSI = 1
	busATA  = 3
	busUSB  = 7
	busRAID = 8
	busSAS  = 10
	busSATA = 11
	busNVMe = 17

	globalRoot = `\\?\GLOBALROOT` // prefix that turns a \Device name into a path Win32 accepts
)

// diskDev is one disk as PnP describes it; nothing here needs the disk opened.
type diskDev struct {
	ID, Model, Enum string
	Policy          uint32   // 0: the property could not be read
	Local           bool     // DEVPKEY_Device_InLocalMachineContainer; false also when it could not be read
	Ancestors       []string // enumerators from the parent up to HTREE; nil: the walk failed
}

// internal is the classification made before any open. The enumerator alone proves little: a UASP disk appears under
// SCSI, like the internal NVMe, so a disk also needs the machine's own container and no USB device above it. A failed
// read leaves a field zero, which fails the test.
func (d diskDev) internal() bool {
	return d.Policy == removalExpectNoRemoval && d.Enum != "" && d.Local && len(d.Ancestors) > 0 &&
		!usbEnum(d.Enum) && !slices.ContainsFunc(d.Ancestors, usbEnum)
}

// usbEnum: USB, USB4, USBSTOR and UASPSTOR.
func usbEnum(e string) bool {
	u := strings.ToUpper(e)
	return strings.HasPrefix(u, "USB") || u == "UASPSTOR"
}

// ancestorEnums walks parent links up from dev and returns each ancestor's enumerator. parent's ok is false at a node
// with no parent. A walk must end at HTREE, the tree root: one that stops short lost a devnode and proves nothing.
func ancestorEnums(dev uint32, parent func(uint32) (uint32, bool, error), id func(uint32) (string, error)) ([]string, error) {
	var out []string
	for range 64 {
		p, ok, err := parent(dev)
		if err != nil {
			return nil, err
		}
		if !ok {
			if len(out) == 0 || out[len(out)-1] != "HTREE" {
				return nil, errors.New("device tree: walk stopped short of the root")
			}
			return out, nil
		}
		s, err := id(p)
		if err != nil {
			return nil, err
		}
		enum, _, _ := strings.Cut(s, `\`)
		out = append(out, strings.ToUpper(enum))
		dev = p
	}
	return nil, errors.New("device tree: too deep")
}

// internalBus allows only buses known to be inside the machine, so a bus that cannot be determined (0) excludes the
// disk, and so does a virtual disk (VHD, Storage Spaces), which may sit on a USB disk.
func internalBus(b uint32) bool {
	switch b {
	case busSCSI, busATA, busRAID, busSAS, busSATA, busNVMe:
		return true
	}
	return false
}

// letterDev is a drive letter and the device its symbolic link names.
type letterDev struct{ Root, Device string }

// fixedDrive is an included drive. Dev is the proven volume device: later calls go through it, so a letter reassigned
// between two map runs does not redirect a poll. A HarddiskVolumeN number reused inside that 60 s window would still
// reach the other volume until the next run.
type fixedDrive struct{ Root, Dev string }

// diskOS is the system surface of a disk-map run. Only Open and the calls on its handles touch a device; the rest is
// PnP properties and object-namespace reads.
type diskOS interface {
	Disks() ([]diskDev, error)
	Interface(id string) (string, error) // the disk's device interface path
	Open(path string) (uintptr, error)   // access 0
	Close(h uintptr)
	Number(h uintptr) (int, error)
	Bus(h uintptr) (uint32, error)
	Relations(id string) ([]string, error) // volume instance IDs of an internal disk
	Volumes() (map[string]string, error)   // upper-case volume instance ID -> \Device name
	Letters() ([]letterDev, error)
	Fixed(path string) bool
	Extents(h uintptr) ([]int, error) // disk numbers
}

// NVMeDisk is an internal NVMe disk. h is a windows.Handle, kept as uintptr so this file's fail-closed logic also runs
// in the Linux gate. The map owns it; it is valid only inside WithNVMe's fn.
type NVMeDisk struct {
	Index int
	Model string
	h     uintptr
}

type diskResult struct {
	drives []fixedDrive // nil until the first run ends
	err    string
}

// DiskMap decides which drives may be polled: skip USB and removable, fail closed (any error excludes the drive).
// Built in its own slot, never on the tick.
type DiskMap struct {
	OS   diskOS
	slot bgSlot[diskResult]
	held map[string]NVMeDisk // by instance ID; the build goroutine only

	mu   sync.RWMutex // a kept handle closes under the write lock, so it never closes under a running fn
	nvme []NVMeDisk
}

// WithNVMe runs fn on the internal NVMe disks of the last run. Their handles are valid only inside fn: a value used
// later could be an unrelated reused handle.
func (m *DiskMap) WithNVMe(fn func([]NVMeDisk)) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	fn(m.nvme)
}

// current is the last result, or none once the last completed run is too old: a hung run must not extend a stale proof.
// The monotonic clock counts sleep on Windows, so the first tick after a sleep finds an old result and the run it just
// kicked: no drives yet, but no failure either, until that run has had a period to end.
func (m *DiskMap) current(now time.Time) diskResult {
	r, ended := m.slot.latestAt()
	if !ended.IsZero() && now.Sub(ended) > diskMapStale {
		if at, running := m.slot.inFlight(); running && now.Sub(at) < diskMapEvery {
			return diskResult{}
		}
		return diskResult{err: "no disk-map run completed in 3 min, so no drive is polled"}
	}
	return r
}

func (m *DiskMap) drives() []fixedDrive { return m.current(time.Now()).drives }

// ProvenExe says whether exe may be opened: a plain X:\ path on a drive of the last run. A USB disk must never be opened,
// and opening a UNC path authenticates outbound as the machine.
func (m *DiskMap) ProvenExe(exe string) bool { return onDrives(exe, m.drives()) }

func onDrives(exe string, drives []fixedDrive) bool {
	if len(exe) < 4 || exe[1] != ':' || exe[2] != '\\' {
		return false
	}
	return slices.ContainsFunc(drives, func(d fixedDrive) bool { return strings.EqualFold(d.Root, exe[:3]) })
}

func (m *DiskMap) build() diskResult {
	var errs []string
	fail := func(what string, err error) { errs = append(errs, what+": "+err.Error()) }
	disks, err := m.OS.Disks()
	if err != nil {
		fail("disks", err)
	}
	internal, onInternal := m.proveDisks(disks, fail) // on a failed enumeration: nothing, and every kept handle closes
	drives := []fixedDrive{}
	if len(onInternal) > 0 {
		drives = m.proveVolumes(internal, onInternal, fail)
	}
	return diskResult{drives: drives, err: strings.Join(errs, "; ")}
}

// proveDisks opens internal disks only. It returns their numbers and their volumes' instance IDs (upper case).
func (m *DiskMap) proveDisks(disks []diskDev, fail func(string, error)) (map[int]bool, map[string]bool) {
	internal, volumes := map[int]bool{}, map[string]bool{}
	keep := map[string]NVMeDisk{}
	for _, d := range disks {
		if !d.internal() {
			continue
		}
		num, bus, h, err := m.diskFacts(d)
		if err != nil {
			fail(d.Model, err)
			continue
		}
		if !internalBus(bus) {
			m.closeNew(d.ID, h)
			continue
		}
		if bus == busNVMe {
			keep[d.ID] = NVMeDisk{Index: num, Model: d.Model, h: h}
		} else {
			m.closeNew(d.ID, h)
		}
		rel, err := m.OS.Relations(d.ID)
		if err != nil {
			fail(d.Model, err)
			continue
		}
		internal[num] = true
		for _, v := range rel {
			volumes[strings.ToUpper(v)] = true
		}
	}
	list := make([]NVMeDisk, 0, len(keep))
	for _, d := range keep {
		list = append(list, d)
	}
	slices.SortFunc(list, func(a, b NVMeDisk) int { return a.Index - b.Index })
	m.mu.Lock()
	m.nvme = list
	for id, d := range m.held {
		if _, ok := keep[id]; !ok {
			m.OS.Close(d.h)
		}
	}
	m.mu.Unlock()
	m.held = keep
	return internal, volumes
}

// closeNew closes a handle this run opened. A kept handle stays open here: fn may be using it, so it closes with the
// list that names it, under the write lock.
func (m *DiskMap) closeNew(id string, h uintptr) {
	if _, kept := m.held[id]; !kept {
		m.OS.Close(h)
	}
}

// diskFacts reads the number and the bus through a kept handle or a new one. On success the caller owns h.
func (m *DiskMap) diskFacts(d diskDev) (num int, bus uint32, h uintptr, err error) {
	if k, ok := m.held[d.ID]; ok {
		h = k.h
	} else {
		path, err := m.OS.Interface(d.ID)
		if err != nil {
			return 0, 0, 0, err
		}
		if h, err = m.OS.Open(path); err != nil {
			return 0, 0, 0, err
		}
	}
	if num, err = m.OS.Number(h); err == nil {
		bus, err = m.OS.Bus(h)
	}
	if err != nil {
		m.closeNew(d.ID, h)
		return 0, 0, 0, err
	}
	return num, bus, h, nil
}

// proveVolumes maps letters to volumes without touching a volume, by the device name the PnP volume devnode reports.
// A letter not proven to be on an internal disk gets no further call at all. A proven volume device is opened only to
// check that every extent is internal. GetDriveType may open the root, so it comes last, after that proof.
func (m *DiskMap) proveVolumes(internal map[int]bool, onInternal map[string]bool, fail func(string, error)) []fixedDrive {
	drives := []fixedDrive{}
	vols, err := m.OS.Volumes()
	if err != nil {
		fail("volumes", err)
		return drives
	}
	proven := map[string]bool{}
	for id, dev := range vols {
		if onInternal[strings.ToUpper(id)] {
			proven[dev] = true
		}
	}
	letters, err := m.OS.Letters()
	if err != nil {
		fail("letters", err)
		return drives
	}
	for _, l := range letters {
		if !proven[l.Device] {
			continue
		}
		dev := globalRoot + l.Device
		h, err := m.OS.Open(dev)
		if err != nil {
			fail(l.Root, err)
			continue
		}
		ext, err := m.OS.Extents(h)
		m.OS.Close(h)
		if err != nil {
			fail(l.Root, err)
			continue
		}
		ok := len(ext) > 0
		for _, n := range ext {
			ok = ok && internal[n]
		}
		if ok && m.OS.Fixed(dev+`\`) {
			drives = append(drives, fixedDrive{l.Root, dev})
		}
	}
	return drives
}

// parseExtents reads VOLUME_DISK_EXTENTS: a count, padding, then 24-byte entries starting with the disk number.
func parseExtents(b []byte) ([]int, error) {
	if len(b) < 8 {
		return nil, errors.New("volume extents: truncated")
	}
	n := int(binary.LittleEndian.Uint32(b))
	if n < 0 || n > (len(b)-8)/24 {
		return nil, errors.New("volume extents: truncated")
	}
	out := make([]int, n)
	for i := range out {
		out[i] = int(binary.LittleEndian.Uint32(b[8+24*i:]))
	}
	return out, nil
}

// DriveSampler fills Win.Drives, and the host's root space from drive C:. Tick goroutine only: it kicks the map and one
// free-space read per included drive, each in its own slot, so a hung drive costs only its own row.
type DriveSampler struct {
	Map   *DiskMap
	Free  func(path string) (free, total uint64, err error) // nil: statFree
	Every time.Duration                                     // 0: freeEvery
	msg   string
	slots map[string]*driveSlot // by device
}

type driveSlot struct {
	bgSlot[freeRead]
	noted bool // this stuck episode has its event; a good read ends the episode
}

type freeRead struct {
	free, total uint64
	err         error
}

const (
	freeEvery = 5 * time.Second
	freeStale = 30 * time.Second // an older reading is not shown, and a read in progress this long is stuck
)

// Resume tells the sampler that the machine woke from a sleep.
func (s *DriveSampler) Resume() {
	for _, sl := range s.slots {
		sl.resume()
	}
}

func (s *DriveSampler) Extra(now time.Time, f *Frame) {
	if f.Win == nil {
		return
	}
	s.Map.slot.kick(diskMapEvery, s.Map.build)
	r := s.Map.current(now)
	free := s.Free
	if free == nil {
		free = statFree
	}
	if s.slots == nil {
		s.slots = map[string]*driveSlot{}
	}
	msg := r.err
	f.Win.Drives = make([]Drive, 0, len(r.drives))
	seen := map[string]bool{}
	for _, d := range r.drives {
		seen[d.Dev] = true
		sl := s.slots[d.Dev]
		if sl == nil {
			sl = &driveSlot{}
			s.slots[d.Dev] = sl
		}
		sl.kick(cmp.Or(s.Every, freeEvery), func() (v freeRead) {
			v.free, v.total, v.err = free(d.Dev + `\`)
			return v
		})
		row := Drive{Root: d.Root}
		v, ok := sl.fresh(freeStale)
		last := sl.latest() // an error counts however long its read took
		since, stuck := sl.stuck(freeStale)
		switch {
		case stuck:
			row.State = fmt.Sprintf("stuck since %d", since.Unix())
			if !sl.noted {
				f.Events = append(f.Events, Event{T: f.T, Kind: "probe-stuck", Text: "drive " + d.Root + " " + row.State})
			}
		case last.err != nil:
			row.State = "unavailable: " + last.err.Error()
		case !ok:
			row.State = "pending"
		default:
			row.Free, row.Total = v.free, v.total
			if strings.EqualFold(d.Root, `C:\`) {
				f.Host.RootFree, f.Host.RootTotal = v.free, v.total
			}
		}
		if last.err != nil { // also while the next read is stuck: the same error again is not news
			msg = strings.TrimPrefix(msg+"; "+d.Root+" "+last.err.Error(), "; ")
		}
		sl.noted = stuck || sl.noted && (!ok || v.err != nil)
		f.Win.Drives = append(f.Win.Drives, row)
	}
	for dev, sl := range s.slots { // the map is also empty for a moment after a sleep: a hung read keeps its slot
		if _, running := sl.inFlight(); !seen[dev] && !running {
			delete(s.slots, dev)
		}
	}
	if msg != "" && msg != s.msg { // once per distinct error
		f.Events = append(f.Events, Event{T: f.T, Kind: "probe-error", Text: "drives: " + msg})
	}
	s.msg = msg
}
