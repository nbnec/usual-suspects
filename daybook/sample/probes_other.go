//go:build !linux

package sample

import (
	"context"
	"errors"
	"time"
)

func Ping(context.Context, string, time.Duration) (float64, error) {
	return 0, errors.New("ping: unsupported on this OS")
}
