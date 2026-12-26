package usage

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/testenv"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// TestMain keeps tests off the machine's own files.
func TestMain(m *testing.M) {
	cleanHome := testenv.Start()
	dir, _ := os.MkdirTemp("", "ccs-test-usage")
	state.UpdateLogPath = filepath.Join(dir, "update.log")
	state.ActivityLogPath = filepath.Join(dir, "activity.log")
	state.SettingsPath = filepath.Join(dir, "settings.json")
	state.MarksPath = filepath.Join(dir, "sessions.json")
	state.SleepClock = func() (time.Duration, time.Duration, bool) { return 0, time.Hour, true }
	pointAt(dir)
	code := m.Run()
	os.RemoveAll(dir)
	cleanHome()
	os.Exit(code)
}

func pointAt(dir string) {
	transcript.GetProjectsDir = func() string { return filepath.Join(dir, "projects") }
	transcript.CodexHome = func() string { return filepath.Join(dir, "codex") }
	transcript.AgyHome = func() string { return filepath.Join(dir, "agy") }
	Dir = func() string { return filepath.Join(dir, "usage") }
}
