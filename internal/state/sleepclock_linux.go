//go:build linux

package state

import (
	"time"

	"golang.org/x/sys/unix"
)

// sleepClock: CLOCK_BOOTTIME is CLOCK_MONOTONIC plus the time suspended.
func sleepClock() (asleep, up time.Duration, ok bool) {
	return clockGap(unix.CLOCK_BOOTTIME, unix.CLOCK_MONOTONIC)
}
