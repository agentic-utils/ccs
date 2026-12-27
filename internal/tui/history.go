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
// text they move by word, as ever, unless the last key was one of them too:
// a session with a message half written is then only passed (histKey).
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
	m.histKey = true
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
	// Work that goes on after its key has an id and is busy until it ends, so
	// ^Z pressed meanwhile is about it and not the change before. That sets
	// wanted: it is taken back as soon as it is done.
	id           int
	busy, wanted bool
	bin          string // the bin entry it would bring back (its Dir), "" for none
}

// undoSettle: a change that failed leaves the undo list by itself, so for this
// long after it ^Z only says what it would undo now.
var undoSettle = time.Second

// beginUndoable notes work a key started and that ^Z can take back; doing is
// what it is doing ("shrinking ..."). Its id is for finishUndoable or
// failUndoable, one of which must follow.
func (m *model) beginUndoable(doing string) int {
	m.didUndoable(doing, nil)
	u := &m.undos[len(m.undos)-1]
	u.busy = true
	return u.id
}

// finishUndoable: the work is done and undo takes it back, now if ^Z was
// pressed meanwhile. undone says so; else the caller says what was done.
func (m *model) finishUndoable(id int, what string, undo func(m *model) tea.Cmd) (cmd tea.Cmd, undone bool) {
	i := slices.IndexFunc(m.undos, func(u undoStep) bool { return u.id == id })
	if i < 0 {
		return nil, false
	}
	step := m.undos[i]
	m.undos = slices.Clone(m.undos)
	m.undos[i] = undoStep{what: what, at: time.Now(), undo: undo, id: id, bin: step.bin}
	if step.wanted {
		return m.takeBack(i), true
	}
	return nil, false
}

// failUndoable: the work came to nothing, so there is nothing to take back.
// It reports whether ^Z was pressed meanwhile.
func (m *model) failUndoable(id int) (wanted bool) {
	if id == 0 { // nothing was begun
		return false
	}
	m.undos = slices.DeleteFunc(slices.Clone(m.undos), func(u undoStep) bool {
		if u.id == id {
			wanted = u.wanted
		}
		return u.id == id
	})
	m.undoMoved = time.Now()
	return wanted
}

// didUndoable notes a change that ^Z can take back.
func (m *model) didUndoable(what string, undo func(m *model) tea.Cmd) {
	m.undoID++
	m.undos = append(slices.Clone(m.undos), undoStep{id: m.undoID, what: what, at: time.Now(), undo: undo})
	if n := len(m.undos); n > undoMax {
		m.undos = m.undos[n-undoMax:]
	}
}

// expireUndos drops the changes older than undoWindow. Only the live tick
// does, so ^Z never means something else than what the screen says.
func (m *model) expireUndos(now time.Time) {
	i := 0
	for i < len(m.undos) && !m.undos[i].busy && now.Sub(m.undos[i].at) > undoWindow {
		if _, restoring := m.restoring[m.undos[i].bin]; restoring {
			break
		}
		i++
	}
	m.undos = m.undos[i:]
}

// undoNext is the step ^Z is about now, -1 for none: the latest, less those it
// has already been pressed for.
func (m model) undoNext() int {
	for i := len(m.undos) - 1; i >= 0; i-- {
		if !m.undos[i].wanted {
			return i
		}
	}
	return -1
}

// A browser's ^Z must refer to the same change, even when two actions
// have identical labels. A busy change keeps its ID until it settles.
func (m model) undoTarget() int {
	if i := m.undoNext(); i >= 0 {
		return m.undos[i].id
	}
	return 0
}

// undoHint is what ^Z would do now, for the header; "" when nothing.
func (m model) undoHint() string {
	if i := m.undoNext(); i >= 0 {
		return undoText(m.undos[i].what)
	}
	return ""
}

func undoText(what string) string { return "undo: " + transcript.Truncate(what, 32) }

// Undo the one change. Restoring the old list would also undo edits made
// in a different window since this key was pressed.
func (m *model) pinsChanged(undo pinEdit, what, where string) {
	var apply func(*model) tea.Cmd
	apply = func(m *model) tea.Cmd {
		_, changed, err := m.editPins(undo)
		if err != nil {
			m.didUndoable(what, apply)
		} else if changed {
			m.note("undid: " + what)
		} else {
			m.undoMoved = time.Now()
		}
		return nil
	}
	m.didUndoable(what, apply)
	m.note(what + where + " · ^Z undo")
}

// undoKey (^Z) takes back the last change that can be, the one undoHint
// names; pressed again, the one before it.
func (m *model) undoKey() tea.Cmd {
	stats.Record("tui.undo", stats.Key)
	i := m.undoNext()
	if i < 0 {
		m.note("nothing to undo")
		return nil
	}
	u := m.undos[i]
	if time.Since(m.undoMoved) < undoSettle {
		m.note("^Z now undoes: " + u.what)
		return nil
	}
	m.undos = slices.Clone(m.undos)
	if u.busy {
		m.undos[i].wanted = true
		m.note("still " + u.what + "; undoing it as soon as that's done")
		return nil
	}
	return m.takeBack(i)
}

// A bin restore can still be refused by a newly opened session or a file
// in the way. Keep that undo until the matching restore succeeds.
func (m *model) takeBack(i int) tea.Cmd {
	u := m.undos[i]
	if u.bin == "" {
		m.undos = slices.Delete(m.undos, i, i+1)
	}
	return u.undo(m)
}

// broughtBack forgets only the entry restored. A restore from the popup
// changes what ^Z means without an undo key, so offer the next step first.
func (m *model) broughtBack(dir string, viaUndo bool) {
	n := len(m.undos)
	m.undos = slices.DeleteFunc(slices.Clone(m.undos), func(u undoStep) bool { return u.bin == dir })
	if !viaUndo && len(m.undos) != n {
		m.undoMoved = time.Now()
	}
}
