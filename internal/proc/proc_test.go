package proc

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

func TestShellQuote(t *testing.T) {
	if got := ShellQuote(`a b`); got != `'a b'` {
		t.Errorf("got %s", got)
	}
	if got := ShellQuote(`it's`); got != `'it'\''s'` {
		t.Errorf("got %s", got)
	}
}

func TestShellSafe(t *testing.T) {
	for s, want := range map[string]bool{"/Users/me/proj": true, "/tmp/it's": true, `/r/a\`: false, "/tmp/a\x01b": false, "/tmp/\xff": false} {
		if ShellSafe(s) != want {
			t.Errorf("shellSafe(%q) != %v", s, want)
		}
	}
}

func TestRunBoundedTimesOut(t *testing.T) {
	if _, err := RunBounded(50*time.Millisecond, nil, "sleep", "5"); !errors.Is(err, ErrTimedOut) {
		t.Errorf("want ErrTimedOut, got %v", err)
	}
}

func TestDetachedCommandIsLogged(t *testing.T) {
	old := state.UpdateLogPath
	state.UpdateLogPath = filepath.Join(t.TempDir(), "logs", "update.log")
	defer func() { state.UpdateLogPath = old }()

	if _, err := RunCommand(5*time.Second, nil, true, "sh", "-c", "echo downloading; echo boom >&2; exit 3"); err == nil {
		t.Fatal("want failure")
	}
	got, err := os.ReadFile(state.UpdateLogPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"$ sh -c", "exit status 3", "  | downloading", "  | boom"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("log missing %q:\n%s", want, got)
		}
	}
	// The start comes first, so a command that hangs still leaves a line.
	if s, e := strings.Index(string(got), "-> started, up to 5s"), strings.Index(string(got), "exit status 3"); s < 0 || s > e {
		t.Errorf("want the start logged before the outcome:\n%s", got)
	}
}

// reaped waits until pid is gone for good: not even a zombie answers
// kill -0 once its parent has waited for it.
func reaped(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d was never reaped (zombie: %v)", pid, state.Zombie(pid))
		}
	}
}

func TestStartReapedReapsTheChild(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := StartReaped(cmd); err != nil {
		t.Fatal(err)
	}
	reaped(t, cmd.Process.Pid)
	if err := StartReaped(exec.Command("/no/such/ccs-test-binary")); err == nil {
		t.Error("a child that can't start is an error")
	}
}

func TestTimedOutCommandIsReaped(t *testing.T) {
	// The shell prints its pid, then becomes sleep, which the deadline kills.
	out, err := RunBounded(300*time.Millisecond, nil, "/bin/sh", "-c", "echo $$; exec sleep 30")
	if !errors.Is(err, ErrTimedOut) {
		t.Fatalf("want a timeout, got %v", err)
	}
	pid, perr := strconv.Atoi(strings.TrimSpace(string(out)))
	if perr != nil {
		t.Fatalf("no pid in %q", out)
	}
	reaped(t, pid)
}

func TestPIDAliveCountsAZombieAsGone(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no process state to read on this platform")
	}
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Wait() })
	pid := cmd.Process.Pid
	for deadline := time.Now().Add(10 * time.Second); !state.Zombie(pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d never became a zombie", pid)
		}
	}
	if PIDAlive(pid) {
		t.Error("a zombie isn't running")
	}
	if !PIDAlive(os.Getpid()) {
		t.Error("this process is running")
	}
}
