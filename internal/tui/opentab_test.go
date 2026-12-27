package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// stubTab records which pid ^X O focuses and whether it resumed instead.
func stubTab(t *testing.T, live map[string]int) (focused *int, resumed *string) {
	t.Helper()
	focused, resumed = new(int), new(string)
	oldPIDs, oldFocus, oldOpen := liveSessionPIDs, focusPID, openResumeTab
	liveSessionPIDs = func() map[string]int { return live }
	focusPID = func(pid int, _ bool) bool { *focused = pid; return true }
	openResumeTab = func(c transcript.Conversation, _ []string) (bool, error) { *resumed = c.SessionID; return true, nil }
	t.Cleanup(func() { liveSessionPIDs, focusPID, openResumeTab = oldPIDs, oldFocus, oldOpen })
	return focused, resumed
}

// ^X O goes to the session's tab while its held question's menu has the
// keys (and Enter), answers nothing, and leaves the menu where it was.
func TestOpenTabOverHeldMenu(t *testing.T) {
	m, calls, _ := menuPane(t, colour())
	focused, resumed := stubTab(t, map[string]int{"live": 4242})
	m = keyType(m, tea.KeyDown) // Green
	m, cmd := chord(m, "o")
	if cmd == nil {
		t.Fatal("^X O over a held menu does nothing")
	}
	m = run(m, cmd)
	if *focused != 4242 || *resumed != "" {
		t.Errorf("^X O focuses the live session's tab: focused %d, resumed %q", *focused, *resumed)
	}
	if len(*calls) != 0 {
		t.Errorf("^X O answered the question: %+v", *calls)
	}
	if !m.heldKeysActive() {
		t.Error("the menu keeps the keys after ^X O")
	}
	if v := strip2(m.View()); !strings.Contains(v, "enter sends → Green") {
		t.Errorf("the menu's progress is kept:\n%s", v)
	}
}

// The pane's header says the question is in its tab and how to go there.
func TestHeldHeaderHintsOpenTab(t *testing.T) {
	m, _, _ := menuPane(t, colour())
	if v := strip2(m.View()); !strings.Contains(v, "also in its tab · ^X O go there") {
		t.Errorf("the pane hints ^X O:\n%s", v)
	}
	// Too narrow for the key: it gives way, the rest stays.
	h := strip2(paneHeader("Colour · 1 of 1", 40))
	if !strings.HasSuffix(h, "also in its tab") || strings.Contains(h, "^X O") {
		t.Errorf("narrow header: %q", h)
	}
}

// An agy question isn't in its tab while ccs holds it: the header says ^X O
// sends it there.
func TestHeldHeaderAgy(t *testing.T) {
	h := strip2(paneHeaderFor(mcp.HeldPrompt{Agent: transcript.KindAgy}, "Pet · 1 of 1", 80))
	if !strings.HasSuffix(h, "held here · ^X O sends it to its tab") || strings.Contains(h, "also in its tab") {
		t.Errorf("agy header: %q", h)
	}
	if h := strip2(paneHeaderFor(mcp.HeldPrompt{}, "Pet · 1 of 1", 80)); !strings.Contains(h, "also in its tab") {
		t.Errorf("Claude header: %q", h)
	}
}

// ^X O on a session that isn't running resumes it in a tab, as Enter does;
// it's listed in ? help and the ^X hint row.
func TestOpenTabResumesAndIsListed(t *testing.T) {
	focused, resumed := stubTab(t, map[string]int{})
	m := waitModel(t)
	m.filtered = m.items
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return !m.live[it.conv.SessionID] })
	if m.cursor < 0 {
		t.Fatal("no exited session to resume")
	}
	id := m.filtered[m.cursor].conv.SessionID
	m, cmd := chord(m, "o")
	if cmd == nil {
		t.Fatal("^X O does nothing on an exited session")
	}
	run(m, cmd)
	if *resumed != id || *focused != 0 {
		t.Errorf("^X O resumes an exited session: resumed %q, focused %d", *resumed, *focused)
	}
	found := false
	for _, s := range m.shortcuts() {
		if s[0] == "^X O" {
			found = true
		}
	}
	if !found {
		t.Error("? help lists ^X O")
	}
	if !strings.Contains(strings.Join(chordXPairs, " "), "O its tab") {
		t.Error("the ^X hint row lists O")
	}
}

func TestHeldTabFocus(t *testing.T) {
	for _, agent := range []string{transcript.KindAgy, transcript.KindCodex} {
		for _, found := range []bool{false, true} {
			h := colour()
			h.Agent = agent
			m, calls, _ := menuPane(t, h)
			stubTab(t, map[string]int{"live": 42})
			focusPID = func(int, bool) bool { return found }
			m, cmd := chord(m, "o")
			if m.menuFor(m.heldPrompt["live"]).sent {
				t.Fatal("released before focus")
			}
			res, next := m.Update(cmd())
			m = run(res.(model), next)
			if (len(*calls) == 1) != found {
				t.Fatalf("%s focus %v: %v", agent, found, *calls)
			}
		}
	}
}
