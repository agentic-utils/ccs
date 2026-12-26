package tui

import (
	"encoding/json"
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

// loadMarks reads them; with no file, everything so far counts as seen.
func loadMarks() *sessionMarks {
	s := &sessionMarks{}
	state.ReadRecord(state.MarksPath, s) // unreadable: save then leaves the file alone
	if s.Since.IsZero() {
		s.Since = time.Now()
		s.save()
	}
	if s.Seen == nil {
		s.Seen = map[string]time.Time{}
	}
	for id, t := range s.Seen { // older than any session the list shows
		if time.Since(t) > 365*24*time.Hour {
			delete(s.Seen, id)
		}
	}
	return s
}

// save writes them atomically. A failure only means a session may show as
// done again after a restart, so it's only logged.
func (s *sessionMarks) save() {
	data, _ := json.Marshal(s)
	state.ReplaceRecord(state.MarksPath, data, &sessionMarks{})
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
		m.marks.Seen[id] = time.Now()
		m.marks.save()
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
	before, from := slices.Clone(m.marks.Pinned), m.drawnParent()
	i := m.pinIndex(id)
	switch {
	case i >= 0:
		m.marks.Pinned = slices.Delete(m.marks.Pinned, i, i+1)
	case id == m.orchID:
		m.note("the orchestrator always comes first: nothing to pin")
		return
	default:
		m.marks.Pinned = append(m.marks.Pinned, id)
	}
	m.marks.save()
	m.sortList()
	m.stayOn(id)
	if i >= 0 {
		where := ", back in its usual place"
		if p := m.drawnParent(); p != "" {
			where += " under " + p
		}
		m.pinsChanged(before, "unpinned it", where)
		return
	}
	m.pinsChanged(before, "pinned it", ", "+m.pinnedPlace(from))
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
		return "ahead of its neighbours under " + from + "; once closed it still folds away"
	}
	it := m.filtered[m.cursor]
	switch {
	case it.fold != nil && it.fold.id == m.filtered[p].conv.SessionID:
		return "among the first closed ones under " + from + "; it still folds away with them"
	case it.cooling:
		return "ahead of those under " + from + " that aren't pinned, until it folds away with the closed ones"
	}
	return "ahead of those under " + from + " that aren't pinned"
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
// swaps with to move by (-1 up, 1 down), -1 for none: the next pin that way,
// or, under the orchestrator, the next one drawn among the same siblings,
// since one elsewhere in the tree would move nothing on screen.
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
		if p < 0 { // the pinned section, or a search
			return j
		}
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
		if where := m.pinsWhere(); where != "" {
			m.note("no pinned session " + map[int]string{-1: "above", 1: "below"}[by] + " it" + where)
		}
		return
	}
	before := slices.Clone(m.marks.Pinned)
	p := m.marks.Pinned
	p[i], p[j] = p[j], p[i]
	m.marks.save()
	m.sortList()
	m.stayOn(id)
	m.pinsChanged(before, map[int]string{-1: "moved it up", 1: "moved it down"}[by], "")
}
