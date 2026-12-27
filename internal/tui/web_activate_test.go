package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"testing"
)

// Never run the returned commands. The model tells us where the key went.
func TestWebOpenRowOnly(t *testing.T) {
	enter := func(m model, id string, want bool) model {
		t.Helper()
		seen := m.webListFocus()
		if m.prScr != nil {
			seen = m.webFocus()
		}
		done := make(chan bool, 1)
		next, _ := m.Update(webKeyMsg{reader: "page", key: tea.KeyMsg{Type: tea.KeyEnter}, size: webSize{170, 50, 118, 42}, focus: seen, done: done, activate: id})
		if len(done) != 1 || <-done != want {
			t.Errorf("activation of %q should be accepted=%v", id, want)
		}
		return next.(model)
	}
	t.Run("PR", func(t *testing.T) {
		stubBoard(t, true)
		stubPage(t)
		stubReview(t, nil)
		m := openBoardKey(t, listModel(t))
		id := m.screenSel()
		if id == "" {
			t.Fatal("missing PR row")
		}
		if n := enter(m, "other", false); n.prScr.pane {
			t.Error("opened wrong PR")
			m.prScr.pane = false
		}
		m, _ = key(m, runes("c"))
		m, _ = key(m, runes("unfinished"))
		n := enter(m, id, false)
		if n.prScr.review == nil || n.prScr.review.box.Value() != "unfinished" || n.prPosting != "" {
			t.Fatal("submitted review by double-clicking")
		}
		if n = enter(n, "", true); n.prPosting == "" {
			t.Fatal("keyboard Enter stopped posting a review")
		}
	})
	t.Run("open", func(t *testing.T) {
		stubBoard(t, true)
		stubPage(t)
		m := openBoardKey(t, listModel(t))
		if !enter(m, m.screenSel(), true).prScr.pane {
			t.Fatal("did not open PR")
		}
	})
	t.Run("permission", func(t *testing.T) {
		m, calls, typed := permPane(t, bashPrompt())
		id := m.selectedSession()
		if id == "" {
			t.Fatal("missing session row")
		}
		n := enter(m, id, false)
		if !n.heldKeysActive() || len(*calls) > 0 || *typed {
			t.Fatal("double-click answered permission")
		}
	})
}
