package sample

import (
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const verCacheMax = 4096

// VerCache looks up an executable's FileDescription and CompanyName. It is for the request path only: the first
// lookup of a file reads it from disk. Safe for concurrent use; failures are cached too, so a missing or unreadable
// file costs one attempt. The cache resets at verCacheMax entries. No signature check (cost).
type VerCache struct {
	mu   sync.Mutex
	m    map[string][2]string
	read func(exe string) (desc, company string) // test seam; nil: readVersion
}

// Lookup returns "" for a field the file does not have.
func (c *VerCache) Lookup(exe string) (desc, company string) {
	if exe == "" {
		return "", ""
	}
	c.mu.Lock()
	v, ok := c.m[exe]
	c.mu.Unlock()
	if ok {
		return v[0], v[1]
	}
	read := c.read
	if read == nil {
		read = readVersion
	}
	desc, company = read(exe) // outside the lock: a slow disk must not stall other lookups
	c.mu.Lock()
	if c.m == nil || len(c.m) >= verCacheMax {
		c.m = map[string][2]string{}
	}
	c.m[exe] = [2]string{desc, company}
	c.mu.Unlock()
	return desc, company
}

func readVersion(exe string) (desc, company string) {
	size, err := windows.GetFileVersionInfoSize(exe, nil)
	if err != nil || size == 0 {
		return "", ""
	}
	buf := make([]byte, size)
	if windows.GetFileVersionInfo(exe, 0, size, unsafe.Pointer(&buf[0])) != nil {
		return "", ""
	}
	lang := "040904B0"
	var tr unsafe.Pointer
	var n uint32
	if windows.VerQueryValue(unsafe.Pointer(&buf[0]), `\VarFileInfo\Translation`, unsafe.Pointer(&tr), &n) == nil && n >= 4 {
		t := (*[2]uint16)(tr)
		lang = fmt.Sprintf("%04X%04X", t[0], t[1])
	}
	str := func(name string) string {
		var p unsafe.Pointer
		var n uint32
		if windows.VerQueryValue(unsafe.Pointer(&buf[0]), `\StringFileInfo\`+lang+`\`+name, unsafe.Pointer(&p), &n) != nil || n == 0 {
			return ""
		}
		return windows.UTF16ToString(unsafe.Slice((*uint16)(p), n))
	}
	return str("FileDescription"), str("CompanyName")
}
