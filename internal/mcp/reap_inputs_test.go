package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// Reuse an unchanged snapshot only. A concurrent send invalidates it
// immediately, as does repairing a damaged record.
func TestReapQueuedInputSnapshot(t *testing.T) {
	stubReap(t)
	dir := t.TempDir()
	oldSettings, oldQueue := state.SettingsPath, sessions.CodexQueue
	t.Cleanup(func() { state.SettingsPath, sessions.CodexQueue = oldSettings, oldQueue })
	state.SettingsPath = filepath.Join(dir, "settings.json")
	sessions.CodexQueue = func(string, string) error { return nil }
	r := idleRow("first")
	r.Kind, r.Status, r.PID = "codex", "idle", 121
	other := r
	other.Name, other.Session, other.PID = "second", "id-second", 122
	lead := TriageRow{Name: r.Parent, Session: "id-lead", Kind: "claude"}
	stubReapParents(t, lead, r, other)
	rows := []TriageRow{r, other, lead}
	c := newReapContext(rows)
	if why := reapStartBlock(r, c, DefaultReapAfter); why != "" {
		t.Fatal(why)
	}
	if _, err := sessions.DeliverCodex(other.Session, other.Name, "new work"); err != nil {
		t.Fatal(err)
	}
	if why := reapStartBlock(other, c, DefaultReapAfter); !strings.Contains(why, "queued") {
		t.Errorf("missed a new message within one eligibility scan: %s", why)
	}
	if why := reapStartBlock(other, newReapContext(rows), DefaultReapAfter); !strings.Contains(why, "queued") {
		t.Errorf("next scan missed new work: %q", why)
	}
	if sessions.CheckCodexInputs(other.Session) == nil {
		t.Error("a fresh check lost queued input")
	}
	path := filepath.Join(dir, "codex-inputs.json")
	broken := []byte("{")
	if err := os.WriteFile(path, broken, 0600); err != nil {
		t.Fatal(err)
	}
	c = newReapContext(rows)
	if why := reapStartBlock(r, c, DefaultReapAfter); !strings.Contains(why, "could not check") {
		t.Fatal("ignored a damaged record", why)
	}
	if err := os.WriteFile(path, []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	if why := reapStartBlock(other, c, DefaultReapAfter); why != "" {
		t.Error("failed to see a repaired file", why)
	}
	if why := reapStartBlock(other, newReapContext(rows), DefaultReapAfter); why != "" {
		t.Error("new pass did not recover", why)
	}
}
