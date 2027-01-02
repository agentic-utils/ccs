package tui

import (
	"crypto/sha256"
	"fmt"
	"io"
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
		if p.mouse == nil || m.chording() || m.resizing || m.prompting() {
			return lines, ""
		}
		h := sha256.New()
		fmt.Fprintf(h, "%d %d %d %q", i, m.width, m.height, lines)
		p.mouse(m, h)
		return lines, fmt.Sprintf("%x", h.Sum(nil)[:16])
	}
	return nil, ""
}

// Only the top popup contributes targets. Changes to the transcript beneath
// it (and therefore viewGen) cannot invalidate an otherwise identical hit map.
type popupTargets func(model, io.Writer)

func (m model) webHelpTargets(h io.Writer)  { fmt.Fprint(h, m.helpScroll) }
func (m model) webNotesTargets(h io.Writer) { fmt.Fprint(h, m.notesScroll) }
func (m model) webBatchTargets(h io.Writer) {
	fmt.Fprintf(h, "%p %d %d", m.prBatch, m.prBatch.phase, m.prBatch.top)
}

func (m model) webAwayTargets(h io.Writer) {
	lines, rows := m.awayDrawn(m.awayWidth())
	room := m.awayRoom()
	from := min(m.away.scroll, max(len(lines)-room, 0))
	for _, r := range rows {
		if r.end > from && r.first < from+room {
			fmt.Fprintf(h, "%d %d %q %q", r.first-from, r.end-from, r.key(), r.work.ID)
		}
	}
}

func (m model) webUsageTargets(h io.Writer) {
	u := m.usage
	rows := u.rows()
	fmt.Fprint(h, u.period)
	end := min(len(rows), u.top+m.usageLayout().list)
	for i := u.top; i < end; i++ {
		r := rows[i].s
		fmt.Fprintf(h, "%q %q", r.Key, r.IDs)
	}
}

func (m model) webLinksTargets(h io.Writer) {
	fmt.Fprintf(h, "%p %q", m.tabs, m.linksTab)
	l := m.linksView()
	for line := l.start; line < l.end; line++ {
		d := l.disp[line]
		if d < 0 {
			continue
		}
		r := l.shown[d]
		fmt.Fprintf(h, "%d %d %q %q %q %t %t", line-l.start, line-l.first[d], r.from, r.docID, r.url, r.disabled, r.disclosure)
		if r.item != nil {
			it := r.item.item
			fmt.Fprintf(h, " task %d %d", it.ID, it.Created.UnixNano())
		}
		if r.dec != nil {
			fmt.Fprintf(h, " decision %q", r.dec.ID)
		}
	}
}

func (m model) webDecisionsTargets(h io.Writer) {
	fmt.Fprintf(h, "%p", m.decs)
	l := m.decLayout()
	for at := l.start; at < min(l.total, l.start+l.rows); at++ {
		i, line := l.item(at)
		if line >= 0 {
			r := m.decs.shown[i]
			fmt.Fprintf(h, "%d %d %q %q", at-l.start, line, r.ID, r.Link)
		}
	}
}

func (m model) webBinTargets(h io.Writer) {
	shown := m.binPop.shown()
	_, start, end := m.binWindow(len(shown))
	for _, r := range shown[start:end] {
		fmt.Fprintf(h, "%q %d", r.SessionID, r.Deleted.UnixNano())
	}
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
	if e.wheel != 0 {
		if e.wheel < -8 || e.wheel > 8 {
			return m, nil
		}
		msg.Button = tea.MouseButtonWheelDown
		if e.wheel < 0 {
			msg.Button = tea.MouseButtonWheelUp
			e.wheel = -e.wheel
		}
		// Keep single-notch semantics for tall rows, with one validated request.
		for range e.wheel {
			m = m.handleMouse(msg)
		}
		return m, nil
	}
	if e.line >= 0 && e.line < len(lines) && e.col >= 0 && e.col < w {
		msg.X, msg.Y = left+e.col, top+e.line
	} else if e.line != -1 || e.col != -1 {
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
