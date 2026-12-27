package github

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// ccs watch backed off on GitHub's rate limit, its pass stuck in a gh that
// hangs (here the rate_limit recheck), stops within a couple of seconds of
// SIGTERM: the hung gh is killed, nothing half-done is saved, and the lock
// is free again. It once ignored SIGTERM for over 30 seconds.
func TestWatchStopsPromptlyOnSIGTERMWhileBackedOff(t *testing.T) {
	dir := t.TempDir()
	oldSettings, oldUpdate, oldGH, oldTick, oldDrain := state.SettingsPath, state.UpdateLogPath, RunGH, SessionTick, SessionTickDrain
	oldStop := watchStopContext
	oldClaims, oldSelves := AutoClaim, threadSelves
	state.SettingsPath = filepath.Join(dir, "settings.json")
	state.UpdateLogPath = filepath.Join(dir, "update.log")
	SessionTick, SessionTickDrain = nil, nil
	resetChecked()
	t.Cleanup(func() {
		state.SettingsPath, state.UpdateLogPath, RunGH, SessionTick, SessionTickDrain = oldSettings, oldUpdate, oldGH, oldTick, oldDrain
		watchStopContext = oldStop
		AutoClaim, threadSelves = oldClaims, oldSelves
		resetChecked()
	})

	// A gh that hangs, through the real RunGH, so the test sees the
	// command itself killed and not a stub giving up.
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "gh-calls")
	script := "#!/bin/sh\necho \"$*\" >> '" + calls + "'\nexec sleep 60\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	RunGH = defaultRunGH

	// Backed off for half an hour on every resource, as after a refusal.
	until := time.Now().Add(30 * time.Minute)
	for _, r := range []string{"search", "core", "graphql"} {
		noteRateLimit(r, until)
	}

	ready := make(chan struct{})
	watchStopContext = func() (context.Context, context.CancelFunc) {
		ctx, cancel := oldStop() // the real handler, so the real signal is caught
		close(ready)
		return ctx, cancel
	}
	result := make(chan int, 1)
	go func() {
		result <- RunWatch([]string{"--author", "someone", "--interval", "1h", "--streams=false", "--no-nudge", "--no-auto-claim"})
	}()
	<-ready
	// Wait until the pass is inside the hung gh.
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(calls)
		if strings.Contains(string(b), "rate_limit") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pass never reached gh; calls: %q", b)
		}
		time.Sleep(10 * time.Millisecond)
	}

	sent := time.Now()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-result:
		if code != 0 {
			t.Errorf("exit %d, want 0", code)
		}
		if took := time.Since(sent); took > 3*time.Second {
			t.Errorf("stopped %s after SIGTERM, want within a couple of seconds", took.Round(time.Millisecond))
		}
	case <-time.After(15 * time.Second):
		t.Fatal("ccs watch still running 15s after SIGTERM")
	}

	if _, ok := LoadPRWatchState(); ok {
		t.Error("a pass cut short saved pr-watch.json")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) > 0 {
		t.Errorf("temp files left behind: %v", left)
	}
	lock, err := LockPRWatch()
	if err != nil {
		t.Fatalf("the lock wasn't released: %v", err)
	}
	lock.Close()
	if b, _ := os.ReadFile(calls); strings.Count(string(b), "\n") != 1 {
		t.Errorf("gh run again after the stop: %q", b)
	}
}

// Once stopped, gh is never started and ghCall fails at once.
func TestGHCallRefusesOnceStopped(t *testing.T) {
	oldGH := RunGH
	t.Cleanup(func() { RunGH = oldGH })
	ran := false
	RunGH = func(...string) ([]byte, error) { ran = true; return nil, nil }
	ctx, cancel := context.WithCancel(context.Background())
	restore := setGHContext(ctx)
	defer restore()
	cancel()
	if _, err := ghCall("api", "user"); err != ErrStopped {
		t.Errorf("err %v, want ErrStopped", err)
	}
	if ran {
		t.Error("gh ran after the stop")
	}
}

// The watch loop's sleep between passes ends with the stop.
func TestSleepCtxEndsWithTheStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	start := time.Now()
	if sleepCtx(ctx, time.Hour) {
		t.Error("sleep said it was whole")
	}
	if time.Since(start) > 2*time.Second {
		t.Error("sleep outlived the stop")
	}
}
