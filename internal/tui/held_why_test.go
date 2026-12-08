package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A waiting question ccs holds no copy of says why ccs can't answer it,
// so the read-only view is never a mystery.
func TestNotHeldSaysWhy(t *testing.T) {
	ask := transcript.Conversation{SessionID: "s"}
	transcript.ParseLine(&ask, []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"AskUserQuestion","input":{"questions":[{"question":"Which?","options":[{"label":"a"},{"label":"b"}]}]}}]}}`))
	now := time.Now()
	since := func(d time.Duration) map[string]sessions.SessionStat {
		return map[string]sessions.SessionStat{"s": {Status: "waiting", Since: now.Add(-d)}}
	}
	codex := ask
	codex.Kind = transcript.KindCodex
	for _, c := range []struct {
		name string
		m    model
		conv transcript.Conversation
		want string
	}{
		{"codex", model{}, codex, "ccs can't answer codex's questions"},
		{"no permission hook", model{permHookOff: true, heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "run ccs hook install"},
		{"waiting past Claude Code's hook limit", model{chatStatus: since(mcp.HookTimeout + time.Minute), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "Claude Code stopped ccs's hook after 23 days"},
		{"past an older ccs's 31-minute timeout", model{permHookLimit: 31 * time.Minute, chatStatus: since(time.Hour), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "Claude Code stopped ccs's hook after 31 minutes, an older ccs's limit: run ccs hook install"},
		{"under an older ccs's timeout is still held", model{permHookLimit: 31 * time.Minute, chatStatus: since(time.Minute), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "its hook never reached ccs"},
		{"the current timeout in the settings", model{permHookLimit: mcp.HookTimeout, chatStatus: since(mcp.HookTimeout + time.Minute), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "Claude Code stopped ccs's hook after 23 days"},
		{"waiting an hour is still held", model{chatStatus: since(time.Hour), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "its hook never reached ccs"},
		{"no holder", model{chatStatus: since(time.Minute)}, ask, "nothing in ccs is holding questions"},
		{"holder without it", model{chatStatus: since(time.Minute), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "its hook never reached ccs"},
	} {
		t.Run(c.name, func(t *testing.T) {
			line := waitingLine(c.conv, c.m.notHeldWhy(c.conv))
			if !strings.Contains(line, c.want) || !strings.Contains(line, "answer it in its tab") {
				t.Errorf("%q, want %q", line, c.want)
			}
		})
	}
}
