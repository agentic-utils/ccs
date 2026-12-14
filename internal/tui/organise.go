package tui

import (
	"fmt"
	"strings"

	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// sessionMarks is what ccs remembers about sessions between runs: when each
// was last looked at, so a session that finished since shows as done, and
// which are pinned, in order.
type sessionMarks struct {
	Since  time.Time            `json:"since"` // first run: nothing that finished before it is done
	Seen   map[string]time.Time `json:"seen,omitempty"`
	Pinned []string             `json:"pinned,omitempty"`
	// Snoozed sessions sit in the snoozed section until a time; settled ones
	// until their last message changes (kept here as it was). Either comes
	// back early when it waits on a menu or prompt.
	Snoozed map[string]time.Time `json:"snoozed,omitempty"`
	Settled map[string]string    `json:"settled,omitempty"`
}

// loadMarks reads them; with no file, everything so far counts as seen.
func loadMarks() *sessionMarks {
	s := &sessionMarks{}
	if b, err := os.ReadFile(state.MarksPath); err == nil {
		json.Unmarshal(b, s)
	}
	if s.Since.IsZero() {
		s.Since = time.Now()
		s.save()
	}
	if s.Seen == nil {
		s.Seen = map[string]time.Time{}
	}
	if s.Snoozed == nil {
		s.Snoozed = map[string]time.Time{}
	}
	if s.Settled == nil {
		s.Settled = map[string]string{}
	}
	for id, t := range s.Snoozed { // woken while ccs wasn't running
		if time.Now().After(t) {
			delete(s.Snoozed, id)
		}
	}
	for id, t := range s.Seen { // older than any session the list shows
		if time.Since(t) > 365*24*time.Hour {
			delete(s.Seen, id)
		}
	}
	return s
}

// save writes them atomically. A failure only means a session may show as
// done again after a restart, so it isn't reported.
func (s *sessionMarks) save() {
	data, _ := json.Marshal(s)
	if os.MkdirAll(filepath.Dir(state.MarksPath), 0o700) != nil {
		return
	}
	tmp := state.MarksPath + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		os.Rename(tmp, state.MarksPath)
	}
}

// unseen: c's last message came after you last looked at it in ccs (or
// after ccs first ran, for one never looked at).
func (m model) unseen(c transcript.Conversation) bool {
	if m.marks == nil {
		return false
	}
	last, err := time.Parse(time.RFC3339, c.LastTimestamp)
	if err != nil {
		return false
	}
	seen := m.marks.Since
	if t := m.marks.Seen[c.SessionID]; t.After(seen) {
		seen = t
	}
	return last.After(seen)
}

// noteSeen notes the selected done session as being looked at while you can
// see it (ccs has the terminal's focus and its preview is drawn), and marks
// it seen once the selection moves off it. Its circle stops showing it
// unread at once, but its place in the list waits for the move.
func (m *model) noteSeen() {
	sel := ""
	if len(m.filtered) > 0 {
		sel = m.filtered[m.cursor].conv.SessionID
	}
	if m.viewing != "" && m.viewing != sel {
		m.markSeen(m.viewing)
		m.viewing = ""
	}
	if m.marks == nil || m.blurred || sel == "" || !m.previewSettled() {
		return
	}
	if c := m.filtered[m.cursor].conv; m.liveGroup(c) == 2 && m.unseen(c) { // only once done: a busy one would write on every reply
		m.viewing = sel
	}
}

