package state

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// UpdateRecord changes the record at path under a flock on path.lock: v (a
// pointer) gets what is saved, change alters it and says whether to save. So
// two ccs processes adding to one record never lose each other's entries.
func UpdateRecord(path string, v any, change func() bool) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := LockRecord(lock); err != nil {
		return err
	}
	if err := ReadRecord(path, v); Unreadable(err) {
		return err
	}
	if !change() {
		return nil
	}
	return SaveRecord(path, v)
}

// LockRecord waits up to a second for an exclusive record lock. The caller
// closes the file to release it, including on error.
func LockRecord(lock *os.File) error {
	// A suspended process can keep the lock indefinitely. Never run the
	// callback on an unlocked or stale copy, even when the wait expires.
	deadline := time.Now().Add(time.Second)
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		if time.Until(deadline) <= 0 {
			return &os.PathError{Op: "lock", Path: lock.Name(), Err: os.ErrDeadlineExceeded}
		}
		time.Sleep(10 * time.Millisecond)
	}
}
