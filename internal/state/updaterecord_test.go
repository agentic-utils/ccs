package state

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestUpdateRecordStalledWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "items")
	if err := os.WriteFile(path, []byte("[1]"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	add := func() error {
		var values []int
		return UpdateRecord(path, &values, func() bool { values = append(values, 2); return true })
	}
	done := make(chan error, 1)
	go func() { done <- add() }()
	select {
	case err := <-done:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("busy writer: %v", err)
		}
	case <-time.After(3 * time.Second):
		f.Close()
		<-done
		t.Fatal("writer blocked until the other process released its lock")
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := add(); err != nil {
		t.Fatal(err)
	}
	var got []int
	if err := ReadRecord(path, &got); err != nil || len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("after retry: %v %v", got, err)
	}
}

// Simulate a burst of short updates on the same file. One millisecond of
// work each fits inside the one second deadline. Polling every ten
// milliseconds in every goroutine would need over a second.
func TestRecordBurst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "items")
	synctest.Test(t, func(t *testing.T) {
		const n = 120
		var wg sync.WaitGroup
		var count atomic.Int32
		start := time.Now()
		for range n {
			wg.Go(func() {
				var record int
				if err := UpdateRecord(path, &record, func() bool {
					time.Sleep(time.Millisecond)
					count.Add(1)
					return false
				}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if count := count.Load(); count != n {
			t.Errorf("%d of %d writers entered in %v", count, n, time.Since(start))
		}
	})
}

func TestRecordQueueDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "held.lock")
	synctest.Test(t, func(t *testing.T) {
		unlock, err := LockRecord(path)
		if err != nil {
			t.Fatal(err)
		}
		other, err := LockRecord(path + ".other")
		if err != nil {
			unlock()
			t.Fatal(err)
		}
		other()
		start := time.Now()
		_, err = LockRecord(path)
		if !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != time.Second {
			t.Errorf("wait %v, err %v", time.Since(start), err)
		}
		unlock()
		next, err := LockRecord(path)
		if err != nil {
			t.Fatal(err)
		}
		next()
		queuesMu.Lock()
		_, left := queues[path]
		queuesMu.Unlock()
		if left {
			t.Error("retained idle record queue")
		}
	})
}

func TestRecordQueueOpenError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "record.lock")
	if _, err := LockRecord(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing directory: %v", err)
	}
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	unlock, err := LockRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}
