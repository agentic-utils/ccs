package tui

// Whatever has the keyboard keeps it: on a question, a key with no job there
// does nothing, and never types in the search instead. Leaving is on purpose
// (Esc, Tab, ^P/^N, a click, a chord).

import (
	tea "github.com/charmbracelet/bubbletea"
)

const searchHint = "to search: esc, then type"

// elsewhere says k has its own job whatever the menu is, so a held prompt
// passes it on. Every other key a menu doesn't use stops there.
func (m model) elsewhere(k string) bool {
	switch k {
	case "ctrl+c", "ctrl+p", "ctrl+n", "tab", "shift+tab", "ctrl+x", "ctrl+t",
		"pgup", "pgdown", "shift+up", "shift+down", "ctrl+]", "ctrl+\\",
		"ctrl+f", "ctrl+g", "ctrl+l", "ctrl+o", "ctrl+r", "ctrl+s", "ctrl+y", "ctrl+z", "alt+up", "alt+down":
		return true
	case "?", "alt+left", "alt+right": // text and moves in a search that isn't empty
		return m.searchQuery() == ""
	}
	return false
}

// types says msg is text: letters, a space or a paste.
func types(msg tea.KeyMsg) bool {
	return !msg.Alt && (msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace)
}

// tabQuestion names the selected session's question that ccs can't answer
// here (only its tab can, or its held copy is still on its way) while it has
// the keyboard: the search is empty and Esc hasn't left it (menuLeft).
func (m model) tabQuestion() (string, bool) {
	if m.needs != nil || m.prScr != nil || m.listOnly() || m.chording() || m.prompting() || m.helpOpen || m.popupOpen() ||
		m.cursor >= len(m.filtered) || m.textInput.Value() != "" || !m.boxHidden() {
		return "", false
	}
	if _, _, held := m.selectedHeld(); held {
		return "", false // its menu's (heldKeysActive)
	}
	id := m.selectedSession()
	key := "tab " + id + " " + m.chatStatus[id].Since.String()
	return key, m.menuLeft != key
}

// tabQuestionKey stops a key that would type in the search from there. Esc
// leaves the question, its session still selected.
func (m *model) tabQuestionKey(k string, msg tea.KeyMsg) bool {
	key, ok := m.tabQuestion()
	switch {
	case !ok || k == "enter" || k == "up" || k == "down" || isChord(k) || m.elsewhere(k):
		return false
	case k == "esc":
		m.menuLeft = key
	case types(msg):
		m.note(searchHint + " · " + keyEnter + ": its tab")
	}
	return true
}
