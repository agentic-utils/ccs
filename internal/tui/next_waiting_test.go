package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
)

// tabModel is waitModel with "live" and "menu" waiting on a menu, sorted,
// and the selection on the last row (a session that needs nothing).
func tabModel(t *testing.T) model {
	t.Helper()
	m := waitModel(t)
	m.width, m.height = 140, 40
	now := time.Now()
	m.setStat("live", waiting(now.Add(-time.Minute), "input needed"))
	m.setStat("menu", waiting(now, "permission prompt"))
	m.sortList()
	m.cursor = len(m.filtered) - 1
	if m.needsYou(m.filtered[m.cursor].conv) {
		t.Fatal("the last row needs nothing")
	}
	return m
}

func tab(m model) model {
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
	return m
}

func selected(m model) string { return m.filtered[m.cursor].conv.SessionID }

// Tab goes to the next session waiting on you, in list order, and wraps.
func TestTabCyclesThroughWaitingSessions(t *testing.T) {
	m := tabModel(t)
	var order []string
	for _, it := range m.filtered {
		if m.needsYou(it.conv) {
			order = append(order, it.conv.SessionID)
		}
	}
	if len(order) != 2 {
		t.Fatalf("two sessions wait: %v", order)
	}
	for i, want := range []string{order[0], order[1], order[0]} {
		if m = tab(m); selected(m) != want {
			t.Fatalf("Tab %d: on %s, want %s", i+1, selected(m), want)
		}
	}
}

// A question ccs holds counts, even before its status says waiting; with
// nothing waiting, Tab only says so.
func TestTabCountsHeldElseNothing(t *testing.T) {
	m := waitModel(t)
	m.width, m.height = 140, 40
	m.sortList()
	before := selected(m)
	if m = tab(m); selected(m) != before || m.noteMsg != "nothing needs you" || m.errorMsg != m.noteMsg {
		t.Fatalf("nothing waits: Tab stays on the list (%s) with a grey note (%q)", selected(m), m.errorMsg)
	}
	m.heldPrompt = map[string]mcp.HeldPrompt{"asks": {ID: "h1", Session: "asks", Tool: "Bash"}}
	// Since now: nothing is done and unread, so only the held question could count.
	m.marks = &sessionMarks{Since: time.Now()}
	m.cursor = len(m.filtered) - 1
	if m = tab(m); selected(m) != "asks" {
		t.Fatalf("a held question counts: on %s", selected(m))
	}
}

// When the search hides every waiting session, Tab clears it to reach one.
func TestTabClearsASearchHidingTheTarget(t *testing.T) {
	m := tabModel(t)
	m.textInput.SetValue("Asking")
	m.updateFilter()
	for _, it := range m.filtered {
		if m.needsYou(it.conv) {
			t.Fatalf("the search hides the waiting sessions, not %s", it.conv.SessionID)
		}
	}
	if m = tab(m); m.textInput.Value() != "" || !m.needsYou(m.filtered[m.cursor].conv) {
		t.Fatalf("Tab cleared the search (%q) and selected a waiting session (%s)", m.textInput.Value(), selected(m))
	}
}

// The header says what Tab does only while something needs you.
func TestTabHint(t *testing.T) {
	m := waitModel(t)
	m.width, m.height = 160, 40
	m.sortList()
	if head := strip2(strings.Split(m.View(), "\n")[0]); strings.Contains(head, "tab ") || strings.Contains(head, "^T Y") {
		t.Errorf("nothing waits: no Tab hint, no usage key: %q", head)
	}
	m = tabModel(t)
	m.width = 160
	if head := strip2(strings.Split(m.View(), "\n")[0]); !strings.Contains(head, "tab needs you") {
		t.Errorf("something waits: %q", head)
	}
}

// ^T Y did nothing once the usage screen went: an unknown chord.
func TestUsageChordDoesNothing(t *testing.T) {
	m := tabModel(t)
	m.width, m.height = 160, 40
	before, view := selected(m), strip2(m.View())
	m = press(keyType(m, tea.KeyCtrlT), "y")
	if selected(m) != before || m.chordT || m.textInput.Value() != "" {
		t.Errorf("^T Y changes nothing: on %s, search %q\n%s\nwas\n%s", selected(m), m.textInput.Value(), strip2(m.View()), view)
	}
}
