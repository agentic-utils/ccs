//go:build linux

package state

import (
	"bytes"
	"os"
	"strconv"
)

// Zombie reports whether pid has exited and waits for its parent to reap
// it: kill -0 still succeeds on one, so a liveness check that stops there
// calls it running. Read from /proc/<pid>/stat, no ps. False when pid
// can't be read.
func Zombie(pid int) bool {
	if pid <= 0 {
		return false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// pid (comm) S ...: comm may hold spaces and parentheses, so the state
	// is the field after the last ')'.
	i := bytes.LastIndexByte(data, ')')
	if i < 0 || i+2 >= len(data) {
		return false
	}
	return data[i+2] == 'Z'
}
