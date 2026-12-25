package tui

import (
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Sessions that can't go on without you though they ask nothing: the last
// turn ended on an API error, or it has been on one command, or without an
// answer from Claude, far too long. The rule is triage's (mcp.StuckOf), so
// the list and the orchestrators' notices agree. They have a red ! for their
// state, count as needing you, and are stops of Tab's and rows of ^Y after
// the sessions that asked something.

func (m *model) stuckTurn(c transcript.Conversation) mcp.StuckTurn {
	s := m.needSession(c)
	return s.Stuck(time.Now(), func() (int, int) { return len(m.runningTasks(c)), m.runningSubagents(c) })
}

func (m *model) isStuck(c transcript.Conversation) bool { return m.stuckTurn(c).Kind != mcp.NotStuck }

// stuckShort is a stuck session's words on its grey row, the time first as a
// narrow list cuts the end; "" for one that isn't.
func (m model) stuckShort(c transcript.Conversation) string {
	t := m.stuckTurn(c)
	took := mcp.AwayFor(t.For.Truncate(time.Minute))
	switch t.Kind {
	case mcp.NotStuck:
		return ""
	case mcp.StuckUnanswered:
		return took + " with no answer"
	case mcp.StuckHung:
		if on := mcp.StuckOn(c); on != "" {
			return took + " on " + on
		}
		return took + " silent"
	}
	return strings.TrimPrefix(mcp.ErrorWords(c.LastError), "Claude's ") // "API failed": the row is narrow
}
