package state

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// useCrashDir points the logs at a temp folder for one test.
func useCrashDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldLog, oldVersion, oldOwn, oldAlive := UpdateLogPath, Version, ownSpool, crashPIDAlive
	UpdateLogPath = filepath.Join(dir, "update.log")
	t.Cleanup(func() { UpdateLogPath, Version, ownSpool, crashPIDAlive = oldLog, oldVersion, oldOwn, oldAlive })
	return dir
}

// TestCrashHelperProcess is the process TestGoroutinePanicLandsInCrashLog
// runs: it installs the crash log in the folder it's given and panics in a
// goroutine, which nothing recovers.
func TestCrashHelperProcess(t *testing.T) {
	dir := os.Getenv("CCS_CRASH_HELPER_DIR")
	if dir == "" {
		t.Skip("run by TestGoroutinePanicLandsInCrashLog")
	}
	UpdateLogPath = filepath.Join(dir, "update.log")
	Version = "9.9.9"
	InstallCrashLog([]string{"watch", "--once"})
	go func() { panic("boom in a goroutine") }()
	select {}
}

func TestGoroutinePanicLandsInCrashLog(t *testing.T) {
	dir := useCrashDir(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelperProcess$")
	// The crashing child cannot remove its test home. Keep it under this test.
	cmd.Env = append(os.Environ(), "TMPDIR="+dir, "CCS_CRASH_HELPER_DIR="+dir)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("the helper should die of its panic: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "boom in a goroutine") {
		t.Errorf("the panic should still reach stderr: %s", out)
	}
	if _, err := os.Stat(CrashLogPath()); err == nil {
		t.Fatal("nothing should be in crash.log before a sweep")
	}
	SweepCrashes() // as the next ccs to start does
	data, err := os.ReadFile(CrashLogPath())
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	header, _, _ := strings.Cut(log, "\n")
	for _, want := range []string{"=== ", " crash · started ", "ccs 9.9.9", fmt.Sprintf("pid %d", cmd.Process.Pid), "ccs watch --once"} {
		if !strings.Contains(header, want) {
			t.Errorf("header %q lacks %q", header, want)
		}
	}
	for _, want := range []string{"panic: boom in a goroutine", "goroutine ", "TestCrashHelperProcess"} {
		if !strings.Contains(log, want) {
			t.Errorf("crash.log lacks %q:\n%s", want, log)
		}
	}
	if info, _ := os.Stat(CrashLogPath()); info.Mode().Perm() != 0o600 {
		t.Errorf("crash.log should be 0600, is %v", info.Mode().Perm())
	}
	if left, _ := os.ReadDir(CrashSpoolDir()); len(left) != 0 {
		t.Errorf("the spool should be empty after a sweep: %v", left)
	}
	SweepCrashes()
	if again, _ := os.ReadFile(CrashLogPath()); string(again) != log {
		t.Error("a second sweep must not copy the crash again")
	}
}

func TestSweepLeavesRunningAndDropsClean(t *testing.T) {
	useCrashDir(t)
	spool := CrashSpoolDir()
	os.MkdirAll(spool, 0o700)
	running := filepath.Join(spool, "111-1.log")
	clean := filepath.Join(spool, "222-1.log")
	os.WriteFile(running, []byte("started x · ccs 1 · pid 111 · ccs\n"), 0o600)
	os.WriteFile(clean, []byte("started x · ccs 1 · pid 222 · ccs hook stop\n"), 0o600)
	crashPIDAlive = func(pid int) bool { return pid == 111 }
	SweepCrashes()
	if _, err := os.Stat(running); err != nil {
		t.Error("a running process's spool file must stay")
	}
	if _, err := os.Stat(clean); err == nil {
		t.Error("a gone process that wrote nothing after its header should be dropped")
	}
	if _, err := os.Stat(CrashLogPath()); err == nil {
		t.Error("a clean exit is no crash")
	}
}

func TestCrashLogRotates(t *testing.T) {
	useCrashDir(t)
	os.MkdirAll(filepath.Dir(CrashLogPath()), 0o755)
	if err := os.WriteFile(CrashLogPath(), make([]byte, crashCap+1), 0o600); err != nil {
		t.Fatal(err)
	}
	RecordPanic("recovered", "a test", "oops", []byte("stack"))
	if info, err := os.Stat(CrashLogPath() + ".1"); err != nil || info.Size() != crashCap+1 {
		t.Errorf("the full log should move to .1: %v", err)
	}
	data, _ := os.ReadFile(CrashLogPath())
	if !strings.Contains(string(data), "panic in a test: oops") || len(data) > 400 {
		t.Errorf("a fresh log should start: %q", data)
	}
}

func TestUnseenCrashOnce(t *testing.T) {
	useCrashDir(t)
	if _, ok := UnseenCrash(); ok {
		t.Fatal("no crash.log is no crash")
	}
	RecordPanic("recovered", "a worker", "fine", nil)
	if _, ok := UnseenCrash(); ok {
		t.Error("a recovered panic isn't a crash")
	}
	RecordPanic("crash", "the TUI's Update", "bad", []byte("stack\n"))
	if _, ok := UnseenCrash(); !ok {
		t.Fatal("a new crash should be unseen")
	}
	if _, ok := UnseenCrash(); ok {
		t.Error("a crash should be mentioned once")
	}
}

// zombieChild starts a child that exits at once and is never waited for
// until the test ends, so it stays a zombie meanwhile.
func zombieChild(t *testing.T) int {
	t.Helper()
	if !zombieReadable {
		t.Skip("no process state to read on this platform")
	}
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Wait() })
	pid := cmd.Process.Pid
	for deadline := time.Now().Add(10 * time.Second); !Zombie(pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d never became a zombie", pid)
		}
	}
	return pid
}

func TestZombieCountsAsGone(t *testing.T) {
	pid := zombieChild(t)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("a zombie still answers kill -0, which is the bug: %v", err)
	}
	if crashPIDAlive(pid) {
		t.Error("a zombie must count as gone")
	}
	if !crashPIDAlive(os.Getpid()) {
		t.Error("this process is running")
	}
	if Zombie(os.Getpid()) || Zombie(0) || Zombie(-1) {
		t.Error("only a zombie is a zombie")
	}
}

func TestSweepTakesAZombiesSpool(t *testing.T) {
	useCrashDir(t)
	pid := zombieChild(t)
	spool := CrashSpoolDir()
	os.MkdirAll(spool, 0o700)
	file := filepath.Join(spool, fmt.Sprintf("%d-1.log", pid))
	os.WriteFile(file, []byte(fmt.Sprintf("started x · ccs 1 · pid %d · ccs list-notices\nfatal error: concurrent map writes\n", pid)), 0o600)
	SweepCrashes()
	if _, err := os.Stat(file); err == nil {
		t.Error("a zombie's spool file should be swept")
	}
	data, _ := os.ReadFile(CrashLogPath())
	if !strings.Contains(string(data), "concurrent map writes") || !strings.Contains(string(data), "ccs list-notices") {
		t.Errorf("its crash should reach crash.log:\n%s", data)
	}
}
