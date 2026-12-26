package tui

import (
	"strconv"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/stats"
)

// Resizing the list, on the main screen, ^G and ^Y alike, which have one
// width: drag its divider (the │ and scrollbar column between the list and
// the pane beside it), or ^T W and ←/→. The width is kept as an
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

// widthHelp is ^T W in ? help, on every screen.
const widthHelp = "resize the list (←/→, 0 default, Enter done), or drag its divider"

// shownListWidth is the width of the list on screen, 0 for none.
func (m model) shownListWidth() int {
	if m.prScr != nil { // there even while ^T L hides the main screen's
		return m.prListWidth()
	}
	return m.sidebarWidth()
}

// keepOldWidth takes a width chosen in an older ccs, saved as the distance
// from the default that one had, as the same columns from this one's.
func (m *model) keepOldWidth() {
	if m.oldSidebarOffset != 0 {
		m.sidebarOffset = narrowCols(m.width) + m.oldSidebarOffset - sidebarCols(m.width)
		m.oldSidebarOffset = 0
	}
}

// setSidebarWidth makes the sidebar w columns wide, within its bounds, and
// the default when w is within snap columns of it.
func (m *model) setSidebarWidth(w, snap int) {
	defer m.keepDiffLine()()
	def := sidebarCols(m.width)
	if abs(w-def) <= snap {
		w = def
	}
	lo, hi := sidebarBounds(m.width)
	m.sidebarOffset = max(min(w, hi), lo) - def
	m.chatInput.Width = chatInputWidth(m.paneWidth())
}

// keepDiffLine notes the code line the PR screen's diff cursor is on, before
// the pane's width changes: long lines then wrap to other rows. What it
// returns puts the cursor back on that line, as far down the screen.
func (m *model) keepDiffLine() func() {
	sc := m.prScr
	if sc == nil || !m.prDiffView {
		return func() {}
	}
	at, up := sc.diffCur, sc.diffCur-sc.diffScroll
	line, ok := m.diffTargetAt(at)
	for !ok && at > 0 { // on a heading or a thread: by the code line above it
		at--
		line, ok = m.diffTargetAt(at)
	}
	if !ok {
		return func() {}
	}
	under := sc.diffCur - at
	return func() {
		rows, _, _ := m.diffLines(m.prPaneWidth())
		for i := range rows {
			if t, ok := m.diffTargetAt(i); ok && t == line {
				sc.diffCur = min(i+under, len(rows)-1)
				sc.diffScroll = max(sc.diffCur-up, 0)
				return
			}
		}
	}
}

// stepSidebar moves the divider by columns, stopping on the default when a
// big step would carry it past.
func (m *model) stepSidebar(by int) {
	cur, def := m.shownListWidth(), sidebarCols(m.width)
	next := cur + by
	if (cur < def && next > def) || (cur > def && next < def) {
		next = def
	}
	m.setSidebarWidth(next, 0)
}

// resizeRefusal says why the sidebar can't be resized now, "" when it can.
func (m model) resizeRefusal() string {
	switch {
	case m.prScr != nil:
		return ""
	case m.listOnly():
		return "The list fills its own pane beside the session: tmux sizes it (^T P goes back to the preview)"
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
	where := strconv.Itoa(m.shownListWidth()) + " columns"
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
	if m.prScr != nil {
		return x == m.prListWidth() && y >= sideHead && y < sideHead+m.sideRows()
	}
	sw := m.sidebarWidth()
	if sw == 0 || m.listOnly() || m.paneCols > 0 {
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
