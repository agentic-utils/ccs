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

// Commands may finish in either order. Only the first decision may leave
// the pane, including when the second key would grant lasting permission.
func TestHeldFirstDecisionWins(t *testing.T) {
	m, calls, typed := permPane(t, bashPrompt())
	m, first := key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
	m, second := key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	m = run(m, second)
	m = run(m, first)
	if *typed || len(*calls) != 1 || (*calls)[0].choice != "deny" || !strings.Contains(m.heldNote, "done deny") {
		t.Fatalf("answers %+v, note %q, error %q", *calls, m.heldNote, m.heldErr)
	}
	m = press(m, "2") // The holder's next list may not have arrived yet.
	if len(*calls) != 1 {
		t.Fatalf("repeated after success: %+v", *calls)
	}
}

func TestHeldReplyIsPerPrompt(t *testing.T) {
	h := bashPrompt()
	m, _, _ := permPane(t, h)
	answer := func() tea.Cmd { return m.answerHeldCmd(h, "worker", "answer", map[int][]string{0: {"A"}}, nil, nil) }
	if answer() == nil || answer() != nil {
		t.Fatal("allowed two outstanding replies")
	}
	m.applyHeldDone(heldDoneMsg{prompt: h.ID, session: h.Session, err: mcp.ErrNoServe})
	if answer() == nil {
		t.Fatal("definitive failure prevented retry")
	}
	m.applyHeldDone(heldDoneMsg{prompt: h.ID, session: h.Session, err: mcp.ErrOutcomeUnknown})
	if answer() != nil || !strings.Contains(m.heldErr, "check its tab") {
		t.Fatal("unknown outcome lost on retry")
	}
	h.ID = "another"
	if answer() == nil {
		t.Fatal("blocked the next prompt")
	}
}
