package github

import (
	"errors"
	"os"
	"strconv"
	"testing"
	"time"
)

func TestCheckWatchFlags(t *testing.T) {
	for _, c := range []struct {
		args []string
		ok   bool
		code int
	}{
		{nil, true, 0},
		{[]string{"--interval", "5m", "--owner", "me", "--no-nudge"}, true, 0},
		{[]string{"--no-such-flag"}, false, 2},
		{[]string{"--stall-after", "never"}, false, 2},
		{[]string{"--review"}, false, 2},
		{[]string{"--help"}, false, 0},
	} {
		if ok, code := CheckWatchFlags(c.args); ok != c.ok || code != c.code {
			t.Errorf("%v: %v %d, want %v %d", c.args, ok, code, c.ok, c.code)
		}
	}
}

func TestOnceIn(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"--once"}, true},
		{[]string{"-once"}, true},
		{[]string{"--interval", "5m", "--once"}, true},
		{[]string{"--once=true"}, true},
		{[]string{"--once=false"}, false},
		{[]string{"--once=0"}, false},
		{[]string{"--interval", "5m"}, false},
		{[]string{"--", "--once"}, false},
	} {
		if got := OnceIn(c.args); got != c.want {
			t.Errorf("%v: %v, want %v", c.args, got, c.want)
		}
	}
}

// Under the launchd agent, a lock another ccs watch holds ends it with 0,
// so launchd (which restarts only after a failure) leaves it stopped rather
// than retrying beside that watcher; anywhere else it's an error.
func TestWatchLockRefused(t *testing.T) {
	lock, err := LockPRWatch()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	second, err := LockPRWatch()
	if err == nil {
		second.Close()
		t.Fatal("second lock succeeded")
	}
	t.Setenv(WatchAgentEnv, "")
	if code := watchLockRefused(err); code != 1 {
		t.Errorf("by hand: %d", code)
	}
	t.Setenv(WatchAgentEnv, "1")
	if code := watchLockRefused(err); code != 0 {
		t.Errorf("under the agent: %d", code)
	}
}

// At login the network or gh's login may not be ready: ccs watch then fails,
// under the agent too, so launchd tries it again rather than leaving it
// stopped.
func TestWatchAgentFailsWhenGHIsNotReady(t *testing.T) {
	claimEnv(t)
	t.Setenv(WatchAgentEnv, "1")
	old := Login
	t.Cleanup(func() { Login = old })
	for _, login := range []func() (string, error){
		func() (string, error) { return "", errors.New("gh: executable file not found in $PATH") },
		func() (string, error) { return "", nil },
	} {
		Login = login
		if code := RunWatch([]string{"--no-session-events", "--no-scorecard"}); code != 1 {
			t.Errorf("code %d, want 1", code)
		}
	}
}

// After a crash or a power cut the lock file still names the old watcher's
// pid: the lock itself is free, and a program that has since got that pid
// isn't taken for a ccs watch.
func TestStaleWatchLock(t *testing.T) {
	claimEnv(t)
	path := prWatchLockPath()
	if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if watchPID() != os.Getpid() {
		t.Error("a pid whose process was there when the file was written is the watcher's")
	}
	before := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(path, before, before); err != nil {
		t.Fatal(err)
	}
	if pid := watchPID(); pid != 0 {
		t.Errorf("a pid reused since the file was written: %d", pid)
	}
	f, err := LockPRWatch()
	if err != nil {
		t.Fatalf("a stale file doesn't hold the lock: %v", err)
	}
	defer f.Close()
	if watchPID() != os.Getpid() {
		t.Error("the new watcher is found by its pid")
	}
}
