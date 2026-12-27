package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
)

func TestRunsLaunchReadsTheCommandLine(t *testing.T) {
	dir := "/tmp/launch/worker-a"
	script := dir + "/launch.sh"
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"/bin/zsh -l " + script, true},
		{"/usr/local/bin/claude --resume abc --name worker-a --channels x", true},
		{"/usr/local/bin/claude brief text here --name=worker-a", true},
		{"/usr/local/bin/cswap run 2 -- --name worker-a", true},
		{"/usr/local/bin/codex -s workspace-write --add-dir " + dir + " --add-dir /x", true},
		{"/usr/local/bin/agy --add-dir " + dir, true},
		// Another session on the same tab: busy, but not this launch.
		{"/usr/local/bin/claude --resume abc --name worker-b", false},
		{"/usr/local/bin/claude --resume abc", false},
		{"/usr/local/bin/codex resume xyz --add-dir /tmp/launch/worker-b", false},
		{"-zsh", false},
		{"vim notes --name worker-a", false}, // not an agent
	} {
		if got := runsLaunch(strings.Fields(c.cmd), script); got != c.want {
			t.Errorf("runsLaunch(%q) = %v, want %v", c.cmd, got, c.want)
		}
	}
}

func TestStaleStartingMarkerIsDroppedAndLogged(t *testing.T) {
	sessionsFixture(t)
	stubLaunch(t) // keeps LauncherRunning real: restored after
	oldPs, oldLog := proc.PsAll, state.ActivityLogPath
	t.Cleanup(func() { proc.PsAll, state.ActivityLogPath = oldPs, oldLog })
	state.ActivityLogPath = filepath.Join(t.TempDir(), "activity.log")

	dir := filepath.Join(state.LaunchDir(), "worker-a")
	os.MkdirAll(dir, 0o700)
	marker := filepath.Join(dir, startingFile)
	script := filepath.Join(dir, "launch.sh")
	mark := func() { os.WriteFile(marker, []byte("/dev/ttys050\n"), 0o600) }

	// The tab now runs another session's claude: busy, but stale for this name.
	mark()
	proc.PsAll = func() (string, error) {
		return "50 ttys050 /usr/local/bin/claude --resume abc --name worker-b\n", nil
	}
	if tty := startingOn("worker-a"); tty != "" {
		t.Errorf("a tab running another session isn't starting this one: %s", tty)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the stale marker is removed")
	}
	log, _ := os.ReadFile(state.ActivityLogPath)
	if !strings.Contains(string(log), "launch worker-a: dropped a stale starting marker (/dev/ttys050)") {
		t.Errorf("the drop is logged: %s", log)
	}

	// Nothing but a shell on it.
	mark()
	proc.PsAll = func() (string, error) { return "51 ttys050 -zsh\n", nil }
	if tty := startingOn("worker-a"); tty != "" {
		t.Errorf("a tab with only a shell isn't starting: %s", tty)
	}

	// An empty marker names no tab.
	os.WriteFile(marker, nil, 0o600)
	if tty := startingOn("worker-a"); tty != "" {
		t.Errorf("an empty marker isn't starting: %s", tty)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("an empty marker is removed")
	}

	// Its own launcher, or the claude it exec'd for this launch, still holds it.
	for _, cmd := range []string{"/bin/zsh -l " + script, "/usr/local/bin/claude --name worker-a --channels x"} {
		mark()
		proc.PsAll = func() (string, error) { return "52 ttys050 " + cmd + "\n", nil }
		if tty := startingOn("worker-a"); tty != "/dev/ttys050" {
			t.Errorf("%s is this launch, still starting: %q", cmd, tty)
		}
	}
}

