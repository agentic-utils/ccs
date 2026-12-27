package sessions

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/testenv"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// TestMain keeps tests off the machine: no real logs, settings, tabs,
// processes, Codex or link handler, as in tui's TestMain. A test that needs
// one of these stubs it itself.
func TestMain(m *testing.M) {
	cleanHome := testenv.Start()
	proc.MayRun = func(string) bool { return true }          // never the machine's own processes
	StartedUnder = func(int, time.Time) bool { return true } // an open call stays busy; approval tests stub their own
	dir, _ := os.MkdirTemp("", "ccs-test-sessions")
	CswapSequencePath = func() string { return filepath.Join(dir, "cswap-sequence.json") } // never the machine's cswap slots
	DefaultClaudeJSON = func() string { return filepath.Join(dir, "claude.json") }         // never the machine's login
	state.UpdateLogPath = filepath.Join(dir, "update.log")
	state.ActivityLogPath = filepath.Join(dir, "activity.log")
	state.SettingsPath = filepath.Join(dir, "settings.json")
	state.SleepClock = func() (time.Duration, time.Duration, bool) { return 0, time.Hour, true } // never this machine's sleeps
	state.MarksPath = filepath.Join(dir, "sessions.json")
	SlackStateDir = func() string { return filepath.Join(dir, "slack-inbox") } // never the machine's Slack subscriptions
	state.LaunchDir = func() string { return filepath.Join(dir, "launch") }
	OpenRecordPath = filepath.Join(dir, "open-sessions.json")
	HostProcOf = func(int) *HostProc { return nil } // never this machine's terminals
	HostOf = func(int, string) string { return "" }
	ListAgents = func() (map[string]BgSession, error) { return nil, nil }
	T3Link = func(int) (string, error) { return "", errors.New("no T3 Code in tests") }
	OpenApp = func(string) error { return errors.New("tests open nothing") }
	LinkAppPath = func() string { return filepath.Join(dir, "CCS Links.app") }
	Lsregister = "/bin/false"
	FocusLinkTTY = func(string) error { return errors.New("tests focus nothing") }
	ITermRunning = func() bool { return false }
	URLHandlerApp = func() string { return "" }
	OpenLaunchTab = func(string) (string, error) { return "", errors.New("tests open no tabs") }
	RetypeLauncher = func(string, string) error { return errors.New("tests type into no tabs") }
	CheckLaunchShell = func() error { return nil }
	CloseTab = func(Tab) TabClose { return TabNotFound }
	ttyGone = func(string) bool { return false } // the made-up ttys of tests all exist
	FocusTTY = func(string, bool) bool { return false }
	TmuxRun = func(...string) (string, error) { return "", errors.New("tests run no tmux") }
	ITermAPI = func() (iTermAPI, error) { return nil, errors.New("tests talk to no iTerm") }
	ITermSessionTTYs = func() (map[string]string, error) { return nil, errors.New("tests ask no iTerm") }
	ITermCookie = func() (string, string, error) { return "", "", errors.New("tests ask no iTerm") }
	ExecScript = func(string) error { return errors.New("tests exec nothing") }
	SpawnRestartHelper = func(string, int, string, time.Duration, string) error { return errors.New("tests spawn no helper") }
	SpawnListNotifier = func() error { return errors.New("tests spawn no helper") }
	CodexQueue = func(string, string) error { return errors.New("tests queue nothing") }
	CodexQueueWithin = func(id, text string, _ time.Duration) error { return CodexQueue(id, text) }
	transcript.AgyHome = func() string { return filepath.Join(dir, "agy") }
	LiveAgySessions = func() map[string]LiveSession { return nil }
	AgyPresenceLocks = func() map[int]string { return nil }
	LiveCodexSessions = func() map[string]LiveSession { return nil }
	transcript.CodexHome = func() string { return filepath.Join(dir, "codex") }
	transcript.CodexProcCwd = func(int) string { return "" }
	proc.PsAll = func() (string, error) { return "", nil }
	proc.Argv = func(int) ([]string, error) { return nil, errors.New("no process arguments in tests") }
	BridgeIDOf = func(string) string { return "" } // never this machine's Remote Control
	RunCloudCLI = func(string, string, string, string, string) (string, error) {
		return "", errors.New("tests start no cloud sessions")
	}
	GitHubRepoOf = func(string) (string, error) { return "", errors.New("tests read no git remotes") }
	ProfileHomes = func() []string { return nil }                                     // never the machine's cswap profiles
	LookCswap = func() (string, error) { return "", errors.New("no cswap in tests") } // a test that needs one stubs it
	proc.PsTree = func() (string, error) { return "", nil }
	RunningNames = func() map[string]string { return nil }            // never this machine's sessions
	CallingSession = func() (Caller, bool) { return Caller{}, false } // never this machine's sessions
	SenderSession = func() (Caller, bool) { return Caller{}, false }  // never this machine's sessions
	proc.TTYOf = func(int) string { return "" }
	proc.SignalPID = func(int, syscall.Signal) error { return errors.New("tests signal nothing") }
	code := m.Run()
	os.RemoveAll(dir)
	cleanHome()
	os.Exit(code)
}
