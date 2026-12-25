package transcript

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// realBinDir is where the bin goes outside tests; bin_test.go points the
// projects folder at a temp one first.
var realBinDir = BinDir

// TestMain keeps tests off the machine's own files: logs, settings and
// Codex's data folder go to a temp folder, as in tui's TestMain.
func TestMain(m *testing.M) {
	for _, k := range []string{"TERM_PROGRAM", "LC_TERMINAL", "ITERM_SESSION_ID", "TMUX", "CODEX_THREAD_ID", "ANTIGRAVITY_CONVERSATION_ID", "ANTIGRAVITY_APP_DATA_DIR"} {
		os.Unsetenv(k)
	}
	dir, _ := os.MkdirTemp("", "ccs-test-transcript")
	state.UpdateLogPath = filepath.Join(dir, "update.log")
	state.ActivityLogPath = filepath.Join(dir, "activity.log")
	state.SettingsPath = filepath.Join(dir, "settings.json")
	BinDir = func() string { return filepath.Join(dir, "bin") }                                  // never the machine's bin
	state.SleepClock = func() (time.Duration, time.Duration, bool) { return 0, time.Hour, true } // never this machine's sleeps
	state.MarksPath = filepath.Join(dir, "sessions.json")
	state.LaunchDir = func() string { return filepath.Join(dir, "launch") }
	CodexHome = func() string { return filepath.Join(dir, "codex") }
	AgyHome = func() string { return filepath.Join(dir, "agy") }
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
