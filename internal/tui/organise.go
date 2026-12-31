package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// sessionMarks is what ccs remembers about sessions between runs: when each
// was last looked at, so a session that finished since shows as done, and
// which are pinned, in order.
type sessionMarks struct {
	Since  time.Time            `json:"since"` // first run: nothing that finished before it is done
	Seen   map[string]time.Time `json:"seen,omitempty"`
	Pinned []string             `json:"pinned,omitempty"`
	// An older ccs also kept "snoozed" and "settled" here; they're ignored
	// on load and gone on the next save.
}

// loadMarks reads them. When two windows start together only the first
// one sets the boundary between old and new sessions.
func loadMarks() *sessionMarks {
	s := &sessionMarks{}
	err := state.ReadRecord(state.MarksPath, s)
	if s.Since.IsZero() {
		s.Since = time.Now()
		if !state.Unreadable(err) {
			if _, err := s.edit(func(*sessionMarks) bool { return false }); err != nil {
				state.LogActivity("initial session marks: %v", err)
			}
		}
	}
	s.trimSeen()
	return s
}

func (s *sessionMarks) trimSeen() {
	if s.Seen == nil {
		s.Seen = map[string]time.Time{}
	}
	for id, t := range s.Seen {
		if time.Since(t) > 365*24*time.Hour {
			delete(s.Seen, id)
		}
	}
}

// edit re-reads under the record lock. Only the requested change belongs
// to this window. In particular a read marker must never replace pins.
func (s *sessionMarks) edit(change func(*sessionMarks) bool) (bool, error) {
	path := state.MarksPath
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return false, err
	}
	unlock, err := state.LockRecord(path + ".lock")
	if err != nil {
		return false, err
	}
	defer unlock()
	var fresh sessionMarks
	if err := state.ReadRecord(path, &fresh); state.Unreadable(err) {
		return false, err
	}
	first := fresh.Since.IsZero()
	if first {
		fresh.Since = s.Since
		if fresh.Since.IsZero() {
			fresh.Since = time.Now()
		}
	}
	fresh.trimSeen()
	changed := change(&fresh)
	if changed || first {
		if err := fresh.save(); err != nil {
			return false, err
		}
	}
	*s = fresh
	return changed, nil
}

// save writes the compact format while edit holds the lock.
func (s *sessionMarks) save() error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return state.ReplaceRecord(state.MarksPath, data, &sessionMarks{})
}

// unseen: c's last message came after you last looked at it in ccs (or
// after ccs first ran, for one never looked at).
func (m model) unseen(c transcript.Conversation) bool {
	return unseenIn(m.marks, c)
}

// unseenIn is unseen against marks, for callers holding a *model (a model
// is too big to copy per session in a sort).
func unseenIn(marks *sessionMarks, c transcript.Conversation) bool {
	if marks == nil {
		return false
	}
	last, err := time.Parse(time.RFC3339, c.LastTimestamp)
	if err != nil {
		return false
	}
	seen := marks.Since
	if t := marks.Seen[c.SessionID]; t.After(seen) {
		seen = t
	}
	return last.After(seen)
}

// noteSeen notes the selected done session as being looked at while you can
// see it (ccs has the terminal's focus and its preview is drawn), and marks
// it seen once the selection moves off it. Its circle stops showing it
// unread at once, but its place in the list waits for the move. folds says
// the one just marked read stopped within closedCooldown, so a sort would now
// put it behind its closed line (stillCooling).
func (m *model) noteSeen() (folds bool) {
	sel := ""
	if len(m.filtered) > 0 {
		sel = m.filtered[m.cursor].conv.SessionID
	}
	if m.viewing != "" && m.viewing != sel {
		m.markSeen(m.viewing)
		sel = m.selectedSession()
		folds = slices.ContainsFunc(m.filtered, func(it listItem) bool {
			return it.conv.SessionID == m.viewing && !m.live[it.conv.SessionID] && justClosed(it.conv)
		})
		m.viewing = ""
	}
	if m.marks == nil || m.blurred || sel == "" || !m.previewSettled() {
		return folds
	}
	// Only once done: a busy one would write on every reply. A closed one
	// counts too, so reading it lets it go behind its closed line.
	c := m.filtered[m.cursor].conv
	if g := m.liveGroup(c); (g == 2 || g == 4 && !m.runningNow(c)) && m.unseen(c) {
		m.viewing = sel
	}
	return folds
}

