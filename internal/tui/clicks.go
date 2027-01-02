package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// clickedOutside is a left click off box, a popup as drawn over the middle
// of the screen: it closes one, as Esc does.
func (m model) clickedOutside(msg tea.MouseMsg, box string) bool {
	if msg.Button != tea.MouseButtonLeft || msg.Action != tea.MouseActionPress {
		return false
	}
	h, w := lipgloss.Height(box), lipgloss.Width(box)
	top, left := overlayOrigin(h, w, m.width, m.height)
	return msg.Y < top || msg.Y >= top+h || msg.X < left || msg.X >= left+w
}

// clickTitle is a click on the title row: "? help" and what ^Y counts do
// what their keys do.
func (m *model) clickTitle(x int) {
	if m.chording() || m.resizing { // the row is that key's hints
		return
	}
	if m.prompting() {
		return
	}
	if m.textInput.Value() != "" {
		m.chatFocus, m.heldFocus = false, false
		return
	}
	title := ansi.Strip(m.topRows(m.width)[0])
	on := func(from, ends string) bool {
		i := strings.Index(title, from)
		if i < 0 {
			return false
		}
		text := title[i:]
		if j := strings.Index(text, ends); j >= 0 {
			text = text[:j]
		}
		at := ansi.StringWidth(title[:i])
		return x >= at && x < at+ansi.StringWidth(strings.TrimRight(text, " "))
	}
	switch {
	case on("? help", "  "):
		stats.Record("tui.help", stats.Mouse)
		m.helpOpen, m.helpScroll = true, 0
	case on("^Y ", " · ") && !on("  ", "^Y "):
		m.toggleNeeds()
	default:
		m.chatFocus, m.heldFocus = false, false
	}
}

// sessionLink starts an address naming a session, as ccs link opens it from
// other apps.
const sessionLink = "ccs://session/"

// sessionLinkMsg is a session's address opened in ccs: go to that session.
type sessionLinkMsg struct{ name string }

// goToNamed selects the listed session called name, a running one first,
// else the newest.
func (m *model) goToNamed(name string) {
	best := -1
	for i := range m.items {
		c := m.items[i].conv
		if m.chatStatus[c.SessionID].Name != name && c.Title != name {
			continue
		}
		if best < 0 || m.live[c.SessionID] && !m.live[m.items[best].conv.SessionID] ||
			m.live[c.SessionID] == m.live[m.items[best].conv.SessionID] && c.LastTimestamp > m.items[best].conv.LastTimestamp {
			best = i
		}
	}
	if best < 0 {
		m.note("no session called " + transcript.Truncate(transcript.CleanText(name), 40) + " in the list")
		return
	}
	if m.linksOpen {
		m.closePopup()
	}
	m.selectSession(m.items[best].conv.SessionID)
}
