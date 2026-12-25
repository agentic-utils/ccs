package tui

import (
	"slices"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Sessions that can't go on without you though they ask nothing: the last
// turn ended on an API error, or it has been on one command, or without an
// answer from Claude, far too long. The rule is triage's (mcp.StuckOf), so
// the list and the orchestrators' notices agree. They have a red ! for their
// state, count as needing you, and are stops of Tab's and rows of ^T Y after
// the sessions that asked something.

func (m model) stuckTurn(c transcript.Conversation) mcp.StuckTurn {
	if !m.live[c.SessionID] || c.Kind == transcript.KindSubagent || c.Headless() || m.needsYou(c) {
		return mcp.StuckTurn{}
	}
	return mcp.StuckOf(c, m.chatStatus[c.SessionID], m.procStart(c), time.Now(), func() (int, int) {
		return len(m.runningTasks(c)), m.runningSubagents(c)
	})
}

func (m model) isStuck(c transcript.Conversation) bool { return m.stuckTurn(c).Kind != mcp.NotStuck }

// stuckOn is what a hung turn is on: a command, another tool call, or nothing.
func stuckOn(c transcript.Conversation) string {
	switch c.RunningTool() {
	case "":
		return ""
	case "Bash", "PowerShell":
		return "one command"
	}
	return "one tool call"
}

// stuckShort is a stuck session's words on its grey row, the time first as a
// narrow list cuts the end; "" for one that isn't.
func (m model) stuckShort(c transcript.Conversation) string {
	t := m.stuckTurn(c)
	took := awayFor(t.For.Truncate(time.Minute))
	switch t.Kind {
	case mcp.NotStuck:
		return ""
	case mcp.StuckUnanswered:
		return took + " with no answer"
	case mcp.StuckHung:
		if on := stuckOn(c); on != "" {
			return took + " on " + on
		}
		return took + " silent"
	}
	return errorWords(c.LastError)
}

// stuckText says what happened and what to do, for ^T Y.
func (m model) stuckText(c transcript.Conversation) string {
	t := m.stuckTurn(c)
	took := awayFor(t.For.Truncate(time.Minute))
	switch t.Kind {
	case mcp.NotStuck:
		return ""
	case mcp.StuckLogin:
		for _, l := range m.loginLapses() {
			if slices.Contains(l.IDs, c.SessionID) {
				return loginText(l)
			}
		}
		return loginText(sessions.LoginLapse{})
	case mcp.StuckUnanswered:
		return github.Capitalised(unansweredText(t.For))
	case mcp.StuckHung:
		on := stuckOn(c)
		if on == "" {
			return "Has written nothing for " + took + ", part way through its turn"
		}
		return github.Capitalised(on) + " has run for " + took + ": " + firstLine(transcript.ToolSummary(c.Pending.Input))
	}
	return github.Capitalised(errorWords(c.LastError)) + ": send it a message to carry on"
}
