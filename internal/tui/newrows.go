package tui

import (
	"os"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Running Claude Code sessions nobody has written to yet. A scan lists
// conversations, and these have none (often not even a transcript), so each
// gets a row from the live tick, made from its session file: its name, its
// folder and when it started. The row has the session's own id, so Enter,
// the message box, its state and its place in a tree work as for any other.
// Once it has a message, the tick hands over the conversation itself.

// newRowMax is the largest transcript the live tick parses to see whether a
// session not listed yet has a message; a bigger one waits for the scan.
const newRowMax = 8 << 20

// newRowNote is the grey note for what a session with no message can't do.
const newRowNote = "It has no message yet, so there is no conversation to fork, rename, shrink or delete"

func isNewRow(c transcript.Conversation) bool { return c.Unwritten }

// newRowConv is running session id as a list row. It has no last message, so
// it is never unread and shows no age.
func newRowConv(id string, s sessions.LiveSession) transcript.Conversation {
	c := transcript.Conversation{SessionID: id, Title: s.Stat.Name, IsCustomTitle: s.Stat.Name != "", Cwd: s.Stat.Cwd, Unwritten: true}
	if t, err := time.Parse(time.ANSIC, strings.Join(strings.Fields(s.Start), " ")); err == nil {
		c.FirstTimestamp = t.UTC().Format(time.RFC3339Nano)
	}
	return c
}

// newRowsFor is a row for each of ids, running sessions the list lacks: the
// conversation when it has a message by now, else newRowConv's. Codex and agy
// sessions are left to the scan, and a claude -p run is no session of yours.
func newRowsFor(ids []string, scan map[string]sessions.LiveSession) []transcript.Conversation {
	var rows []transcript.Conversation
	for _, id := range ids {
		s := scan[id]
		if s.Codex || s.Agy || s.Entrypoint == "sdk-cli" {
			continue
		}
		if path := transcript.TranscriptPath(id); path != "" {
			if info, err := os.Stat(path); err != nil || info.Size() > newRowMax {
				continue
			}
			if convs := transcript.GetConversationsFor([]string{id}); len(convs) > 0 {
				rows = append(rows, convs...)
				continue
			}
		}
		rows = append(rows, newRowConv(id, s))
	}
	slices.SortFunc(rows, func(a, b transcript.Conversation) int { return strings.Compare(a.SessionID, b.SessionID) })
	return rows
}

// applyNewRows brings the rows of sessions with no message in m.items up to
// rows, keeping the selection and its scroll.
func (m *model) applyNewRows(rows []transcript.Conversation) {
	listed := make(map[string]bool, len(m.items))
	var had []listItem
	items := make([]listItem, 0, len(m.items)+len(rows))
	for _, it := range m.items {
		if isNewRow(it.conv) {
			had = append(had, it)
			continue
		}
		listed[it.conv.SessionID] = true
		items = append(items, it)
	}
	rows = slices.DeleteFunc(slices.Clone(rows), func(c transcript.Conversation) bool { return listed[c.SessionID] })
	if slices.EqualFunc(had, rows, func(it listItem, c transcript.Conversation) bool {
		return isNewRow(c) && it.conv.SessionID == c.SessionID && it.conv.Title == c.Title && it.conv.Cwd == c.Cwd
	}) {
		return
	}
	m.listGen++
	selected, scroll := m.selectedSession(), m.previewScroll
	m.items = append(items, buildItems(rows)...)
	m.launchResN = -1      // nest the new rows
	m.lastFilterQuery = "" // match them all again
	m.updateFilter()
	if i := m.cursorOf(selected); i >= 0 {
		m.cursor = i
		m.previewScroll = min(scroll, m.maxPreviewScroll())
	}
}

// refuseNewRow: the selected session has no message yet, so there is no
// conversation to act on; says so with a grey note.
func (m *model) refuseNewRow() bool {
	if len(m.filtered) == 0 || !isNewRow(m.filtered[m.cursor].conv) {
		return false
	}
	m.note(newRowNote)
	return true
}