// markSeen records that you've looked at session id now.
func (m *model) markSeen(id string) {
	if m.marks != nil && !isLaunchID(id) { // a launch row isn't a session to remember
		pins := m.marks.Pinned
		at := time.Now()
		_, err := m.marks.edit(func(s *sessionMarks) bool {
			if !at.After(s.Seen[id]) {
				return false
			}
			s.Seen[id] = at
			return true
		})
		if err != nil {
			state.LogActivity("mark session seen: %v", err)
		} else if !slices.Equal(pins, m.marks.Pinned) {
			// A navigation key can skip the usual sort. Visible neighbours
			// must still agree with the order used by the next Alt+arrow.
			m.refilterState()
			m.sortList()
		}
	}
}

// reloadPins rereads the pins when the marks file changed, from each live
// tick: ccs switch, in any process, moves a pin to the new session.
func (m *model) reloadPins() {
	if m.marks == nil {
		return
	}
	info, err := os.Stat(state.MarksPath)
	if err != nil || info.ModTime().Equal(m.marksMod) {
		return
	}
	m.marksMod = info.ModTime()
	var fresh sessionMarks
	if state.ReadRecord(state.MarksPath, &fresh) == nil {
		m.marks.Pinned = fresh.Pinned
	}
}

// pinIndex is id's place among the pinned sessions, -1 if not pinned.
func (m model) pinIndex(id string) int {
	if m.marks == nil {
		return -1
	}
	return slices.Index(m.marks.Pinned, id)
}

// togglePin (^X P) pins the selected session after the other pins, or unpins
// it. The selection stays on it: where that takes it into a closed fold (or
// past what an open one lists), the fold opens.
func (m *model) togglePin() {
	if m.marks == nil || len(m.filtered) == 0 {
		return
	}
	id := m.filtered[m.cursor].conv.SessionID
	from, i := m.drawnParent(), m.pinIndex(id)
	if i < 0 && id == m.orchID {
		m.note("the orchestrator always comes first: nothing to pin")
		return
	}
	undo, changed, _ := m.editPins(pinEdit{id: id, pin: i < 0})
	if !changed {
		return
	}
	if i >= 0 {
		where := ", back in its usual place"
		if p := m.drawnParent(); p != "" {
			where += " under " + p
		}
		m.pinsChanged(undo, "unpinned it", where)
		return
	}
	m.pinsChanged(undo, "pinned it", ", "+m.pinnedPlace(from))
}

// stayOn puts the cursor back on session id after a sort that folded it
// away, opening its folds.
func (m *model) stayOn(id string) {
	find := func() int {
		return slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
	}
	m.openFoldsOf(id, find)
	if i := find(); i >= 0 {
		m.cursor = i
	}
}

// orchListed: the orchestrator is in the list, so every session is drawn in
// its tree and there is no pinned section.
func (m model) orchListed() bool {
	_, ok := m.itemAt(m.orchID)
	return ok && m.orchID != ""
}

// drawnParent names the session the selected one is drawn under, "" for none
// (always so in a search, which is flat).
func (m model) drawnParent() string {
	p := m.parentRow(m.cursor)
	if p < 0 {
		return ""
	}
	if c := m.filtered[p].conv; c.SessionID != m.orchID {
		return foldName(c)
	}
	return "the orchestrator"
}

// pinnedPlace is where the selected session is once pinned, for the note and
// ? help; from is the session it's nested under before that.
func (m model) pinnedPlace(from string) string {
	if !m.orchListed() {
		where := "in the pinned section at the top of the list"
		if from != "" {
			where += ", out from under " + from
		}
		return where
	}
	if from == "" { // a search
		from = "the session it's nested under"
	}
	p := m.parentRow(m.cursor)
	if p < 0 {
		return "ahead of its neighbours under " + from
	}
	where := "ahead of those under " + from + " that aren't pinned"
	if it := m.filtered[m.cursor]; it.cooling || !m.running(it.conv) {
		where += ", and never folded away with the closed ones"
	}
	return where
}

