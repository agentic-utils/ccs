package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func stubOutdated(t *testing.T, tmux bool) (resets *int) {
	t.Helper()
	oldRun, oldReset, oldTmux, oldSettings := restartOutdated, resetOutdated, inTmux, state.SettingsPath
	t.Cleanup(func() {
		restartOutdated, resetOutdated, inTmux, state.SettingsPath = oldRun, oldReset, oldTmux, oldSettings
	})
	state.SettingsPath = t.TempDir() + "/settings.json"
	n := 0
	inTmux = func() bool { return tmux }
	resetOutdated = func() error { n++; return nil }
	restartOutdated = func(*mcp.OutdatedGuard, map[string]transcript.Conversation) mcp.OutdatedResult {
		return mcp.OutdatedResult{}
	}
	return &n
}

func outdatedModel() model {
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s-a", Messages: []transcript.Message{{Role: "user", Text: "hi"}}}}), "", nil)
	m.width, m.height = 220, 30
	m.live = map[string]bool{"s-a": true}
	return m
}

func pressAutoRestart(m model) (model, tea.Cmd) {
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlT})
	return key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k")})
}

func TestAutoRestartIsOffUntilTurnedOn(t *testing.T) {
	resets := stubOutdated(t, true)
	m := outdatedModel()
	if m.restartOutdated {
		t.Fatal("on without being asked for")
	}
	if v := strip2(m.View()); !strings.Contains(v, "^T K auto-restart off") {
		t.Errorf("the header doesn't say it's off:\n%s", v)
	}
	m, _ = pressAutoRestart(m)
	if !m.restartOutdated || !m.outArmed || !loadSettings().RestartOutdated || *resets != 1 {
		t.Fatalf("on %v, ticking %v, saved %v, %d resets", m.restartOutdated, m.outArmed, loadSettings().RestartOutdated, *resets)
	}
	if v := strip2(m.View()); !strings.Contains(v, "^T K auto-restart on") {
		t.Errorf("the header doesn't say it's on:\n%s", v)
	}
	m, _ = pressAutoRestart(m)
	if m.restartOutdated || loadSettings().RestartOutdated {
		t.Error("^T K turns it off again")
	}
	if !strings.HasPrefix(m.noteMsg, "Auto-restart off: ") {
		t.Errorf("the note says it's off: %q", m.noteMsg)
	}
}

// "off" is in the header all the time, so where there's no room for it the
// other toggles stay, and it is the one that goes.
func TestAutoRestartOffNeverCostsTheOtherToggles(t *testing.T) {
	stubOutdated(t, true)
	m := outdatedModel()
	m.checkLatest = func() (string, error) { return "", nil }
	gone := false
	for m.width = 220; m.width >= 60; m.width-- {
		head := strip2(strings.Split(m.View(), "\n")[0])
		has := strings.Contains(head, "^T K auto-restart off")
		others := strings.Contains(head, "^T A auto-focus off") && strings.Contains(head, "^T I auto-update off")
		if has && !others {
			t.Fatalf("at %d columns it is there and the others aren't: %q", m.width, head)
		}
		if w := lipgloss.Width(head); w > m.width {
			t.Fatalf("at %d columns the title row is %d wide: %q", m.width, w, head)
		}
		gone = gone || !has && others
	}
	if !gone {
		t.Error("no width keeps the others without it")
	}
}

func TestAutoRestartNeedsTmux(t *testing.T) {
	stubOutdated(t, false)
	m, _ := pressAutoRestart(outdatedModel())
	if m.restartOutdated || !strings.Contains(m.errorMsg, "tmux") {
		t.Errorf("refused, saying why: %v %q", m.restartOutdated, m.errorMsg)
	}
}

func TestAutoRestartReportsWhatItDid(t *testing.T) {
	stubOutdated(t, true)
	m, _ := pressAutoRestart(outdatedModel())
	res, _ := m.Update(outdatedMsg{mcp.OutdatedResult{Name: "worker", From: "2.1.9", To: "2.1.10"}})
	m = res.(model)
	if m.errorMsg != "Restarted worker: Claude Code 2.1.9 → 2.1.10" || m.noteMsg != m.errorMsg || !m.outArmed {
		t.Errorf("a note, and it goes on: %q, ticking %v", m.errorMsg, m.outArmed)
	}
	res, _ = m.Update(outdatedMsg{mcp.OutdatedResult{Failed: "worker isn't back", Stopped: "worker"}})
	m = res.(model)
	if !strings.Contains(m.errorMsg, "worker isn't back") || m.noteMsg == m.errorMsg {
		t.Errorf("a failure is an error, not a note: %q", m.errorMsg)
	}
	if v := strip2(m.View()); !strings.Contains(v, "auto-restart stopped") {
		t.Errorf("the header says they stopped:\n%s", v)
	}
}

func TestAutoRestartLooksAtTheRunningSessions(t *testing.T) {
	stubOutdated(t, true)
	m, _ := pressAutoRestart(outdatedModel())
	var got map[string]transcript.Conversation
	restartOutdated = func(g *mcp.OutdatedGuard, convs map[string]transcript.Conversation) mcp.OutdatedResult {
		got = convs
		return mcp.OutdatedResult{}
	}
	cmd := m.outdatedCmd()
	if cmd == nil {
		t.Fatal("no look")
	}
	if _, ok := cmd().(outdatedMsg); !ok || len(got) != 1 {
		t.Errorf("looked at %d sessions", len(got))
	}
	m.restartOutdated = false
	if m.outdatedCmd() != nil {
		t.Error("off: it looks at nothing")
	}
}
