package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Closing the selected session: ^X K, and ^X W, which hands it over to its
// parent. An idle one closes at once, and ^Z resumes it. One in the middle of
// something asks first, since that work can't be brought back.

// answerPause: a question that came up by itself takes no answer until you
// have stopped typing for this long, as what you were typing isn't one; and no
// question takes a key that is held down, or repeats within it.
var answerPause = 700 * time.Millisecond

// heldDown reports whether k, just pressed, is the last key again, too soon to
// be meant: a key held down repeats many times a second.
func (m model) heldDown(k string) bool {
	return k == m.prevKeyName && time.Since(m.lastKeyAt) < answerPause
}

// midTask is what stopping the session would cut short, "" for nothing.
func (m model) midTask(conv transcript.Conversation) string {
	id := conv.SessionID
	if _, held := m.heldPrompt[id]; held {
		return "is waiting for your answer"
	}
	switch m.chatStatus[id].Status {
	case "busy":
		return "is in the middle of a turn"
	case "waiting":
		return "is waiting for your answer"
	}
	if n := m.runningSubagents(conv); n > 0 {
		return fmt.Sprintf("has %d subagent(s) running", n)
	}
	if n := len(m.runningTasks(conv)); n > 0 {
		return fmt.Sprintf("has %d background task(s) running", n)
	}
	return ""
}

// A resume can keep the conversation ID and replace the process.
// A delayed answer belongs only to the process that was shown.
type closeSelection struct {
	process    sessions.CloseProcess
	background string
}

func (m model) closingTarget(id string) closeSelection {
	p := sessions.CloseProcess{PID: m.livePIDs[id]}
	if l := m.lastScan[id]; l.PID == p.PID {
		p.Start = l.Start
	}
	return closeSelection{process: p, background: m.bg[id].ID}
}

const closeChanged = "The session changed while you were deciding. Check it before closing."

// closeKey is ^X K on conv.
func (m *model) closeKey(conv transcript.Conversation) tea.Cmd {
	switch {
	case isCloudRow(conv):
		return m.sessionCmd(dismissCloudCmd(conv))
	case !m.stoppable(conv.SessionID):
		m.errorMsg = "^X K stops a live session in a terminal tab, or a background one; this one isn't"
		return nil
	case m.midTask(conv) != "":
		target := m.closingTarget(conv.SessionID)
		m.closeSelection = &target
		m.confirmStop, m.errorMsg = conv.SessionID, ""
		return nil
	}
	return m.startClose(conv, sessions.CloseOpts{})
}

// Only a session with a message socket can get a turn before closing.
func noFinalTurn(conv transcript.Conversation) bool {
	return conv.Kind == transcript.KindCodex || conv.Kind == transcript.KindAgy
}

func (m *model) startClose(conv transcript.Conversation, o sessions.CloseOpts) tea.Cmd {
	name := m.restartName(conv)
	if b, bg := m.bg[conv.SessionID]; bg {
		m.note("stopping " + name + "…")
		return m.sessionCmd(stopCmd(name, b, conv, m.beginUndoable("stopping "+name)))
	}
	if noFinalTurn(conv) {
		m.note("closing " + name + " · no final turn · ^Z undo")
	} else if !o.Force && !o.SkipTurn {
		m.note(fmt.Sprintf("closing %s: it first sees to its todos and hands over, 2m at most · ^Z undo", name))
	} else {
		m.note("closing " + name + "…")
	}
	o.Process = m.closingTarget(conv.SessionID).process
	return m.sessionCmd(graceCloseCmd(conv, name, o, m.beginUndoable("closing "+name)))
}

// handoverKey is ^X W on conv.
func (m *model) handoverKey(conv transcript.Conversation) tea.Cmd {
	if !m.handoverable(conv.SessionID) {
		m.errorMsg = "^X W hands a live Claude Code session or Codex session in a terminal tab over to its parent; this one isn't"
		return nil
	}
	parent, err := handoverParent(m.restartName(conv))
	if err != nil {
		m.errorMsg = err.Error()
		return nil
	}
	if m.midTask(conv) != "" {
		target := m.closingTarget(conv.SessionID)
		m.closeSelection = &target
		m.confirmHandover, m.handoverTo, m.errorMsg = conv.SessionID, parent, ""
		return nil
	}
	return m.startHandover(conv, parent)
}

func (m *model) startHandover(conv transcript.Conversation, parent string) tea.Cmd {
	name := m.restartName(conv)
	if noFinalTurn(conv) {
		m.note("ccs will hand over to " + parent + " · closing " + name + " with no final turn · ^Z undo")
	} else {
		m.note(fmt.Sprintf("asking %s to hand over to %s; it closes once it's done · ^Z undo", name, parent))
	}
	o := sessions.CloseOpts{RequireParent: true, Process: m.closingTarget(conv.SessionID).process}
	return m.sessionCmd(graceCloseCmd(conv, name, o, m.beginUndoable("handing over "+name)))
}

