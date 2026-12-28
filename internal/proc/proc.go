// Package proc runs external commands with deadlines and asks about
// processes: whether one is alive, when it started, its terminal.
package proc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/state"
)

// RunBounded runs an external command with a deadline, so a hung ps, tmux
// server or unresponsive iTerm can't stall ccs indefinitely.
func RunBounded(timeout time.Duration, env []string, name string, args ...string) ([]byte, error) {
	return RunCommand(timeout, env, false, name, args...)
}

// ErrTimedOut marks a command that hit its deadline, as opposed to one that
// failed: a timed-out tab open may still have opened, a failed one didn't.
var ErrTimedOut = errors.New("timed out")

// RunCommand runs name with a deadline. detach puts it in its own session
// with no controlling terminal, so it can't prompt (git credentials, ssh
// passphrases) behind the TUI and swallow keystrokes. Output is stdout, or
// stdout+stderr when detached (for error messages).
func RunCommand(timeout time.Duration, env []string, detach bool, name string, args ...string) ([]byte, error) {
	return RunCommandIn("", timeout, env, detach, name, args...)
}

// RunBoundedCtx is RunBounded that also stops when parent ends: the command
// is killed and the error wraps parent's (context.Canceled once a caller is
// told to stop), so a process shutting down never waits out a deadline.
func RunBoundedCtx(parent context.Context, timeout time.Duration, env []string, name string, args ...string) ([]byte, error) {
	if err := parent.Err(); err != nil {
		return nil, fmt.Errorf("%s: not run: %w", name, err)
	}
	out, err := runCommand(parent, "", timeout, env, false, name, args...)
	if perr := parent.Err(); perr != nil && err != nil && !errors.Is(err, perr) {
		err = fmt.Errorf("%s: stopped: %w", name, perr)
	}
	return out, err
}

// RunCommandIn is runCommand in another folder.
func RunCommandIn(dir string, timeout time.Duration, env []string, detach bool, name string, args ...string) ([]byte, error) {
	return runCommand(context.Background(), dir, timeout, env, detach, name, args...)
}

func runCommand(parent context.Context, dir string, timeout time.Duration, env []string, detach bool, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	// Without this, a child that inherits the output pipe keeps Output()
	// waiting past the deadline.
	cmd.WaitDelay = time.Second
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	var out []byte
	var err error
	start := time.Now()
	if detach {
		// Logged as it starts too: a command that hangs (a pull on a stalled
		// network) otherwise leaves no line until its deadline.
		state.LogUpdate("$ %s %s\n  -> started, up to %s", name, strings.Join(args, " "), timeout)
		PrepareUpdateExec()
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		out, err = cmd.CombinedOutput()
	} else {
		out, err = cmd.Output()
	}
	if ctx.Err() == context.DeadlineExceeded {
		err = fmt.Errorf("%s: %w after %s", name, ErrTimedOut, timeout)
	}
	if detach { // git/brew during self-update: keep a record to diagnose slow or failed updates
		state.LogUpdate("$ %s %s\n  -> %v in %s\n%s", name, strings.Join(args, " "), state.ErrOrOK(err), time.Since(start).Round(time.Millisecond), state.Indent(out))
	}
	return out, err
}

// RunInput runs name with input on its stdin and a deadline, for a command
// that reads what to do from stdin (pbcopy).
func RunInput(timeout time.Duration, input, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(input)
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		err = fmt.Errorf("%s: %w after %s", name, ErrTimedOut, timeout)
	}
	return err
}

// ShellResult is what RunShell saw: the output (stdout and stderr together,
// at most the limit, Cut when there was more), the exit code (-1 when it
// didn't exit by itself) and how long it ran.
type ShellResult struct {
	Out  []byte
	Cut  bool
	Code int
	Took time.Duration
}

// capped keeps the first limit bytes written to it and notes whether more came.
type capped struct {
	mu    sync.Mutex
	buf   []byte
	limit int
	cut   bool
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.limit - len(c.buf); room < len(p) {
		c.buf = append(c.buf, p[:max(room, 0)]...)
		c.cut = true
	} else {
		c.buf = append(c.buf, p...)
	}
	return len(p), nil
}

