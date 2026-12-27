package tui

import (
	"regexp"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// ccs launch and ccs close: start a named claude (or codex or agy) session in a new
// iTerm tab, and close one by name. Also behind ^X N / ^X K in the list and
// the launch_session / close_session MCP tools.

type launchDoneMsg struct {
	name string
	l    sessions.Launched
	err  error
}

// launchCmd starts o off the UI goroutine: launch waits for the session.
func launchCmd(o sessions.LaunchOpts) tea.Cmd {
	return func() tea.Msg {
		l, err := sessions.LaunchSession(o)
		return launchDoneMsg{o.Name, l, err}
	}
}

// newSession is the session ^X N started last, to select once it is listed:
// the next thing typed is most likely for it. Pressing any key first drops it,
// so the selection never moves from under one being typed.
type newSession struct {
	name string
	at   time.Time // the Enter that started it
}

// newSessionMax is how long a launch may take to be listed and still be
// selected.
const newSessionMax = 2 * time.Minute

// selectNew selects the session of m.newest once it is listed, from Update.
func (m *model) selectNew() {
	n := m.newest
	if n.name == "" {
		return
	}
	if m.lastKeyAt.After(n.at) || time.Since(n.at) > newSessionMax || m.needs != nil || m.prScr != nil || m.popupOpen() {
		m.newest = newSession{}
		return
	}
	for id, live := range m.live {
		if !live || m.chatStatus[id].Name != n.name {
			continue
		}
		if _, listed := m.itemAt(id); listed {
			m.newest = newSession{}
			m.selectSession(id)
			return
		}
	}
}

// procDetail is the pid and terminal in a close's or restart's result, kept
// for the CLI and agents.
var procDetail = regexp.MustCompile(` \(pid \d+[^)]*\)`)

// plainResult is such a result for the user, without procDetail.
func plainResult(s string) string { return procDetail.ReplaceAllString(s, "") }

type closeDoneMsg struct {
	text string
	err  error
}

// restartCmd targets the session selected at ^X R. A later session with
// the same name must never inherit the request to stop an active turn.
func restartCmd(name, id string, force bool) tea.Cmd {
	return func() tea.Msg {
		text, err := restartSession(sessions.RestartOpts{Name: name, ID: id, Force: force})
		return closeDoneMsg{text, err}
	}
}

// restartSession is sessions.RestartSession, stubbed in tests.
var restartSession = sessions.RestartSession

// handoverCmd asks the session called name (still conv) to hand its leftovers
// to its parent, then closes it (^X W), off the UI goroutine: it waits until
// the session goes idle after the notice.
func handoverCmd(conv transcript.Conversation, name string, undo int) tea.Cmd {
	return func() tea.Msg {
		text, err := closeHandover(name, conv.SessionID, 0, nil)
		return graceDoneMsg{conv: conv, name: name, text: text, err: err, undo: undo}
	}
}

// handoverParent and closeHandover are sessions.HandoverParentName and
// sessions.CloseHandover, stubbed in tests.
var (
	handoverParent = sessions.HandoverParentName
	closeHandover  = sessions.CloseHandover
)

// graceCloseCmd closes the session called name (still conv) as o says, off
// the UI goroutine: a turn waits until it goes idle, 2 minutes at most.
func graceCloseCmd(conv transcript.Conversation, name string, o sessions.CloseOpts, undo int) tea.Cmd {
	o.ID = conv.SessionID
	return func() tea.Msg {
		text, err := closeGrace(name, o)
		return graceDoneMsg{conv: conv, name: name, force: o.Force, text: text, err: err, undo: undo}
	}
}

// graceDoneMsg is graceCloseCmd's or handoverCmd's outcome: an
// *sessions.OpenTodosError asks the user what to do with the todos it still
// has open.
type graceDoneMsg struct {
	conv  transcript.Conversation
	name  string
	force bool
	text  string
	err   error
	undo  int // beginUndoable's id
}

// todosAsk is the question after a close held by open todos: m moves them to
// the parent and closes, l closes leaving them, esc keeps it.
type todosAsk struct {
	conv         transcript.Conversation
	name, parent string
	force        bool
	open         int
	shown        time.Time
}

// closeGrace is sessions.Close, stubbed in tests.
var closeGrace = sessions.Close

// launchAgent is one agent ^X N can start: its id (saved as launch_agent),
// the name its row shows and the CLI it runs.
type launchAgent struct{ id, label, bin string }

// launchAgents are the agents ^X N offers, in the order its row shows them.
// Gemini is the Antigravity CLI, agy.
var launchAgents = []launchAgent{
	{"claude", "Claude", "claude"},
	{transcript.KindCodex, "Codex", "codex"},
	{transcript.KindAgy, "Gemini", "agy"},
}

// availableAgents are the launchAgents whose CLI is on PATH.
func availableAgents() []launchAgent {
	var out []launchAgent
	for _, a := range launchAgents {
		if _, err := sessions.LookBin(a.bin); err == nil {
			out = append(out, a)
		}
	}
	return out
}

// agentIndex is id's place in agents, else 0: the first offered, Claude
// when it's installed.
func agentIndex(agents []launchAgent, id string) int {
	for i, a := range agents {
		if a.id == id {
			return i
		}
	}
	return 0
}

// launchAgentNow is the agent ^X N has chosen.
func (m model) launchAgentNow() launchAgent {
	if m.launchAgentIdx < 0 || m.launchAgentIdx >= len(m.launchAgents) {
		return launchAgents[0]
	}
	return m.launchAgents[m.launchAgentIdx]
}

// cycleAgent moves ^X N's choice by d, wrapping.
func (m *model) cycleAgent(d int) {
	if n := len(m.launchAgents); n > 1 {
		m.launchAgentIdx = ((m.launchAgentIdx+d)%n + n) % n
	}
}

// agentGlyph is the agent's list glyph in its colour.
func agentGlyph(id string) string {
	g, c := transcript.AgentGlyph(transcript.Conversation{Kind: id})
	return "\033[" + c + "m" + g + "\033[0m"
}

// agentRow is ^X N's agent choice as one row: every installed agent, the
// chosen one bold and underlined.
func (m model) agentRow() string {
	parts := make([]string, len(m.launchAgents))
	for i, a := range m.launchAgents {
		label := a.label + " " + m.gauge(a, time.Now()).percent()
		if i == m.launchAgentIdx {
			label = "\033[1;4m" + label + "\033[0m"
		} else {
			label = "\033[90m" + label + "\033[0m"
		}
		parts[i] = agentGlyph(a.id) + " " + label
	}
	return "Agent: " + strings.Join(parts, "   ")
}

// launchOptsFor is ^X N's launch with the chosen agent.
func launchOptsFor(a launchAgent, name, brief, cwd string) sessions.LaunchOpts {
	return sessions.LaunchOpts{Name: name, Brief: brief, Cwd: cwd, Codex: a.id == transcript.KindCodex, Agy: a.id == transcript.KindAgy, RecordParent: true}
}

// launchLine is ^X N's row under the header: the agent choice at step 1,
// then the name or brief box with the agent it will start.
func (m model) launchLine() string {
	where := "\033[90min " + sessions.TildePath(m.launchCwd) + "  "
	a := m.launchAgentNow()
	gauge := m.gauge(a, time.Now())
	if m.launchStep == 1 {
		row := m.agentRow()
		if ansi.StringWidth(row)+2 > m.width {
			row = "← " + agentGlyph(a.id) + " " + a.label + " " + gauge.percent() + " →"
		}
		return "  " + row + "  " + where + hints("←/→", "agent", keyEnter, "next", keyEsc, "cancel") + "\033[0m"
	}
	compact := a.label
	if gauge.p >= 100 {
		a.label += " · allowance used up"
		compact += " 100%"
	}
	next := map[bool]string{true: "next", false: "start it"}[m.launchStep == 2]
	short := hints(keyEnter, next, keyEsc, "cancel")
	keys := []string{keyEnter, next, keyEsc, "cancel"}
	if len(m.launchAgents) > 1 {
		keys = append([]string{keyTab, "agent"}, keys...)
	}
	agent := agentGlyph(a.id) + " \033[90m" + a.label + "  "
	// Tab can still change the destination while typing. Give up hints
	// and shorten the prompt before letting the agent scroll off screen.
	in := m.launchInput
	room := m.width - 5 - ansi.StringWidth(compact)
	if room-ansi.StringWidth(in.Prompt) < boxRowMin {
		in.Prompt = map[bool]string{true: "Name: ", false: "Brief: "}[m.launchStep == 2]
		if room-ansi.StringWidth(in.Prompt) < boxRowMin {
			in.Prompt = "› "
		}
	}
	tail := compact
	for _, hint := range []string{short, hints(keyEsc, "cancel")} {
		if room-ansi.StringWidth(in.Prompt)-2-ansi.StringWidth(hint) >= boxRowMin {
			tail += "  " + hint
			break
		}
	}
	return boxRow(in, m.width, agent+where+hints(keys...), agent+hints(keys...), agent+short, tail)
}
