package github

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
)

// InstallationPath returns the matching launch alias or executable.
func InstallationPath() string {
	exe, _ := os.Executable()
	return watchBinaryPath(exe, os.Args[0])
}

// Keep the launch symlink (Homebrew can repoint it while the old Cellar
// file still exists). Only follow a PATH entry that matches this process.
func watchBinaryPath(executable, invocation string) string {
	initial, err := os.Stat(executable)
	if err != nil {
		return ""
	}
	for _, name := range []string{invocation, "ccs"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if info, err := os.Stat(path); err == nil && os.SameFile(initial, info) {
			abs, err := filepath.Abs(path)
			if err == nil && abs != executable {
				return abs
			}
		}
	}
	return executable
}

// A missing file can be the brief gap while an installer replaces a link.
// Keep checking against the original until a replacement is present.
func watchReplacement(path string) func() bool {
	original, _ := os.Stat(path)
	return func() bool {
		if original == nil {
			return false
		}
		current, err := os.Stat(path)
		if err != nil || !current.Mode().IsRegular() {
			return false
		}
		if os.SameFile(original, current) && original.Size() == current.Size() && original.ModTime().Equal(current.ModTime()) {
			return false
		}
		original = nil
		return true
	}
}

// watchUpgradeExit is ccs watch's exit under its launchd agent once its
// binary has been replaced: a failure (EX_TEMPFAIL), so launchd's KeepAlive
// starts the new version.
const watchUpgradeExit = 75

// watchBinaryVersion is the version the ccs at path says it is; an error
// when it doesn't run. Stubbed in tests.
var watchBinaryVersion = func(path string) (string, error) {
	out, err := proc.RunBounded(10*time.Second, nil, path, "--version")
	if err != nil {
		return "", err
	}
	v, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "ccs v")
	if !ok || v == "" {
		return "", fmt.Errorf("--version said %.80q", out)
	}
	return v, nil
}

// watchUpgrade is RunWatch's check before each full pass: whether to exit
// for the new version now. Stubbed in tests.
var watchUpgrade = func() func(now time.Time) bool {
	return watchRestartDue(InstallationPath())
}

// watchRestartDue watches the binary at path. A ccs watch run by hand is
// only told of a replacement (warnWatchUpgrade), since nothing would start
// it again. Under the launchd agent it is due a restart once the new binary
// runs and is another version, so a half-finished upgrade, or the same
// version installed again, never makes launchd start it over and over; one
// that doesn't run yet is told of once and tried again at each check.
func watchRestartDue(path string) func(now time.Time) bool {
	replaced := watchReplacement(path)
	if os.Getenv(WatchAgentEnv) != "1" {
		return func(now time.Time) bool {
			if replaced() {
				warnWatchUpgrade(now, "stop this watcher and rerun ccs watch with the same flags")
			}
			return false
		}
	}
	pending := false // replaced by one that didn't run
	return func(now time.Time) bool {
		first := replaced()
		if !first && !pending {
			return false
		}
		v, err := watchBinaryVersion(path)
		switch {
		case err != nil:
			pending = true
			if first {
				warnWatchUpgrade(now, fmt.Sprintf("the new one doesn't run (%v); the agent restarts into it once it does", err))
			}
			return false
		case v == state.Version:
			pending = false
			replaced = watchReplacement(path) // for the next one
			state.LogActivity("pr watch: ccs binary changed on disk, still %s: not restarting", v)
			return false
		}
		msg := "ccs " + v + " replaced " + state.Version + " on disk: stopping, for launchd to start the new version"
		fmt.Fprintln(os.Stderr, "ccs watch:", msg)
		state.LogActivity("pr watch: %s", msg)
		return true
	}
}

// warnWatchUpgrade says, as one watch_restart_required event, that the
// binary changed and this watcher still runs the old one, and what to do.
func warnWatchUpgrade(now time.Time, action string) {
	msg := "ccs binary changed on disk; still running " + state.Version + "; " + action
	fmt.Fprintln(os.Stderr, "ccs watch:", msg)
	state.LogActivity("pr watch: %s", msg)
	if err := writePREvents([]PREvent{{At: now.UTC().Format(time.RFC3339), Event: "watch_restart_required", Review: msg}}); err != nil {
		state.LogActivity("pr watch: writing restart warning: %v", err)
	}
}