// RunShell runs line with `shell -lc line` in dir: line is one argument,
// never split or interpolated. It runs in its own session (Setsid: no
// controlling terminal, so nothing can prompt behind the TUI) with no stdin,
// until it exits, timeout passes (ErrTimedOut) or ctx is cancelled
// (context.Canceled); either kills its whole process group.
var RunShell = func(ctx context.Context, dir, shell, line string, timeout time.Duration, limit int) (ShellResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-lc", line)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) } // the group: what it started too
	cmd.WaitDelay = time.Second
	out := &capped{limit: limit}
	cmd.Stdout, cmd.Stderr = out, out
	start := time.Now()
	err := cmd.Run()
	if cmd.Process != nil {
		// The shell is gone, but what it put in the background ("cmd &")
		// is still in its group, unowned: it goes with it.
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	res := ShellResult{Took: time.Since(start), Code: -1}
	if cmd.ProcessState != nil {
		res.Code = cmd.ProcessState.ExitCode()
	}
	out.mu.Lock()
	res.Out, res.Cut = out.buf, out.cut
	out.mu.Unlock()
	if res.Cut { // the cap may have split a character: drop its first bytes
		i := len(res.Out) - 1
		for i > 0 && i > len(res.Out)-utf8.UTFMax && !utf8.RuneStart(res.Out[i]) {
			i--
		}
		if i >= 0 && !utf8.FullRune(res.Out[i:]) {
			res.Out = res.Out[:i]
		}
	}
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return res, fmt.Errorf("%w after %s", ErrTimedOut, timeout)
	case ctx.Err() != nil:
		return res, context.Canceled
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) || errors.Is(err, exec.ErrWaitDelay) {
		err = nil // a non-zero exit is the command's answer, in Code; a child left holding the output was killed above
	}
	return res, err
}

// PIDAlive probes pid with signal 0; EPERM still means the process exists.
// A zombie (exited, not yet reaped by its parent) answers signal 0 too, but
// isn't running, so it counts as gone.
func PIDAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return (err == nil || err == syscall.EPERM) && !state.Zombie(pid)
}

// StartReaped starts cmd and waits for it in the background, so it never
// stays a zombie under a long-running ccs (ccs mcp, ccs watch, the TUI)
// once it exits. For a child ccs doesn't wait on itself: a detached helper
// or an opener such as open or xdg-open. Process.Release is no substitute:
// it frees Go's handle and reaps nothing. If this ccs exits first, the child
// is handed to init, which reaps it.
func StartReaped(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// ProcessStartTimes returns each pid's start time: read in-process where
// sysStartTimes can (macOS), since every program started costs (a scanner
// may check each one), else from one ps call. Pids it can't report are
// left out.
var ProcessStartTimes = func(live map[string]int) map[int]time.Time {
	out := make(map[int]time.Time)
	if len(live) == 0 {
		return out
	}
	ids := make([]int, 0, len(live))
	for _, pid := range live {
		ids = append(ids, pid)
	}
	if got, err := sysStartTimes(ids); err == nil {
		return got
	}
	pids := make([]string, 0, len(live))
	for _, pid := range live {
		pids = append(pids, strconv.Itoa(pid))
	}
	// Fixed lstart layout, in UTC like procStart: local time is ambiguous in
	// the hour clocks go back.
	raw, _ := RunBounded(2*time.Second, []string{"LC_ALL=C", "TZ=UTC"}, "ps", "-o", "pid=,lstart=", "-p", strings.Join(pids, ","))
	for _, line := range strings.Split(string(raw), "\n") {
		pidStr, rest, ok := strings.Cut(strings.TrimSpace(line), " ")
		pid, err := strconv.Atoi(pidStr)
		if !ok || err != nil {
			continue
		}
		if t, err := time.Parse(time.ANSIC, strings.Join(strings.Fields(rest), " ")); err == nil {
			out[pid] = t
		}
	}
	return out
}

// ShellQuote wraps s for /bin/sh single-quoted use.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ShellSafe reports whether s can go through shellQuote into a shell safely
// whatever that shell is: fish treats backslash as an escape even inside
// single quotes, and control characters break the AppleScript string.
func ShellSafe(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r == '\\' || r < 0x20 || r == 0x7f || r == utf8.RuneError })
}

