package tui

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type webPopupEvent struct {
	size             webSize
	token            string
	line, col, wheel int
}

// Bind the hit map to this frame, including targets that can have identical labels.
func (m model) webModal() ([]string, string) {
	stack := m.overPopups()
	for i := len(stack) - 1; i >= 0; i-- {
		p := stack[i]
		if !p.open {
			continue
		}
		lines := strings.Split(p.draw(m), "\n")
		if !p.mouse || m.chording() || m.resizing || m.prompting() {
			return lines, ""
		}
		h := sha256.New()
		fmt.Fprintf(h, "%d %d %d %d %q %p %p %p %p", m.viewGen, i, m.width, m.height, lines, m.tabs, m.decs, m.binPop, m.prBatch)
		if m.linksOpen {
			for _, r := range m.linksShown() {
				fmt.Fprintf(h, "%q %q %t", r.docID, r.url, r.disabled)
			}
		}
		if m.decs != nil {
			for _, r := range m.decs.shown {
				fmt.Fprintf(h, "%q %q", r.ID, r.Link)
			}
		}
		return lines, fmt.Sprintf("%x", h.Sum(nil)[:16])
	}
	return nil, ""
}

func (m model) popupEvent(e webPopupEvent) (tea.Model, tea.Cmd) {
	if e.token == "" || e.size.width <= 0 || e.size.rows <= 0 {
		return m, nil
	}
	lines, token := m.webModal()
	if token != e.token {
		return m, nil
	}
	w := lipgloss.Width(strings.Join(lines, "\n"))
	top, left := overlayOrigin(len(lines), w, m.width, m.height)
	// Session tabs start at row zero, unlike centred overlays.
	if m.tabs != nil && m.linksOpen && !m.sessionScreen() && m.decs == nil && m.binPop == nil && m.prBatch == nil {
		top, left = 0, 0
	}
	msg := tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: -1, Y: -1}
	switch e.wheel {
	case -1:
		msg.Button = tea.MouseButtonWheelUp
	case 1:
		msg.Button = tea.MouseButtonWheelDown
	case 0:
		if e.line >= 0 && e.line < len(lines) && e.col >= 0 && e.col < w {
			msg.X, msg.Y = left+e.col, top+e.line
		} else if e.line != -1 || e.col != -1 {
			return m, nil
		}
	default:
		return m, nil
	}
	return m.update(msg)
}

// A lost browser must stop counting as focused even without a blur event.
type webView struct {
	width int
	until time.Time
}
type webViewing struct {
	reader string
	width  int
	expiry time.Time
}

func (m model) briefPaused() bool { return m.blurred && len(m.webViews) == 0 }
func (m model) noteViewing(v webViewing) (tea.Model, tea.Cmd) {
	now := frameNow()
	var timer tea.Cmd
	if !v.expiry.IsZero() {
		if m.webViews[v.reader].until != v.expiry {
			return m, nil
		}
		delete(m.webViews, v.reader)
	} else if v.width == 0 {
		delete(m.webViews, v.reader)
	} else {
		if m.webViews == nil {
			m.webViews = make(map[string]webView)
		}
		const lease = 3 * time.Second
		v.expiry = now.Add(lease)
		m.webViews[v.reader] = webView{v.width, v.expiry}
		timer = tea.Tick(lease, func(time.Time) tea.Msg { return v })
	}
	cmd := m.syncBrief(now)
	return m, tea.Batch(timer, cmd)
}
