package github

import (
	"errors"
	"testing"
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
	err := errors.New("ccs watch is already running (pid 7)")
	t.Setenv(WatchAgentEnv, "")
	if code := watchLockRefused(err); code != 1 {
		t.Errorf("by hand: %d", code)
	}
	t.Setenv(WatchAgentEnv, "1")
	if code := watchLockRefused(err); code != 0 {
		t.Errorf("under the agent: %d", code)
	}
}
