package tui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// The real session beside the list (^T P, opt-in, saved as real_pane;
// docs/design/real-session-pane.md). With ccs in tmux, the selected live
// Claude Code session's own pane is swapped in beside the list
// (sessions.Borrower), with ccs's preview header drawn in a thin pane above
// it. ccs's pane then draws only the list (listOnly). Sessions it can't
// borrow (not on ccs's tmux server, Codex, an app, a subagent row), the
// table layout, a typed search and the usage screen keep ccs's own view, the
// borrowed pane going back first.

// paneBorrower is sessions.Borrower, an interface so tests can stub it.
type paneBorrower interface {
	Show(pid, headerRows int) (sessions.BorrowState, error)
	SetHeaderRows(rows int) error
	DrawHeader(lines []string) error
	Focus() error
	Release() error
}

// newBorrower is nil outside tmux. Stubbed in tests, which never touch tmux.
var newBorrower = func() paneBorrower {
	if b := sessions.NewBorrower(listColsFor); b != nil {
		return b
	}
	return nil
}

// listColsFor is the list's width beside a borrowed pane in a window that
// wide: what sidebarWidth gives it beside the preview.
func listColsFor(windowWidth int) int { return min(max(windowWidth/4, 30), 48) }

// borrowDoneMsg is a Show's outcome: want is the session it was asked for
// ("" for none).
type borrowDoneMsg struct {
	want string
	st   sessions.BorrowState
	err  error
}

// borrowHeaderMsg says a header draw finished.
type borrowHeaderMsg struct{ err error }

// borrowFocusMsg says Enter's select-pane finished.
type borrowFocusMsg struct{ err error }

// listOnly: a borrowed pane is beside ccs's, so ccs draws the list alone.
func (m model) listOnly() bool { return m.realPane && m.borrowShown != "" }

// paneShown: the selected session is the one beside the list.
func (m model) paneShown() bool {
	return m.listOnly() && len(m.filtered) > 0 && m.filtered[m.cursor].conv.SessionID == m.borrowShown
}

// borrowTarget is the session whose pane should be beside the list now, ""
// for none.
func (m model) borrowTarget() string {
	if !m.realPane || m.borrower == nil || m.table || m.searching() || m.showUsage || m.orderingTabs || len(m.filtered) == 0 {
		return ""
	}
	conv := m.filtered[m.cursor].conv
	id := conv.SessionID
	if conv.Kind != "" || !m.live[id] || m.hostedApp(id) != "" {
		return "" // Codex, agy, subagent rows, sessions not running or in an app
	}
	if _, bg := m.bg[id]; bg {
		return ""
	}
	return id
}

// syncBorrow asks for the pane that should be beside the list once the
// selection has rested (previewDebounce), one request at a time; force asks
// again even when nothing changed (the live tick: a pane may have closed).
func (m *model) syncBorrow(force bool) tea.Cmd {
	if m.borrower == nil || m.borrowBusy {
		return nil
	}
	want := m.borrowTarget()
	if want != "" && time.Since(m.selectedAt) < previewDebounce {
		return nil // still moving through the list: previewSettledMsg comes back
	}
	if want == m.borrowWant && !force {
		return nil
	}
	if want == "" && m.borrowWant == "" && m.borrowShown == "" && !m.borrowColumn {
		return nil
	}
	m.borrowWant, m.borrowBusy = want, true
	b, rows := m.borrower, len(m.borrowHeaderLines(80))
	return func() tea.Msg {
		pid := 0
		if want != "" {
			pid = liveSessionPIDs()[want]
		}
		st, err := b.Show(pid, rows)
		return borrowDoneMsg{want: want, st: st, err: err}
	}
}

// applyBorrow takes a Show's outcome.
func (m *model) applyBorrow(msg borrowDoneMsg) {
	m.borrowBusy = false
	if msg.st.HeaderTTY != m.borrowTTY || msg.st.Pane == "" { // a new header pane, or none: draw it afresh
		m.borrowHeaderSent = ""
	}
	m.borrowShown, m.borrowTTY = "", msg.st.HeaderTTY
	m.borrowColumn = msg.st.HeaderTTY != ""
	if msg.st.Pane != "" {
		m.borrowShown, m.borrowCols = msg.want, msg.st.HeaderCol
	}
	if msg.err != nil {
		state.LogActivity("real pane: %v", msg.err)
		m.note("^T P: " + msg.err.Error())
	}
	if m.listOnly() {
		m.chatFocus, m.heldFocus = false, false
	}
}

// borrowHeaderLines is ccs's preview header for the borrowed session, cols
// wide, ending with a rule over the session.
func (m model) borrowHeaderLines(cols int) []string {
	if len(m.filtered) == 0 {
		return []string{""}
	}
	mm := m
	mm.paneCols = max(cols, 20)
	h := mm.previewHeader(m.filtered[m.cursor].conv, "")
	h[len(h)-1] = "\033[90m" + strings.Repeat("─", max(cols, 1)) + "\033[0m"
	return h
}

// drawBorrowHeader redraws the header pane when its text has changed.
func (m *model) drawBorrowHeader() tea.Cmd {
	if !m.paneShown() || m.borrowCols <= 0 {
		return nil
	}
	lines := m.borrowHeaderLines(m.borrowCols)
	text := strings.Join(lines, "\n")
	if text == m.borrowHeaderSent {
		return nil
	}
	m.borrowHeaderSent = text
	b := m.borrower
	return func() tea.Msg {
		if err := b.SetHeaderRows(len(lines)); err != nil {
			return borrowHeaderMsg{err: err}
		}
		return borrowHeaderMsg{err: b.DrawHeader(lines)}
	}
}

// focusBorrowedCmd gives the borrowed pane the keys.
func (m model) focusBorrowedCmd() tea.Cmd {
	b := m.borrower
	return func() tea.Msg { return borrowFocusMsg{err: b.Focus()} }
}

// toggleRealPane is ^T P.
func (m *model) toggleRealPane() tea.Cmd {
	if m.borrower == nil && !m.realPane {
		m.note("^T P shows the real session beside the list when ccs runs in tmux, and this isn't tmux")
		return nil
	}
	m.realPane = !m.realPane
	saveSettings(m.settings())
	if m.realPane {
		m.borrowWant = "\x00" // ask on the next Update
		return nil
	}
	return m.syncBorrow(true) // gives it back and removes the column
}

// releaseBorrow gives a borrowed pane back on the way out (quit, an update's
// restart); the keeper would too, a second later.
func releaseBorrow(b paneBorrower) {
	if b != nil {
		_ = b.Release()
	}
}
