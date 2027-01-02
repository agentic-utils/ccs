package tui

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/selfupdate"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/testenv"
	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/agentic-utils/ccs/internal/usage"
)

// testReleaseKey stands in for CI's signing key: TestMain makes ccs trust it.
var testReleaseKey = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))

// firstOfBatch runs the first command of a tea.Batch (the upgrade itself;
// the rest is the 1s redraw tick, which would just sleep).
func firstOfBatch(cmd tea.Cmd) tea.Msg {
	if batch, ok := cmd().(tea.BatchMsg); ok {
		return batch[0]()
	}
	return cmd()
}

func appendTo(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func TestMain(m *testing.M) {
	briefTick = func(time.Duration, briefExpired) tea.Cmd { return nil }
	github.StackGH = func(args ...string) ([]byte, error) {
		path := args[1]
		return []byte(`{"number":` + path[strings.LastIndexByte(path, '/')+1:] + `}`), nil
	}
	cleanHome := testenv.Start()
	sessions.ProfileHomes = func() []string { return nil }            // never the machine's cswap profiles
	proc.MayRun = func(string) bool { return true }                   // never the machine's own processes
	sessions.StartedUnder = func(int, time.Time) bool { return true } // an open Codex or agy call stays busy
	os.Setenv("CCS_NO_STATS", "1")                                    // feature stats are tested in internal/stats; nothing else writes them
	stats.NoBackground()
	// ccs prs checks only the claims' pids (github.LiveAmong): through each test's LiveByPID stub.
	github.LiveAmong = func([]int) map[int]github.PRClaim { return github.LiveByPID() }
	github.Reachable = func() bool { return true }                                    // never the network
	github.SendClaimNotice = func(github.PRClaim, string) error { return nil }        // a taken claim's notice never reaches a real session
	boardFetch = func(time.Time) (github.Board, error) { return github.Board{}, nil } // ^G never asks gh; board_test.go sets its rows
	fetchPRPage = func(string, string, bool) (github.PRPage, error) {
		return github.PRPage{}, errors.New("no GitHub in tests")
	} // the PR screen never asks gh
	fetchPRFiles = func(string) ([]github.PRFile, error) { return nil, errors.New("no GitHub in tests") }
	cachedPRPage = func(string) (github.PRPage, bool) { return github.PRPage{}, false } // never the machine's saved pages
	ghBackoff = func(time.Time) []string { return nil }                                 // never the machine's gh-limit.json
	statusDir, _ := os.MkdirTemp("", "ccs-test-statusline")
	github.StatusLineDir = func() string { return statusDir } // never the real TMPDIR the status line reads
	claimHold = func() {}                                     // a test never takes the real hold lock or sockets
	github.MergeLookup = func([]string) (map[string]github.PRInfo, error) {
		return nil, errors.New("no GitHub in tests")
	} // nor does merging marked PRs
	footprint = func() (uint64, uint64) { return 0, 0 } // applyRefresh never forces a collection in a test; memlimit_test.go turns it on
	newBorrower = func() paneBorrower { return nil }    // a test never moves a tmux pane
	revealFile = func(string) error { return errors.New("tests never open the file manager") }
	foldsTop = false // most tests' sessions are old and not running: tree_test.go turns the list's own fold on
	pbcopy = func(string) error { return errors.New("tests never write the clipboard") }
	webOpen = func(string) {} // ^T B never opens a browser in a test
	osc52 = func(string) {}
	// Keep tests from writing into the real update log.
	dir, _ := os.MkdirTemp("", "ccs-test-log")
	sessions.CswapSequencePath = func() string { return filepath.Join(dir, "cswap-sequence.json") } // never the machine's cswap slots
	sessions.DefaultClaudeJSON = func() string { return filepath.Join(dir, "claude.json") }         // never the machine's login
	state.UpdateLogPath = filepath.Join(dir, "update.log")
	state.ActivityLogPath = filepath.Join(dir, "activity.log")
	state.TreeWidthLogPath = filepath.Join(dir, "tree-width.jsonl")
	focusRecordPath = filepath.Join(dir, "auto-focus.json")
	notifyRecordPath = filepath.Join(dir, "notify.json")
	notifyWrite = func(string) {}                            // never the real terminal
	notifyMacRun = func(string, string) error { return nil } // never osascript
	sessions.OpenRecordPath = filepath.Join(dir, "open-sessions.json")
	sessions.HostProcOf = func(int) *sessions.HostProc { return nil } // never this machine's terminals
	answerPause = 0                                                   // keys pressed one after another are separate presses
	previewDebounce = 0                                               // tests check the preview right after moving
	state.SettingsPath = filepath.Join(dir, "settings.json")
	transcript.BinDir = func() string { return filepath.Join(dir, "bin") }                       // never the machine's bin
	state.SleepClock = func() (time.Duration, time.Duration, bool) { return 0, time.Hour, true } // never this machine's sleeps
	state.MarksPath = filepath.Join(dir, "sessions.json")
	sessions.HostOf = func(int, string) string { return "" }                                // every session in a terminal, wherever the tests run
	sessions.ListAgents = func() (map[string]sessions.BgSession, error) { return nil, nil } // never the real claude agents
	sessions.T3Link = func(int) (string, error) { return "", errors.New("no T3 Code in tests") }
	sessions.OpenApp = func(string) error { return errors.New("tests open nothing") }
	selfupdate.ReleaseKey = testReleaseKey.Public().(ed25519.PublicKey)
	// links never register a handler or drive the real iTerm unless a test stubs them.
	sessions.LinkAppPath = func() string { return filepath.Join(dir, "CCS Links.app") }
	sessions.Lsregister = "/bin/false"
	sessions.FocusLinkTTY = func(string) error { return errors.New("tests focus nothing") }
	sessions.ITermRunning = func() bool { return false }
	sessions.URLHandlerApp = func() string { return "" }
	// launch and close never touch real tabs or processes unless a test stubs them.
	state.LaunchDir = func() string { return filepath.Join(dir, "launch") }
	sessions.RunningNames = func() map[string]string { return nil }                                // never this machine's sessions
	startingLaunches = func(map[string]sessions.LiveSession) []sessions.StartingTab { return nil } // no launch is starting unless a test says so
	sessions.OpenLaunchTab = func(string) (string, error) { return "", errors.New("tests open no tabs") }
	sessions.RetypeLauncher = func(string, string) error { return errors.New("tests type into no tabs") }
	sessions.SendKey = func(sessions.Terminal, sessions.Key) error { return errors.New("tests press no keys") }
	// Clearing a session's input box presses no real keys; fakeTerminal puts
	// the real clear back, aimed at its fake tmux.
	realClearInput = sessions.ClearInput
	sessions.ClearInput = func(sessions.Terminal) error { return nil }
	sessions.ClearDelay = 0
	sessions.CheckLaunchShell = func() error { return nil }
	sessions.CloseTab = func(sessions.Tab) sessions.TabClose { return sessions.TabNotFound }
	sessions.FocusTTY = func(string, bool) bool { return false }
	sessions.OrderTabs = func([]string) (int, error) { return 0, errors.New("tests move no tabs") }
	focusPID = func(int, bool) bool { return false }
	sessions.ExecScript = func(string) error { return errors.New("tests exec nothing") }
	sessions.SpawnRestartHelper = func(string, int, string, time.Duration, string) error { return errors.New("tests spawn no helper") }
	sessions.SpawnListNotifier = func() error { return errors.New("tests spawn no helper") }
	flushListNotices = func() {}
	readUsage = func(func() map[string]string, func() bool) (usage.ReadResult, error) { return usage.ReadResult{}, nil }
	usage.Dir = func() string { return filepath.Join(dir, "usage") }
	readDecisions = func(func() bool) (decisions.ReadResult, error) { return decisions.ReadResult{}, nil } // never the machine's transcripts
	mcpRun = func(string, ...string) ([]byte, error) { return nil, errors.New("tests run no claude or codex") }
	namedTranscript = func(string) string { return "" }
	orchestratorProbe = func() tea.Msg { return nil }
	hooksOutOfDate = func() []string { return nil } // never the real Claude Code settings
	permissionHook = func() (bool, time.Duration) { return false, 0 }
	agyHookOn = func() bool { return false } // never the real agy hooks.json
	agyHooksOutOfDate = func() []string { return nil }
	codexHookOn = func() bool { return false } // never the real Codex hooks.json
	proc.PsAll = func() (string, error) { return "", nil }
	sessions.ClaudeEnv = func(int) (map[string]string, bool) { return nil, false } // a made-up pid may be a real process
	proc.Argv = func(int) ([]string, error) { return nil, errors.New("no process arguments in tests") }
	serveStatus = func() mcp.ServiceStatus { return mcp.ServiceStatus{} } // never launchd
	mcp.Launchctl = func(...string) (string, error) { return "", errors.New("tests run no launchctl") }
	proc.PsTree = func() (string, error) { return "", nil } // never the machine's own processes
	sessions.CallingSession = func() (sessions.Caller, bool) { return sessions.Caller{}, false }
	sessions.DefaultLaunchParent = func(string) (sessions.Caller, bool) { return sessions.Caller{}, false }
	// never the real Codex: its data folder is a temp one, and nothing is queued.
	transcript.CodexHome = func() string { return filepath.Join(dir, "codex") }
	sessions.CodexQueue = func(string, string) error { return errors.New("tests queue nothing") }
	sessions.CodexQueueWithin = func(id, text string, _ time.Duration) error { return sessions.CodexQueue(id, text) }
	sessions.LiveCodexSessions = func() map[string]sessions.LiveSession { return nil } // never the machine's own Codex tabs
	transcript.CodexProcCwd = func(int) string { return "" }
	// never the real agy: its data folder is a temp one, and nothing is delivered.
	transcript.AgyHome = func() string { return filepath.Join(dir, "agy") }
	sessions.LiveAgySessions = func() map[string]sessions.LiveSession { return nil }
	sessions.AgyPresenceLocks = func() map[int]string { return nil }
	proc.TTYOf = func(int) string { return "" }
	proc.SignalPID = func(int, syscall.Signal) error { return errors.New("tests signal nothing") }
	github.Login = func() (string, error) { return "", errors.New("tests ask gh nothing") }
	// Every repo allows merge commits unless a test says otherwise; GitHub is never asked.
	prMergesCached = func(string) (github.RepoMerges, bool) { return github.RepoMerges{Merge: true}, true }
	prMergesLookup = func(string) (github.RepoMerges, error) {
		return github.RepoMerges{}, errors.New("tests ask gh nothing")
	}
	code := m.Run()
	os.RemoveAll(dir)
	cleanHome()
	os.Exit(code)
}

func mouseModel(t *testing.T) model {
	t.Helper()
	var convs []transcript.Conversation
	for i := 0; i < 10; i++ {
		c := transcript.Conversation{SessionID: fmt.Sprint("s", i), LastTimestamp: fmt.Sprintf("2026-09-29T10:%02d:00Z", 59-i)}
		for j := 0; j < 40; j++ {
			c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: fmt.Sprintf("message %d", j)})
		}
		convs = append(convs, c)
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 120, 40
	return m
}

