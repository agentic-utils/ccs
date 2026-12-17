package transcript

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/state"
)

// codex resume refuses --add-dir; a resume names the same folders in
// writable_roots, and CodexWritableIn reads either form back, spaces and all.
func TestCodexResumeWritableRoots(t *testing.T) {
	dirs := []string{"/launch/a b", `/q"x`}
	args := CodexResumeSandboxArgs(dirs...)
	if slices.Contains(args, "--add-dir") {
		t.Fatalf("no --add-dir on a resume: %v", args)
	}
	want := append(slices.Clone(dirs), filepath.Dir(state.SettingsPath))
	if got := CodexWritableIn(args); !slices.Equal(got, want) {
		t.Errorf("read back %q, want %q", got, want)
	}
	if got := CodexWritableIn(CodexSandboxArgs(dirs...)); !slices.Equal(got, want) {
		t.Errorf("--add-dir read back %q", got)
	}
	if got := CodexWritableIn([]string{"--add-dir=/x"}); !slices.Equal(got, []string{"/x"}) {
		t.Errorf("--add-dir=: %q", got)
	}
}

// A subagent's or reviewer's thread shares its parent's workspace roots
// but isn't the launch: it has no launch name.
func TestSpawnedThreadHasNoLaunchName(t *testing.T) {
	roots := []string{"/w", filepath.Join(state.LaunchDir(), "lead")}
	main := codexMeta{ID: "m", Roots: roots, Source: json.RawMessage(`"cli"`)}
	if CodexLaunchName(main) != "lead" || main.Spawned() {
		t.Fatalf("the launch's own thread: %+v", main)
	}
	for _, m := range []codexMeta{
		{ID: "s", Roots: roots, ParentThread: "m", Source: json.RawMessage(`{"subagent":{"thread_spawn":{"parent_thread_id":"m"}}}`)},
		{ID: "g", Roots: roots, ParentThread: "m", Source: json.RawMessage(`{"subagent":{"other":"guardian"}}`)},
		{ID: "o", Roots: roots, Source: json.RawMessage(`{"subagent":{"other":"guardian"}}`)},
	} {
		if !m.Spawned() || CodexLaunchName(m) != "" {
			t.Errorf("%s is spawned, with no launch name", m.ID)
		}
	}
	if s := strings.Join(CodexResumeArgs("codex", Conversation{SessionID: "x"}, true), " "); strings.Contains(s, "writable_roots") || strings.Contains(s, "--add-dir") {
		t.Errorf("codex fork refuses extra folders in either form: %s", s)
	}
}
