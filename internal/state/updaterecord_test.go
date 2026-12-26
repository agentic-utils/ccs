package state

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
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
