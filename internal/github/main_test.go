package github

import (
	"errors"
	"github.com/agentic-utils/ccs/internal/sessions"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/testenv"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// TestMain keeps tests off the machine's own files and gh, as in tui's
// TestMain: logs, settings and the watcher's state go to a temp folder.
func TestMain(m *testing.M) {
	StackGH = func(args ...string) ([]byte, error) {
		path := args[1]
		return []byte(`{"number":` + path[strings.LastIndexByte(path, '/')+1:] + `}`), nil
	}
	cleanHome := testenv.Start()
	sessions.ProfileHomes = func() []string { return nil } // never the machine's cswap profiles
	os.Setenv("CCS_NO_STATS", "1")                         // feature stats are tested in internal/stats; nothing else writes them
	dir, _ := os.MkdirTemp("", "ccs-test-github")
	sessions.CswapSequencePath = func() string { return filepath.Join(dir, "cswap-sequence.json") } // never the machine's cswap slots
	sessions.DefaultClaudeJSON = func() string { return filepath.Join(dir, "claude.json") }         // never the machine's login
	state.UpdateLogPath = filepath.Join(dir, "update.log")
	state.ActivityLogPath = filepath.Join(dir, "activity.log")
	state.TreeWidthLogPath = filepath.Join(dir, "tree-width.jsonl")
	state.SettingsPath = filepath.Join(dir, "settings.json")
	state.SleepClock = func() (time.Duration, time.Duration, bool) { return 0, time.Hour, true } // never this machine's sleeps
	state.MarksPath = filepath.Join(dir, "sessions.json")
	// ccs prs checks only the claims' pids (github.LiveAmong): through each test's LiveByPID stub.
	runningNow = func() map[string]string { return nil } // never the machine's sessions
	LiveAmong = func([]int) map[int]PRClaim { return LiveByPID() }
	SendClaimNotice = func(PRClaim, string) error { return nil } // a taken claim's notice never reaches a real session
	Reachable = func() bool { return true }                      // never the network
	statusDir, _ := os.MkdirTemp("", "ccs-test-statusline")
	StatusLineDir = func() string { return statusDir } // never the real TMPDIR the status line reads
	Login = func() (string, error) { return "", errors.New("tests ask gh nothing") }
	// No test reads the machine's own transcripts for who opened or merged a PR.
	transcript.GetProjectsDir = func() string { return filepath.Join(dir, "projects") }
	transcript.AgyHome = func() string { return filepath.Join(dir, "agy") }
	code := m.Run()
	os.RemoveAll(dir)
	cleanHome()
	os.Exit(code)
}
