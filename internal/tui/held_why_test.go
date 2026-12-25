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
	held := map[string]mcp.HeldPrompt{}
	// call is the hook's record of a call for the wait since(time.Minute)
	// shows, by the wait it recorded.
	call := func(outcome string) mcp.HookCall {
		return mcp.HookCall{At: now.Add(-time.Minute).UnixMilli(), WaitAt: now.Add(-time.Minute).UnixMilli(), Tool: "Bash", Outcome: outcome}
	}
	calls := func(c ...mcp.HookCall) map[string]mcp.HookCall {
		m := map[string]mcp.HookCall{}
		for _, x := range c {
			m["s"] = x
		}
		return m
	}
	codex := ask
	codex.Kind = transcript.KindCodex
	agy := transcript.Conversation{SessionID: "s", Kind: transcript.KindAgy, Asks: []transcript.Ask{{Questions: []transcript.AskQuestion{{Question: "Which?", Options: []transcript.AskOption{{Label: "a"}}}}}}}
	for _, c := range []struct {
		name string
		m    model
		conv transcript.Conversation
		want string
	}{
		{"codex without ccs's hook", model{codexHookOff: true, heldPrompt: held}, codex, "run ccs hook install --codex"},
		{"codex with no holder", model{}, codex, "nothing in ccs is holding questions"},
		{"codex without a recorded hold", model{heldPrompt: held}, codex, "ccs has no held prompt for this session"},
		{"agy without ccs's hook", model{agyHookOff: true, heldPrompt: held}, agy, "run ccs hook install --agy"},
		{"agy with no holder", model{}, agy, "nothing in ccs is holding questions"},
		{"agy without a recorded hold", model{heldPrompt: held}, agy, "ccs has no held prompt for this session"},
		{"no permission hook", model{permHookOff: true, heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "run ccs hook install"},
		{"waiting past Claude Code's hook limit", model{chatStatus: since(mcp.HookTimeout + time.Minute), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "Claude Code stopped ccs's hook after 23 days"},
		{"past an older ccs's 31-minute timeout", model{permHookLimit: 31 * time.Minute, chatStatus: since(time.Hour), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "Claude Code stopped ccs's hook after 31 minutes, an older ccs's limit: run ccs hook install"},
		{"under an older ccs's timeout is still held", model{permHookLimit: 31 * time.Minute, chatStatus: since(time.Minute), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "its hook hasn't reached ccs"},
		{"the current timeout in the settings", model{permHookLimit: mcp.HookTimeout, chatStatus: since(mcp.HookTimeout + time.Minute), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "Claude Code stopped ccs's hook after 23 days"},
		{"waiting an hour is still held", model{chatStatus: since(time.Hour), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "its hook hasn't reached ccs"},
		{"no holder", model{chatStatus: since(time.Minute)}, ask, "nothing in ccs is holding questions"},
		{"holder without it", model{chatStatus: since(time.Minute), heldPrompt: map[string]mcp.HeldPrompt{}}, ask, "its hook hasn't reached ccs"},
		// The hook's own record of its last call says which.
		{"no call for this wait", model{chatStatus: since(time.Minute), heldPrompt: held, hookCalls: calls()}, ask, "Claude Code didn't run ccs's hook for this prompt"},
		{"only an earlier prompt's call", model{chatStatus: since(time.Minute), heldPrompt: held, hookCalls: calls(mcp.HookCall{At: now.Add(-time.Hour).UnixMilli(), Outcome: mcp.CallHeld})}, ask, "Claude Code didn't run ccs's hook for this prompt"},
		{"a wait just begun", model{chatStatus: since(time.Second), heldPrompt: held, hookCalls: calls()}, ask, "its hook hasn't reached ccs yet"},
		{"the hook still starting", model{chatStatus: since(time.Minute), heldPrompt: held, hookCalls: calls(call(mcp.CallStarted))}, ask, "its hook hasn't reached ccs yet"},
		{"no holder when it ran", model{chatStatus: since(time.Minute), heldPrompt: held, hookCalls: calls(call(mcp.CallNoHolder))}, ask, "nothing in ccs was holding questions when it came up"},
		{"a socket it didn't trust", model{chatStatus: since(time.Minute), heldPrompt: held, hookCalls: calls(call(mcp.CallUntrusted))}, ask, "its hook refused ccs's socket"},
		{"no acknowledgement", model{chatStatus: since(time.Minute), heldPrompt: held, hookCalls: calls(call(mcp.CallNoAck))}, ask, "ccs didn't answer its hook in time"},
		{"let go", model{chatStatus: since(time.Minute), heldPrompt: held, hookCalls: calls(call(mcp.CallLetGo))}, ask, "ccs let it go to its tab"},
	} {
		t.Run(c.name, func(t *testing.T) {
			line := waitingLine(c.conv, c.m.notHeldWhy(c.conv))
			if !strings.Contains(line, c.want) || !strings.Contains(line, "answer it in its tab") {
				t.Errorf("%q, want %q", line, c.want)
			}
		})
	}
}

// The waiting sessions' hook calls come with the held list, read off the UI
// goroutine, and only for sessions that have one.
func TestHeldListBringsHookCalls(t *testing.T) {
	old := lastHookCall
	lastHookCall = func(id string) (mcp.HookCall, bool) {
		if id == "a" {
			return mcp.HookCall{At: 1, Tool: "Bash", Outcome: mcp.CallNoHolder}, true
		}
		return mcp.HookCall{}, false
	}
	t.Cleanup(func() { lastHookCall = old })
	calls := hookCallsOf([]string{"a", "b"})
	if len(calls) != 1 || calls["a"].Outcome != mcp.CallNoHolder {
		t.Fatalf("calls %+v", calls)
	}
	var m model
	m.applyHeld(heldMsg{calls: calls})
	if m.hookCalls["a"].Tool != "Bash" {
		t.Errorf("applyHeld kept %+v", m.hookCalls)
	}
}

func TestGuessedApprovalIsUncertain(t *testing.T) {
	m := waitModel(t)
	conv := transcript.Conversation{Kind: transcript.KindCodex, SessionID: "live"}
	m.chatStatus = map[string]sessions.SessionStat{"live": {Status: "waiting", WaitingFor: sessions.ApprovalProbably, Name: "example"}}
	line := m.chatBox(conv, m.chatInput, false, 160)
	if !strings.Contains(line, "possible approval") || strings.Contains(line, "its question") {
		t.Error(line)
	}
	title, body := m.notifyText("live", conv, waitPrompt)
	if !strings.Contains(title, "may need you") || body != sessions.ApprovalProbably {
		t.Error(title, body)
	}
}