func strip2(s string) string { return ansiSeq.ReplaceAllString(s, "") }

// listView is the screen as text with the preview cut off, so a check on the
// list's order isn't thrown by the selected session's title in the preview's
// summary line. With no sidebar (the table) it's the whole screen.
func listView(m model) string {
	lines := strings.Split(strip2(m.View()), "\n")
	if sw := m.sidebarWidth(); sw > 0 {
		for i, l := range lines {
			lines[i] = ansi.Cut(l, 0, sw)
		}
	}
	return strings.Join(lines, "\n")
}

// chatModel has two conversations, the second live (pid of this process).
func chatModel(t *testing.T) model {
	t.Helper()
	dir := t.TempDir()
	old := sessions.GetSessionsDir
	sessions.GetSessionsDir = func() string { return dir }
	t.Cleanup(func() { sessions.GetSessionsDir = old })
	items := buildItems([]transcript.Conversation{
		{SessionID: "idle", Title: "Quiet one", LastTimestamp: "2026-09-29T11:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "hello"}}},
		{SessionID: "live", Title: "Busy one", LastTimestamp: "2026-09-29T10:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "hi"}}},
	})
	m := initialModel(items, "", nil)
	m.width, m.height = 120, 40
	m.live = map[string]bool{"live": true}
	m.livePIDs = map[string]int{"live": os.Getpid()}
	return m
}

func key(m model, k tea.KeyMsg) (model, tea.Cmd) {
	res, cmd := m.Update(k)
	return res.(model), cmd
}

// chord presses ^X then letter: one of ccs's own actions.
func chord(m model, letter string) (model, tea.Cmd) {
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	return key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(letter)})
}

