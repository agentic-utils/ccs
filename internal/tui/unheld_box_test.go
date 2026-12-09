package tui

import (
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// A question ccs doesn't hold is drawn in the held menu's box, read-only:
// the same frame, header and numbered options, "only in its tab" where a
// held one says "also in its tab", and a footer saying where to answer it
// and why ccs can't. Never the old magenta "? " lines.
func TestUnheldQuestionInTheSameBox(t *testing.T) {
	m, now := flashModel(t)
	m.applyStats(map[string]sessions.SessionStat{"live": waiting(*now, "input needed")})
	view := m.chatView()
	plain := strip2(view)
	for _, want := range []string{"╭", "1 of 1", "only in its tab", "Which fruit?", "1. apple", "2. pear", "answer it in its tab", "holding questions"} { // the reason wraps in the footer
		if !strings.Contains(plain, want) {
			t.Errorf("the unheld question's box shows %q:\n%s", want, plain)
		}
	}
	if strings.Contains(view, "\033[1;"+waitColour+"m? ") {
		t.Errorf("no magenta question lines:\n%s", plain)
	}
	if strings.Contains(plain, "also in its tab") || strings.Contains(plain, "enter sends") {
		t.Errorf("nothing says it can be answered here:\n%s", plain)
	}
	if lines := strings.Split(plain, "\n"); !strings.Contains(lines[1], "╭") {
		t.Errorf("status line first, then the box, as for a held menu:\n%s", plain)
	}
	if strings.Count(plain, "answer it in its tab") != 1 {
		t.Errorf("where to answer it is said once, in the footer:\n%s", plain)
	}

	// Held, the same question is the held menu in the same place.
	stubHeld(t)
	m.applyHeld(heldMsg{prompts: []mcp.HeldPrompt{fruitHeld()}})
	if held := strip2(m.chatView()); !strings.Contains(held, "also in its tab") || strings.Contains(held, "only in its tab") {
		t.Errorf("held, it's the held menu:\n%s", held)
	}
}
