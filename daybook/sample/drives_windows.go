package sample

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	ioctlStorageGetDeviceNumber = 0x2D1080
	ioctlStorageQueryProperty   = 0x2D1400
	ioctlVolumeDiskExtents      = 0x560000 // IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS
	storageDescriptorBus        = 28       // STORAGE_DEVICE_DESCRIPTOR.BusType
	cmFilterRemovalRelations    = 0x8      // CM_GETIDLIST_FILTER_REMOVALRELATIONS
)

var (
	guidDevInterfaceDisk   = windows.GUID{Data1: 0x53F56307, Data2: 0xB6BF, Data3: 0x11D0, Data4: [8]byte{0x94, 0xF2, 0x00, 0xA0, 0xC9, 0x1E, 0xFB, 0x8B}}
	guidDevInterfaceVolume = windows.GUID{Data1: 0x53F5630D, Data2: 0xB6BF, Data3: 0x11D0, Data4: [8]byte{0x94, 0xF2, 0x00, 0xA0, 0xC9, 0x1E, 0xFB, 0x8B}}

	// DEVPKEY_Device_InLocalMachineContainer
	devpkeyInLocalMachine = windows.DEVPROPKEY{FmtID: windows.DEVPROPGUID{Data1: 0x8C7ED206, Data2: 0x3F8A, Data3: 0x4827, Data4: [8]byte{0xB3, 0xAB, 0xAE, 0x9E, 0x1F, 0xAE, 0xFC, 0x6C}}, PID: 4}

	cfgmgr32               = windows.NewLazySystemDLL("cfgmgr32.dll")
	procCMDeviceIDListSize = cfgmgr32.NewProc("CM_Get_Device_ID_List_SizeW")
	procCMDeviceIDList     = cfgmgr32.NewProc("CM_Get_Device_ID_ListW")
	procCMGetParent        = cfgmgr32.NewProc("CM_Get_Parent")
	procCMGetDeviceID      = cfgmgr32.NewProc("CM_Get_Device_IDW")
	procCMGetDevNodeProp   = cfgmgr32.NewProc("CM_Get_DevNode_PropertyW")
)

// NewDiskMap is the production map.
func NewDiskMap() *DiskMap { return &DiskMap{OS: winDiskOS{}} }

type winDiskOS struct{}

// eachDevice walks the present devices with an interface of class guid. Only PnP properties are read.
func eachDevice(guid *windows.GUID, fn func(set windows.DevInfo, d *windows.DevInfoData, id string)) error {
	set, err := windows.SetupDiGetClassDevsEx(guid, "", 0, windows.DIGCF_PRESENT|windows.DIGCF_DEVICEINTERFACE, 0, "")
	if err != nil {
		return err
	}
	defer set.Close()
	for i := 0; ; i++ {
		d, err := set.EnumDeviceInfo(i)
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			return nil
		}
		if err != nil {
			return err
		}
		if id, err := set.DeviceInstanceID(d); err == nil { // no ID: unprovable, so left out
			fn(set, d, id)
		}
	}
}

func (winDiskOS) Disks() ([]diskDev, error) {
	var out []diskDev
	err := eachDevice(&guidDevInterfaceDisk, func(set windows.DevInfo, d *windows.DevInfoData, id string) {
		// A property that fails or has an unexpected type stays zero, which internal() rejects.
		model, _ := set.DeviceRegistryProperty(d, windows.SPDRP_FRIENDLYNAME)
		enum, _ := set.DeviceRegistryProperty(d, windows.SPDRP_ENUMERATOR_NAME)
		policy, _ := set.DeviceRegistryProperty(d, windows.SPDRP_REMOVAL_POLICY)
		row := diskDev{ID: id}
		row.Model, _ = model.(string)
		row.Enum, _ = enum.(string)
		row.Policy, _ = policy.(uint32)
		row.Local = inLocalMachine(d.DevInst)
		row.Ancestors, _ = ancestorEnums(uint32(d.DevInst), cmParent, cmDeviceID) // nil on failure: not internal
		out = append(out, row)
	})
	return out, err
}

// inLocalMachine reads the boolean x/sys's SetupDiGetDeviceProperty cannot decode. Any failure is false.
func inLocalMachine(d windows.DEVINST) bool {
	if procCMGetDevNodeProp.Find() != nil {
		return false
	}
	var typ windows.DEVPROPTYPE
	var val byte
	size := uint32(1)
	r, _, _ := procCMGetDevNodeProp.Call(uintptr(d), uintptr(unsafe.Pointer(&devpkeyInLocalMachine)), uintptr(unsafe.Pointer(&typ)),
		uintptr(unsafe.Pointer(&val)), uintptr(unsafe.Pointer(&size)), 0)
	return r == 0 && typ == windows.DEVPROP_TYPE_BOOLEAN && size == 1 && val != 0
}

// cmParent's ok is false only at a node with no parent; ancestorEnums checks that this was the tree root.
func cmParent(d uint32) (uint32, bool, error) {
	if err := procCMGetParent.Find(); err != nil {
		return 0, false, err
	}
	var p uint32
	r, _, _ := procCMGetParent.Call(uintptr(unsafe.Pointer(&p)), uintptr(d), 0)
	switch windows.CONFIGRET(r) {
	case windows.CR_SUCCESS:
		return p, true, nil
	case windows.CR_NO_SUCH_DEVNODE:
		return 0, false, nil
	}
	return 0, false, windows.CONFIGRET(r)
}