// chordT presses ^T then letter: a view or tool.
func chordT(m model, letter string) (model, tea.Cmd) {
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlT})
	return key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(letter)})
}

// fakeSocket listens on a unix socket in a temp dir and returns what one
// connection sent.
func fakeSocket(t *testing.T) (path string, got chan string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ccs-sock") // unix socket paths must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path = filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got = make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		data, _ := io.ReadAll(c) // until the sender closes its write side
		c.Close()
		got <- string(data)
	}()
	return path, got
}

// fakeTerminal puts fake ps and tmux on PATH; tmux logs what it's asked.
func fakeTerminal(t *testing.T) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "tmux.log")
	os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\necho ttys099\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\nif [ \"$1\" = list-panes ]; then echo '/dev/ttys099 main:0.1'; exit 0; fi\nprintf '%s|' \"$@\" >> "+log+"\necho >> "+log+"\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("TMUX", "fake")
	old := sessions.ClearInput
	sessions.ClearInput = realClearInput // its keys go to the fake tmux, logged before the text
	t.Cleanup(func() { sessions.ClearInput = old })
	return log
}

// realClearInput is sessions.ClearInput as shipped, kept by TestMain before
// it stubs it.
var realClearInput func(sessions.Terminal) error

// tmuxCalls reads fakeTerminal's log: one line per tmux call, its arguments
// joined by |.
func tmuxCalls(t *testing.T, log string) []string {
	t.Helper()
	data, _ := os.ReadFile(log)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// isClear says whether a logged tmux call is ClearInput's: send-keys of ^K ^U pairs only.
func isClear(call string) bool {
	return strings.HasPrefix(call, "send-keys|-t|") && strings.Contains(call, "|C-k|C-u|") && !strings.Contains(call, "|-l|")
}

// fakeCswap puts a fake cswap on PATH (and nothing else from the user's
// PATH, so the real one can never run). It prints canned list JSON, records
// every call's arguments, and fails "switch" when CSWAP_FAIL is set.
func fakeCswap(t *testing.T) (logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "calls")
	list := `{"schemaVersion":1,"activeAccountNumber":1,"accounts":[` +
		`{"number":1,"email":"me@work.example","organizationName":"Work","active":true,"usageStatus":"unavailable","usage":null,"lastGoodUsage":{"fiveHour":{"pct":21},"sevenDay":{"pct":24}}},` +
		`{"number":2,"email":"me@home.example","organizationName":"Home","active":false,"usageStatus":"ok","usage":{"fiveHour":{"pct":4},"sevenDay":{"pct":10}}},` +
		`{"number":3,"email":"old@example.com","organizationName":"Old","active":false,"usageStatus":"relogin_required"}]}`
	script := "#!/bin/sh\necho \"$@\" >> " + logPath + "\n" +
		"case \"$1\" in\n" +
		"  list) echo '" + list + "' ;;\n" +
		"  switch) if [ -n \"$CSWAP_FAIL\" ]; then echo 'Error: account 2 needs re-login' >&2; exit 1; fi ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(dir, "cswap"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	return logPath
}

