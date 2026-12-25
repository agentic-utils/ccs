package tui

import (
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Back and forward through the sessions you've selected (Alt+←/→ on an
// empty box), and undo (^Z) for what a key did without asking.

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

// undoWindow is how long ^Z can undo a change: long enough to notice a
// mistake after looking elsewhere.
var undoWindow = 10 * time.Minute

// undoMax is how many changes ^Z can go back through.
const undoMax = 20

// undoStep is one change ^Z can take back. What it says is what it does: the
// step holds the session or PR it was about, never "the selected one".
type undoStep struct {
	what string // what was done: `deleted "x"`
	at   time.Time
	undo func(m *model) tea.Cmd // takes it back and notes what happened
}

// didUndoable notes a change that ^Z can take back.
func (m *model) didUndoable(what string, undo func(m *model) tea.Cmd) {
	m.undos = append(slices.Clone(m.undos), undoStep{what, time.Now(), undo})
	if n := len(m.undos); n > undoMax {
		m.undos = m.undos[n-undoMax:]
	}
}

// expireUndos drops the changes older than undoWindow. Only the live tick
// does, so ^Z never means something else than what the screen says.
func (m *model) expireUndos(now time.Time) {
	i := 0
	for i < len(m.undos) && now.Sub(m.undos[i].at) > undoWindow {
		i++
	}
	m.undos = m.undos[i:]
}

// undoHint is what ^Z would do now, for the header; "" when nothing.
func (m model) undoHint() string {
	if len(m.undos) == 0 {
		return ""
	}
	return "undo: " + transcript.Truncate(m.undos[len(m.undos)-1].what, 32)
}

// pinsChanged finishes a pin change made without asking: if the pins aren't
// as they were, the note says what happened and ^Z puts them back.
func (m *model) pinsChanged(before []string, what string) {
	if m.marks == nil || slices.Equal(before, m.marks.Pinned) {
		return
	}
	m.didUndoable(what, func(m *model) tea.Cmd {
		m.marks.Pinned = before
		m.marks.save()
		m.sortList()
		m.note("undid: " + what)
		return nil
	})
	m.note(what + " · ^Z undo") // plain: the note row is drawn in one colour
}

// undoKey (^Z) takes back the last change that can be, the one undoHint
// names; pressed again, the one before it.
func (m *model) undoKey() tea.Cmd {
	stats.Record("tui.undo", stats.Key)
	n := len(m.undos)
	if n == 0 {
		m.note("nothing to undo")
		return nil
	}
	u := m.undos[n-1]
	m.undos = m.undos[: n-1 : n-1]
	return u.undo(m)
}
