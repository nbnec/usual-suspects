//go:build !linux && !windows

package sample

import "errors"

func statFree(path string) (free, total uint64, err error) {
	return 0, 0, errors.New("statFree: linux only")
}