// runAcct feeds a key to the model and runs any command it returns (and the
// ones those return), like bubbletea would, skipping the allowance fetch.
func runAcct(t *testing.T, m model, msg tea.Msg) model {
	t.Helper()
	res, cmd := m.Update(msg)
	m = res.(model)
	for cmd != nil {
		out := cmd()
		if b, ok := out.(tea.BatchMsg); ok {
			cmd = nil
			for _, c := range b {
				if c == nil {
					continue
				}
				if r := c(); r != nil {
					if _, isAllow := r.(allowanceMsg); isAllow {
						continue
					}
					res, next := m.Update(r)
					m = res.(model)
					if next != nil {
						cmd = next
					}
				}
			}
			continue
		}
		if out == nil {
			break
		}
		res, cmd = m.Update(out)
		m = res.(model)
	}
	return m
}

// rowText is a session's sidebar row as drawn 80 wide: its title line, then
// its grey line.
func rowText(m model, it listItem, selected bool) string {
	r := m.sidebarRow(it, selected, 80)
	return r[0] + "\n" + r[1]
}

// writtenHere gives session id a transcript in the projects folder ccs reads.
func writtenHere(t *testing.T, id string) {
	t.Helper()
	root, old := t.TempDir(), transcript.GetProjectsDir
	t.Cleanup(func() { transcript.GetProjectsDir = old })
	transcript.GetProjectsDir = func() string { return root }
	if err := os.MkdirAll(filepath.Join(root, "-made-up"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "-made-up", id+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
