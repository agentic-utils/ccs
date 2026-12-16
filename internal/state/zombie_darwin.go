//go:build darwin

package state

import "golang.org/x/sys/unix"

// sZomb is a process's state between its exit and its parent's wait.
const sZomb = 5

// Zombie reports whether pid has exited and waits for its parent to reap
// it: kill -0 still succeeds on one, so a liveness check that stops there
// calls it running. One sysctl, no ps. False when pid can't be read.
func Zombie(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || p == nil || int(p.Proc.P_pid) != pid {
		return false
	}
	return p.Proc.P_stat == sZomb
}