// pinHelp is ? help's line for pinning the selected session.
func (m model) pinHelp() string {
	// shortcuts evaluates the label even when it omits the key.
	if m.selectedSession() == "" {
		return ""
	}
	return "pin it: it goes " + m.pinnedPlace(m.drawnParent())
}

// pinBeside is the place in Pinned of the pin the selected pinned session
// swaps with to move by (-1 up, 1 down), -1 for none. Skip pins missing
// from the list as well as those drawn under a different parent or fold.
func (m model) pinBeside(by int) int {
	if m.marks == nil || len(m.filtered) == 0 {
		return -1
	}
	i := m.pinIndex(m.filtered[m.cursor].conv.SessionID)
	if i < 0 {
		return -1
	}
	p := m.parentRow(m.cursor)
	for j := i + by; j >= 0 && j < len(m.marks.Pinned); j += by {
		k := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == m.marks.Pinned[j] })
		if k >= 0 && m.parentRow(k) == p && m.filtered[k].fold == m.filtered[m.cursor].fold {
			return j
		}
	}
	return -1
}

// pinsWhere says which pins Alt+↑/↓ moves the selected one among, when it
// isn't all of them.
func (m model) pinsWhere() string {
	if p := m.drawnParent(); p != "" {
		return " under " + p
	}
	return ""
}

// movePin (Alt+↑/↓) moves the selected pinned session up or down past the
// next pinned one (pinBeside).
func (m *model) movePin(by int) {
	if len(m.filtered) == 0 {
		return
	}
	id := m.filtered[m.cursor].conv.SessionID
	i, j := m.pinIndex(id), m.pinBeside(by)
	if i < 0 {
		return
	}
	if j < 0 {
		m.note("no pinned session " + map[int]string{-1: "above", 1: "below"}[by] + " it" + m.pinsWhere())
		return
	}
	lo, hi := min(i, j), max(i, j)
	p := m.marks.Pinned
	undo, changed, _ := m.editPins(pinEdit{id: p[lo], swap: p[hi], between: slices.Clone(p[lo+1 : hi])})
	if !changed {
		return
	}
	m.pinsChanged(undo, map[int]string{-1: "moved it up", 1: "moved it down"}[by], "")
}

// A move names the earlier and later pin as displayed, not two indexes
// into a file that may have changed. An unpin remembers its neighbours.
type pinEdit struct {
	id, swap string
	pin      bool
	restore  []string
	between  []string // untouched pins hidden between two visible neighbours
}

func (e pinEdit) apply(p []string) ([]string, pinEdit, bool) {
	i := slices.Index(p, e.id)
	switch {
	case e.swap != "":
		j := slices.Index(p, e.swap)
		if i >= 0 && j > i && slices.Equal(p[i+1:j], e.between) {
			p[i], p[j] = p[j], p[i]
			return p, pinEdit{id: e.swap, swap: e.id, between: e.between}, true
		}
	case e.pin && i < 0:
		at := len(p)
		if k := slices.Index(e.restore, e.id); k >= 0 {
			// Prefer the first surviving successor, else the nearest
			// predecessor. Never rearrange any of the other pins.
			for _, prior := range e.restore[:k] {
				if n := slices.Index(p, prior); n >= 0 {
					at = n + 1
				}
			}
			for _, next := range e.restore[k+1:] {
				if n := slices.Index(p, next); n >= 0 {
					at = n
					break
				}
			}
		}
		return slices.Insert(p, at, e.id), pinEdit{id: e.id}, true
	case !e.pin && i >= 0:
		undo := pinEdit{id: e.id, pin: true, restore: slices.Clone(p)}
		return slices.Delete(p, i, i+1), undo, true
	}
	return p, pinEdit{}, false
}

func (m *model) editPins(edit pinEdit) (pinEdit, bool, error) {
	var undo pinEdit
	changed, err := m.marks.edit(func(s *sessionMarks) bool {
		var ok bool
		s.Pinned, undo, ok = edit.apply(s.Pinned)
		return ok
	})
	if err != nil {
		state.LogActivity("change pins: %v", err)
		m.errorMsg = "Could not save pins: " + err.Error()
		return pinEdit{}, false, err
	}
	sel := m.selectedSession()
	m.refilterState()
	m.sortList()
	m.stayOn(sel)
	if !changed {
		m.note("pins changed in another window · list refreshed")
	}
	return undo, changed, nil
}
