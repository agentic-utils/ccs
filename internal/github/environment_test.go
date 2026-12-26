package github

import (
	"os"
	"testing"
	"time"
)

func TestPackageEnvironment(t *testing.T) {
	for _, k := range []string{"CODEX_THREAD_ID", "CLAUDE_CONFIG_DIR", "ANTIGRAVITY_CONVERSATION_ID", "GH_TOKEN", "TMUX", "TERM_PROGRAM", "XDG_CONFIG_HOME"} {
		if _, ok := os.LookupEnv(k); ok {
			t.Errorf("%s reached the tests", k)
		}
	}
	if os.Getenv("LC_ALL") != "C" || os.Getenv("TZ") != "UTC" || time.Local.String() != "UTC" {
		t.Error("want C locale and UTC")
	}
}
