package tui

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// promptModel is a list with its fold open, every session with a transcript
// of its own, and extra-03 selected.
func promptModel(t *testing.T) (m model, path func(title string) string) {
	t.Helper()
	m = topFoldModel(t, 8)
	dir := t.TempDir()
	path = func(title string) string { return filepath.Join(dir, title+"-id.jsonl") }
	for i := range m.items {
		c := &m.items[i].conv
		c.FilePath, c.FirstTimestamp = path(c.Title), c.LastTimestamp // the order goes by this, not the file birth
		line := `{"type":"user","sessionId":"` + c.SessionID + `","timestamp":"` + c.LastTimestamp + `","message":{"role":"user","content":"x"}}` + "\n"
		if err := os.WriteFile(c.FilePath, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m.openClosed = map[string]bool{topFoldID: true}
	m.refilter()
	selectTitle(&m, "extra-03")
	return m, path
}

// resumedElsewhere is the live tick that finds title running again: it leaves
// the closed fold, so every row between moves down one.
func resumedElsewhere(t *testing.T, m model, title string) model {
	t.Helper()
	was := m.cursor
	live, stats := maps.Clone(m.live), maps.Clone(m.chatStatus)
	live[title+"-id"], stats[title+"-id"] = true, sessions.SessionStat{Status: "idle"}
	res, _ := m.Update(liveMsg{live: live, stats: stats, gen: m.gen})
	m = res.(model)
	if m.cursor == was || m.selectedSession() != "extra-03-id" {
		t.Fatalf("the rows should move under the prompt, the selection with them: %d, was %d, on %s: %v live %v", m.cursor, was, m.selectedSession(), order(m), m.live)
	}
	return m
}

// A delete, prune or rename acts on the session it was pressed on, as does
// undoing it, though the list is sorted again meanwhile.
func TestPromptKeepsItsSessionWhenTheListMoves(t *testing.T) {
	t.Run("delete", func(t *testing.T) {
		m, path := promptModel(t)
		files, _ := filepath.Glob(filepath.Join(filepath.Dir(path("x")), "*.jsonl"))
		only := func(gone bool) {
			t.Helper()
			for _, f := range files {
				if _, err := os.Stat(f); (err != nil) != (gone && f == path("extra-03")) {
					t.Errorf("%s: %v, and only extra-03 should be deleted (%v)", filepath.Base(f), err, gone)
				}
			}
		}
		m, _ = chord(m, "d")
		only(true)
		live, stats := maps.Clone(m.live), maps.Clone(m.chatStatus) // the rows move before the undo
		live["extra-06-id"], stats["extra-06-id"] = true, sessions.SessionStat{Status: "idle"}
		res, _ := m.Update(liveMsg{live: live, stats: stats, gen: m.gen})
		m, cmd := ctrlZ(res.(model))
		m = runCmd(t, m, cmd)
		only(false)
		if m.selectedSession() != "extra-03-id" {
			t.Errorf("back and selected: on %s", m.selectedSession())
		}
	})
	t.Run("rename", func(t *testing.T) {
		m, path := promptModel(t)
		m, _ = chord(m, "e")
		m = resumedElsewhere(t, m, "extra-06")
		m.renameInput.SetValue("new name")
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
		files, _ := filepath.Glob(filepath.Join(filepath.Dir(path("x")), "*.jsonl"))
		for _, f := range files {
			b, _ := os.ReadFile(f)
			if got, want := strings.Contains(string(b), "new name"), f == path("extra-03"); got != want {
				t.Errorf("%s renamed: %v, want %v", filepath.Base(f), got, want)
			}
		}
	})
	t.Run("prune", func(t *testing.T) {
		m, path := promptModel(t)
		snap := `{"type":"file-history-snapshot","snapshot":{"a":"` + strings.Repeat("x", 500) + `"}}` + "\n"
		files, _ := filepath.Glob(filepath.Join(filepath.Dir(path("x")), "*.jsonl"))
		for _, f := range files {
			if err := appendLine(f, []byte(strings.TrimSuffix(snap, "\n"))); err != nil {
				t.Fatal(err)
			}
		}
		m, _ = chord(m, "x")
		m = resumedElsewhere(t, m, "extra-06")
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		for _, f := range files {
			b, _ := os.ReadFile(f)
			if got, want := !strings.Contains(string(b), "file-history-snapshot"), f == path("extra-03"); got != want {
				t.Errorf("%s pruned: %v, want %v", filepath.Base(f), got, want)
			}
		}
	})
}
