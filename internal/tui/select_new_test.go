package tui

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// The session ^X N started is selected once it is listed, unless you have
// pressed a key since: then the selection stays under what you're doing.
func TestNewSessionIsSelectedOnceListed(t *testing.T) {
	for _, typed := range []bool{false, true} {
		at := time.Now()
		m, _ := needsModel(t, &at)
		m.selectSession("done")
		m.newest = newSession{name: "fresh", at: m.lastKeyAt}
		res, _ := m.Update(launchDoneMsg{name: "fresh"})
		if m = res.(model); selected(m) != "done" || m.newest.name == "" {
			t.Fatalf("not listed yet: on %s, still waiting for %q", selected(m), m.newest.name)
		}
		if typed {
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
		}
		m.chatStatus["busy"] = sessions.SessionStat{Name: "fresh", Status: "busy", Since: at}
		res, _ = m.Update(launchDoneMsg{name: "fresh"})
		m = res.(model)
		want := "busy"
		if typed {
			want = "done"
		}
		if selected(m) != want || m.newest.name != "" {
			t.Errorf("typed %v: on %s, want %s; still waiting for %q", typed, selected(m), want, m.newest.name)
		}
	}
}
