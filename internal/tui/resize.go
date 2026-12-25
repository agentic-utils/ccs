package tui

import (
	"strconv"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/stats"
)

// Resizing the sidebar: drag its divider (the │ and scrollbar column between
// the list and the preview), or ^T W and ←/→. The width is kept as an
// offset from the default (sidebarCols), so the default stays the default on
// a terminal of another width, and nothing is saved while it is at the
// default. Within sidebarSnap columns of the default, a drag lands on it.

const (
	// listMinCols is the narrowest a resize makes the list.
	listMinCols = 20
	// sidebarSnap is how near the default, in columns, a drag snaps to it.
	sidebarSnap = 2
	// sidebarBigStep is how far shift+←/→ moves the divider in ^T W.
	sidebarBigStep = 5
	// dividerDoubleClick is the most between two presses on the divider for
	// a double-click, which puts the default width back.
	dividerDoubleClick = 400 * time.Millisecond
)

// sidebarBounds is the narrowest and widest a resize makes the sidebar on a
// terminal width wide: the list never under listMinCols, the preview never
// under previewMin while the default leaves it that much, and never wider
// than the default would be where it doesn't.
func sidebarBounds(width int) (lo, hi int) {
	def := sidebarCols(width)
	return min(listMinCols, def), max(width-1-previewMin, def)
}

// sidebarSized is the sidebar's width on a terminal width wide, offset
// columns from the default, within sidebarBounds.
func sidebarSized(width, offset int) int {
	lo, hi := sidebarBounds(width)
	return max(min(sidebarCols(width)+offset, hi), lo)
}

// setSidebarWidth makes the sidebar w columns wide, within its bounds, and
// the default when w is within snap columns of it.
func (m *model) setSidebarWidth(w, snap int) {
	def := sidebarCols(m.width)
	if abs(w-def) <= snap {
		w = def
	}
	lo, hi := sidebarBounds(m.width)
	m.sidebarOffset = max(min(w, hi), lo) - def
	m.chatInput.Width = chatInputWidth(m.paneWidth())
}

// stepSidebar moves the divider by columns, stopping on the default when a
// big step would carry it past.
func (m *model) stepSidebar(by int) {
	cur, def := m.sidebarWidth(), sidebarCols(m.width)
	next := cur + by
	if (cur < def && next > def) || (cur > def && next < def) {
		next = def
	}
	m.setSidebarWidth(next, 0)
}

// resizeRefusal says why the sidebar can't be resized now, "" when it can.
func (m model) resizeRefusal() string {
	switch {
	case m.listOnly():
		return "The list fills its own pane beside the session: tmux sizes it (^T P goes back to the preview)"
	case m.needs != nil:
		return "This list keeps its own width: ^Y goes back to the session list, which ^T W resizes"
	case m.sidebarWidth() == 0:
		return "The list is hidden: ^T L shows it, then ^T W resizes it"
	}
	return ""
}

// startResize is ^T W: the resize mode, which owns the keyboard until Enter
// or Esc.
func (m *model) startResize() {
	stats.Record("tui.sidebar_width", stats.Key)
	m.helpOpen = false
	if why := m.resizeRefusal(); why != "" {
		m.note(why)
		return
	}
	m.resizing = true
}

// resizeKey handles a key in the resize mode. Ctrl+C leaves it and goes on
// to quit as ever (handled false); every other key is the mode's.
func (m model) resizeKey(msg tea.KeyMsg) (model, bool) {
	switch msg.String() {
	case "left", "h":
		m.stepSidebar(-1)
	case "right", "l":
		m.stepSidebar(1)
	case "shift+left", "H":
		m.stepSidebar(-sidebarBigStep)
	case "shift+right", "L":
		m.stepSidebar(sidebarBigStep)
	case "0", "=":
		m.setSidebarWidth(sidebarCols(m.width), 0)
	case "enter", "esc":
		m.resizing = false
		saveSettings(m.settings())
	case "ctrl+c":
		m.resizing = false
		saveSettings(m.settings())
		return m, false
	}
	return m, true
}

// resizeHint is the resize mode's hint rows, in place of the title and
// search rows, as a chord's are, cut to width.
func (m model) resizeHint(width int) []string {
	where := strconv.Itoa(m.sidebarWidth()) + " columns"
	if m.sidebarOffset == 0 {
		where += ", the default"
	} else {
		where += ", default " + strconv.Itoa(sidebarCols(m.width))
	}
	rows := []string{
		"  \033[1;36m^T W\033[0m \033[90mlist width: " + where + "\033[0m",
		"  " + hints("←→", "a column", "shift+←→", strconv.Itoa(sidebarBigStep)+" columns", "0", "default", keyEnter+"/"+keyEsc, "done"),
	}
	for i := range rows {
		rows[i] = ansi.Truncate(rows[i], width, "…")
	}
	return rows
}

// onDivider reports whether a mouse press at x, y is on the sidebar's
// divider, beside the list's rows.
func (m model) onDivider(x, y int) bool {
	sw := m.sidebarWidth()
	if sw == 0 || m.listOnly() || m.paneCols > 0 || m.needs != nil {
		return false
	}
	listTop, listHeight, _ := m.listLayout()
	return x == sw && y >= listTop && y < listTop+listHeight
}

// dividerMouse handles the mouse on the divider: a press starts a drag (a
// second within dividerDoubleClick puts the default back), motion moves the
// divider to the pointer, and the release saves the width. handled is false
// for anything else.
func (m model) dividerMouse(msg tea.MouseMsg) (model, bool) {
	if m.dragSidebar {
		switch msg.Action {
		case tea.MouseActionMotion:
			m.setSidebarWidth(msg.X, sidebarSnap)
		case tea.MouseActionRelease:
			m.dragSidebar = false
			saveSettings(m.settings())
		}
		return m, true
	}
	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft || !m.onDivider(msg.X, msg.Y) {
		return m, false
	}
	m.sel = previewSel{}
	now := time.Now()
	if !m.dividerPressAt.IsZero() && now.Sub(m.dividerPressAt) <= dividerDoubleClick {
		stats.Record("tui.sidebar_width", stats.Mouse)
		m.dividerPressAt = time.Time{}
		m.setSidebarWidth(sidebarCols(m.width), 0)
		saveSettings(m.settings())
		return m, true
	}
	m.dividerPressAt = now
	m.dragSidebar = true
	return m, true
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
