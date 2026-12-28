package mcp

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/profiling"
	"github.com/agentic-utils/ccs/internal/state"
)

// stubWatchPID says which ccs watch holds the lock (0 none).
func stubWatchPID(t *testing.T, pid *int) {
	t.Helper()
	old := github.PRWatchPID
	github.PRWatchPID = func() int { return *pid }
	t.Cleanup(func() { github.PRWatchPID = old })
}

func TestWatchInstallerIdentity(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(dir+"/ccs", []byte("other"), 0755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got := serveBinary(); got != exe {
		t.Fatalf("installed %s instead of %s", got, exe)
	}
}

func TestWatchInstallWritesTheAgent(t *testing.T) {
	os.RemoveAll(LaunchAgentsDir())
	state := ""
	stubLaunchctl(t, &state)
	pid := 0
	stubWatchPID(t, &pid)
	oldBin := serveBinary
	serveBinary = func() string { return "/opt/homebrew/bin/ccs" }
	t.Cleanup(func() { serveBinary = oldBin })
	t.Setenv("PATH", "/opt/homebrew/bin:/usr/bin:/bin")

	var out, errb strings.Builder
	// Flags ccs watch would refuse are refused here too (its exit code), as
	// are --help (nothing to install) and --once (one pass, then stopped);
	// nothing is written for any of them.
	for _, c := range []struct {
		args []string
		code int
	}{
		{[]string{"install", "--no-such-flag"}, 2},
		{[]string{"install", "--interval", "soon"}, 2},
		{[]string{"install", "--review"}, 2},
		{[]string{"install", "--help"}, 0},
		{[]string{"install", "--once"}, 1},
		{[]string{"install", "--once=true"}, 1},
	} {
		if code := RunWatchService(c.args, &out, &errb); code != c.code {
			t.Errorf("%v: code %d, want %d", c.args, code, c.code)
		}
		if _, err := os.Stat(WatchPlistPath()); err == nil {
			t.Fatalf("%v wrote the plist", c.args)
		}
	}
	out.Reset()
	args := []string{"install", "--interval", "5m", "--owner", "a&b", "--once=false", "--streams"}
	if code := RunWatchService(args, &out, &errb); code != 0 {
		t.Fatalf("install: %d %s", code, errb.String())
	}
	if msg := out.String(); !strings.Contains(msg, "starts at your next login") || !strings.Contains(msg, "ccs watch start runs it now") {
		t.Errorf("install says when it starts: %q", msg)
	}
	if state != "" {
		t.Error("install itself starts nothing")
	}
	info, err := os.Stat(WatchPlistPath())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the plist is 0600, as serve's: %v %v", info, err)
	}
	b, _ := os.ReadFile(WatchPlistPath())
	plist := string(b)
	for _, want := range []string{
		"<string>" + WatchLabel + "</string>",
		"<string>/opt/homebrew/bin/ccs</string>\n\t\t<string>watch</string>\n\t\t<string>--interval</string>\n\t\t<string>5m</string>",
		"<string>a&amp;b</string>",
		"<key>PATH</key>\n\t\t<string>/opt/homebrew/bin:/usr/bin:/bin</string>",
		"<key>" + github.WatchAgentEnv + "</key>\n\t\t<string>1</string>",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>",
		"<key>ThrottleInterval</key>\n\t<integer>30</integer>",
		"<key>ProcessType</key>\n\t<string>Standard</string>",
		"<string>" + WatchLogPath() + "</string>",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("the plist lacks %q:\n%s", want, plist)
		}
	}
	if strings.Contains(plist, "install") {
		t.Error("the agent runs `ccs watch <flags>`, not install")
	}
	if fi, err := os.Stat(WatchLogPath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the agent's log is private before launchd writes it: %v %v", fi, err)
	}
	// serve's plist is unchanged by the shared writer: never at login.
	if p := string(servePlist("/x/ccs", nil)); !strings.Contains(p, "<string>Interactive</string>") || !strings.Contains(p, "<key>RunAtLoad</key>\n\t<false/>") || strings.Contains(p, "EnvironmentVariables") {
		t.Errorf("serve's plist changed:\n%s", p)
	}
}

