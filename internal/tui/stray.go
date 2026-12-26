package tui

// Whatever has the keyboard keeps it: on a question, a key with no job there
// does nothing, and never types in the search instead. Leaving is on purpose
// (Esc, Tab, ^P/^N, a click, a chord).

import (
	"time"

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

// landOn selects session id for Tab or auto-select, which go to a question to
// answer it: its menu has the keys (syncLanded), where ↑/↓, a click on its
// row or a link leave them with the list.
func (m *model) landOn(id string) {
	m.selectSession(id)
	if m.selectedSession() == id && m.boxHidden() {
		m.landed = id
		if h, _, ok := m.heldOnPane(); ok {
			m.focusHeldPane(h)
		}
	}
}

// syncLanded, from Update: landed lasts as long as that question does, and a
// held copy that comes after landing there takes the keys, behind the guard.
func (m *model) syncLanded() {
	if m.landed == "" {
		return
	}
	if m.landed != m.selectedSession() || !m.boxHidden() {
		m.landed = ""
		return
	}
	if _, _, ok := m.heldOnPane(); ok && !m.heldFocus && m.textInput.Value() == "" {
		m.heldFocus, m.heldAutoAt = true, heldNow()
	}
}

// tabQuestion: Tab or auto-select went to a question that ccs can't answer
// here (only its tab can, or its held copy is still on its way), and Esc
// hasn't left it.
func (m model) tabQuestion() bool {
	if m.landed == "" || m.landed != m.selectedSession() ||
		m.needs != nil || m.prScr != nil || m.listOnly() || m.chording() || m.prompting() || m.helpOpen || m.popupOpen() ||
		m.textInput.Value() != "" || !m.boxHidden() {
		return false
	}
	_, _, held := m.selectedHeld() // its menu's (heldKeysActive)
	return !held
}

// tabQuestionKey stops a key that would type in the search from there. Esc
// leaves the question, its session still selected.
func (m *model) tabQuestionKey(k string, msg tea.KeyMsg) bool {
	switch {
	case !m.tabQuestion() || k == "enter" || k == "up" || k == "down" || isChord(k) || m.elsewhere(k):
		return false
	case k == "esc":
		m.landed = ""
	case types(msg):
		m.note(searchHint + " · " + keyEnter + ": its tab")
	}
	return true
}

// boxGuard drops a key pressed just after a question took the message box's
// place: it was meant for the message, not for the list, which has the keys
// now. Moving and keys with a job of their own still work.
func (m *model) boxGuard(k string, prevKey time.Time) bool {
	if m.boxTakenAt.IsZero() || m.popupOpen() || m.prompting() {
		return false
	}
	now := heldNow()
	if k == "up" || k == "down" || isChord(k) || m.elsewhere(k) || !m.boxHidden() ||
		now.Sub(m.boxTakenAt) >= heldGuard && now.Sub(prevKey) >= heldGuardGap {
		m.boxTakenAt = time.Time{}
		return false
	}
	m.note("a question came up here, so that key was dropped; your message is kept")
	return true
}
