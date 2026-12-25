package main

import (
	"errors"

	"golang.org/x/sys/windows"

	"daybook/sample"
)

// checkClock fails when the cycle calibration did: GetProcessTimes (15.6 ms ticks) would put about ±1 s on a run.
func checkClock() error {
	if sample.CycleHz() == 0 {
		return errors.New("sample.CycleHz() = 0: no exact CPU clock")
	}
	return nil
}

// procCPU is this process's CPU seconds, from cycles as the collector's self.cpu does (self_windows.go).
func procCPU() float64 {
	c, err := sample.ProcessCycles(windows.CurrentProcess())
	if err != nil {
		panic(err)
	}
	return float64(c) / sample.CycleHz()
}
