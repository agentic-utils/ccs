package decisions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// TestMain keeps tests off the machine's own files; each test that reads or
// writes the record starts with fresh.
func TestMain(m *testing.M) {
	for _, k := range []string{"CODEX_THREAD_ID", "ANTIGRAVITY_CONVERSATION_ID", "ANTIGRAVITY_APP_DATA_DIR"} {
		os.Unsetenv(k)
	}
	dir, _ := os.MkdirTemp("", "ccs-test-decisions")
	state.UpdateLogPath = filepath.Join(dir, "update.log")
	state.ActivityLogPath = filepath.Join(dir, "activity.log")
	state.SettingsPath = filepath.Join(dir, "settings.json")
	state.MarksPath = filepath.Join(dir, "sessions.json")
	state.SleepClock = func() (time.Duration, time.Duration, bool) { return 0, time.Hour, true }
	pointAt(dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func pointAt(dir string) {
	transcript.GetProjectsDir = func() string { return filepath.Join(dir, "projects") }
	transcript.CodexHome = func() string { return filepath.Join(dir, "codex") }
	transcript.AgyHome = func() string { return filepath.Join(dir, "agy") }
	Dir = func() string { return filepath.Join(dir, "decisions") }
}

// fresh gives the test an empty record and no transcripts, in its own folder.
func fresh(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	projects, codex, agy, rec := transcript.GetProjectsDir, transcript.CodexHome, transcript.AgyHome, Dir
	pointAt(dir)
	t.Cleanup(func() {
		transcript.GetProjectsDir, transcript.CodexHome, transcript.AgyHome, Dir = projects, codex, agy, rec
	})
	return dir
}

func write(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func add(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T) ReadResult {
	t.Helper()
	r, err := Read(nil)
	if err != nil || r.Busy {
		t.Fatalf("Read: %+v, %v", r, err)
	}
	return r
}

func load(t *testing.T) []Decision {
	t.Helper()
	ds, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// one is the only decision there is.
func one(t *testing.T) Decision {
	t.Helper()
	ds := load(t)
	if len(ds) != 1 {
		t.Fatalf("%d decisions, want 1: %+v", len(ds), ds)
	}
	return ds[0]
}
