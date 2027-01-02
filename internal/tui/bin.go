package tui

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Deleting a conversation (^X D) moves it to the bin (transcript/bin.go) at
// once, and shrinking one (^X X) leaves its original there; ^Z, or the bin
// popup (^T Z, binpopup.go) or ccs bin later, brings either back.

// deleteConversation moves conv to the bin and takes it off the list. The
// cursor stays where it was, on the next session.
func (m *model) deleteConversation(conv transcript.Conversation) {
	id, name := conv.SessionID, transcript.Truncate(transcript.GetTopic(conv), 40)
	if _, starting := m.starting[id]; starting || m.isLive(id) {
		m.errorMsg = "Not deleted: it's open in claude. Close it first (^X K)"
		return
	}
	if m.shrinking[id] {
		m.errorMsg = "Not deleted: it's still being shrunk"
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
	m.items = slices.DeleteFunc(slices.Clone(m.items), is)
	m.cursor = max(min(m.cursor, len(m.filtered)-1), 0)

	what := fmt.Sprintf("deleted %q", name)
	m.didUndoable(what, func(m *model) tea.Cmd { return m.startRestore(e, true) })
	m.undos[len(m.undos)-1].bin = e.Dir
	m.note(fmt.Sprintf("%s · ^Z undo · in the bin (^T Z) for %d days", what, state.BinDays()))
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

// shrunkMsg is what came of shrinking a conversation.
type shrunkMsg struct {
	conv  transcript.Conversation // as it was
	entry transcript.BinEntry
	err   error
	undo  int // beginUndoable's id
}

var errOpenInClaude = errors.New("it's open in claude. Close it first (^X K)")

// shrinkCmd shrinks conv's transcript off the UI goroutine, since a big one
// takes seconds to read. Refused while it is open: what claude wrote meanwhile
// would be lost.
func (m *model) shrinkCmd(conv transcript.Conversation) tea.Cmd {
	id := conv.SessionID
	if m.shrinking[id] {
		m.note("still shrinking it")
		return nil
	}
	if _, starting := m.starting[id]; starting || m.isLive(id) {
		m.errorMsg = fmt.Sprintf("Not shrunk: %v", errOpenInClaude)
		return nil
	}
	m.shrinking = maps.Clone(m.shrinking)
	if m.shrinking == nil {
		m.shrinking = map[string]bool{}
	}
	m.shrinking[id] = true
	doing := fmt.Sprintf("shrinking %q", transcript.Truncate(transcript.GetTopic(conv), 40))
	m.note(doing + "…")
	undo := m.beginUndoable(doing)
	return func() tea.Msg {
		e, err := transcript.ShrinkConversation(conv, time.Now, sessions.CheckTranscriptClosed)
		if err == nil {
			transcript.SweepBin(time.Now()) // the originals' size limit
		}
		return shrunkMsg{conv, e, err, undo}
	}
}

// applyShrunk shows a conversation's new size and lets ^Z put the original
// back.
func (m *model) applyShrunk(msg shrunkMsg) tea.Cmd {
	id, name := msg.conv.SessionID, transcript.Truncate(transcript.GetTopic(msg.conv), 40)
	m.shrinking = maps.Clone(m.shrinking)
	delete(m.shrinking, id)
	state.LogActivity("shrink %s: %v", id, state.ErrOrOK(msg.err))
	if msg.err != nil {
		m.failUndoable(msg.undo)
		if errors.Is(msg.err, transcript.ErrNothingToShrink) {
			m.note(fmt.Sprintf("%q is as small as it gets", name))
		} else {
			m.errorMsg = fmt.Sprintf("Not shrunk: %q: %v", name, msg.err)
		}
		return nil
	}
	m.rewritten(id, msg.conv.FilePath, msg.entry.Shrunk.Size)
	what := fmt.Sprintf("shrunk %q", name)
	// An early ^Z can launch the restore inside finishUndoable.
	if i := slices.IndexFunc(m.undos, func(u undoStep) bool { return u.id == msg.undo }); i >= 0 {
		m.undos = slices.Clone(m.undos)
		m.undos[i].bin = msg.entry.Dir
	}
	if cmd, undone := m.finishUndoable(msg.undo, what, func(m *model) tea.Cmd { return m.startRestore(msg.entry, true) }); undone {
		return cmd
	}
	m.note(fmt.Sprintf("%s: %s → %s · ^Z undo · the original is in the bin (^T Z) for %d days", what,
		transcript.FormatBytes(msg.entry.Size), transcript.FormatBytes(msg.entry.Shrunk.Size), int(transcript.OriginalKeep.Hours()/24)))
	return nil
}

// rewritten marks a conversation whose file was replaced: its parse state (read
// position) no longer fits, so the next read is a whole one, off the UI
// goroutine.
func (m *model) rewritten(id, path string, size int64) {
	m.dropParsed(path)
	m.items = slices.Clone(m.items) // a live worker may still read the previous slice
	for _, items := range [][]listItem{m.items, m.filtered} {
		for i := range items {
			if c := &items[i].conv; c.SessionID == id {
				c.Size, c.TailApplied, c.ReadAt = size, true, time.Time{}
			}
		}
	}
}

// restoredMsg is a conversation back from the bin, read again.
type restoredMsg struct {
	entry transcript.BinEntry
	conv  *transcript.Conversation
	err   error
}

// bringBack brings e back from the bin: ^Z, or Enter in the bin popup. An
// original is refused while its conversation is open: claude would go on
// writing to the file it replaces.
func (m *model) bringBack(e transcript.BinEntry) tea.Cmd {
	return m.startRestore(e, false)
}

func (m *model) startRestore(e transcript.BinEntry, viaUndo bool) tea.Cmd {
	if _, ok := m.restoring[e.Dir]; ok {
		m.note("still bringing it back")
		return nil
	}
	if _, starting := m.starting[e.SessionID]; e.Shrunk != nil && (starting || m.isLive(e.SessionID)) {
		m.errorMsg = fmt.Sprintf("Original not put back: %v", errOpenInClaude)
		return nil
	}
	m.restoring = maps.Clone(m.restoring)
	if m.restoring == nil {
		m.restoring = map[string]bool{}
	}
	m.restoring[e.Dir] = viaUndo
	return restoreCmd(e)
}

// restoreCmd brings e back from the bin, off the UI goroutine: a big
// transcript takes a while to read.
func restoreCmd(e transcript.BinEntry) tea.Cmd {
	return func() tea.Msg {
		if err := e.Restore(sessions.CheckTranscriptClosed); err != nil {
			return restoredMsg{entry: e, err: err}
		}
		if e.Shrunk != nil { // still in the list
			return restoredMsg{entry: e}
		}
		conv, _ := transcript.ParseConversationFile(e.Parts[0].From, time.Time{}, 0)
		return restoredMsg{entry: e, conv: conv}
	}
}

// applyRestored puts a conversation back from the bin into the list and
// selects it.
func (m *model) applyRestored(msg restoredMsg) tea.Cmd {
	e := msg.entry
	viaUndo := m.restoring[e.Dir]
	m.restoring = maps.Clone(m.restoring)
	delete(m.restoring, e.Dir)
	state.LogActivity("restore %s from the bin: %v", e.SessionID, state.ErrOrOK(msg.err))
	if msg.err != nil {
		if errors.Is(msg.err, transcript.ErrNotInBin) {
			m.broughtBack(e.Dir, false)
		}
		m.errorMsg = fmt.Sprintf("Couldn't bring back %q: %v", transcript.Truncate(e.Topic, 40), msg.err)
		return nil
	}
	m.broughtBack(e.Dir, viaUndo)
	if e.Shrunk != nil {
		m.rewritten(e.SessionID, e.Parts[0].From, e.Size)
		m.note(fmt.Sprintf("%q has its original back, %s", transcript.Truncate(e.Topic, 40), transcript.FormatBytes(e.Size)))
		return nil
	}
	m.note(fmt.Sprintf("%q is back from the bin", transcript.Truncate(e.Topic, 40)))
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
