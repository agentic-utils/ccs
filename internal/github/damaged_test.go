package github

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/agentic-utils/ccs/internal/state"
)

func damagedFixture(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	settings, update, act := state.SettingsPath, state.UpdateLogPath, state.ActivityLogPath
	state.SettingsPath, state.UpdateLogPath, state.ActivityLogPath = filepath.Join(dir, "settings.json"), filepath.Join(dir, "update.log"), filepath.Join(dir, "activity.log")
	t.Cleanup(func() { state.SettingsPath, state.UpdateLogPath, state.ActivityLogPath = settings, update, act })
}

func TestDamagedRecordsAreKeptByEveryWriter(t *testing.T) {
	const bad = `{"claims":{"https://github.com/acme/api/pull/1":[{"sess`
	yes := func() bool { return true }
	for name, c := range map[string]struct {
		path  func() string
		write func() error
	}{
		"claims":         {ClaimsPath, func() error { return WithClaims(func(*ClaimsFile) bool { return yes() }) }},
		"depends":        {DependsPath, func() error { return WithDepends(func(*DependsFile) bool { return yes() }) }},
		"nudges":         {NudgesPath, func() error { return withNudgeState(func(*nudgeState) bool { return yes() }) }},
		"restart claims": {heldClaimsPath, func() error { return saveHeldClaims(map[string]heldClaims{"s": {PID: 1}}) }},
		"watch state":    {PRWatchStatePath, func() error { return SavePRWatchState(PRWatchState{PRs: map[string]*WatchedPR{}}) }},
	} {
		t.Run(name, func(t *testing.T) {
			damagedFixture(t)
			path := c.path()
			os.WriteFile(path, []byte(bad), 0o600)
			if err := c.write(); err != nil {
				t.Fatal(err)
			}
			kept, _ := filepath.Glob(path + ".damaged-*")
			if len(kept) != 1 {
				t.Fatalf("one copy should be kept: %v", kept)
			}
			if b, _ := os.ReadFile(kept[0]); string(b) != bad {
				t.Errorf("the copy is %q", b)
			}
			if d := state.TakeDamaged(); len(d) != 1 || d[0].Path != path {
				t.Errorf("the user is told once: %v", d)
			}
		})
	}
}

func TestUnreadableRecordsRefuseTheChange(t *testing.T) {
	damagedFixture(t)
	never := func() bool { t.Error("the change shouldn't run"); return true }
	for path, change := range map[string]func() error{
		ClaimsPath():  func() error { return WithClaims(func(*ClaimsFile) bool { return never() }) },
		DependsPath(): func() error { return WithDepends(func(*DependsFile) bool { return never() }) },
		NudgesPath():  func() error { return withNudgeState(func(*nudgeState) bool { return never() }) },
	} {
		if err := os.Symlink(path, path); err != nil { // a loop: unreadable to root too
			t.Fatal(err)
		}
		if change() == nil {
			t.Errorf("%s: want an error", filepath.Base(path))
		}
		if to, err := os.Readlink(path); err != nil || to != path {
			t.Errorf("%s changed: %v", filepath.Base(path), err)
		}
	}
}
