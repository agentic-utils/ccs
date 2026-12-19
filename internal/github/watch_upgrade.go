package github

import (
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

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
			return path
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

func warnWatchUpgrade(now time.Time) {
	action := "stop this watcher and rerun ccs watch with the same flags"
	if os.Getenv(WatchAgentEnv) == "1" {
		action = "run ccs watch stop && ccs watch start"
	}
	msg := "ccs binary changed on disk; still running " + state.Version + "; " + action
	fmt.Fprintln(os.Stderr, "ccs watch:", msg)
	state.LogActivity("pr watch: %s", msg)
	if err := writePREvents([]PREvent{{At: now.UTC().Format(time.RFC3339), Event: "watch_restart_required", Review: msg}}); err != nil {
		state.LogActivity("pr watch: writing restart warning: %v", err)
	}
}
