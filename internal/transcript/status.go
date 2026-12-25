package transcript

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// What a session is doing right now, worked out from its transcript and the
// start of the claude process running it: shared by the list, `ccs sessions`
// and the MCP tools.

// RunningTasks is conv's background tasks still going, for a session open
// in a claude process that started at since (zero when unknown): no end
// reported, a monitor not past its expiry, and started by that process,
// since one that exits (or is replaced by a resume) takes its tasks with it
// without reporting their end.
func RunningTasks(conv Conversation, since, now time.Time) []BgTask {
	var out []BgTask
	for _, t := range conv.Tasks {
		started, err := time.Parse(time.RFC3339, t.Started)
		if t.Status == "" && (t.Expires.IsZero() || now.Before(t.Expires)) && (err != nil || !started.Before(since)) {
			out = append(out, t)
		}
	}
	return out
}

// SubagentAlive: not finished, and started by the session's current claude
// process (since). Older Claude Code wrote no finished flag at all, so an
// old subagent without one ended with the process that ran it.
func SubagentAlive(s Subagent, since time.Time) bool {
	return !s.Finished && !s.Started.Before(since)
}

// SubagentRunning: alive and still writing or inside a tool call
// (SubagentWorking), not an idle teammate.
func SubagentRunning(s Subagent, since, now time.Time) bool {
	return SubagentAlive(s, since) && SubagentWorking(s, now)
}

// ToolSummary is the part of a tool call's input a person would check first.
func ToolSummary(input json.RawMessage) string {
	var in map[string]any
	json.Unmarshal(input, &in)
	for _, k := range []string{"command", "file_path", "url", "pattern", "description"} {
		if v, ok := in[k].(string); ok && v != "" {
			return CleanText(strings.Join(strings.Fields(v), " "))
		}
	}
	return ""
}

// Asks: the text ends in a question. Markdown closing it ("(yes?)", "push?**")
// still asks, and so does one with only links listed after it; a bare "?"
// doesn't.
func Asks(text string) bool { return ClosingQuestion(text) != "" }

// linkLine is a line that only lists a link, with or without a bullet and a
// word or two naming it ("Open PRs:", "- https://…", "[app#12](https://…)").
var linkLine = regexp.MustCompile(`^\s*(?:[-*]\s+)?(?:(?:\w+ ){0,2}(?:PRs?|links?):?\s*)?(?:\[[^\]\n]*\]\()?(?:<?https?://\S+)?\s*$`)

// ClosingQuestion is the line text ends on when that is a question, the
// links listed under it left out; "" when it doesn't end in one.
func ClosingQuestion(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for len(lines) > 1 && linkLine.MatchString(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	last := strings.TrimSpace(lines[len(lines)-1])
	t := strings.TrimRight(last, ")*_` ")
	if !strings.HasSuffix(t, "?") || strings.TrimRight(t, "?") == "" {
		return ""
	}
	return last
}

// LastSaid is the index of the last message the session or the user said
// (not one it sent another session, an event, nor a compaction's summary),
// -1 if none.
func LastSaid(msgs []Message) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		if r := msgs[i].Role; r != "sent" && r != "channel" && r != RoleCompact {
			return i
		}
	}
	return -1
}

// AskedLast: the last thing said was the session's, and ends in a question:
// an idle session's guess at "asked you something".
func (c Conversation) AskedLast() bool {
	n := LastSaid(c.Messages)
	return n >= 0 && c.Messages[n].Role == "assistant" && Asks(c.Messages[n].Text)
}

// RunningTool is the name of the last tool call still without a result, ""
// with none: while the session is busy, the call it's running; with none,
// it is writing a reply.
func (c Conversation) RunningTool() string {
	if c.Pending == nil {
		return ""
	}
	return c.Pending.Name
}

// PendingAsk is what a session waiting on the user asks, as plain text: its
// AskUserQuestion menu, options numbered as claude shows them, else the tool
// call a permission prompt is about. "" with no call pending. A busy
// session's pending call is one that's running, so only a waiting session's
// is a question.
func (c Conversation) PendingAsk() string {
	if qs := c.Questions(); len(qs) > 0 {
		var b strings.Builder
		for i, q := range qs {
			if i > 0 {
				b.WriteString("\n")
			}
			b.WriteString(CleanText(q.Question))
			if q.MultiSelect {
				b.WriteString(" (pick any)")
			}
			for j, o := range q.Options {
				fmt.Fprintf(&b, "\n  %d. %s", j+1, CleanText(o.Label))
				if o.Description != "" {
					b.WriteString(": " + CleanText(o.Description))
				}
			}
		}
		return b.String()
	}
	if c.Pending == nil {
		return ""
	}
	return strings.TrimSpace("wants to use " + c.Pending.Name + " " + ToolSummary(c.Pending.Input))
}

// CompletedAt distinguishes an actual turn completion from an abort,
// which also looks idle in Codex's process status.
func (c Conversation) CompletedAt(at time.Time) bool {
	return !at.IsZero() && c.turnEnd.Equal(at) && !c.CodexBusy
}
