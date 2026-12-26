package tui

import (
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The real session beside the list (^T P, opt-in, saved as real_pane;
// docs/design/real-session-pane.md). With ccs in tmux, the selected live
// Claude Code session's own pane is swapped in beside the list
// (sessions.Borrower), laid out as ccs draws its own screen: a band pane
// across the top with ccs's title and search rows, and under it the list
// (ccs's own pane, which then draws only the list: listOnly) beside the
// session, with ccs's preview header in a thin pane over it. tmux's borders
// stand in for ccs's rules. Sessions it can't
// borrow (not on ccs's tmux server, Codex, an app, a subagent row)
// and a typed search keep ccs's own view, the
// borrowed pane going back first.

// paneBorrower is sessions.Borrower, an interface so tests can stub it.
type paneBorrower interface {
	Show(pid, bandRows, headerRows int) (sessions.BorrowState, error)
	SetRows(part sessions.Part, rows int) error
	Draw(part sessions.Part, lines []string) error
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

// listColsFor is the list's width beside a borrowed pane, out of ccs's pane
// that wide. Allow one column for the terminal margin and one for the thumb.
func listColsFor(paneWidth int) int { return sidebarSized(paneWidth-1, 0) + 2 }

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
func (m model) listOnly() bool { return m.needs == nil && m.realPane && m.borrowShown != "" }

// paneShown: the selected session is the one beside the list.
func (m model) paneShown() bool {
	return m.listOnly() && len(m.filtered) > 0 && m.filtered[m.cursor].conv.SessionID == m.borrowShown
}

// borrowTarget is the session whose pane should be beside the list now, ""
// for none.
func (m model) borrowTarget() string {
	if m.needs != nil || !m.realPane || m.borrower == nil || m.searching() || m.orderingTabs || len(m.filtered) == 0 {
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

// noPaneWhy is why ^T P, on, shows no pane for the selected session, and what
// would show one; "" when it does or will, or while it's off.
func (m model) noPaneWhy(conv transcript.Conversation) string {
	if !m.realPane || m.borrower == nil || m.needs != nil || m.orderingTabs || m.borrowTarget() == conv.SessionID {
		return ""
	}
	_, bg := m.bg[conv.SessionID]
	switch app := m.hostedApp(conv.SessionID); {
	case conv.Kind == transcript.KindSubagent:
		return "a subagent has none of its own"
	case isCloudRow(conv):
		return "it runs on claude.ai"
	case isLaunchRow(conv):
		return "it's still starting: enter goes to its tab"
	case conv.Kind != "":
		return "only a Claude Code session has one ccs can show"
	case !m.live[conv.SessionID]:
		return "it isn't running: enter resumes it"
	case app != "":
		return "it runs in " + app
	case bg:
		return "it runs in the background: enter opens it in a tab"
	case m.searching():
		return "a search is typed: esc clears it"
	}
	return ""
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
	bandCols := m.width
	if m.bandCols > 0 {
		bandCols = m.bandCols
	}
	b, band, rows := m.borrower, len(m.borrowBandLines(bandCols)), len(m.borrowHeaderLines(80))
	return func() tea.Msg {
		pid := 0
		if want != "" {
			pid = liveSessionPIDs()[want]
		}
		st, err := b.Show(pid, band, rows)
		return borrowDoneMsg{want: want, st: st, err: err}
	}
}

// applyBorrow takes a Show's outcome.
func (m *model) applyBorrow(msg borrowDoneMsg) {
	m.borrowBusy = false
	if msg.st.HeaderTTY != m.borrowTTY || msg.st.Pane == "" { // a new header pane, or none: draw it afresh
		m.borrowHeaderSent = ""
	}
	if msg.st.BandTTY != m.bandTTY || msg.st.Pane == "" { // the same for the band
		m.bandSent = ""
	}
	m.borrowShown, m.borrowTTY, m.bandTTY = "", msg.st.HeaderTTY, msg.st.BandTTY
	m.borrowColumn = msg.st.HeaderTTY != "" || msg.st.BandTTY != ""
	if msg.st.Pane != "" {
		m.borrowShown, m.borrowCols, m.bandCols = msg.want, msg.st.HeaderCol, msg.st.BandCol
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
// wide. tmux's border under the header pane is the rule, so the header's
// trailing blank line goes.
func (m model) borrowHeaderLines(cols int) []string {
	if len(m.filtered) == 0 {
		return []string{""}
	}
	mm := m
	mm.paneCols = max(cols, 20)
	h := mm.previewHeader(m.filtered[m.cursor].conv, "")
	if len(h) > 1 && h[len(h)-1] == "" {
		h = h[:len(h)-1]
	}
	return h
}

// borrowBandLines are the band's rows, cols wide: ccs's title row, then its
// search row (or the prompt in its place) and any note, as ccs draws them
// over its own list. A pending chord's hint is wrapped to the band's width
// and drawn there whole, the band growing by the rows it needs until the
// chord ends: ccs's own pane is only the list, far too narrow for it.
func (m model) borrowBandLines(cols int) []string {
	cols = max(cols, 20)
	rows := m.topRows(cols)
	if hint := m.chordHint(cols); m.chording() && len(hint) > 2 && len(rows) >= 2 {
		rows = slices.Concat(rows[:2], hint[2:], rows[2:])
	}
	return rows
}

// drawBorrowHeader redraws the band and the header pane when their text has
// changed. The band is drawn whatever is selected, so a chord pressed just
// after the selection moves still shows its hint; the header only while its
// session is the one selected.
func (m *model) drawBorrowHeader() tea.Cmd {
	if !m.listOnly() {
		return nil
	}
	b := m.borrower
	var cmds []tea.Cmd
	draw := func(part sessions.Part, lines []string, sent *string) {
		lines = paintLines(lines)
		text := strings.Join(lines, "\n")
		if text == *sent {
			return
		}
		*sent = text
		cmds = append(cmds, func() tea.Msg {
			if err := b.SetRows(part, len(lines)); err != nil {
				return borrowHeaderMsg{err: err}
			}
			return borrowHeaderMsg{err: b.Draw(part, lines)}
		})
	}
	if m.bandCols > 0 {
		draw(sessions.Band, m.borrowBandLines(m.bandCols), &m.bandSent)
	}
	if m.borrowCols > 0 && m.paneShown() {
		draw(sessions.Header, m.borrowHeaderLines(m.borrowCols), &m.borrowHeaderSent)
	}
	return tea.Batch(cmds...)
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
