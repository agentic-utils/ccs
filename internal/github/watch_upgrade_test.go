package github

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

func TestWatchReplacement(t *testing.T) {
	dir := t.TempDir()
	old, next, link := filepath.Join(dir, "old"), filepath.Join(dir, "new"), filepath.Join(dir, "ccs")
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if watchReplacement(link)() {
		t.Fatal("missing at startup")
	}
	write(old, "one")
	write(next, "two")
	if err := os.Symlink(old, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if got := watchBinaryPath(old, old); got != link {
		t.Errorf("direct invocation lost link: %s", got)
	}
	path := watchBinaryPath(old, "ccs")
	if path != link {
		t.Fatalf("lost launch link: %s", path)
	}
	changed := watchReplacement(path)
	if changed() {
		t.Fatal("unchanged")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if changed() {
		t.Fatal("missing during upgrade")
	}
	if err := os.Symlink(next, link); err != nil {
		t.Fatal(err)
	}
	if !changed() || changed() {
		t.Fatal("expected one warning after relink")
	}
	if watchBinaryPath(old, "ccs") != old {
		t.Fatal("followed unrelated PATH binary")
	}
	direct := watchReplacement(old)
	if err := os.Rename(next, old); err != nil {
		t.Fatal(err)
	}
	if !direct() || direct() {
		t.Fatal("expected one warning after rename")
	}
	inplace := watchReplacement(old)
	write(old, "three")
	if !inplace() {
		t.Fatal("missed in-place change")
	}
}

// upgradeEnv is a fake ccs binary, and logs and events in a temp folder.
func upgradeEnv(t *testing.T) (bin string, replace func(), events func() string) {
	t.Helper()
	claimEnv(t)
	dir := t.TempDir()
	oldUpdate, oldVersion, oldBinary := state.UpdateLogPath, state.Version, watchBinaryVersion
	state.UpdateLogPath, state.Version = filepath.Join(dir, "update.log"), "1.0.0"
	t.Cleanup(func() { state.UpdateLogPath, state.Version, watchBinaryVersion = oldUpdate, oldVersion, oldBinary })
	bin = filepath.Join(dir, "ccs")
	content := "x"
	replace = func() {
		t.Helper()
		content += "x" // another size, whatever the clock's resolution
		if err := os.WriteFile(bin, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	replace()
	return bin, replace, func() string { b, _ := os.ReadFile(PREventsPath()); return string(b) }
}

// Run by hand, a replaced binary is told of once and never ends the watch.
func TestWatchRestartByHandOnlyWarns(t *testing.T) {
	bin, replace, events := upgradeEnv(t)
	t.Setenv(WatchAgentEnv, "")
	watchBinaryVersion = func(string) (string, error) { return "1.1.0", nil }
	due := watchRestartDue(bin)
	replace()
	if due(time.Now()) || due(time.Now()) {
		t.Error("nothing would start it again")
	}
	if s := events(); strings.Count(s, "watch_restart_required") != 1 || !strings.Contains(s, "rerun ccs watch") {
		t.Errorf("one warning: %q", s)
	}
}

// Under the agent it restarts only into another version that runs.
func TestWatchRestartUnderTheAgent(t *testing.T) {
	bin, replace, events := upgradeEnv(t)
	t.Setenv(WatchAgentEnv, "1")
	version, verr := "1.0.0", error(nil)
	asked := 0
	watchBinaryVersion = func(string) (string, error) { asked++; return version, verr }
	due := watchRestartDue(bin)
	now := time.Now()
	if due(now) || asked != 0 {
		t.Errorf("not replaced: asked %d", asked)
	}
	replace() // the same version installed again
	if due(now) || due(now) || asked != 1 || events() != "" {
		t.Errorf("the same version: asked %d, %q", asked, events())
	}
	replace() // half an upgrade
	verr = errors.New("exec format error")
	if due(now) || due(now) || asked != 3 {
		t.Errorf("one that doesn't run is tried again, not restarted into: asked %d", asked)
	}
	if s := events(); strings.Count(s, "watch_restart_required") != 1 || !strings.Contains(s, "exec format error") {
		t.Errorf("told of once: %q", s)
	}
	version, verr = "1.1.0", nil
	if !due(now) {
		t.Error("the new version runs: restart")
	}
}

func TestWatchBinaryVersion(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "ccs")
	for _, c := range []struct{ script, want string }{
		{"#!/bin/sh\necho 'ccs v1.2.3'\n", "1.2.3"},
		{"#!/bin/sh\necho nonsense\n", ""},
		{"#!/bin/sh\nexit 1\n", ""},
	} {
		if err := os.WriteFile(bin, []byte(c.script), 0o755); err != nil {
			t.Fatal(err)
		}
		if v, err := watchBinaryVersion(bin); v != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%q: %q %v", c.script, v, err)
		}
	}
	if _, err := watchBinaryVersion(bin + "-missing"); err == nil {
		t.Error("a missing binary doesn't run")
	}
}

// The restart comes after a pass that saved its state, once no session tick
// can start another close and those started have finished; its exit is a
// failure, which launchd starts again.
func TestWatchExitsForTheNewVersionBetweenPasses(t *testing.T) {
	upgradeEnv(t)
	oldGH, oldTick, oldDrain, oldUpgrade := RunGH, SessionTick, SessionTickDrain, watchUpgrade
	oldClaims, oldSelves := AutoClaim, threadSelves
	t.Cleanup(func() { AutoClaim, threadSelves = oldClaims, oldSelves })
	t.Cleanup(func() { RunGH, SessionTick, SessionTickDrain, watchUpgrade = oldGH, oldTick, oldDrain, oldUpgrade })
	RunGH = func(...string) ([]byte, error) { return []byte("[]"), nil }
	drained, saved, late := false, false, false
	SessionTick = func(SessionTickOpts) error { late = late || drained; return nil }
	SessionTickDrain = func() {
		_, saved = LoadPRWatchState()
		time.Sleep(50 * time.Millisecond) // ticks come every 5ms: none may now
		drained = true
	}
	watchUpgrade = func() func(time.Time) bool {
		n := 0
		return func(time.Time) bool { n++; return n > 1 }
	}
	code := RunWatch([]string{"--author", "someone", "--interval", "5ms", "--streams=false", "--no-nudge", "--no-auto-claim"})
	if code != watchUpgradeExit || code == 0 {
		t.Errorf("exit %d, want %d", code, watchUpgradeExit)
	}
	if !drained || !saved || late {
		t.Errorf("drained %v, state saved before %v, a tick after the drain %v", drained, saved, late)
	}
	lock, err := LockPRWatch()
	if err != nil {
		t.Fatalf("the lock wasn't released for the new version: %v", err)
	}
	lock.Close()
}

func TestAgentStorageFailure(t *testing.T) {
	t.Setenv(WatchAgentEnv, "1")
	old := state.SettingsPath
	defer func() { state.SettingsPath = old }()
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	if err := os.Mkdir(prWatchLockPath(), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := LockPRWatch()
	if err == nil {
		f.Close()
		t.Fatal("locked directory")
	}
	if watchLockRefused(err) == 0 {
		t.Fatal("storage failure stops launchd retries")
	}
}
