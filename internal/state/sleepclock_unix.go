//go:build darwin || linux

package state

import (
	"time"

	"golang.org/x/sys/unix"
)

// clockGap reads the clock that goes on through a sleep (all) and the one
// that stops (awake).
func clockGap(all, awake int32) (asleep, up time.Duration, ok bool) {
	var a, b unix.Timespec
	if unix.ClockGettime(awake, &b) != nil || unix.ClockGettime(all, &a) != nil {
		return 0, 0, false
	}
	up = time.Duration(a.Nano())
	return max(up-time.Duration(b.Nano()), 0), up, true
}
