package state

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Crashes: every ccs process (the TUI, ccs watch, ccs serve, ccs mcp, the
// hooks, every CLI command) calls InstallCrashLog first, so a panic it
// doesn't recover, in any goroutine, and any fatal runtime error (a
// concurrent map write, say) lands in crash.log beside the other logs, as
// well as on stderr as before. Never stdout: ccs mcp's stdout is its
// protocol stream.
//
// The runtime writes a crash to the file debug.SetCrashOutput was given, at
// the moment it dies, with nothing ccs can add, so each process gets a
// spool file of its own (CrashSpoolDir, <pid>-<nanos>.log) starting with a
// line saying what it is (time, version, pid, command line). The next ccs
// to start (they start all the time: every hook is one) sweeps the spool:
// a file whose process has gone is appended to crash.log, with a header,
// when the runtime wrote anything after that first line, and removed
// either way. A panic ccs recovers itself (RecordPanic: a worker's, or one
// bubbletea caught in the TUI) is appended to crash.log straight away.

// crashCap is how big crash.log grows before it becomes crash.log.1.
const crashCap = 1 << 20

// CrashLogPath is crash.log, beside the update log (so a test that points
// UpdateLogPath at a temp folder moves it too).
func CrashLogPath() string { return filepath.Join(filepath.Dir(UpdateLogPath), "crash.log") }

// CrashSpoolDir holds each running process's crash file until it is swept.
func CrashSpoolDir() string { return filepath.Join(filepath.Dir(UpdateLogPath), "crash-spool") }

// crashSeenPath records the newest crash the TUI's header has mentioned.
func crashSeenPath() string { return filepath.Join(filepath.Dir(UpdateLogPath), "crash.seen") }

// crashCommand is this process's command line, for RecordPanic's header.
var crashCommand = "ccs"

// crashPrefix starts every entry in crash.log; UnseenCrash reads it.
const crashPrefix = "=== "

// InstallCrashLog sweeps the spool, then sends this process's crash output
// to a spool file of its own. args are the arguments after "ccs". Errors
// are ignored: a ccs that can't write its logs still runs.
func InstallCrashLog(args []string) {
	crashCommand = strings.TrimSpace("ccs " + strings.Join(args, " "))
	SweepCrashes()
	dir := CrashSpoolDir()
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	name := filepath.Join(dir, fmt.Sprintf("%d-%d.log", os.Getpid(), time.Now().UnixNano()))
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close() // SetCrashOutput keeps a duplicate of the descriptor
	fmt.Fprintf(f, "started %s · ccs %s · pid %d · %s\n", time.Now().Format(time.RFC3339), Version, os.Getpid(), crashCommand)
	if debug.SetCrashOutput(f, debug.CrashOptions{}) != nil {
		os.Remove(name)
		return
	}
	ownSpool = name
}

// ownSpool is this process's spool file, which its sweeps leave alone.
var ownSpool string

// spoolPID is the pid a spool file is named after, 0 if none.
func spoolPID(name string) int {
	head, _, ok := strings.Cut(name, "-")
	if !ok || !strings.HasSuffix(name, ".log") {
		return 0
	}
	pid, _ := strconv.Atoi(head)
	return pid
}

// crashPIDAlive is proc.PIDAlive, which state can't import: kill -0, and
// not a zombie. A process that has exited but whose parent never reaped it
// (a long-running ccs mcp's helpers, before they were waited for) still
// answers kill -0, and its spool file would never be swept.
var crashPIDAlive = func(pid int) bool {
	err := syscall.Kill(pid, 0)
	return (err == nil || errors.Is(err, syscall.EPERM)) && !Zombie(pid)
}

// SweepCrashes moves the spool files of processes that have gone into
// crash.log (or drops them, when the runtime wrote nothing). A file named
// after this process's own pid that isn't its own was written before an
// exec into this ccs (an update's restart keeps the pid), so that process
// has gone too. Each file is claimed by a rename first, so two ccs starting
// at once never copy one crash twice.
func SweepCrashes() {
	dir := CrashSpoolDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	self := os.Getpid()
	for _, e := range entries {
		name := e.Name()
		pid := spoolPID(name)
		path := filepath.Join(dir, name)
		if pid == 0 || path == ownSpool || (pid != self && crashPIDAlive(pid)) {
			continue
		}
		claimed := path + fmt.Sprintf(".sweep-%d", self)
		if os.Rename(path, claimed) != nil {
			continue // another ccs took it
		}
		info, _ := os.Stat(claimed)
		data, err := os.ReadFile(claimed)
		if err == nil {
			first, rest, _ := bytes.Cut(data, []byte("\n"))
			if len(bytes.TrimSpace(rest)) > 0 {
				when := time.Now()
				if info != nil {
					when = info.ModTime() // its last write: the crash
				}
				var b bytes.Buffer
				fmt.Fprintf(&b, "%s%s crash · %s\n", crashPrefix, when.Format(time.RFC3339), first)
				b.Write(rest)
				if !bytes.HasSuffix(rest, []byte("\n")) {
					b.WriteByte('\n')
				}
				b.WriteByte('\n')
				appendCrash(b.Bytes())
			}
		}
		os.Remove(claimed)
	}
	sweepClaims(dir, entries)
}

// sweepClaims removes claimed files a sweep left behind when it died
// half way, once they are an hour old.
func sweepClaims(dir string, entries []os.DirEntry) {
	for _, e := range entries {
		if !strings.Contains(e.Name(), ".sweep-") {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// appendCrash adds an entry to crash.log.
func appendCrash(entry []byte) { appendCrashTo(CrashLogPath(), entry) }

// appendCrashTo adds an entry to path (0600), which becomes path.1 first
// once it is over crashCap.
func appendCrashTo(path string, entry []byte) {
	logMu.Lock()
	defer logMu.Unlock()
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return
	}
	if info, err := os.Stat(path); err == nil && info.Size() > crashCap {
		os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	f.Chmod(0o600) // one made by hand, or by an older ccs, is private too
	f.Write(entry)
	f.Close()
}

// RecordPanic appends a panic ccs recovered to crash.log: kind is "crash"
// when the process stops because of it (bubbletea caught it in the TUI) and
// "recovered" when it carries on (a worker's), where says where it was
// caught, and stack is debug.Stack() taken in the deferred recover, which
// still holds the panicking frames.
func RecordPanic(kind, where string, r any, stack []byte) {
	RecordPanicTo(CrashLogPath(), kind, where, r, stack)
}

// RecordPanicTo is RecordPanic into path.
func RecordPanicTo(path, kind, where string, r any, stack []byte) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s%s %s · ccs %s · pid %d · %s\npanic in %s: %v\n\n", crashPrefix, time.Now().Format(time.RFC3339), kind, Version, os.Getpid(), crashCommand, where, r)
	b.Write(stack)
	if !bytes.HasSuffix(stack, []byte("\n")) {
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	appendCrashTo(path, b.Bytes())
}

// UnseenCrash is the time of the newest crash in crash.log newer than the
// last one it returned, and marks it seen, so the TUI's header mentions
// each crash once. Recovered panics don't count: the ccs they happened in
// said so in its own header. A first run with no record mentions only a
// crash from the last day.
func UnseenCrash() (time.Time, bool) {
	newest := newestCrash(CrashLogPath())
	if newest.IsZero() {
		return time.Time{}, false
	}
	seen := time.Now().Add(-24 * time.Hour)
	if data, err := os.ReadFile(crashSeenPath()); err == nil {
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data))); err == nil {
			seen = t
		}
	}
	if !newest.After(seen) {
		return time.Time{}, false
	}
	os.WriteFile(crashSeenPath(), []byte(newest.Format(time.RFC3339)+"\n"), 0o600)
	return newest, true
}

// newestCrash reads the latest crash entry's time from the end of path.
func newestCrash(path string) time.Time {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > crashCap {
		f.Seek(info.Size()-crashCap, io.SeekStart) // a header past here would be newer anyway
	}
	var newest time.Time
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), crashPrefix)
		if !ok {
			continue
		}
		when, rest, _ := strings.Cut(line, " ")
		if !strings.HasPrefix(rest, "crash ") {
			continue
		}
		if t, err := time.Parse(time.RFC3339, when); err == nil && t.After(newest) {
			newest = t
		}
	}
	return newest
}
