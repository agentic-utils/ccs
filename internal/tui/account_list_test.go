package tui

import (
	"errors"
	"fmt"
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

func TestAccountResultAfterDismissal(t *testing.T) {
	old := cswapPath
	cswapPath = func() string { return "fake-cswap" }
	t.Cleanup(func() { cswapPath = old })
	for _, result := range []string{"failed", "success"} {
		t.Run(result, func(t *testing.T) {
			m := chatModel(t)
			m.width = 80
			m.acctOpen = true
			m.accts = []cswapAccount{{Number: 1, Email: "demo@example.org", OrganizationName: "First team", Active: true}, {Number: 2, Email: "demo@example.org", OrganizationName: "Second team"}}
			n, cmd := m.acctKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
			m = n.(model)
			if cmd == nil || !m.acctBusy {
				t.Fatal("expected switch command")
			}
			what := strings.TrimSuffix(m.acctMsg, "…")
			if !strings.Contains(what, "Second team") || !strings.Contains(what, "2") {
				t.Errorf("ambiguous account: %q", what)
			}
			// Never execute the external command. Let the user return to work first.
			m = keyType(m, tea.KeyEsc)
			if m.acctOpen {
				t.Fatal("still open")
			}
			msg := acctActionMsg{what: what, done: "Switched to Claude account 2"}
			if result == "failed" {
				msg.err = errors.New("offline")
			}
			n, _ = m.Update(msg)
			m = n.(model)
			if m.acctOpen {
				t.Error("reopened over ongoing work")
			}
			if result == "success" {
				if !strings.Contains(m.errorMsg, msg.done) {
					t.Errorf("missing confirmation: %q", m.errorMsg)
				}
				return
			}
			if !strings.Contains(m.errorMsg, "offline") || !strings.Contains(m.errorMsg, "Second team") {
				t.Errorf("missing error: %q", m.errorMsg)
			}
			n, _ = m.openAccounts()
			n, _ = n.(model).Update(acctListMsg{accts: []cswapAccount{{Number: 1, Email: "demo@example.org"}}})
			m = n.(model)
			if got := strip2(m.acctPopup()); !strings.Contains(got, "offline") || !strings.Contains(got, "Second team") {
				t.Errorf("lost error on reopen: %q", got)
			}
			m = keyType(m, tea.KeyEsc)
			n, _ = m.openAccounts()
			if strings.Contains(n.(model).acctPopup(), "offline") {
				t.Error("stale error after dismissal")
			}
		})
	}
}

func TestWebAccountKeyKeepsTheDisplayedTarget(t *testing.T) {
	old := cswapPath
	cswapPath = func() string { return "fake-cswap" }
	t.Cleanup(func() { cswapPath = old })
	for _, which := range []string{"cursor", "loading", "organisation", "number", "active", "login", "usage"} {
		t.Run(which, func(t *testing.T) {
			m := chatModel(t)
			m.acctOpen = true
			list := []cswapAccount{{Number: 1, Email: "demo@example.org", OrganizationName: "First"}, {Number: 2, Email: "demo@example.org", OrganizationName: "Second"}}
			m.accts = list
			k := tea.KeyMsg{Type: tea.KeyEnter}
			if which == "loading" {
				m.acctBusy = true
				m.accts = nil
			}
			before := m.webListFocus()
			switch which {
			case "cursor":
				m = keyType(m, tea.KeyDown)
			case "loading":
				n, _ := m.Update(acctListMsg{accts: list})
				m = n.(model)
			case "organisation":
				m.accts[1].OrganizationName = "Third"
				k = runes("2")
			case "number":
				m.accts[0].Number = 8
			case "active":
				m.accts[1].Active = true
			case "login":
				m.account = "different@example.org"
				k = runes("+")
			case "usage":
				m.accts[0].UsageStatus = "fresh"
			}
			check := func(focus string) bool {
				// Only inspect the action. Never run the returned account command.
				n, _ := m.Update(webKeyMsg{key: k, focus: focus, reader: "page"})
				return n.(model).acctBusy
			}
			if check(before) != (which == "usage") {
				t.Error("wrong handling of a key from the previous account view")
			}
			if !check(m.webListFocus()) {
				t.Error("current account choice was blocked")
			}
		})
	}
}

func TestAccountPickerKeepsSelectionVisible(t *testing.T) {
	m := chatModel(t)
	m.acctOpen = true
	for i := 1; i <= 9; i++ {
		m.accts = append(m.accts, cswapAccount{Number: i, Email: fmt.Sprintf("login%d@example.org", i), OrganizationName: "Workspace"})
	}
	for _, size := range [][2]int{{80, 16}, {58, 12}, {120, 30}} {
		m.width, m.height = size[0], size[1]
		for i := range 9 {
			if i > 0 {
				m = keyType(m, tea.KeyDown)
			}
			text := strip2(m.View())
			if !strings.Contains(text, m.accts[i].Email) || i == 8 && !strings.Contains(text, "switch") {
				t.Errorf("%v, selection %d, login visible %t, switch visible %t", size, i+1, strings.Contains(text, m.accts[i].Email), strings.Contains(text, "switch"))
			}
		}
		if m.acctCursor != 8 {
			t.Fatal("did not reach the last account")
		}
		m.acctMissed = "Could not switch to another login"
		text := strip2(m.View())
		if !strings.Contains(text, m.acctMissed) || !strings.Contains(text, m.accts[8].Email) || !strings.Contains(text, "switch") {
			t.Errorf("missed switch result hid the selection at %v: %s", size, text)
		}
		m.acctMissed = ""
		n, cmd := m.acctKey(tea.KeyMsg{Type: tea.KeyEnter})
		if cmd == nil || !strings.Contains(n.(model).acctMsg, m.accts[8].Email) {
			t.Error("Enter lost the visible account")
		}
		for i := 7; i >= 0; i-- {
			m = keyType(m, tea.KeyUp)
			if !strings.Contains(strip2(m.View()), m.accts[i].Email) {
				t.Errorf("%v, moving up lost %d", size, i+1)
			}
		}
	}
}