// closeAnswer handles a key while ^X K or ^X W asks about a session in the
// middle of something.
func (m *model) closeAnswer(k string) tea.Cmd {
	id, handover := m.confirmStop, m.confirmHandover != ""
	if handover {
		id = m.confirmHandover
	}
	k = strings.ToLower(k)
	if k != "y" && k != "n" && k != "esc" && (k != "f" || handover) {
		return nil // every other key is ignored
	}
	target := m.closeSelection
	m.confirmStop, m.confirmHandover, m.closeSelection = "", "", nil
	if k == "n" || k == "esc" {
		return nil
	}
	i, listed := m.itemAt(id)
	if !listed || handover && !m.handoverable(id) || !m.stoppable(id) { // it ended, or went, while asking
		m.errorMsg = "It isn't running any more"
		return nil
	}
	if target == nil || *target != m.closingTarget(id) {
		m.errorMsg = closeChanged
		return nil
	}
	if handover {
		return m.startHandover(m.items[i].conv, m.handoverTo)
	}
	return m.startClose(m.items[i].conv, sessions.CloseOpts{Force: k == "f"})
}

// closeQuestion is what ^X K or ^X W asks, "" when neither does.
func (m model) closeQuestion() string {
	id := m.confirmStop + m.confirmHandover
	i, ok := m.itemAt(id)
	if id == "" || !ok {
		return ""
	}
	conv := m.items[i].conv
	why := m.midTask(conv)
	if why == "" {
		why = "has just finished"
	}
	what := transcript.Truncate(m.restartName(conv), 40) + " " + why + "."
	long, short := []string{"y", "close, after a turn to wrap up", "f", "stop it now", "n/" + keyEsc, "keep it"}, []string{"y", "close", "f", "now", keyEsc, "keep"}
	if noFinalTurn(conv) {
		long = []string{"y", "close with no final turn", "f", "stop without handover", "n/" + keyEsc, "keep it"}
		short = []string{"y", "close (no final turn)", "f", "force", keyEsc, "keep"}
	}
	if _, bg := m.bg[id]; bg {
		long, short = []string{"y", "stop it", "n/" + keyEsc, "keep it"}, []string{"y", "stop", keyEsc, "keep"}
	}
	if m.confirmHandover != "" {
		long, short = []string{"y", "hand over to " + transcript.Truncate(m.handoverTo, 30) + " and close", "n/" + keyEsc, "keep it"}, []string{"y", "hand over", keyEsc, "keep"}
	}
	return m.questionRow(palBrightRed, what, hints(long...), hints(short...))
}

// questionRow is a question under the header, on one row. Its keys always
// show: on a narrow terminal the short ones, and what it asks is cut.
func (m model) questionRow(colour lipgloss.TerminalColor, what, keys, short string) string {
	if 2+ansi.StringWidth(what)+2+ansi.StringWidth(keys) > m.width {
		keys = short
	}
	what = ansi.Truncate(what, max(m.width-2-2-ansi.StringWidth(keys), 0), "…")
	return "  " + lipgloss.NewStyle().Foreground(colour).Render(what) + "  \033[90m" + keys + "\033[0m"
}

// todosQuestion is what a close held by open todos asks.
func (m model) todosQuestion() string {
	a := m.askTodos
	n := "an open todo"
	if a.open != 1 {
		n = fmt.Sprintf("%d open todos", a.open)
	}
	what := transcript.Truncate(a.name, 40) + " still has " + n + ", so it's still running."
	long, short := []string{"l", "close, leave them on its list", keyEsc, "keep it running"}, []string{"l", "close, leave todos", keyEsc, "keep"}
	if a.parent != "" {
		long = []string{"m", "move them to " + transcript.Truncate(a.parent, 30) + " and close", "l", "close, leave them", keyEsc, "keep it running"}
		short = append([]string{"m", "move and close"}, short...)
	}
	keys := hints(long...)
	if 4+ansi.StringWidth(what)+ansi.StringWidth(keys) > m.width {
		keys = hints(short...)
		if ansi.StringWidth(keys)+20 > m.width {
			short = []string{"l", "close", keyEsc, "keep"}
			if a.parent != "" {
				short = append([]string{"m", "move+close"}, short...)
			}
			keys = hints(short...)
		}
		if 4+ansi.StringWidth(what)+ansi.StringWidth(keys) > m.width {
			what = transcript.Truncate(a.name, max(1, m.width-6-ansi.StringWidth(keys)-ansi.StringWidth(n))) + ": " + n
		}
	}
	return m.questionRow(palAmber, what, keys, keys)
}

