//go:build linux

package sample

import "syscall"

// statFree reports space available to unprivileged users and total size.
func statFree(path string) (free, total uint64, err error) {
	var s syscall.Statfs_t
	if err = syscall.Statfs(path, &s); err != nil {
		return 0, 0, err
	}
	bs := uint64(s.Bsize)
	return s.Bavail * bs, s.Blocks * bs, nil
}
