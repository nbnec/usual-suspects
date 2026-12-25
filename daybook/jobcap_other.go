//go:build !windows

package main

import "io"

// applyLimits is a no-op off Windows: Linux's limits come from its systemd unit, and its health.json gains no field;
// no job, so no setRate and no cap controller.
func applyLimits(Config) (string, func(uint32) error, error) { return "", nil, nil }

// openLog is a no-op off Windows: stderr goes to the journal.
func openLog(Config) (io.Closer, error) { return nil, nil }