// A launched tab stopped at a question before claude wrote its session file
// is listed as starting, and restart and close say so rather than that
// nothing by that name runs.
func TestATabStuckBeforeRegisteringIsSaid(t *testing.T) {
	sessionsFixture(t)
	// Closing the vanished tab records its name beside the open sessions.
	oldRecord := OpenRecordPath
	OpenRecordPath = filepath.Join(t.TempDir(), "open-sessions.json")
	t.Cleanup(func() { OpenRecordPath = oldRecord })
	stubLaunch(t)
	oldPs := proc.PsAll
	t.Cleanup(func() { proc.PsAll = oldPs })

	dir := filepath.Join(state.LaunchDir(), "stuck")
	os.MkdirAll(dir, 0o700)
	script := filepath.Join(dir, "launch.sh")
	os.WriteFile(script, []byte("cd '/w'\nexec '/bin/cswap' 'run' '2' -- '/bin/claude' --name 'stuck'\n"), 0o600)
	marker := filepath.Join(dir, startingFile)
	os.WriteFile(marker, []byte("/dev/ttys050\n"), 0o600)
	since := time.Now().Add(-time.Minute)
	os.Chtimes(marker, since, since)
	proc.PsAll = func() (string, error) { return "52 ttys050 /bin/zsh -l " + script + "\n", nil }

	tabs := StartingTabs()
	if len(tabs) != 1 || tabs[0].Name != "stuck" || tabs[0].TTY != "/dev/ttys050" || tabs[0].Kind != "claude" || !tabs[0].Stuck(time.Now()) {
		t.Fatalf("listed, stuck past the grace: %+v", tabs)
	}
	if tabs[0].Stuck(since.Add(StartingGrace / 2)) {
		t.Error("not stuck within the grace")
	}

	if _, err := RestartSession(RestartOpts{Name: "stuck"}); err == nil || !strings.Contains(err.Error(), "stuck hasn't registered a session yet: its tab (/dev/ttys050) is still starting") {
		t.Errorf("restart says it's stuck in its tab: %v", err)
	}
	if _, err := CloseByName("stuck"); err == nil || !strings.Contains(err.Error(), "Answer it in its tab") {
		t.Errorf("close says the same: %v", err)
	}
	if ClosedByName("stuck", time.Time{}) {
		t.Error("it isn't noted closed: it may still come up")
	}

	// Once nothing on the tab runs the launcher, it's an ordinary no-such-session.
	proc.PsAll = func() (string, error) { return "52 ttys050 -zsh\n", nil }
	if _, err := CloseByName("stuck"); err == nil || !strings.Contains(err.Error(), "no running session named stuck") {
		t.Errorf("%v", err)
	}
	if !ClosedByName("stuck", time.Time{}) {
		t.Error("the missing tab should be recorded as closed")
	}
	if tabs := StartingTabs(); len(tabs) != 0 {
		t.Errorf("nothing starting: %+v", tabs)
	}
}

func TestLaunchKindReadsTheExecLine(t *testing.T) {
	dir := t.TempDir()
	for body, want := range map[string]string{
		"exec '/opt/bin/codex' -a on-request\n":       "codex",
		"exec '/opt/bin/agy' --add-dir x\n":           "agy",
		"exec '/opt/bin/claude' --name x\n":           "claude",
		"exec '/opt/bin/cswap' 'run' '2' -- claude\n": "claude",
		"": "claude",
	} {
		os.WriteFile(filepath.Join(dir, "launch.sh"), []byte(body), 0o600)
		if got := launchKind(dir); got != want {
			t.Errorf("%q: %s, want %s", body, got, want)
		}
	}
}

func TestRestartLockLeftBehindDoesNotBlock(t *testing.T) {
	stubLaunch(t)
	// A restart.lock left by a process that has gone: only a held flock
	// blocks, never the file being there.
	dir := filepath.Join(state.LaunchDir(), "worker-a")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "restart.lock"), nil, 0o600)
	unlock, err := lockRestart("worker-a")
	if err != nil {
		t.Fatalf("a leftover lock file isn't a held lock: %v", err)
	}
	if _, err := lockRestart("worker-a"); err == nil {
		t.Error("a held lock still refuses a second restart")
	}
	unlock()
}
