package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
)

// Enter on a question before the last sends nothing, so no hint says it does;
// on a question of its own it does send.
func TestHeldEnterSaysWhatItDoes(t *testing.T) {
	two := colour()
	two.Questions = append(two.Questions, two.Questions[0])
	m, _, _ := menuPane(t, two)
	m = keyType(m, tea.KeyUp) // Other…
	if v := strip2(m.View()); strings.Contains(v, "enter send") || !strings.Contains(v, "enter next") {
		t.Errorf("Other… on question 1 of 2:\n%s", v)
	}
	m, _, _ = menuPane(t, colour())
	m = keyType(m, tea.KeyUp)
	if v := strip2(m.View()); !strings.Contains(v, "enter send ·") {
		t.Errorf("the only question:\n%s", v)
	}
}

// Between Enter and the outcome the pane says the answer is on its way, so
// the prompt still there doesn't look untouched.
func TestHeldAnswerSaysItIsBeingSent(t *testing.T) {
	m, _, _ := menuPane(t, colour())
	h := m.heldPrompt["live"]
	m.answerHeldCmd(h, "Busy one", "deny", nil, nil, nil)
	if v := strip2(strings.Join(m.heldPaneLines(h), "\n")); !strings.Contains(v, "sending to Busy one…") {
		t.Errorf("%s", v)
	}
	m.applyHeldDone(heldDoneMsg{name: "Busy one", session: "live", prompt: h.ID, err: mcp.ErrNoServe})
	if v := strip2(strings.Join(m.heldPaneLines(h), "\n")); strings.Contains(v, "sending") {
		t.Errorf("failed: %s", v)
	}
}
