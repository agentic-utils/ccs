package state

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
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
	unlock, err := LockRecord(path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	if err := ReadRecord(path, v); Unreadable(err) {
		return err
	}
	if !change() {
		return nil
	}
	return SaveRecord(path, v)
}

// Each path has a queue only while in use. Passing the turn directly
// avoids a full flock polling delay between short writes in one process.
type recordQueue struct {
	turn  chan struct{}
	users int
}

var (
	queuesMu sync.Mutex
	queues   = map[string]*recordQueue{}
)

func joinRecordQueue(path string) (*recordQueue, func()) {
	queuesMu.Lock()
	q := queues[path]
	if q == nil {
		q = &recordQueue{turn: make(chan struct{}, 1)}
		queues[path] = q
	}
	q.users++
	queuesMu.Unlock()
	return q, func() {
		queuesMu.Lock()
		q.users--
		if q.users == 0 {
			delete(queues, path)
		}
		queuesMu.Unlock()
	}
}

// LockRecord acquires an exclusive flock. The local queue and contention
// with other processes share a one-second deadline. Call unlock on success.
func LockRecord(path string) (func(), error) {
	deadline := time.Now().Add(time.Second)
	timeout := &os.PathError{Op: "lock", Path: path, Err: os.ErrDeadlineExceeded}
	q, leave := joinRecordQueue(path)
	select {
	case q.turn <- struct{}{}:
	case <-time.After(time.Until(deadline)):
		leave()
		return nil, timeout
	}
	release := func() {
		<-q.turn
		leave()
	}
	lock, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		release()
		return nil, err
	}
	unlock := func() {
		lock.Close()
		release()
	}
	for {
		if time.Until(deadline) <= 0 {
			unlock()
			return nil, timeout
		}
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return unlock, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			unlock()
			return nil, err
		}
		time.Sleep(min(time.Until(deadline), 10*time.Millisecond))
	}
}