// markSeen records that you've looked at session id now.
func (m *model) markSeen(id string) {
	if m.marks != nil {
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
	m.rememberMarks()
	what := "pinned "
	if i := m.pinIndex(id); i >= 0 {
		m.marks.Pinned = slices.Delete(m.marks.Pinned, i, i+1)
		what = "unpinned "
	} else {
		m.marks.Pinned = append(m.marks.Pinned, id)
	}
	m.marks.save()
	m.sortList()
	m.changedMarks(what + markTitle(c))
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
	m.rememberMarks()
	p := m.marks.Pinned
	p[i], p[i+by] = p[i+by], p[i]
	m.marks.save()
	m.sortList()
	m.changedMarks(map[int]string{-1: "moved up ", 1: "moved down "}[by] + markTitle(c))
}

// Put-away states (putAway), each a section at the bottom of the list.
const (
	awake = iota
	settled
	snoozed
)

// putAway is whether c is settled or snoozed now. A session waiting on a
// menu or prompt is always awake: a question is never put away.
func (m *model) putAway(c transcript.Conversation) int {
	if m.marks == nil || m.live[c.SessionID] && m.waitSignal(c) == waitPrompt {
		return awake
	}
	if t, ok := m.marks.Snoozed[c.SessionID]; ok && time.Now().Before(t) {
		return snoozed
	}
	if last, ok := m.marks.Settled[c.SessionID]; ok && last == c.LastTimestamp {
		return settled
	}
	return awake
}

// snoozeChoice is one line of the ^X Z picker: a time to snooze until, or
// settle (zero until).
type snoozeChoice struct {
	label string
	until time.Time
}

// snoozeChoices are the ^X Z picker's lines, from now.
func snoozeChoices(now time.Time) []snoozeChoice {
	morning := time.Date(now.Year(), now.Month(), now.Day()+1, 9, 0, 0, 0, now.Location())
	return []snoozeChoice{
		{"until it does something (settle)", time.Time{}},
		{"for an hour", now.Add(time.Hour)},
		{"for 4 hours", now.Add(4 * time.Hour)},
		{"until tomorrow " + morning.Format("Mon 15:04"), morning},
	}
}

// snoozeFeatures count each snoozeChoices entry, in its order.
var snoozeFeatures = []stats.Feature{"tui.snooze_settle", "tui.snooze_1h", "tui.snooze_4h", "tui.snooze_tomorrow"}

func recordSnooze(i int) {
	if i >= 0 && i < len(snoozeFeatures) {
		stats.Record(snoozeFeatures[i], stats.Key)
	}
}

// putAwayNow settles or snoozes the selected session as chosen in the picker.
func (m *model) putAwayNow(choice snoozeChoice) {
	if m.marks == nil || len(m.filtered) == 0 {
		return
	}
	c := m.filtered[m.cursor].conv
	m.rememberMarks()
	what := "settled "
	if choice.until.IsZero() {
		m.marks.Settled[c.SessionID] = c.LastTimestamp
	} else {
		m.marks.Snoozed[c.SessionID] = choice.until
		what = "snoozed "
	}
	m.marks.save()
	m.sortList()
	m.changedMarks(what + markTitle(c))
}

// wake brings a settled or snoozed session back.
func (m *model) wake(id string) {
	delete(m.marks.Snoozed, id)
	delete(m.marks.Settled, id)
	m.marks.save()
	m.sortList()
}

// snoozePopup is the ^X Z picker.
func (m model) snoozePopup() string {
	var b strings.Builder
	b.WriteString("\033[1mPut it away\033[0m\n\n")
	for i, c := range snoozeChoices(time.Now()) {
		row := fmt.Sprintf("%d %s", i+1, c.label)
		if i == m.snoozeCursor {
			row = "\033[1m› " + row + "\033[0m"
		} else {
			row = "  " + row
		}
		b.WriteString(row + "\n")
	}
	b.WriteString("\n\033[90mback early if it waits on you\033[0m\n")
	b.WriteString("\n\033[90m" + hints("↑↓", "move", keyEnter, "put away", "1-4", "pick", "^X Z/"+keyEsc, "close") + "\033[0m")
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("39")).
		Padding(1, 3).
		Render(b.String())
}

// snoozeKey handles a key while the ^X Z picker is open.
func (m model) snoozeKey(k string) (tea.Model, tea.Cmd) {
	choices := snoozeChoices(time.Now())
	switch k {
	case "esc", "^x z":
		m.snoozeOpen = false
	case "ctrl+c":
		m.quitting = true
		return m, tea.Quit
	case "up", "ctrl+p":
		m.snoozeCursor = max(m.snoozeCursor-1, 0)
	case "down", "ctrl+n":
		m.snoozeCursor = min(m.snoozeCursor+1, len(choices)-1)
	case "enter":
		m.snoozeOpen = false
		recordSnooze(m.snoozeCursor)
		m.putAwayNow(choices[m.snoozeCursor])
	default:
		if len(k) == 1 && k[0] >= '1' && int(k[0]-'1') < len(choices) {
			m.snoozeOpen = false
			recordSnooze(int(k[0] - '1'))
			m.putAwayNow(choices[k[0]-'1'])
		}
	}
	return m, nil
}
