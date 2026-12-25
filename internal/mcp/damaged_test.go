package mcp

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

func TestDamagedRecordsAreKeptByEveryWriter(t *testing.T) {
	const bad = `{"messages":[{"id":"m-`
	now := time.Now()
	for name, c := range map[string]struct {
		path  func() string
		write func() error
	}{
		"messages":      {func() string { return messagesPath() }, func() error { return withMessages(func(*msgStore) bool { return true }) }},
		"waits":         {func() string { return waitsPath() }, func() error { return setWait("s", "worker", now.Add(time.Hour), "a deploy", now) }},
		"child notices": {func() string { return childNoticesPath() }, func() error { return withChildNotices(func(*childNotices) bool { return true }) }},
		"auto-restarts": {outdatedPath, func() error { return outdatedState{Restarts: map[string]carriedRestart{}}.save() }},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			settings, update, act := state.SettingsPath, state.UpdateLogPath, state.ActivityLogPath
			state.SettingsPath, state.UpdateLogPath, state.ActivityLogPath = filepath.Join(dir, "settings.json"), filepath.Join(dir, "update.log"), filepath.Join(dir, "activity.log")
			t.Cleanup(func() { state.SettingsPath, state.UpdateLogPath, state.ActivityLogPath = settings, update, act })
			path := c.path()
			if filepath.Dir(path) != dir {
				t.Fatalf("%s isn't in the test's folder", path)
			}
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