func TestWatchServiceStartStopStatus(t *testing.T) {
	os.RemoveAll(LaunchAgentsDir())
	state := ""
	calls := stubLaunchctl(t, &state)
	pid := 0
	stubWatchPID(t, &pid)
	if _, err := StartWatchService(); err == nil || !strings.Contains(err.Error(), "ccs watch install") {
		t.Errorf("start with no plist: %v", err)
	}
	if msg := watchStatusText(WatchServiceStatus(), 0); !strings.HasPrefix(msg, "not installed") {
		t.Errorf("status before install: %q", msg)
	}
	if _, err := InstallWatchService(nil); err != nil {
		t.Fatal(err)
	}
	if st := WatchServiceStatus(); !st.Installed || st.Running {
		t.Errorf("installed, not running until started or the next login: %+v", st)
	}

	// A ccs watch already running by hand: start refuses, says what to do,
	// and never bootstraps a second beside it.
	pid = 999
	n := len(*calls)
	_, err := StartWatchService()
	if err == nil || !strings.Contains(err.Error(), "pid 999") || !strings.Contains(err.Error(), "then ccs watch start") {
		t.Errorf("start beside a hand-run watcher: %v", err)
	}
	if slices.ContainsFunc((*calls)[n:], func(c string) bool { return strings.HasPrefix(c, "bootstrap") }) {
		t.Errorf("start bootstrapped beside a hand-run watcher: %v", (*calls)[n:])
	}
	if msg := watchStatusText(WatchServiceStatus(), pid); !strings.Contains(msg, "outside the agent (pid 999)") {
		t.Errorf("status names the hand-run watcher: %q", msg)
	}
	if msg, _ := InstallWatchService(nil); !strings.Contains(msg, "pid 999") || !strings.Contains(msg, "next login, not now") {
		t.Errorf("install names the hand-run watcher: %q", msg)
	}

	pid = 0
	if _, err := StartWatchService(); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(*calls, func(c string) bool {
		return strings.HasPrefix(c, "bootstrap gui/") && strings.HasSuffix(c, WatchPlistPath())
	}) {
		t.Errorf("start bootstraps the plist: %v", *calls)
	}
	st := WatchServiceStatus()
	if !st.Running || st.PID != 4321 {
		t.Errorf("running from launchctl print: %+v", st)
	}
	// The agent's own watcher holds the lock: that's not one outside it.
	if msg := watchStatusText(st, 4321); !strings.HasPrefix(msg, "running (pid 4321)") || strings.Contains(msg, "outside") {
		t.Errorf("status of the running agent: %q", msg)
	}
	n = len(*calls)
	if msg, _ := StartWatchService(); !strings.Contains(msg, "already running") || slices.ContainsFunc((*calls)[n:], func(c string) bool { return strings.HasPrefix(c, "bootstrap") }) {
		t.Errorf("a second start does nothing: %q", msg)
	}
	// Loaded but not running (it exited, lost the lock, or crashed): start
	// loads it afresh.
	state = "not running"
	if msg := watchStatusText(WatchServiceStatus(), 0); !strings.Contains(msg, "launchd tries again") || !strings.Contains(msg, WatchLogPath()) {
		t.Errorf("status of an agent that stopped by itself: %q", msg)
	}
	target := "gui/" + strconv.Itoa(os.Getuid()) + "/" + WatchLabel
	if _, err := StartWatchService(); err != nil || !slices.Contains(*calls, "bootout "+target) || state != "running" {
		t.Errorf("start after an exit: %v %v", err, *calls)
	}
	n = len(*calls)
	if msg, err := StopWatchService(); err != nil || WatchServiceStatus().Loaded || !strings.Contains(msg, "until your next login") {
		t.Errorf("stop unloads it until the next login, and says so: %q %v", msg, err)
	}
	if after := (*calls)[n:]; !slices.Contains(after, "bootout "+target) || slices.ContainsFunc(after, func(c string) bool { return strings.HasPrefix(c, "kill") }) {
		t.Errorf("stop boots the job out, never only kills it: %v", after)
	}
	if msg, _ := StopWatchService(); !strings.Contains(msg, "isn't running") {
		t.Errorf("stop when stopped: %q", msg)
	}
	if _, err := UninstallWatchService(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(WatchPlistPath()); err == nil {
		t.Error("uninstall removes the plist")
	}
	if msg, _ := UninstallWatchService(); msg != "not installed" {
		t.Errorf("uninstall twice: %q", msg)
	}
}

// An agent installed before it started at login is named by status, and
// start doesn't claim it will.
func TestWatchStatusNamesAnOldPlist(t *testing.T) {
	os.RemoveAll(LaunchAgentsDir())
	state := ""
	stubLaunchctl(t, &state)
	pid := 0
	stubWatchPID(t, &pid)
	status := func() string {
		var out, errb strings.Builder
		if code := RunWatchService([]string{"status"}, &out, &errb); code != 0 {
			t.Fatalf("status: %d %s", code, errb.String())
		}
		return out.String()
	}
	if s := status(); strings.Contains(s, "older ccs") {
		t.Errorf("not installed: %q", s)
	}
	if _, err := InstallWatchService(nil); err != nil {
		t.Fatal(err)
	}
	if s := status(); strings.Contains(s, "older ccs") {
		t.Errorf("a current plist: %q", s)
	}
	old := agentPlist(WatchLabel, []string{"/x/ccs", "watch"}, WatchLogPath(), "Standard", false, nil)
	if err := os.WriteFile(WatchPlistPath(), old, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := status(); !strings.Contains(s, "older ccs") || !strings.Contains(s, "ccs watch install") {
		t.Errorf("an old plist needs a reinstall: %q", s)
	}
	if msg, err := StartWatchService(); err != nil || !strings.Contains(msg, "won't start at login") {
		t.Errorf("start with an old plist: %q %v", msg, err)
	}
}

func TestWatchServiceCommands(t *testing.T) {
	for _, a := range []string{"install", "uninstall", "start", "stop", "status"} {
		if !IsWatchServiceCommand(a) {
			t.Errorf("%s is an agent command", a)
		}
	}
	for _, a := range []string{"--once", "--interval", "qr", ""} {
		if IsWatchServiceCommand(a) {
			t.Errorf("%q is ccs watch's own", a)
		}
	}
}

func TestWatchStopThenImmediateStart(t *testing.T) {
	dir, oldDir, oldPID := t.TempDir(), LaunchAgentsDir, github.PRWatchPID
	LaunchAgentsDir = func() string { return dir }
	t.Cleanup(func() { LaunchAgentsDir, github.PRWatchPID = oldDir, oldPID })
	if err := os.WriteFile(WatchPlistPath(), []byte("installed"), 0600); err != nil {
		t.Fatal(err)
	}
	state := "running"
	calls := stubLaunchctl(t, &state)
	checks := 0
	github.PRWatchPID = func() int {
		if state == "running" {
			return 4321
		}
		checks++
		if checks <= 2 {
			return 4321
		}
		return 0
	}
	if _, err := StopWatchService(); err != nil {
		t.Fatal(err)
	}
	if _, err := StartWatchService(); err != nil {
		t.Fatalf("start raced the retiring watcher: %v", err)
	}
	if state != "running" || checks < 3 {
		t.Fatalf("state %s, checks %d", state, checks)
	}
	for _, call := range *calls {
		if strings.HasPrefix(call, "kill") {
			t.Fatalf("sent a signal: %s", call)
		}
	}
}

func TestWatchStopDoesNotWaitForAnotherWatcher(t *testing.T) {
	pid := 234
	stubWatchPID(t, &pid)
	if !watchRetired(4321, 0) || !watchRetired(0, 0) {
		t.Error("waited for an unrelated process")
	}
	if watchRetired(pid, 0) {
		t.Error("claimed watcher stopped before it exited")
	}
}

func TestWatchStatusVersion(t *testing.T) {
	old, v := watchInfo, state.Version
	defer func() { watchInfo, state.Version = old, v }()
	state.Version = "0.364.32"
	target := profiling.Target{PID: 42, Role: "watch", Version: "0.362.3"}
	watchInfo = func(pid int) (profiling.Target, error) {
		if pid != 42 {
			t.Fatalf("pid %d", pid)
		}
		return target, nil
	}
	st := ServiceStatus{Installed: true, Running: true, PID: 42}
	for _, pid := range []int{0, 42} {
		if msg := watchStatusText(st, pid); !strings.Contains(msg, "0.362.3") || !strings.Contains(msg, state.Version) {
			t.Fatal(msg)
		}
	}
	const restarts, byHand = "restarts itself", "run ccs watch again"
	if msg := watchStatusText(st, 42); !strings.Contains(msg, restarts) || strings.Contains(msg, byHand) {
		t.Errorf("the agent's older watcher: %s", msg)
	}
	if msg := watchStatusText(ServiceStatus{Installed: true}, 42); strings.Contains(msg, restarts) || !strings.Contains(msg, byHand) {
		t.Errorf("an older watcher run by hand: %s", msg)
	}
	target.Version = "0.365.0"
	if msg := watchStatusText(st, 42); !strings.Contains(msg, "0.365.0") || strings.Contains(msg, restarts) {
		t.Errorf("a watcher newer than this ccs: %s", msg)
	}
	target.Role = "serve"
	if strings.Contains(watchStatusText(st, 42), target.Version) {
		t.Fatal("wrong role")
	}
}
