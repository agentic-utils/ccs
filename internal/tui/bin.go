package tui

import (
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Deleting a conversation (^X D) moves it to the bin (transcript/bin.go) at
// once; ^Z, or ccs bin later, brings it back.

// deleteConversation moves conv to the bin and takes it off the list. The
// cursor stays where it was, on the next session.
func (m *model) deleteConversation(conv transcript.Conversation) {
	id, name := conv.SessionID, transcript.Truncate(transcript.GetTopic(conv), 40)
	if _, starting := m.starting[id]; starting || m.isLive(id) {
		m.errorMsg = "Not deleted: it's open in claude. Close it first (^X K)"
		return
	}
	e, err := transcript.BinConversation(conv, time.Now())
	if err != nil {
		m.errorMsg = fmt.Sprintf("Not deleted: %v", err)
		return
	}
	state.LogActivity("deleted %s: moved to the bin, %s", id, e.Dir)
	m.dropParsed(conv.FilePath)
	is := func(it listItem) bool { return it.conv.SessionID == id }
	// Out of the list, unless a fold has taken it out already.
	if i := slices.IndexFunc(m.filtered, is); i >= 0 {
		m.filtered = append(m.filtered[:i], m.filtered[i+1:]...)
		if i < m.cursor {
			m.cursor--
		}
	}
	m.items = slices.DeleteFunc(m.items, is)
	m.cursor = max(min(m.cursor, len(m.filtered)-1), 0)

	what := fmt.Sprintf("deleted %q", name)
	m.didUndoable(what, func(m *model) tea.Cmd { return restoreCmd(e) })
	m.note(fmt.Sprintf("%s · ^Z undo · in the bin for %d days (ccs bin)", what, state.BinDays()))
}

// dropParsed forgets a transcript ccs has just moved or rewritten, and any
// scan under way that may have read it before.
func (m *model) dropParsed(path string) {
	m.gen++
	m.listGen++
	transcript.ParseCacheMu.Lock()
	delete(transcript.ParseCache, path)
	transcript.ParseCacheMu.Unlock()
}

// restoredMsg is a conversation back from the bin, read again.
type restoredMsg struct {
	entry transcript.BinEntry
	conv  *transcript.Conversation
	err   error
}

// restoreCmd brings e back from the bin, off the UI goroutine: a big
// transcript takes a while to read.
func restoreCmd(e transcript.BinEntry) tea.Cmd {
	return func() tea.Msg {
		if err := e.Restore(); err != nil {
			return restoredMsg{entry: e, err: err}
		}
		conv, _ := transcript.ParseConversationFile(e.Parts[0].From, time.Time{}, 0)
		return restoredMsg{entry: e, conv: conv}
	}
}

// applyRestored puts a conversation back from the bin into the list and
// selects it.
func (m *model) applyRestored(msg restoredMsg) tea.Cmd {
	e := msg.entry
	state.LogActivity("restore %s from the bin: %v", e.SessionID, state.ErrOrOK(msg.err))
	if msg.err != nil {
		m.errorMsg = fmt.Sprintf("Couldn't bring back %q: %v", transcript.Truncate(e.Topic, 40), msg.err)
		return nil
	}
	m.note(fmt.Sprintf("undid: %q is back from the bin", transcript.Truncate(e.Topic, 40)))
	m.gen++ // a scan under way may have looked before it was back
	if msg.conv == nil {
		return m.startRefresh(true)
	}
	if _, ok := m.itemAt(e.SessionID); !ok {
		m.items = append(slices.Clone(m.items), buildItems([]transcript.Conversation{*msg.conv})...)
		m.listGen++
		m.updateFilter()
	}
	m.selectSession(e.SessionID)
	return nil
}

// binSwept is when this process last swept the bin (unix seconds).
var binSwept atomic.Int64

// sweepBin empties the bin of what it has kept long enough, at most hourly.
// From the background scan, off the UI goroutine.
func sweepBin(now time.Time) {
	if last := binSwept.Load(); now.Unix()-last >= 3600 && binSwept.CompareAndSwap(last, now.Unix()) {
		transcript.SweepBin(now)
	}
}
