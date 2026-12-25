package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const healthEvery = 10 // seconds between health.json writes

// health is <DataDir>/health.json: a one-look summary for troubleshooting on Linux.
type health struct {
	T            int64             `json:"t"`
	Seq          uint64            `json:"seq"`
	StoreDropped uint64            `json:"storeDropped"`
	Paused       bool              `json:"paused"`
	MountState   string            `json:"mountState"`
	Media        map[string]string `json:"media"`
	SelfCPU      float64           `json:"selfCpu"`
	SelfRSS      uint64            `json:"selfRss"`
	MemCommit    uint64            `json:"mem_commit,omitzero"` // Windows only
	Limits       string            `json:"limits,omitempty"`    // Windows: Job Object state; empty on Linux
}

// offerHealth hands h to the writer without blocking the tick; while the writer is busy, h is dropped.
func offerHealth(ch chan<- health, h health) {
	select {
	case ch <- h:
	default:
	}
}

// writeHealth writes each record to path atomically until ch is closed. An error is logged once until it changes.
func writeHealth(path string, ch <-chan health) {
	var last string
	for h := range ch {
		msg := ""
		if err := writeJSONAtomic(path, h); err != nil {
			msg = err.Error()
			if msg != last {
				fmt.Fprintln(os.Stderr, "daybook: health:", msg)
			}
		}
		last = msg
	}
}

func writeJSONAtomic(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".health-*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}
