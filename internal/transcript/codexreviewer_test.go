package transcript

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Bug: a Codex thread keeps the approvals reviewer it was created with, and
// codex resume brings it back over config.toml's, so sessions made with
// "user" sent every approval to the user while config.toml said
// "auto_review". Every Codex start ccs makes passes config.toml's reviewer.
func TestCodexStartsPassTheConfiguredReviewer(t *testing.T) {
	home := t.TempDir()
	old := CodexHome
	CodexHome = func() string { return home }
	t.Cleanup(func() { CodexHome = old })
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := `approvals_reviewer="auto_review"`

	if slices.Contains(codexSandboxFlags(), want) || CodexReviewer() != "" {
		t.Error("no config: Codex's own default, nothing passed")
	}
	write("model = \"x\"\napprovals_reviewer = \"auto_review\" # comment\n\n[mcp_servers.ccs]\ncommand = \"ccs\"\n")
	for _, args := range [][]string{CodexResumeSandboxArgs("/l"), CodexSandboxArgs("/l"), codexSandboxFlags()} {
		if i := slices.Index(args, want); i < 1 || args[i-1] != "-c" {
			t.Errorf("the configured reviewer is passed: %q", args)
		}
	}
	write("[profiles.x]\napprovals_reviewer = \"user\"\n")
	if r := CodexReviewer(); r != "" {
		t.Errorf("only the top level counts, not a table's: %q", r)
	}
	write("approvals_reviewer = \"a b; rm -rf /\"\n")
	if r := CodexReviewer(); r != "" {
		t.Errorf("an odd value is left to Codex: %q", r)
	}
}
