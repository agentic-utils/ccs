package state

import (
	"os"
	"path/filepath"
	"syscall"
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
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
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
