package tui

import (
	"maps"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Back and forward through the sessions you've selected (Alt+←/→ on an
// empty box), and one level of undo for the marks changed without asking
// (^Z: pin, unpin, a pin move, snooze, settle, wake).

// histMax is how many selections the history keeps.
const histMax = 50

// histRest: a step (an arrow, the wheel, a search narrowing the list) within
// this of the last one continues its run, so a run of steps is one entry, the
// place it rests; a jump (Tab, a click, a link, auto-select) is always its own.
var histRest = time.Second

// histEntry is one selected session.
type histEntry struct {
	id   string
	step bool      // reached by a step, so a step right after replaces it
	at   time.Time // when it was recorded
}

// selHistory is the selections, oldest first, and where back and forward
// stand in them.
type selHistory struct {
	entries []histEntry
	pos     int
}

// histStep reports a message that moves the selection a step rather than
// jumping it: the arrow and page keys, the wheel, or typing that narrows the
// search.
func histStep(msg tea.Msg, queryChanged bool) bool {
	switch msg := msg.(type) {
	case tea.MouseMsg:
		return msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown
	case tea.KeyMsg:
		return movesOnly(msg) || queryChanged
	}
	return false
}

// noteHistory records the selection once a message has moved it (from
// Update, after everything that may move it, auto-select included).
func (m *model) noteHistory(msg tea.Msg, queryChanged bool) {
	id := m.selectedSession()
	if id == "" {
		return
	}
	h := &m.hist
	if len(h.entries) > 0 && h.entries[h.pos].id == id {
		return // not moved, or moved by back/forward, which set pos
	}
	now := time.Now()
	step := histStep(msg, queryChanged)
	h.entries = h.entries[:min(h.pos+1, len(h.entries))] // a new selection drops what was forward
	if n := len(h.entries); step && n > 0 && h.entries[n-1].step && now.Sub(h.entries[n-1].at) < histRest {
		h.entries[n-1] = histEntry{id, true, now} // the run goes on: it rests here for now
	} else {
		h.entries = append(h.entries, histEntry{id, step, now})
	}
	// Collapse a run that came back to where it started.
	if n := len(h.entries); n > 1 && h.entries[n-2].id == id {
		h.entries = h.entries[:n-1]
	}
	if n := len(h.entries); n > histMax {
		h.entries = slices.Delete(h.entries, 0, n-histMax)
	}
	h.pos = len(h.entries) - 1
}

// historyMove (Alt+← by -1, Alt+→ by 1) selects the previous or next
// session in the history, skipping any no longer listed; one a search hides
// clears the search, as a link does (selectSession).
func (m *model) historyMove(by int) {
	h := &m.hist
	listed := m.convByID()
	for i := h.pos + by; i >= 0 && i < len(h.entries); i += by {
		id := h.entries[i].id
		if _, ok := listed[id]; !ok {
			continue // gone since
		}
		h.pos = i
		if id != m.selectedSession() {
			m.selectSession(id)
		}
		return
	}
	if by < 0 {
		m.note("nothing to go back to")
	} else {
		m.note("nothing to go forward to")
	}
}

// historyKey handles Alt+←/→ when the box being typed into is empty; with
// text they move by word, as ever.
func (m *model) historyKey(k string) bool {
	switch k {
	case "alt+left":
		stats.Record("tui.history_back", stats.Key)
		m.historyMove(-1)
	case "alt+right":
		stats.Record("tui.history_forward", stats.Key)
		m.historyMove(1)
	default:
		return false
	}
	return true
}

// undoWindow is how long ^Z can undo the last quick change.
var undoWindow = 10 * time.Second

// undoMarks is the marks as they were before the last quick change.
type undoMarks struct {
	what    string // what it undoes, for the note
	pinned  []string
	snoozed map[string]time.Time
	settled map[string]string
	at      time.Time
}

// rememberMarks keeps the marks as they are now, before a quick change, so
// ^Z can put them back. One level: a later change replaces it.
func (m *model) rememberMarks() {
	if m.marks == nil {
		return
	}
	u := &undoMarks{
		pinned:  slices.Clone(m.marks.Pinned),
		snoozed: maps.Clone(m.marks.Snoozed),
		settled: maps.Clone(m.marks.Settled),
		at:      time.Now(),
	}
	if u.snoozed == nil { // putAwayNow writes into them once they're back
		u.snoozed = map[string]time.Time{}
	}
	if u.settled == nil {
		u.settled = map[string]string{}
	}
	m.undo = u
}

// changedMarks finishes a quick change remembered by rememberMarks: if the
// marks did change, the note says what happened and that ^Z undoes it; if
// not, there is nothing to undo.
func (m *model) changedMarks(what string) {
	u := m.undo
	if u == nil || m.marks == nil {
		return
	}
	if slices.Equal(u.pinned, m.marks.Pinned) && maps.EqualFunc(u.snoozed, m.marks.Snoozed, time.Time.Equal) && maps.Equal(u.settled, m.marks.Settled) {
		m.undo = nil
		return
	}
	u.what = what
	m.note(what + " · ^Z undo") // plain: the note row is drawn in one colour
}

// undoKey (^Z) puts the marks back as they were before the last quick
// change, within undoWindow; after it, or with nothing to undo, it says so.
func (m *model) undoKey() {
	stats.Record("tui.undo", stats.Key)
	u := m.undo
	m.undo = nil
	if u == nil || m.marks == nil || u.what == "" || time.Since(u.at) > undoWindow {
		m.note("nothing to undo")
		return
	}
	m.marks.Pinned = u.pinned
	m.marks.Snoozed = u.snoozed
	m.marks.Settled = u.settled
	m.marks.save()
	m.sortList()
	m.note("undid: " + u.what)
}

// markTitle is c's title for a note.
func markTitle(c transcript.Conversation) string {
	t := transcript.GetTopic(c)
	if r := []rune(t); len(r) > 40 {
		t = string(r[:39]) + "…"
	}
	return t
}
