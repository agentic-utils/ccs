package tui

import (
	"github.com/agentic-utils/ccs/internal/sessions"
	tea "github.com/charmbracelet/bubbletea"
	"strings"
	"testing"
)

func TestRefusalPreservesSeparateDrafts(t *testing.T) {
	for _, when := range []string{"typing", "away"} {
		t.Run(when, func(t *testing.T) {
			const id = "live"
			m := boxModel(t, "idle", t.TempDir())
			m.syncChatDraft()
			failed := strings.Repeat("持", 3996) + "STOP"
			next := "!echo new"
			m.chatInput.SetValue(next)
			if when == "away" {
				m = moveTo(t, m, "idle")
			}
			n, _ := m.Update(sendDoneMsg{id: id, text: failed, err: sessions.ErrUnsent, note: "✗ could not send"})
			m = n.(model)
			if when == "away" && strings.Contains(m.chatInput.Value(), "持") {
				t.Error("landed in another session")
			}
			m = moveTo(t, m, id)
			if v := m.chatInput.Value(); v != next {
				t.Errorf("changed the newer command to %d characters", len([]rune(v)))
			}
			m = moveTo(t, moveTo(t, m, "idle"), id)
			if m.chatInput.Value() != next {
				t.Error("newer command lost on reselection")
			}
			m.chatFocus = true
			m.chatInput.SetValue("")
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
			if v := m.chatInput.Value(); v != failed {
				t.Errorf("did not restore complete refused draft ending in STOP: %d characters", len([]rune(v)))
			}
			if m.sending {
				t.Error("recovery submitted the draft")
			}
		})
	}
}

func TestReturnedDraftQueueAcrossUpdate(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	m.syncChatDraft()
	m.chatInput.SetValue("my new draft")
	m.giveBack("live", "!!one")
	m.giveBack("live", "//two")
	if got := strip2(strings.Join(m.statusLines(m.filtered[m.cursor].conv, 47), " ")); !strings.Contains(got, "2 unsent") || !strings.Contains(got, "Esc in empty box") {
		t.Errorf("recovery hint: %q", got)
	}
	saved := m.uiState()
	n := boxModel(t, "idle", t.TempDir())
	n.restore(saved)
	n.chatFor = ""
	n.syncChatDraft()
	if n.chatInput.Value() != "my new draft" {
		t.Fatalf("lost newer draft on update: %q", n.chatInput.Value())
	}
	n.chatFocus = true
	n, _ = key(n, tea.KeyMsg{Type: tea.KeyEsc})
	if n.chatInput.Value() != "my new draft" {
		t.Fatal("Esc replaced a non-empty draft")
	}
	for _, want := range []string{"!!one", "//two", ""} {
		n.chatInput.SetValue("")
		n.chatFocus = true
		n, _ = key(n, tea.KeyMsg{Type: tea.KeyEsc})
		if got := n.chatInput.Value(); got != want || n.sending {
			t.Errorf("recovered %q want %q, sending %v", got, want, n.sending)
		}
	}
	if n.hasDraft() {
		t.Error("a consumed draft still blocks the interface")
	}
}
