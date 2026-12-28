package github

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
)

// RunWatch is `ccs watch`; it returns the exit code.
func RunWatch(args []string) int { return runWatch(args, false) }

// watchHelped is runWatch's answer to --help when it only checks the flags,
// so `ccs watch install --help` writes nothing.
const watchHelped = -1

// CheckWatchFlags parses args exactly as `ccs watch` does (its usage or the
// error goes to stderr, as there) without running anything: ok is false
// when ccs watch would refuse them, or they asked for --help, and code is
// then the exit code ccs watch would give.
func CheckWatchFlags(args []string) (ok bool, code int) {
	switch code := runWatch(args, true); code {
	case 0:
		return true, 0
	case watchHelped:
		return false, 0
	default:
		return false, code
	}
}

// OnceIn says args ask for --once (set to anything but false), which a
// background agent can't use: it would make one pass, exit and stay stopped.
func OnceIn(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if !strings.HasPrefix(a, "-") { // a flag's value
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if name != "once" {
			continue
		}
		if !hasVal {
			return true
		}
		b, err := strconv.ParseBool(val)
		return err != nil || b
	}
	return false
}

// WatchAgentEnv is set (to 1) in the environment of the ccs watch that
// `ccs watch install`'s launchd agent runs.
const WatchAgentEnv = "CCS_WATCH_AGENT"

var errWatchBusy = errors.New("ccs watch is already running")

// watchLockRefused is ccs watch's exit when another holds its lock. In a
// terminal or a session that's an error (exit 1). Under the launchd agent it
// exits 0, so launchd (which restarts it only after a failure) leaves it
// stopped rather than retrying every 30 seconds beside the watcher already
// running; the log and `ccs watch status` say why.
func watchLockRefused(err error) int {
	if errors.Is(err, errWatchBusy) && os.Getenv(WatchAgentEnv) == "1" {
		fmt.Fprintf(os.Stderr, "%v: the agent stops here and won't run beside it; stop that one, then ccs watch start\n", err)
		state.LogActivity("pr watch: agent not started: %v", err)
		return 0
	}
	fmt.Fprintln(os.Stderr, err)
	return 1
}

// PRWatchPID is the pid of the running ccs watch, from the pid LockPRWatch
// wrote, or 0 when none runs. As PRWatchRunning, it never takes the lock.
// Stubbed in tests.
var PRWatchPID = watchPID

// watchPID reads the pid LockPRWatch wrote. The file outlives a crash or a
// power cut (the flock doesn't), so after a restart its pid may be another
// program's: a process that started after the file was written isn't the
// watcher that wrote it.
func watchPID() int {
	b, err := os.ReadFile(prWatchLockPath())
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 || !proc.PIDAlive(pid) {
		return 0
	}
	if fi, err := os.Stat(prWatchLockPath()); err == nil {
		start, ok := proc.ProcessStartTimes(map[string]int{"": pid})[pid]
		if ok && start.After(fi.ModTime().Add(2*time.Second)) {
			return 0
		}
	}
	return pid
}
