package mcp

// ccs watch as a per-user launchd agent (`ccs watch install|uninstall|start|
// stop|status`), so PR events and nudges keep landing in pr-events.jsonl with
// no session open. Its lifecycle is ccs serve's (service.go): written by
// install, never started at login, restarted by launchd only after a crash,
// and stop unloads it. It runs `ccs watch` with the flags given at install,
// checked as ccs watch checks them, and holds ccs watch's own single-instance
// lock (github.LockPRWatch) like any other ccs watch: start refuses while one
// runs outside the agent, and an agent that loses the race for the lock
// exits 0 so launchd leaves it stopped (github.WatchAgentEnv). See
// docs/design/relay.md.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
)

// WatchLabel is the launchd label of ccs watch's agent.
const WatchLabel = "io.github.agentic-utils.ccs-watch"

// WatchPlistPath is the agent's plist.
func WatchPlistPath() string { return filepath.Join(LaunchAgentsDir(), WatchLabel+".plist") }

// WatchLogPath is where the agent's output goes (its event lines, as ccs
// watch prints them, and its errors), beside the update log and
// pr-events.jsonl.
func WatchLogPath() string { return filepath.Join(filepath.Dir(state.UpdateLogPath), "pr-watch.log") }

// defaultAgentPath is the agent's PATH when the installing shell has none:
// launchd's own is only the system folders, where gh isn't.
const defaultAgentPath = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

// IsWatchServiceCommand says `ccs watch <a>` is one of the agent's commands
// rather than ccs watch itself (whose arguments are all flags).
func IsWatchServiceCommand(a string) bool {
	switch a {
	case "install", "uninstall", "start", "stop", "status":
		return true
	}
	return false
}

// RunWatchService is `ccs watch install|uninstall|start|stop|status`.
func RunWatchService(args []string, stdout, stderr io.Writer) int {
	var msg string
	var err error
	switch args[0] {
	case "install":
		flags := args[1:]
		if ok, code := github.CheckWatchFlags(flags); !ok {
			return code
		}
		msg, err = InstallWatchService(flags)
	case "uninstall":
		msg, err = UninstallWatchService()
	case "start":
		msg, err = StartWatchService()
	case "stop":
		msg, err = StopWatchService()
	case "status":
		msg = watchStatusText(WatchServiceStatus(), github.PRWatchPID())
	}
	if err != nil {
		fmt.Fprintln(stderr, "ccs watch:", err)
		return 1
	}
	fmt.Fprintln(stdout, msg)
	return 0
}

// watchStatusText says how the agent stands, and names a ccs watch running
// outside it.
func watchStatusText(st ServiceStatus, pid int) string {
	byHand := pid != 0 && !(st.Running && pid == st.PID)
	var msg string
	switch {
	case !st.Installed:
		msg = "not installed: ccs watch install [ccs watch's flags] writes it"
	case st.Running:
		msg = fmt.Sprintf("running (pid %d), %s; its output: %s", st.PID, WatchPlistPath(), WatchLogPath())
	default:
		msg = "installed, not running: ccs watch start runs it"
	}
	if byHand {
		msg += fmt.Sprintf("\na ccs watch runs outside the agent (pid %d)", pid)
	}
	return msg
}

// watchAgentEnv is the agent's environment: the installing shell's PATH, so
// it finds gh, git, claude and codex as ccs watch does in a terminal, and
// WatchAgentEnv, which tells ccs watch it runs under launchd.
func watchAgentEnv() [][2]string {
	path := os.Getenv("PATH")
	if path == "" {
		path = defaultAgentPath
	}
	return [][2]string{{"PATH", path}, {github.WatchAgentEnv, "1"}}
}

// watchPlist is the agent's plist: this ccs, `watch` and the flags given.
// ProcessType Standard, not serve's Interactive: nobody waits on it, but
// Background would let macOS delay its timers and throttle its passes.
func watchPlist(bin string, flags []string) []byte {
	return agentPlist(WatchLabel, append([]string{bin, "watch"}, flags...), WatchLogPath(), "Standard", watchAgentEnv())
}

