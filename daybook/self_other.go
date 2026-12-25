//go:build !linux && !windows

package main

import "errors"

func readSelfStat() ([]byte, error) { return nil, errors.New("self stat: linux only") }