// PsAll is every process's pid, tty and command line, from the shared
// listing. Stubbed in tests.
var PsAll = func() (string, error) {
	rows, err := listing()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(r.pid)
		b.WriteByte(' ')
		b.WriteString(r.tty)
		b.WriteByte(' ')
		b.WriteString(r.cmd)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

// ListingShare is how long one full process listing answers every PsAll and
// PsTree: even in-process it is a syscall per process, and a full `ps -axww`
// (elsewhere) costs a fifth of a second of CPU with a thousand processes, and
// one live tick asks for it up to three times (Codex's TUIs,
// agy's, Codex execs' parents). It's shorter than a tick, so each tick still
// sees the processes as they are then.
var ListingShare = time.Second

type psRow struct{ pid, ppid, tty, cmd string }

var shared struct {
	sync.Mutex
	at   time.Time
	rows []psRow
}

// Fresh makes the next PsAll or PsTree list the processes again, for a
// caller that waits on a change and must not read a listing from before it.
func Fresh() {
	shared.Lock()
	shared.rows = nil
	shared.Unlock()
}

// listing is every process's pid, parent, tty and command line, shared for
// ListingShare: read in-process where sysListing can (macOS), else from one
// ps call. A failed call isn't kept.
func listing() ([]psRow, error) {
	shared.Lock()
	defer shared.Unlock()
	if shared.rows != nil && time.Since(shared.at) < ListingShare {
		return shared.rows, nil
	}
	rows, err := sysListing() // in-process on macOS, a fraction of ps's cost
	if err != nil || len(rows) == 0 {
		out, err := RunBounded(3*time.Second, nil, "ps", "-axww", "-o", "pid=,ppid=,tty=,command=")
		if err != nil {
			shared.rows = nil
			return nil, err
		}
		rows = parseListing(string(out))
	}
	shared.at, shared.rows = time.Now(), rows
	return rows, nil
}

// parseListing reads `ps -o pid=,ppid=,tty=,command=` output. The command
// keeps its own spacing.
func parseListing(out string) []psRow {
	var rows []psRow
	for _, line := range strings.Split(out, "\n") {
		var f [3]string
		rest := line
		ok := true
		for i := range f {
			rest = strings.TrimLeft(rest, " ")
			var cut bool
			f[i], rest, cut = strings.Cut(rest, " ")
			if f[i] == "" {
				ok = false
				break
			}
			if !cut {
				rest = ""
			}
		}
		if !ok {
			continue
		}
		rows = append(rows, psRow{f[0], f[1], f[2], strings.TrimLeft(rest, " ")})
	}
	return rows
}

// TTYOf is pid's terminal, "" when it has none. Stubbed in tests.
var TTYOf = func(pid int) string {
	out, err := RunBounded(2*time.Second, nil, "ps", "-o", "tty=", "-p", strconv.Itoa(pid))
	tty := strings.TrimSpace(string(out))
	if err != nil || tty == "" || tty == "??" {
		return ""
	}
	return "/dev/" + tty
}

// SignalPID is syscall.Kill, stubbed in tests.
var SignalPID = syscall.Kill

// PsTree is every process's pid, parent pid and command line, from the
// shared listing. Stubbed in tests.
var PsTree = func() (string, error) {
	rows, err := listing()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(r.pid)
		b.WriteByte(' ')
		b.WriteString(r.ppid)
		b.WriteByte(' ')
		b.WriteString(r.cmd)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

var names struct {
	sync.Mutex
	at  time.Time
	set map[string]bool
}

// MayRun: a process named name (its executable's name) may be running. True
// whenever it can't tell, so a caller that skips work on false never misses
// a process; false only when the process table, read in one call and shared
// for ListingShare, has none. Much cheaper than PsAll, which reads every
// process's command line.
// Stubbed in tests, which must not see this machine's processes.
var MayRun = func(name string) bool {
	names.Lock()
	defer names.Unlock()
	if names.set == nil || time.Since(names.at) >= ListingShare {
		set, err := sysNames()
		if err != nil {
			names.set = nil
			return true
		}
		names.at, names.set = time.Now(), set
	}
	return names.set[name]
}
