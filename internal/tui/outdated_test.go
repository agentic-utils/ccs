package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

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

func pressKeepCurrent(m model) (model, tea.Cmd) {
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlT})
	return key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k")})
}

func TestKeepCurrentIsOffUntilTurnedOn(t *testing.T) {
	resets := stubOutdated(t, true)
	m := outdatedModel()
	if m.restartOutdated || strings.Contains(strip2(m.View()), "keep current") {
		t.Fatal("on, or in the header, without being asked for")
	}
	m, _ = pressKeepCurrent(m)
	if !m.restartOutdated || !m.outArmed || !loadSettings().RestartOutdated || *resets != 1 {
		t.Fatalf("on %v, ticking %v, saved %v, %d resets", m.restartOutdated, m.outArmed, loadSettings().RestartOutdated, *resets)
	}
	if v := strip2(m.View()); !strings.Contains(v, "^T K keep current on") {
		t.Errorf("the header doesn't say it's on:\n%s", v)
	}
	m, _ = pressKeepCurrent(m)
	if m.restartOutdated || loadSettings().RestartOutdated {
		t.Error("^T K turns it off again")
	}
}

func TestKeepCurrentNeedsTmux(t *testing.T) {
	stubOutdated(t, false)
	m, _ := pressKeepCurrent(outdatedModel())
	if m.restartOutdated || !strings.Contains(m.errorMsg, "tmux") {
		t.Errorf("refused, saying why: %v %q", m.restartOutdated, m.errorMsg)
	}
}

func TestKeepCurrentReportsWhatItDid(t *testing.T) {
	stubOutdated(t, true)
	m, _ := pressKeepCurrent(outdatedModel())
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
	if v := strip2(m.View()); !strings.Contains(v, "keep current stopped") {
		t.Errorf("the header says they stopped:\n%s", v)
	}
}

func TestKeepCurrentLooksAtTheRunningSessions(t *testing.T) {
	stubOutdated(t, true)
	m, _ := pressKeepCurrent(outdatedModel())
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
