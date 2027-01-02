package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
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
	if head := strip2(strings.Split(m.View(), "\n")[0]); strings.Contains(head, "tab ") || strings.Contains(head, "^Y") {
		t.Errorf("nothing waits: no Tab hint, no usage key: %q", head)
	}
	m = tabModel(t)
	m.width = 160
	if head := strip2(strings.Split(m.View(), "\n")[0]); !strings.Contains(head, "^Y 2 waiting") {
		t.Errorf("something waits: %q", head)
	}
}

// The session selected as ccs opens, or by ccs itself, is no place you have
// been: the first Tab counts it when it needs you as much as any, and only
// the next goes past it.
func TestFirstTabCountsTheSelectedSession(t *testing.T) {
	setup := func(sel string) model {
		m := waitModel(t)
		m.setStat("menu", waiting(time.Now(), "permission prompt"))
		m.setStat("live", waiting(time.Now(), "permission prompt"))
		m.sortList()
		m.cursor = m.cursorOf(sel)
		return m
	}

	m := tab(setup("live"))
	if selected(m) != "live" || !strings.Contains(m.errorMsg, "Tab again") {
		t.Errorf("the first Tab stays, saying so: on %q, %q", selected(m), m.errorMsg)
	}
	if m = tab(m); selected(m) != "menu" {
		t.Errorf("the second goes on: %q", selected(m))
	}

	// Moved to on purpose, or a key pressed there: been there.
	m = setup("live")
	at, step, back := m.cursor, tea.KeyDown, tea.KeyUp
	if at > 0 {
		step, back = tea.KeyUp, tea.KeyDown
	}
	m, _ = key(m, tea.KeyMsg{Type: step})
	m, _ = key(m, tea.KeyMsg{Type: back})
	if selected(m) != "live" {
		t.Fatalf("back on it: %q", selected(m))
	}
	if m = tab(m); selected(m) != "menu" {
		t.Errorf("moved to with the arrows, Tab goes on: %q", selected(m))
	}

	// Something more urgent elsewhere: Tab goes there, and comes back to
	// this one before anything less urgent.
	m = setup("asks")
	m.setStat("live", sessions.SessionStat{Status: "busy", Since: time.Now()})
	m.setStat("asks", sessions.SessionStat{Status: "idle", Since: time.Now()})
	if m = tab(m); selected(m) != "menu" {
		t.Fatalf("the menu first: %q", selected(m))
	}
	if m = tab(m); selected(m) != "asks" {
		t.Errorf("then the question never visited: %q", selected(m))
	}
}

func TestMessageBack(t *testing.T) {
	for _, width := range []int{190, 100} {
		m := tabModel(t)
		m.width, m.height = width, 54
		for _, id := range []string{"menu", "gone", "live", "live", "automatic"} {
			next, _ := m.Update(sendDoneMsg{id: id, fromBox: id != "automatic"})
			m = next.(model)
		}
		m.syncChatDraft()
		start := selected(m)
		m.chatInput.SetValue("unfinished")
		for step, want := range []string{"live", "menu", "menu"} {
			if step == 1 {
				seen := m.webFocus()
				for i, name := range actionKeys["^X B"] {
					k, err := parseWebKey(name)
					if err != nil {
						t.Fatal(err)
					}
					done := make(chan bool, 1)
					w := webKeyMsg{key: k, size: webSize{width, 54, width - 40, 42}, focus: seen, done: done}
					if i == 1 {
						w.after = "ctrl+x"
					}
					n, _ := m.Update(w)
					m = n.(model)
					if !<-done {
						t.Fatal("browser refused", name)
					}
				}
			} else {
				m, _ = chord(m, "b")
			}
			if m.chatDrafts[start] != "unfinished" || m.chatInput.Value() != "" {
				t.Fatal("draft moved")
			}

			if selected(m) != want {
				t.Fatalf("got %s want %s", selected(m), want)
			}
		}
		t.Log(strip2(m.View()))
		if !strings.Contains(m.noteMsg, "no earlier") {
			t.Fatal(m.noteMsg)
		}
	}
}

func TestMessageBackAfterManualMove(t *testing.T) {
	m := tabModel(t)
	start := selected(m)
	for _, id := range []string{"menu", "live"} {
		m.selectSession(id)
		next, _ := m.Update(sendDoneMsg{id: id, fromBox: true})
		m = next.(model)
	}
	for _, steps := range []int{2, 1, 3} {
		m.selectSession(start)
		for i := 0; i < steps; i++ {
			m, _ = chord(m, "b")
			want := "live"
			if i > 0 {
				want = "menu"
			}
			if selected(m) != want {
				t.Fatalf("step %d after selecting %s: got %s want %s", i, start, selected(m), want)
			}
		}
	}
}
