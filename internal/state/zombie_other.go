//go:build !darwin && !linux

package state

// Zombie is false where ccs can't read a process's state.
func Zombie(int) bool { return false }
