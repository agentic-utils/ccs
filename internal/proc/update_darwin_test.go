package proc

import (
	"fmt"
	"syscall"
	"testing"
	"time"
)

func TestUpdateSocketInheritance(t *testing.T) {
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pair[0])
	defer syscall.Close(pair[1])
	for range 2 {
		out, err := RunCommand(5*time.Second, nil, true, "/bin/sh", "-c", fmt.Sprintf("test ! -S /dev/fd/%d", pair[0]))
		if err != nil {
			t.Fatalf("update inherited socket: %v %s", err, out)
		}
	}
	if _, err := syscall.Getsockname(pair[0]); err != nil {
		t.Fatalf("parent socket closed: %v", err)
	}
}
