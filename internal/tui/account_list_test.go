package tui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestAccountListMustBeCurrent(t *testing.T) {
	old := cswapPath
	cswapPath = func() string { return "fake-cswap" }
	t.Cleanup(func() { cswapPath = old })
	m := chatModel(t)
	open := func() tea.Cmd {
		n, cmd := m.openAccounts()
		m = n.(model)
		return cmd
	}
	reply := func(msg acctListMsg) {
		n, _ := m.Update(msg)
		m = n.(model)
	}
	open()
	reply(acctListMsg{accts: []cswapAccount{{Number: 2, Email: "before@example.org"}}})
	m = keyType(m, tea.KeyEsc)
	open()
	if v := strip2(m.acctPopup()); strings.Contains(v, "before@example.org") {
		t.Error("still showing a stale account during refresh")
	}
	m = keyType(m, tea.KeyEsc)
	if cmd := open(); cmd != nil {
		t.Error("reopening scheduled another command while a read was pending")
	}
	reply(acctListMsg{err: errors.New("offline")})
	for _, msg := range []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune("2")}, {Type: tea.KeyEnter}} {
		v := strip2(m.acctPopup())
		if !strings.Contains(v, "offline") || strings.Contains(v, "before@example.org") || strings.Contains(v, "no accounts yet") || strings.Contains(v, "1-9") {
			t.Errorf("stale picker after error: %q", v)
		}
		// Inspect the model only, never execute a cswap action.
		if _, cmd := m.acctKey(msg); cmd != nil {
			t.Errorf("%s can switch using the previous account list", msg)
		}
	}
	m = keyType(m, tea.KeyEsc)
	if cmd := open(); cmd == nil {
		t.Fatal("reopening after an error must retry")
	}
	reply(acctListMsg{accts: []cswapAccount{{Number: 2, Email: "after@example.org"}}})
	n, cmd := m.acctKey(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || !strings.Contains(n.(model).acctMsg, "after@example.org") {
		t.Error("fresh list did not restore account selection")
	}
}
