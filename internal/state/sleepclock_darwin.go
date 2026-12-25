//go:build darwin

package state

import (
	"time"

	"golang.org/x/sys/unix"
)

// sleepClock: CLOCK_MONOTONIC_RAW goes on through a sleep on macOS (unlike
// Linux's), CLOCK_UPTIME_RAW stops.
func sleepClock() (asleep, up time.Duration, ok bool) {
	return clockGap(unix.CLOCK_MONOTONIC_RAW, unix.CLOCK_UPTIME_RAW)
}
