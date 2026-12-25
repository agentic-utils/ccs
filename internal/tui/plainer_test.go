package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// ^X E on a running session says what does rename it.
func TestRenameRunningSaysHow(t *testing.T) {
	m := chatModel(t)
	m.selectSession("live")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	m = press(m, "e")
	if m.renaming || !strings.Contains(m.errorMsg, "/rename <new name> in its message box") {
		t.Errorf("renaming %v, said %q", m.renaming, m.errorMsg)
	}
}

// Tab on the only session that needs you says there is no other.
func TestTabSaysThereIsNoOther(t *testing.T) {
	m := waitModel(t)
	m.width, m.height = 140, 40
	m.marks = &sessionMarks{Since: time.Now()} // nothing done and unread
	m.setStat("menu", waiting(time.Now(), "permission prompt"))
	m.sortList()
	m.cursor = len(m.filtered) - 1
	if m = tab(m); selected(m) != "menu" || m.noteMsg != "" {
		t.Fatalf("on %s, note %q", selected(m), m.noteMsg)
	}
	if m = tab(m); selected(m) != "menu" || m.noteMsg != "nothing else needs you" {
		t.Errorf("on %s, note %q", selected(m), m.noteMsg)
	}
}

// A launch's note is its name, and what is past the suggested span or the depth
// limit without the advice.
func TestLaunchNoteIsShort(t *testing.T) {
	m := chatModel(t)
	res, _ := m.Update(launchDoneMsg{name: "favicon", l: sessions.Launched{PID: 7, TTY: "/dev/ttys001", Warning: "hint: lead now has 7 direct sessions, more than the suggested 6. That's fine when each is a separate job"}})
	if got, want := res.(model).noteMsg, "Started favicon; lead now has 7 direct sessions, more than the suggested 6"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

// The last question of several says a review comes next.
func TestLastQuestionSaysReview(t *testing.T) {
	m, _, _ := menuPane(t, twoQuestions())
	if v := strings.Join(paneText(m), "\n"); !strings.Contains(v, "enter pick") {
		t.Errorf("the first question picks:\n%s", v)
	}
	m = keyType(m, tea.KeyEnter)
	if v := strings.Join(paneText(m), "\n"); !strings.Contains(v, "enter review") {
		t.Errorf("the last one goes to the review:\n%s", v)
	}
}

// The ? help opens with what the list's symbols mean.
func TestHelpOpensWithTheSymbols(t *testing.T) {
	m := chatModel(t)
	if l := strip2(m.helpLines(100)[0]); !strings.HasPrefix(l, "state:") {
		t.Errorf("first line %q", l)
	}
}
