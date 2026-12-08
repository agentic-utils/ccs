package github

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// Every line gets logged_at, the time it was appended, while at stays the
// event's own time: a merge GitHub stamped earlier than the lines already
// written keeps its at, and logged_at says when it arrived.
func TestEventLinesStampLoggedAt(t *testing.T) {
	saved, savedNow := state.UpdateLogPath, eventNow
	t.Cleanup(func() { state.UpdateLogPath, eventNow = saved, savedNow })
	state.UpdateLogPath = filepath.Join(t.TempDir(), "update.log")
	eventNow = func() time.Time { return time.Date(2026, 3, 4, 10, 0, 0, 120e6, time.FixedZone("x", 3600)) }

	type ev struct {
		At    string `json:"at"`
		Event string `json:"event"`
		PR    string `json:"pr"`
	}
	if err := appendEventLines([]any{
		ev{At: "2026-03-04T08:45:08Z", Event: "merged", PR: "https://github.com/acme/widgets/pull/7"},
		map[string]any{},
	}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(PREventsPath())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	want := []string{
		`{"at":"2026-03-04T08:45:08Z","event":"merged","pr":"https://github.com/acme/widgets/pull/7","logged_at":"2026-03-04T09:00:00.120Z"}`,
		`{"logged_at":"2026-03-04T09:00:00.120Z"}`,
	}
	if len(lines) != len(want) {
		t.Fatalf("lines = %q", lines)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d = %s\nwant      %s", i, lines[i], want[i])
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &m); err != nil {
			t.Errorf("line %d isn't JSON: %v", i, err)
		}
	}
}

func TestWithLoggedAtLeavesNonObjects(t *testing.T) {
	for _, in := range []string{`null`, `[1]`, `"x"`, ``} {
		if got := string(withLoggedAt([]byte(in), "t")); got != in {
			t.Errorf("withLoggedAt(%q) = %q", in, got)
		}
	}
}
