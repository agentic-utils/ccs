package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// binModel lists made-up sessions with real transcripts in a temp projects
// folder, each with a subagent, and a bin beside it.
func binModel(t *testing.T, ids ...string) (model, map[string]string) {
	t.Helper()
	root := t.TempDir()
	projects := filepath.Join(root, "projects")
	oldP, oldB, oldS := transcript.GetProjectsDir, transcript.BinDir, sessions.GetSessionsDir
	transcript.GetProjectsDir = func() string { return projects }
	transcript.BinDir = func() string { return filepath.Join(root, "bin") }
	sessions.GetSessionsDir = func() string { return filepath.Join(root, "sessions") }
	t.Cleanup(func() { transcript.GetProjectsDir, transcript.BinDir, sessions.GetSessionsDir = oldP, oldB, oldS })
	paths := map[string]string{}
	var convs []transcript.Conversation
	for i, id := range ids {
		p := filepath.Join(projects, "-work-app", id+".jsonl")
		sub := filepath.Join(projects, "-work-app", id, "subagents")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":"/work/app","message":{"content":"about %s"},"timestamp":"2026-01-0%dT10:00:00Z"}`+"\n", id, id, 9-i)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(sub, "agent-1.jsonl"), []byte("{}\n"), 0o600)
		c, err := transcript.ParseConversationFile(p, time.Time{}, 0)
		if err != nil || c == nil {
			t.Fatal(err)
		}
		paths[id] = p
		convs = append(convs, *c)
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 160, 30
	return m, paths
}

func ctrlZ(m model) (model, tea.Cmd) { return key(m, tea.KeyMsg{Type: tea.KeyCtrlZ}) }

func TestDeleteGoesToTheBinAtOnceAndUndoBringsItBack(t *testing.T) {
	m, paths := binModel(t, "alpha", "beta")
	m = jump(m, "alpha")
	gen := m.gen
	m, _ = chord(m, "d")
	if m.prompting() {
		t.Error("deleting asks nothing")
	}
	if len(m.items) != 1 || len(m.filtered) != 1 || m.selectedSession() != "beta" {
		t.Errorf("alpha leaves the list and the cursor goes to the next one: %d items, on %q", len(m.items), m.selectedSession())
	}
	if exists(paths["alpha"]) || exists(strings.TrimSuffix(paths["alpha"], ".jsonl")) || !exists(paths["beta"]) {
		t.Error("only alpha's transcript and subagents move")
	}
	transcript.ParseCacheMu.Lock()
	_, cached := transcript.ParseCache[paths["alpha"]]
	transcript.ParseCacheMu.Unlock()
	if m.gen == gen || cached {
		t.Errorf("a scan under way must not list it again: gen %d, cached %v", m.gen, cached)
	}
	for _, w := range []int{80, 120, 160, 200} {
		m.width = w
		if row := strings.Split(strip2(m.View()), "\n")[0]; !strings.Contains(row, `^Z undo: deleted "about alpha"`) {
			t.Errorf("width %d: the title row says what ^Z would undo: %q", w, row)
		}
	}
	if !strings.Contains(m.noteMsg, `deleted "about alpha"`) || !strings.Contains(m.noteMsg, "30 days") {
		t.Errorf("the note says what happened: %q", m.noteMsg)
	}

	m, cmd := ctrlZ(m)
	m = runCmd(t, m, cmd)
	if len(m.items) != 2 || m.selectedSession() != "alpha" || !exists(paths["alpha"]) ||
		!exists(filepath.Join(strings.TrimSuffix(paths["alpha"], ".jsonl"), "subagents", "agent-1.jsonl")) {
		t.Errorf("^Z brings it back whole and selects it: %d items, on %q", len(m.items), m.selectedSession())
	}
	if len(m.undos) != 0 || !strings.Contains(m.noteMsg, `"about alpha" is back`) {
		t.Errorf("and says so: %q", m.noteMsg)
	}
}

// ^Z goes back one change at a time, always the one the title row names.
func TestUndoTakesBackTheChangeItNames(t *testing.T) {
	m, paths := binModel(t, "alpha", "beta", "gamma")
	m = jump(m, "alpha")
	m, _ = chord(m, "d")
	m = jump(m, "gamma")
	m, _ = chord(m, "d")
	if h := m.undoHint(); !strings.Contains(h, "gamma") {
		t.Errorf("the hint names the latest: %q", h)
	}
	m, cmd := ctrlZ(m)
	m = runCmd(t, m, cmd)
	if !exists(paths["gamma"]) || exists(paths["alpha"]) {
		t.Error("the first ^Z brings back gamma only")
	}
	if h := m.undoHint(); !strings.Contains(h, "alpha") {
		t.Errorf("then it names the one before: %q", h)
	}
	m, cmd = ctrlZ(m)
	m = runCmd(t, m, cmd)
	if !exists(paths["alpha"]) || len(m.undos) != 0 || m.undoHint() != "" {
		t.Error("the second brings back alpha, and nothing is left")
	}
}

func TestDeleteRefusedWhileOpen(t *testing.T) {
	for name, open := range map[string]func(t *testing.T, m *model){
		"running, as the last tick saw": func(t *testing.T, m *model) { m.live = map[string]bool{"alpha": true} },
		"opened since the last tick": func(t *testing.T, m *model) {
			os.MkdirAll(sessions.GetSessionsDir(), 0o755)
			os.WriteFile(filepath.Join(sessions.GetSessionsDir(), "1.json"), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":"alpha"}`, os.Getpid())), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, paths := binModel(t, "alpha")
			open(t, &m)
			m, _ = chord(m, "d")
			if !exists(paths["alpha"]) || len(m.items) != 1 || len(m.undos) != 0 || !strings.Contains(m.errorMsg, "open in claude") {
				t.Errorf("deleted while open: error %q", m.errorMsg)
			}
		})
	}
}

func TestFailedDeleteAndFailedUndoSaySo(t *testing.T) {
	m, paths := binModel(t, "alpha")
	os.Remove(paths["alpha"])
	m, _ = chord(m, "d")
	if len(m.items) != 1 || len(m.undos) != 0 || !strings.Contains(m.errorMsg, "Not deleted") {
		t.Errorf("nothing was deleted: %q", m.errorMsg)
	}

	m, paths = binModel(t, "beta")
	m, _ = chord(m, "d")
	os.WriteFile(paths["beta"], []byte("newer\n"), 0o600) // something is there again
	m, cmd := ctrlZ(m)
	m = runCmd(t, m, cmd)
	if !strings.Contains(m.errorMsg, `Couldn't bring back "about beta"`) {
		t.Errorf("a failed undo says so: %q", m.errorMsg)
	}
	if b, _ := os.ReadFile(paths["beta"]); string(b) != "newer\n" {
		t.Error("an undo writes over nothing")
	}
	if in, _ := transcript.Bin(); len(in) != 1 {
		t.Error("and it stays in the bin")
	}
}
