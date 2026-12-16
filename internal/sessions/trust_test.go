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

func TestClaudeTrustsReadsTheFolderAndThoseAbove(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "claude.json")
	if got := ClaudeTrusts(cfg, "/work/app"); got != TrustUnknown {
		t.Errorf("no config: %v, want unknown", got)
	}
	os.WriteFile(cfg, []byte("not json"), 0o600)
	if got := ClaudeTrusts(cfg, "/work/app"); got != TrustUnknown {
		t.Errorf("unreadable config: %v, want unknown", got)
	}
	os.WriteFile(cfg, []byte(`{"projects": {
		"/work": {"hasTrustDialogAccepted": true},
		"/other/app": {"hasTrustDialogAccepted": false},
		"/other/app/sub": {}
	}}`), 0o600)
	for dir, want := range map[string]Trust{
		"/work":            TrustYes,
		"/work/app":        TrustYes, // under a trusted folder
		"/work/app/deeper": TrustYes,
		"/other/app":       TrustNo,
		"/other/app/sub":   TrustNo,
		"/elsewhere":       TrustNo,
		"/workshop":        TrustNo, // a sibling with the same prefix isn't under it
	} {
		if got := ClaudeTrusts(cfg, dir); got != want {
			t.Errorf("%s: %v, want %v", dir, got, want)
		}
	}
}

func TestLaunchedTextWarnsOfAnUntrustedFolder(t *testing.T) {
	l := Launched{TTY: "/dev/ttys041", Starting: true, Script: "/x/launch.sh", Untrusted: "/home/me/.claude.json"}
	if got := l.Text("made-up"); !strings.Contains(got, "isn't trusted in Claude Code's config (/home/me/.claude.json)") || !strings.Contains(got, "folder-trust question") {
		t.Errorf("%q", got)
	}
	l.Untrusted = ""
	if got := l.Text("made-up"); strings.Contains(got, "isn't trusted") || !strings.Contains(got, "may be waiting") {
		t.Errorf("unknown trust is hedged: %q", got)
	}
}

func TestITermNameLineNamesOnlyAValidName(t *testing.T) {
	if got := iTermNameLine("worker-a"); got != `set name of s to "worker-a"` {
		t.Errorf("%q", got)
	}
	for _, bad := range []string{"", "a\"b", "x y"} {
		if got := iTermNameLine(bad); got != "" {
			t.Errorf("%q: %q, want nothing", bad, got)
		}
	}
}

func TestLaunchCwdReadsTheLauncher(t *testing.T) {
	dir := t.TempDir()
	if got := launchCwd(dir); got != "" {
		t.Errorf("no launcher: %q", got)
	}
	os.WriteFile(filepath.Join(dir, "launch.sh"), []byte("#!/bin/zsh -l\ncd "+proc.ShellQuote("/w/it's here")+" || exit 1\nexec claude\n"), 0o600)
	if got := launchCwd(dir); got != "/w/it's here" {
		t.Errorf("%q", got)
	}
}

// StartingTabsIn takes the caller's scan: a tab a listed session's process
// runs on has registered, so it isn't starting.
func TestStartingTabsInUsesTheGivenScan(t *testing.T) {
	sessionsFixture(t)
	stubLaunch(t)
	oldPs := proc.PsAll
	t.Cleanup(func() { proc.PsAll = oldPs })

	dir := filepath.Join(state.LaunchDir(), "made-up-worker")
	os.MkdirAll(dir, 0o700)
	script := filepath.Join(dir, "launch.sh")
	os.WriteFile(script, []byte("#!/bin/zsh -l\ncd '/w/app' || exit 1\nexec '/bin/claude' --name 'made-up-worker'\n"), 0o600)
	os.WriteFile(filepath.Join(dir, startingFile), []byte("/dev/ttys060\n"), 0o600)
	proc.PsAll = func() (string, error) {
		return "61 ttys060 /bin/zsh -l " + script + "\n77 ttys060 /bin/claude --name made-up-worker\n88 ttys099 /bin/claude\n", nil
	}

	tabs := StartingTabsIn(map[string]LiveSession{})
	if len(tabs) != 1 || tabs[0].Name != "made-up-worker" || tabs[0].Cwd != "/w/app" || tabs[0].TTY != "/dev/ttys060" {
		t.Fatalf("starting, with its folder: %+v", tabs)
	}
	if time.Since(tabs[0].Since) > time.Minute {
		t.Errorf("since the marker was written: %v", tabs[0].Since)
	}
	if tabs := StartingTabsIn(map[string]LiveSession{"sess-made-up": {PID: 77}}); len(tabs) != 0 {
		t.Errorf("a session registered from that tab: %+v", tabs)
	}
}
