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

// macOS's resolver also holds a network policy descriptor, which fstat
// refuses. It must not keep the sockets listed after it from being marked.
func TestUpdateSocketsPastAPolicyDescriptor(t *testing.T) {
	const necpOpen = 501 // necp_open(2), not in package syscall
	policy, _, errno := syscall.Syscall(necpOpen, 0, 0, 0)
	if errno != 0 {
		t.Skipf("necp_open: %v", errno)
	}
	defer syscall.Close(int(policy))
	for range 100 { // more than one read of the directory's worth
		pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer syscall.Close(pair[0])
		defer syscall.Close(pair[1])
		defer func() {
			for _, fd := range pair {
				if flags, _, _ := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0); flags&syscall.FD_CLOEXEC == 0 {
					t.Errorf("socket %d would be inherited", fd)
				}
			}
		}()
	}
	PrepareUpdateExec()
}