// applyClosed handles the end of a close or a handover.
func (m *model) applyClosed(msg graceDoneMsg) tea.Cmd {
	var held *sessions.OpenTodosError
	if errors.As(msg.err, &held) {
		if m.failUndoable(msg.undo) { // ^Z meanwhile: it shouldn't close, and it hasn't
			m.note(msg.name + " keeps running, with its todos")
			return nil
		}
		// The reply can arrive minutes later. Only the list and a
		// Needs You session can show this question. A hidden question
		// would turn ordinary typing in a PR filter into a close.
		if m.screenCovers() || (m.prScr != nil && m.prScr.filtering) || m.prompting() || m.popupOpen() || m.resizing || m.chording() || m.prAsk != nil {
			m.note(msg.name + " keeps running · open todos · try ^X K again to close")
			if m.prScr != nil && m.prActNote == "" {
				m.prActNote, m.prActBad = m.noteMsg, false
			}
			return nil
		}
		m.askTodos = &todosAsk{conv: msg.conv, name: msg.name, parent: held.Parent, opts: msg.opts.WithOpenTodos(held), open: len(held.Items), shown: time.Now()}
		m.errorMsg = "" // the note that it is closing
		return nil
	}
	if msg.err != nil {
		m.failUndoable(msg.undo)
		m.errorMsg = msg.err.Error()
		return nil
	}
	return m.closed(msg.undo, "closed "+msg.name, msg.text, msg.conv)
}

// closed notes what happened to a session that has just stopped and lets ^Z
// resume it.
func (m *model) closed(undo int, what, text string, conv transcript.Conversation) tea.Cmd {
	if cmd, undone := m.finishUndoable(undo, what, func(m *model) tea.Cmd { return m.resumeClosed(conv) }); undone {
		return cmd
	}
	first, rest, more := strings.Cut(strings.TrimSpace(plainResult(text)), "\n")
	first += " · ^Z undo"
	if more {
		first += " · " + rest
	}
	m.note(first)
	return nil
}

// resumeClosed resumes a session that was closed, as Enter on it does. What it gave
// its parent (PRs, children, todos) stays there: the parent has been told.
func (m *model) resumeClosed(conv transcript.Conversation) tea.Cmd {
	name := m.restartName(conv)
	state.LogActivity("undo: reopening %s", conv.SessionID)
	if _, listed := m.itemAt(conv.SessionID); !listed {
		m.errorMsg = "Couldn't reopen " + name + ": it isn't listed any more"
		return nil
	}
	m.selectSession(conv.SessionID)
	if !canOpenTabs() { // resuming here would take ccs's place
		m.errorMsg = "Can't open a tab here: press enter on " + name + " to resume it in place of ccs"
		return nil
	}
	_, bg := m.bg[conv.SessionID]
	cmd := m.resumeCmd(conv, false)
	switch {
	case cmd != nil && bg: // it had no turn to hand anything over
		m.note("undid: reopening " + name)
	case cmd != nil:
		m.note("undid: reopening " + name + "; what it handed over stays with its parent")
	}
	return cmd
}

// canOpenTabs is sessions.CanOpenTabs, stubbed in tests.
var canOpenTabs = sessions.CanOpenTabs

// todosAnswer handles a key while a close held by open todos asks what to do
// with them. It comes up by itself, up to two minutes after ^X K, so it takes
// no answer while you are still typing something else.
func (m *model) todosAnswer(k string, prevKey time.Time) tea.Cmd {
	a := m.askTodos
	if now := time.Now(); now.Sub(prevKey) < answerPause || now.Sub(a.shown) < answerPause {
		return nil
	}
	answer := ""
	switch strings.ToLower(k) {
	case "m":
		if a.parent == "" {
			return nil // nowhere to move them
		}
		answer = sessions.TodosMove
	case "l":
		answer = sessions.TodosLeave
	case "esc", "n":
		m.askTodos = nil
		m.note(a.name + " keeps running, with its todos")
		return nil
	default:
		return nil // every other key is ignored
	}
	m.askTodos = nil
	o := a.opts
	if o.Process.PID > 0 {
		target := m.closingTarget(a.conv.SessionID)
		if !m.stoppable(a.conv.SessionID) || target.background != "" || o.Process != target.process {
			m.errorMsg = closeChanged
			return nil
		}
	}
	o.Todos, o.SkipTurn = answer, !o.Force
	return m.sessionCmd(graceCloseCmd(a.conv, a.name, o, m.beginUndoable("closing "+a.name)))
}

// answers reports that k would answer a question on screen. Other keys of the
// several-PRs question scroll it, and may be held down.
func (m model) answers(k string) bool {
	if m.prBatch != nil {
		return m.prBatch.phase == batchAsking && strings.EqualFold(k, "y")
	}
	return slices.Contains([]bool{m.prAsk != nil, m.confirmStop != "", m.confirmHandover != "", m.confirmSwitch != nil, m.askTodos != nil}, true)
}
