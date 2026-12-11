package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