func cmDeviceID(d uint32) (string, error) {
	if err := procCMGetDeviceID.Find(); err != nil {
		return "", err
	}
	b := make([]uint16, 512)
	if r, _, _ := procCMGetDeviceID.Call(uintptr(d), uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0); r != 0 {
		return "", windows.CONFIGRET(r)
	}
	return windows.UTF16ToString(b), nil
}

func (winDiskOS) Interface(id string) (string, error) {
	list, err := windows.CM_Get_Device_Interface_List(id, &guidDevInterfaceDisk, windows.CM_GET_DEVICE_INTERFACE_LIST_PRESENT)
	if err != nil {
		return "", err
	}
	if len(list) != 1 {
		return "", fmt.Errorf("%d disk interfaces", len(list))
	}
	return list[0], nil
}

func (winDiskOS) Open(path string) (uintptr, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	return uintptr(h), err
}

func (winDiskOS) Close(h uintptr) { windows.CloseHandle(windows.Handle(h)) }

func (winDiskOS) Number(h uintptr) (int, error) {
	var b [12]byte // STORAGE_DEVICE_NUMBER
	var n uint32
	if err := windows.DeviceIoControl(windows.Handle(h), ioctlStorageGetDeviceNumber, nil, 0, &b[0], uint32(len(b)), &n, nil); err != nil {
		return 0, err
	}
	num := binary.LittleEndian.Uint32(b[4:])
	if n < 12 || num == ^uint32(0) {
		return 0, errors.New("no device number")
	}
	return int(num), nil
}

func (winDiskOS) Bus(h uintptr) (uint32, error) {
	var in [12]byte // STORAGE_PROPERTY_QUERY: StorageDeviceProperty, PropertyStandardQuery, both 0
	var out [64]byte
	var n uint32
	err := windows.DeviceIoControl(windows.Handle(h), ioctlStorageQueryProperty, &in[0], uint32(len(in)), &out[0], uint32(len(out)), &n, nil)
	if err != nil {
		return 0, err
	}
	if n < storageDescriptorBus+4 {
		return 0, errors.New("device descriptor: truncated")
	}
	return binary.LittleEndian.Uint32(out[storageDescriptorBus:]), nil
}

func (winDiskOS) Relations(id string) ([]string, error) {
	p, err := windows.UTF16PtrFromString(id)
	if err != nil {
		return nil, err
	}
	if err := procCMDeviceIDListSize.Find(); err != nil {
		return nil, err
	}
	var size uint32
	if r, _, _ := procCMDeviceIDListSize.Call(uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(p)), cmFilterRemovalRelations); r != 0 {
		return nil, windows.CONFIGRET(r)
	}
	buf := make([]uint16, size+1)
	if r, _, _ := procCMDeviceIDList.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&buf[0])), uintptr(size), cmFilterRemovalRelations); r != 0 {
		return nil, windows.CONFIGRET(r)
	}
	return multiString(buf), nil
}

// multiString splits a double-NUL-terminated list.
func multiString(b []uint16) []string {
	var out []string
	for len(b) > 0 && b[0] != 0 {
		end := 0
		for end < len(b) && b[end] != 0 {
			end++
		}
		out = append(out, windows.UTF16ToString(b[:end]))
		b = b[min(end+1, len(b)):]
	}
	return out
}

func (winDiskOS) Volumes() (map[string]string, error) {
	out := map[string]string{}
	err := eachDevice(&guidDevInterfaceVolume, func(set windows.DevInfo, d *windows.DevInfoData, id string) {
		dev, _ := set.DeviceRegistryProperty(d, windows.SPDRP_PHYSICAL_DEVICE_OBJECT_NAME)
		if s, ok := dev.(string); ok {
			out[strings.ToUpper(id)] = s
		}
	})
	return out, err
}

func (winDiskOS) Letters() ([]letterDev, error) {
	var b [128]uint16
	n, err := windows.GetLogicalDriveStrings(uint32(len(b)), &b[0])
	if err != nil {
		return nil, err
	}
	if int(n) > len(b) {
		return nil, errors.New("logical drive list: too long")
	}
	var out []letterDev
	for _, root := range multiString(b[:n]) {
		name, err := windows.UTF16PtrFromString(strings.TrimSuffix(root, `\`))
		if err != nil {
			continue
		}
		var t [512]uint16
		if _, err := windows.QueryDosDevice(name, &t[0], uint32(len(t))); err == nil { // a failure leaves the letter out
			out = append(out, letterDev{root, windows.UTF16ToString(t[:])})
		}
	}
	return out, nil
}

func (winDiskOS) Fixed(path string) bool {
	p, err := windows.UTF16PtrFromString(path)
	return err == nil && windows.GetDriveType(p) == windows.DRIVE_FIXED
}

func (winDiskOS) Extents(h uintptr) ([]int, error) {
	var b [8 + 24*32]byte // a volume over more extents fails with ERROR_MORE_DATA, so it is excluded
	var n uint32
	if err := windows.DeviceIoControl(windows.Handle(h), ioctlVolumeDiskExtents, nil, 0, &b[0], uint32(len(b)), &n, nil); err != nil {
		return nil, err
	}
	return parseExtents(b[:n])
}
