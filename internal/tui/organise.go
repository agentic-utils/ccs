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

// togglePin (^X P) pins the selected session at the bottom of the pinned
// ones, or unpins it.
func (m *model) togglePin() {
	if m.marks == nil || len(m.filtered) == 0 {
		return
	}
	c := m.filtered[m.cursor].conv
	id := c.SessionID
	before := slices.Clone(m.marks.Pinned)
	what, where := "pinned it", ", "+m.pinnedPlace()
	if i := m.pinIndex(id); i >= 0 {
		m.marks.Pinned = slices.Delete(m.marks.Pinned, i, i+1)
		what, where = "unpinned it", ""
	} else if id == m.orchID {
		m.note("the orchestrator always comes first: nothing to pin")
		return
	} else {
		m.marks.Pinned = append(m.marks.Pinned, id)
	}
	m.marks.save()
	m.sortList()
	m.pinsChanged(before, what, where)
}

// pinnedPlace is where the pinned section is in this list.
func (m model) pinnedPlace() string {
	if _, ok := m.itemAt(m.orchID); ok && m.orchID != "" {
		return "in the pinned section below the orchestrator's tree"
	}
	return "at the top of the list"
}

// pinHelp is ? help's line for pinning the selected session.
func (m model) pinHelp() string {
	return "pin it: it stays " + m.pinnedPlace() + ", out from under the session it's nested under"
}

// movePin (Alt+↑/↓) moves the selected pinned session up or down among the
// pinned ones.
func (m *model) movePin(by int) {
	if len(m.filtered) == 0 {
		return
	}
	c := m.filtered[m.cursor].conv
	i := m.pinIndex(c.SessionID)
	if j := i + by; i < 0 || j < 0 || j >= len(m.marks.Pinned) {
		return
	}
	before := slices.Clone(m.marks.Pinned)
	p := m.marks.Pinned
	p[i], p[i+by] = p[i+by], p[i]
	m.marks.save()
	m.sortList()
	m.pinsChanged(before, map[int]string{-1: "moved it up", 1: "moved it down"}[by], "")
}
