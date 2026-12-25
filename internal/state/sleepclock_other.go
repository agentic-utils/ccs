//go:build !darwin && !linux

package state

import "time"

func sleepClock() (asleep, up time.Duration, ok bool) { return 0, 0, false }
