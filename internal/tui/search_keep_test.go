package tui

import (
	"slices"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func lists(m model, id string) bool {
	return slices.ContainsFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
}

// onSearch is filterModel with q typed and the session id selected.
func onSearch(t *testing.T, q, id string) model {
	t.Helper()
	m := filterModel(t)
	search(&m, q)
	i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
	if i < 0 {
		t.Fatalf("%q lists %s", q, id)
	}
	m.cursor = i
	return m
}

// The selected session stops matching the search by itself (its turn ends
// under is:busy): the selection stays on it, so a key meant for it never
// reaches the row that would have taken its place, and it goes once you move.
func TestSelectionStaysWhenItStopsMatchingTheSearch(t *testing.T) {
	m := onSearch(t, "is:live", "worker")
	m.chatStatus["worker"] = sessions.SessionStat{Status: "busy"}
	res, _ := m.Update(liveMsg{live: map[string]bool{"waiter": true, "held": true, "asker": true, "quiet": true}})
	m = res.(model)
	if m.live["worker"] {
		t.Fatal("the tick says worker has stopped")
	}
	if got := m.selectedSession(); got != "worker" {
		t.Fatalf("the selection moved by itself to %q", got)
	}
	m.refilterState() // again, as each later tick does
	m.sortList()
	if got := m.selectedSession(); got != "worker" {
		t.Fatalf("the selection moved at the second tick, to %q", got)
	}

	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = res.(model)
	if m.selectedSession() == "worker" {
		res, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp}) // it was the last row
		m = res.(model)
	}
	if got := m.selectedSession(); got == "worker" || got == "" {
		t.Fatalf("a key moves the selection, on %q", got)
	}
	if lists(m, "worker") {
		t.Error("once you've moved on, it's no longer listed")
	}
}

// The same when its transcript is what stopped matching: read again by the
// live tick (applyLive) or the minute's scan (applyRefresh).
func TestSelectionStaysWhenItsTextStopsMatching(t *testing.T) {
	shrunk := func(m model) transcript.Conversation {
		c := m.items[slices.IndexFunc(m.items, func(it listItem) bool { return it.conv.SessionID == "worker" })].conv
		c.Messages = []transcript.Message{{Role: "user", Text: "start"}}
		c.SearchLower, c.ReadAt = "", time.Now()
		return c
	}
	t.Run("live tick", func(t *testing.T) {
		m := onSearch(t, "login", "worker")
		m.applyLive([]transcript.Conversation{shrunk(m)})
		m.sortList()
		if got := m.selectedSession(); got != "worker" {
			t.Errorf("the selection moved by itself to %q", got)
		}
	})
	t.Run("scan", func(t *testing.T) {
		m := onSearch(t, "login", "worker")
		c := shrunk(m)
		items := slices.Clone(m.items)
		for i := range items {
			if items[i].conv.SessionID == "worker" {
				items[i] = buildItems([]transcript.Conversation{c})[0]
			}
		}
		m.applyRefresh(refreshMsg{items: items})
		if got := m.selectedSession(); got != "worker" {
			t.Errorf("the selection moved by itself to %q", got)
		}
	})
}

// Typing more is you changing the list: what doesn't match goes, selected
// or not.
func TestTypingDropsTheSelectedSessionThatDoesntMatch(t *testing.T) {
	m := onSearch(t, "login", "worker")
	search(&m, "login is:closed")
	if lists(m, "worker") {
		t.Error("worker runs: is:closed doesn't list it")
	}
}
