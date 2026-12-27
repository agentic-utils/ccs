package mcp

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/testenv"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Hook test state, read by the stubs TestMain installs: otherPeer makes the
// hook see another user listening; testClock, non-zero, is the hook's clock
// (unix ns), moved on by its sleeps; testOwnFile is its own session file;
// testParent, non-zero, is its parent pid (its claude).
var (
	otherPeer   atomic.Bool
	testClock   atomic.Int64
	testOwnFile atomic.Pointer[ownFile]
	testParent  atomic.Int64
)

// TestMain keeps tests off the machine, as in tui's TestMain: launch_session
// and close_session reach sessions' tab and process hooks, so those are
// stubbed, and logs, settings and Codex's folder go to a temp folder.
// realSendTodoNudge is sendTodoNudge before TestMain stubs it, for the
// tests that deliver to an inbox in a temp folder.
var realSendTodoNudge func(TriageRow, string) error

func TestMain(m *testing.M) {
	cleanHome := testenv.Start()
	sessions.ProfileHomes = func() []string { return nil }            // never the machine's cswap profiles
	proc.MayRun = func(string) bool { return true }                   // never the machine's own processes
	sessions.StartedUnder = func(int, time.Time) bool { return true } // an open Codex or agy call stays busy
	os.Setenv("CCS_NO_STATS", "1")                                    // feature stats are tested in internal/stats; nothing else writes them
	// ccs prs checks only the claims' pids (github.LiveAmong): through each test's LiveByPID stub.
	github.LiveAmong = func([]int) map[int]github.PRClaim { return github.LiveByPID() }
	github.Reachable = func() bool { return true }                             // never the network
	github.SendClaimNotice = func(github.PRClaim, string) error { return nil } // a taken claim's notice never reaches a real session
	statusDir, _ := os.MkdirTemp("", "ccs-test-statusline")
	github.StatusLineDir = func() string { return statusDir } // never the real TMPDIR the status line reads
	dir, _ := os.MkdirTemp("", "ccs-test-mcp")
	sessions.CswapSequencePath = func() string { return filepath.Join(dir, "cswap-sequence.json") } // never the machine's cswap slots
	sessions.DefaultClaudeJSON = func() string { return filepath.Join(dir, "claude.json") }         // never the machine's login
	state.UpdateLogPath = filepath.Join(dir, "update.log")
	state.ActivityLogPath = filepath.Join(dir, "activity.log")
	state.TreeWidthLogPath = filepath.Join(dir, "tree-width.jsonl")
	sessions.OpenRecordPath = filepath.Join(dir, "open-sessions.json") // close marks go beside it
	sessions.HostProcOf = func(int) *sessions.HostProc { return nil }  // never this machine's terminals
	state.SettingsPath = filepath.Join(dir, "settings.json")
	state.SleepClock = func() (time.Duration, time.Duration, bool) { return 0, time.Hour, true } // never this machine's sleeps
	state.MarksPath = filepath.Join(dir, "sessions.json")
	sessions.SlackStateDir = func() string { return filepath.Join(dir, "slack-inbox") } // never the machine's Slack subscriptions
	state.LaunchDir = func() string { return filepath.Join(dir, "launch") }
	sessions.RunningNames = func() map[string]string { return nil }                    // never this machine's sessions
	agyHooksPath = func() string { return filepath.Join(dir, "gemini", "hooks.json") } // never the machine's agy hooks
	startingTabs = func() []sessions.StartingTab { return nil }                        // no launch is starting unless a test says so
	startingConvs = func([]string) []transcript.Conversation { return nil }
	// ccs watch has known every session for long, unless a test says otherwise (firstSightHold).
	readWatchFirstSeen = watchFirstSeen
	watchFirstSeen = func() func(string) (time.Time, bool) {
		return func(string) (time.Time, bool) { return time.Time{}, true }
	}
	sessions.TmuxRun = func(...string) (string, error) { return "", errors.New("tests run no tmux") }
	sessions.OpenLaunchTab = func(string) (string, error) { return "", errors.New("tests open no tabs") }
	cloudLaunchFn = func(sessions.LaunchOpts) (sessions.CloudSession, error) {
		return sessions.CloudSession{}, errors.New("tests start no cloud sessions")
	}
	sessions.BridgeIDOf = func(string) string { return "" } // never this machine's Remote Control
	sessions.RunCloudCLI = func(string, string, string, string, string) (string, error) {
		return "", errors.New("tests start no cloud sessions")
	}
	sessions.RetypeLauncher = func(string, string) error { return errors.New("tests type into no tabs") }
	sessions.CheckLaunchShell = func() error { return nil }
	sessions.CloseTab = func(sessions.Tab) sessions.TabClose { return sessions.TabNotFound }
	sessions.SpawnRestartHelper = func(string, int, string, time.Duration, string) error { return errors.New("tests spawn no helper") }
	sessions.SpawnListNotifier = func() error { return errors.New("tests spawn no helper") }
	realSendTodoNudge = sendTodoNudge
	sendTodoNudge = func(TriageRow, string) error { return errors.New("tests nudge no real session") }
	sessions.FocusTTY = func(string, bool) bool { return false }
	sessions.FindTerminal = func(int) sessions.Terminal { return sessions.Terminal{} }
	Launchctl = func(...string) (string, error) { return "", errors.New("tests run no launchctl") }
	LaunchAgentsDir = func() string { return filepath.Join(dir, "LaunchAgents") }
	sessions.SendKeys = func(sessions.Terminal, string, bool) error { return errors.New("tests type into no terminals") }
	sessions.ClearInput = func(sessions.Terminal) error { return nil }
	sessions.ClearDelay = 0
	sessions.CodexQueue = func(string, string) error { return errors.New("tests queue nothing") }
	sessions.CodexQueueWithin = func(id, text string, _ time.Duration) error { return sessions.CodexQueue(id, text) }
	sessions.LiveCodexSessions = func() map[string]sessions.LiveSession { return nil }
	prsNow = func([]string) map[string]string { return nil } // tests ask GitHub nothing: triage keeps the saved state's word
	transcript.AgyHome = func() string { return filepath.Join(dir, "agy") }
	sessions.LiveAgySessions = func() map[string]sessions.LiveSession { return nil }
	sessions.AgyPresenceLocks = func() map[int]string { return nil }
	liveSessions = func() map[string]sessions.LiveSession { return nil }
	procStart = func(int) (time.Time, bool) { return time.Time{}, false } // never a real ps
	// A hook's own wait reads as over (another session), so a hook its test
	// left behind stops at its first redial; tests of redialling set
	// testOwnFile. The hook's stubs are set once here and read test state
	// through atomics, so a hook still running from a test never races the
	// next one's set-up.
	hookSessionFile = func() (sessions.SessionFile, error) {
		if f := testOwnFile.Load(); f != nil {
			return f.file(), nil
		}
		return sessions.SessionFile{}, nil
	}
	hookNow = func() time.Time {
		if v := testClock.Load(); v != 0 {
			return time.Unix(0, v)
		}
		return time.Now()
	}
	hookSleep = func(d time.Duration) {
		if testClock.Load() != 0 {
			testClock.Add(int64(d))
			d = time.Millisecond
		}
		time.Sleep(d)
	}
	hookRedial = 20 * time.Millisecond
	hookParent = func() int {
		if v := testParent.Load(); v != 0 {
			return int(v)
		}
		return os.Getppid()
	}
	handoffFresh.Store(0)                            // a handoff a test leaves behind never makes a later hook wait; stubHandoffFresh turns it on
	hookPeerUID = func(c net.Conn) (uint32, error) { // otherPeer makes the listener another user
		if otherPeer.Load() {
			return uint32(os.Getuid()) + 1, nil
		}
		return peerUID(c)
	}
	openPreview = func(string) {}           // never a real browser
	sock, _ := os.MkdirTemp("/tmp", "ccsh") // a socket path must be short
	hookSockPath = func() string { return filepath.Join(sock, "h.sock") }
	claudeSettingsPath = func() string { return filepath.Join(dir, "claude-settings.json") }
	transcript.CodexHome = func() string { return filepath.Join(dir, "codex") }
	proc.PsAll = func() (string, error) { return "", nil }
	proc.Argv = func(int) ([]string, error) { return nil, errors.New("no process arguments in tests") }
	proc.PsTree = func() (string, error) { return "", nil }
	sessions.CallingSession = func() (sessions.Caller, bool) { return sessions.Caller{}, false } // never this machine's sessions
	sessions.DefaultLaunchParent = func(string) (sessions.Caller, bool) { return sessions.Caller{}, false }
	sessions.SenderSession = func() (sessions.Caller, bool) { return sessions.Caller{}, false } // never this machine's sessions
	proc.TTYOf = func(int) string { return "" }
	proc.SignalPID = func(int, syscall.Signal) error { return errors.New("tests signal nothing") }
	code := m.Run()
	os.RemoveAll(dir)
	os.RemoveAll(sock)
	cleanHome()
	os.Exit(code)
}
