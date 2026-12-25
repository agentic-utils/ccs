package tui

import (
	"fmt"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// loginNote is the header's one note for lapsed logins: how many running
// sessions one stopped and what to do, which only the user can. Once the
// login works again, what is left is a message to each. "" when none lapsed.
func (m model) loginNote() string {
	var running []transcript.Conversation
	lapsed := false
	m.eachRunning(func(c transcript.Conversation) {
		if c.Kind == "" && m.live[c.SessionID] {
			running = append(running, c)
			lapsed = lapsed || c.LoginLapsed
		}
	})
	if !lapsed { // the usual case: no account to look up
		return ""
	}
	out, back := 0, 0
	for _, l := range sessions.LoginLapses(running) {
		if l.Works {
			back += len(l.IDs)
		} else {
			out += len(l.IDs)
		}
	}
	stopped := func(n int) string {
		if n == 1 {
			return "1 session stopped"
		}
		return fmt.Sprintf("%d sessions stopped", n)
	}
	each := func(n int) string {
		if n == 1 {
			return "it"
		}
		return "each"
	}
	switch {
	case out > 0:
		return "\033[1;31mlogin lapsed, " + stopped(out) + ": /login in one, then message " + each(out) + "\033[0m\033[90m"
	case back > 0:
		return "\033[33mlogin works again, " + stopped(back) + ": message " + each(back) + " to carry on\033[90m"
	}
	return ""
}

// unanswered is how long c's turn has waited for Claude with no tool or
// subagent running (sessions.Unanswered), 0 while that is no sign of trouble.
func (m model) unanswered(c transcript.Conversation) time.Duration {
	if !m.live[c.SessionID] {
		return 0
	}
	d := sessions.Unanswered(c, m.chatStatus[c.SessionID], time.Now())
	if d == 0 || m.runningSubagents(c) > 0 {
		return 0
	}
	return d
}

func unansweredText(d time.Duration) string {
	return "no answer from Claude for " + formatTook(d.Truncate(time.Minute)) + ": it may not be reachable, or the login lapsed"
}
