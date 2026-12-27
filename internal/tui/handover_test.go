package tui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// ^X W refuses a session with no running parent at once; otherwise it asks
// first, naming the parent, and only y hands it over (by name and session
// id). Esc cancels.
func TestHandoverFromTheList(t *testing.T) {
	oldP, oldH := handoverParent, closeGrace
	t.Cleanup(func() { handoverParent, closeGrace = oldP, oldH })
	parent := ""
	handoverParent = func(name string) (string, error) {
		if parent == "" {
			return "", errors.New(name + " has no running parent: use ^X K to close it, or adopt it first")
		}
		return parent, nil
	}
	type call struct{ name, id string }
	var got []call
	closeGrace = func(name string, o sessions.CloseOpts) (string, error) {
		if !o.RequireParent || o.Process.PID != 999999 {
			t.Fatalf("missing handover target: %+v", o)
		}
		got = append(got, call{name, o.ID})
		return "closed " + name + " (pid 41, /dev/ttys009; its tab closed itself)\nhanded over to lead", nil
	}
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s1", Title: "one", LastTimestamp: "2026-11-03T10:00:00Z"}}), "", nil)
	m.width, m.height = 120, 30
	m, cmd := chord(m, "w")
	if cmd != nil || m.confirmHandover != "" || !strings.Contains(m.errorMsg, "^X W hands") {
		t.Fatalf("a session that isn't running can't be handed over: %q", m.errorMsg)
	}
	m.errorMsg = ""
	m.live = map[string]bool{"s1": true}
	m.livePIDs = map[string]int{"s1": 999999}
	m, cmd = chord(m, "w")
	if cmd != nil || m.confirmHandover != "" || m.errorMsg != "one has no running parent: use ^X K to close it, or adopt it first" {
		t.Fatalf("no running parent: refused before asking: %q", m.errorMsg)
	}
	m.errorMsg, parent = "", "lead"
	m.chatStatus = map[string]sessions.SessionStat{"s1": {Status: "busy"}}
	m, cmd = chord(m, "w")
	if cmd != nil || m.confirmHandover != "s1" || !strings.Contains(strip2(m.View()), "one is in the middle of a turn.  y hand over to lead and close") {
		t.Fatalf("^X W asks first mid-turn, naming the parent: %q", m.confirmHandover)
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if cmd != nil || m.confirmHandover != "" || len(got) != 0 {
		t.Fatal("esc cancels it")
	}
	m, _ = chord(m, "w")
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if cmd != nil || m.confirmHandover != "s1" || len(got) != 0 {
		t.Fatal("other keys do nothing while it asks")
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	if cmd == nil || m.confirmHandover != "" || !strings.Contains(m.errorMsg, "asking one to hand over to lead") {
		t.Fatalf("y hands it over: %q", m.errorMsg)
	}
	if m.updateBlocker() == "" {
		t.Error("update could interrupt handover")
	}
	res, _ := m.Update(cmd())
	m = res.(model)
	if why := m.updateBlocker(); why != "" {
		t.Errorf("finished handover still blocks update: %s", why)
	}
	if len(got) != 1 || got[0] != (call{"one", "s1"}) || !strings.Contains(m.errorMsg, "handed over to lead") || strings.Contains(m.errorMsg, "pid") {
		t.Errorf("handed over by name and id: %+v, %q", got, m.errorMsg)
	}
	m.chatStatus = nil
	if m, cmd = chord(m, "w"); cmd == nil || m.confirmHandover != "" {
		t.Error("an idle one is handed over without asking")
	}
}
