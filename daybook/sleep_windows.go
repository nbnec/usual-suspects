package main

import (
	"time"

	"daybook/sample"
)

// newIntervals returns the deps.intervals hook: interrupt-time deltas (biased counts sleep, unbiased
// does not) since the previous call. A failed read reports 0, 0, which classifies as a stall.
func newIntervals() func() (biased, unbiased time.Duration) {
	pb, pu, _ := sample.InterruptTimes()
	return func() (time.Duration, time.Duration) {
		b, u, err := sample.InterruptTimes()
		if err != nil {
			return 0, 0
		}
		db, du := b-pb, u-pu
		pb, pu = b, u
		return db, du
	}
}
