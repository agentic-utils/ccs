package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
)

func TestClickWhileQuestionWaitsBehindDraft(t *testing.T) {
	for _, screen := range []string{"needs", "list"} {
		t.Run(screen, func(t *testing.T) {
			at := time.Now()
			m, calls := openedNeeds(t, &at)
			m = goIn(t, keyType(keyType(m, tea.KeyCtrlN), tea.KeyCtrlN), &at)
			if screen == "list" {
				m.closeNeeds(true)
				m.focusChat()
			}
			m = typeKey(m, "wai")
			m.applyStats(map[string]sessions.SessionStat{"asked1": {Status: "waiting", Since: at}})
			q := mcp.HeldPrompt{ID: "p2", Session: "asked1", Tool: "Bash", Summary: "synthetic action", At: at}
			m = update(m, heldMsg{prompts: []mcp.HeldPrompt{m.heldPrompt["held"], q}})
			if !m.editingDraft() || m.heldHere() || !strings.Contains(strip2(m.View()), "wai") {
				t.Fatalf("expected visible draft before click: %q %v", m.chatInput.Value(), m.chatFocus)
			}
			click := func() {
				x := m.width - 6
				if m.needs != nil {
					x = m.prListWidth() + 6
				}
				y := m.paneEnd() - 2
				for _, action := range []tea.MouseAction{tea.MouseActionPress, tea.MouseActionRelease} {
					m = update(m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: action})
				}
			}
			click()
			at = at.Add(time.Second)
			m, cmd := key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
			if m.chatInput.Value() != "waia" || !m.chatFocus || m.heldKeysActive() {
				if cmd != nil {
					runCmd(t, m, cmd)
				}
				t.Fatalf("draft=%q focus=%t hidden answers=%v", m.chatInput.Value(), m.chatFocus, *calls)
			}
			m = keyType(m, tea.KeyEsc)
			if !m.heldHere() {
				t.Fatal("Esc did not reveal the pending prompt")
			}
			click()
			if !m.heldKeysActive() || len(*calls) > 0 {
				t.Fatal("visible prompt should accept focus without answering")
			}
		})
	}
}
