package sample

import (
	"encoding/binary"
	"errors"

	"golang.org/x/sys/windows"
)

const (
	ioctlBatteryQueryTag    = 0x294040
	ioctlBatteryQueryInfo   = 0x294044
	ioctlBatteryQueryStatus = 0x29404C

	storageDeviceTemperatureProperty = 52

	batteryLevelInformation = 0 // BATTERY_QUERY_INFORMATION_LEVEL
	batteryLevelTemperature = 2

	batteryQueryInfoSize  = 12 // BATTERY_QUERY_INFORMATION
	batteryWaitStatusSize = 20 // BATTERY_WAIT_STATUS: BatteryTag, then Timeout 0, so it returns at once
	diskTempBufSize       = 512
)

// GUID_DEVICE_BATTERY
var guidDeviceBattery = windows.GUID{Data1: 0x72631E54, Data2: 0x78A4, Data3: 0x11D0, Data4: [8]byte{0xBC, 0xF7, 0x00, 0xAA, 0x00, 0xB7, 0xB3, 0x2A}}

// NewTempSampler reads temperatures through the disk map's kept NVMe handles, and the battery.
func NewTempSampler(m *DiskMap) *TempSampler {
	return &TempSampler{NVMe: m.WithNVMe, DiskQuery: queryDiskTemp, Battery: openBattery}
}

// unsupportedErr names the two ways a driver says it has no such feature.
func unsupportedErr(err error) error {
	if errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		return errUnsupported
	}
	return err
}

func queryDiskTemp(h uintptr) ([]byte, error) {
	var in [12]byte // STORAGE_PROPERTY_QUERY, PropertyStandardQuery
	binary.LittleEndian.PutUint32(in[:], storageDeviceTemperatureProperty)
	out := make([]byte, diskTempBufSize)
	var n uint32
	err := windows.DeviceIoControl(windows.Handle(h), ioctlStorageQueryProperty, &in[0], uint32(len(in)), &out[0], uint32(len(out)), &n, nil)
	if err != nil {
		return nil, unsupportedErr(err)
	}
	return out[:n], nil
}

type winBattery struct{ h windows.Handle }

// openBattery opens the first battery. GENERIC_READ, unlike the disk handles: access 0 gets "Access is denied" on the tag
// query.
func openBattery() (batteryDev, error) {
	list, err := windows.CM_Get_Device_Interface_List("", &guidDeviceBattery, windows.CM_GET_DEVICE_INTERFACE_LIST_PRESENT)
	if errors.Is(err, windows.ERROR_NO_SUCH_DEVICE_INTERFACE) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p, err := windows.UTF16PtrFromString(list[0])
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, err
	}
	return winBattery{h}, nil
}

func (b winBattery) Close() { windows.CloseHandle(b.h) }

func (b winBattery) Tag() (uint32, error) {
	var in, out [4]byte // in: wait 0, so it returns at once
	var n uint32
	if err := windows.DeviceIoControl(b.h, ioctlBatteryQueryTag, &in[0], 4, &out[0], 4, &n, nil); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(out[:]), nil
}

func (b winBattery) query(tag, level uint32, size int) ([]byte, error) {
	var in [batteryQueryInfoSize]byte
	binary.LittleEndian.PutUint32(in[:], tag)
	binary.LittleEndian.PutUint32(in[4:], level)
	out := make([]byte, size)
	var n uint32
	err := windows.DeviceIoControl(b.h, ioctlBatteryQueryInfo, &in[0], uint32(len(in)), &out[0], uint32(size), &n, nil)
	if err != nil {
		return nil, err
	}
	return out[:n], nil
}

func (b winBattery) Info(tag uint32) ([]byte, error) {
	return b.query(tag, batteryLevelInformation, batteryInfoSize)
}

func (b winBattery) Temperature(tag uint32) ([]byte, error) {
	out, err := b.query(tag, batteryLevelTemperature, 4)
	return out, unsupportedErr(err)
}

func (b winBattery) Status(tag uint32) ([]byte, error) {
	var in [batteryWaitStatusSize]byte
	binary.LittleEndian.PutUint32(in[:], tag)
	out := make([]byte, batteryStatusSize)
	var n uint32
	err := windows.DeviceIoControl(b.h, ioctlBatteryQueryStatus, &in[0], uint32(len(in)), &out[0], uint32(len(out)), &n, nil)
	if err != nil {
		return nil, err
	}
	return out[:n], nil
}