// InstallWatchService writes the agent's plist (0600, as serve's), with
// flags already checked by github.CheckWatchFlags. A running agent keeps its
// old flags until it's stopped and started again.
func InstallWatchService(flags []string) (string, error) {
	if github.OnceIn(flags) {
		return "", errors.New("--once isn't for the background agent: it would make one pass and stay stopped; run ccs watch --once in a terminal")
	}
	if err := os.MkdirAll(LaunchAgentsDir(), 0o755); err != nil {
		return "", err
	}
	if err := privateLog(WatchLogPath(), "ccs watch"); err != nil {
		return "", err
	}
	path := WatchPlistPath()
	tmp := fmt.Sprintf("%s.tmp-%d-%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, watchPlist(serveBinary(), flags), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return "", err
	}
	st := WatchServiceStatus()
	msg := "wrote " + path + ": ccs watch start runs it"
	switch pid := github.PRWatchPID(); {
	case st.Running:
		msg = "wrote " + path + ": the running agent keeps its old flags until ccs watch stop, then start"
	case pid != 0:
		msg = fmt.Sprintf("wrote %s: a ccs watch already runs outside the agent (pid %d); stop it, then ccs watch start", path, pid)
	}
	state.LogActivity("pr watch: agent installed: %s", path)
	return msg, nil
}

// UninstallWatchService stops the agent if it runs and removes its plist.
func UninstallWatchService() (string, error) {
	path := WatchPlistPath()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return "not installed", nil
	}
	if WatchServiceStatus().Loaded {
		if _, err := StopWatchService(); err != nil {
			return "", err
		}
	}
	if err := os.Remove(path); err != nil {
		return "", err
	}
	state.LogActivity("pr watch: agent uninstalled")
	return "removed " + path, nil
}

// StartWatchService loads and runs the agent, never beside a ccs watch
// already running outside it (in a terminal, or a session's background
// task): that one holds the lock, so the agent would only stop again.
func StartWatchService() (string, error) {
	st := WatchServiceStatus()
	switch {
	case !st.Installed:
		return "", errors.New("ccs watch isn't installed as an agent: run ccs watch install [ccs watch's flags] first")
	case st.Running:
		return fmt.Sprintf("ccs watch's agent is already running (pid %d)", st.PID), nil
	}
	if pid := github.PRWatchPID(); pid != 0 {
		return "", fmt.Errorf("a ccs watch is already running outside the agent (pid %d), and only one runs at a time: stop it first (Ctrl+C in its terminal, stop the session's background task that runs it, or kill %d), then ccs watch start; or leave it running and skip the agent", pid, pid)
	}
	if st.Loaded { // loaded but not running (exited, or crashed out of throttling): start it afresh
		Launchctl("bootout", targetOf(WatchLabel))
	}
	if err := privateLog(WatchLogPath(), "ccs watch"); err != nil {
		return "", err
	}
	if out, err := Launchctl("bootstrap", serviceDomain(), WatchPlistPath()); err != nil {
		return "", fmt.Errorf("launchctl bootstrap: %v %s", err, strings.TrimSpace(out))
	}
	state.LogActivity("pr watch: agent started")
	return "started ccs watch's agent (its output: " + WatchLogPath() + "; events: " + github.PREventsPath() + ")", nil
}

// StopWatchService unloads the agent, so it stays stopped. launchd sends it
// SIGTERM, on which ccs watch deletes its Event Streams subscriptions. A
// ccs watch running outside the agent is never touched.
func StopWatchService() (string, error) {
	if !WatchServiceStatus().Loaded {
		return "ccs watch's agent isn't running", nil
	}
	if out, err := Launchctl("bootout", targetOf(WatchLabel)); err != nil {
		return "", fmt.Errorf("launchctl bootout: %v %s", err, strings.TrimSpace(out))
	}
	state.LogActivity("pr watch: agent stopped")
	return "stopped ccs watch's agent", nil
}

// WatchServiceStatus reads the agent's plist and `launchctl print`'s state.
func WatchServiceStatus() ServiceStatus { return agentStatus(WatchLabel, WatchPlistPath()) }
