package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
)

const (
	warnThread = "slack:C0TEST01/1700000000.000100"
	warnPR     = "https://github.com/o/r/pull/12"
)

func bashReq(cmd string) preToolRequest {
	in, _ := json.Marshal(map[string]string{"command": cmd})
	return preToolRequest{Event: "PreToolUse", SessionID: "s-me", Cwd: "/work/r", Tool: "Bash", Input: in}
}

func TestPreToolTargets(t *testing.T) {
	old := gitRemote
	t.Cleanup(func() { gitRemote = old })
	gitRemote = func(dir string) string {
		if dir == "/work/r" {
			return "o/r"
		}
		return ""
	}
	for cmd, want := range map[string][]string{
		"gh pr review 12 --approve":                                   {warnPR},
		"gh pr review --approve 12":                                   {warnPR},
		"cd x && gh pr comment " + warnPR + " --body-file b.md":       {warnPR},
		"gh pr merge 7 --repo a/b --merge":                            {"https://github.com/a/b/pull/7"},
		"gh pr merge -R a/b 7":                                        {"https://github.com/a/b/pull/7"},
		"gh api repos/o/r/pulls/12/reviews -F event=APPROVE":          {warnPR},
		"gh api --method POST repos/o/r/issues/12/comments -F body=x": {warnPR},
		"gh pr view 12":                                               nil,
		"gh pr review":                                                nil, // the branch's PR: not looked up
		"gh api repos/o/r/pulls/12":                                   nil,
		"echo gh pr list":                                             nil,
		`curl -s https://slack.com/api/chat.postMessage -d '{"channel":"C0TEST01","thread_ts":"1700000000.000100","text":"hi"}'`: {warnThread},
		`curl https://slack.com/api/chat.postMessage -d '{"channel":"C0TEST01","text":"top level"}'`:                             nil,
	} {
		if got := preToolTargets(bashReq(cmd)); !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", cmd, got, want)
		}
	}
	// a bare number with no GitHub remote names nothing
	r := bashReq("gh pr review 12")
	r.Cwd = "/elsewhere"
	if got := preToolTargets(r); got != nil {
		t.Errorf("no remote: %v", got)
	}

	mcpReq := func(tool, in string) preToolRequest {
		return preToolRequest{Event: "PreToolUse", SessionID: "s-me", Tool: tool, Input: json.RawMessage(in)}
	}
	for _, c := range []struct {
		req  preToolRequest
		want []string
	}{
		{mcpReq("mcp__claude_ai_Slack__slack_send_message", `{"channel_id":"C0TEST01","thread_ts":"1700000000.000100","message":"x"}`), []string{warnThread}},
		{mcpReq("mcp__slack__post_message", `{"channel":"C0TEST01","thread_ts":"1700000000.000100"}`), []string{warnThread}},
		{mcpReq("mcp__claude_ai_Slack__slack_schedule_message", `{"channel_id":"C0TEST01","thread_ts":"1700000000.000100"}`), []string{warnThread}},
		{mcpReq("mcp__claude_ai_Slack__slack_send_message", `{"channel_id":"C0TEST01","message":"top level"}`), nil},
		{mcpReq("mcp__claude_ai_Slack__slack_read_thread", `{"channel_id":"C0TEST01","message_ts":"1700000000.000100"}`), nil},
		{mcpReq("mcp__claude_ai_Slack__slack_add_reaction", `{"channel_id":"C0TEST01","thread_ts":"1700000000.000100"}`), nil},
	} {
		if got := preToolTargets(c.req); !slices.Equal(got, c.want) {
			t.Errorf("%s %s: got %v, want %v", c.req.Tool, c.req.Input, got, c.want)
		}
	}
}

func TestRepoOfRemote(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/o/r.git":   "o/r",
		"git@github.com:o/r.git":       "o/r",
		"ssh://git@github.com/o/r":     "o/r",
		"https://gitlab.com/o/r.git":   "",
		"https://github.com/o/r/extra": "",
	} {
		if got := repoOfRemote(in); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
}

// claimAs records name's claim on target with github's own code, the
// session being the one LiveNamed and LiveAmong know.
func claimAs(t *testing.T, target, name, id string, pid int, take bool) {
	t.Helper()
	c := github.PRClaim{Session: id, Name: name, PID: pid, ProcStart: "x"}
	github.LiveNamed = func(n string) []github.PRClaim {
		if n == name {
			return []github.PRClaim{c}
		}
		return nil
	}
	prev := github.LiveAmong
	github.LiveAmong = func(pids []int) map[int]github.PRClaim {
		out := prev(pids)
		out[pid] = c
		return out
	}
	if _, err := github.ClaimAs(target, name, false, take, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func runPreTool(t *testing.T, req preToolRequest) string {
	t.Helper()
	b, _ := json.Marshal(req)
	var out bytes.Buffer
	if code := RunHook([]string{"pre-tool"}, bytes.NewReader(b), &out, &out); code != 0 {
		t.Fatalf("exit %d", code)
	}
	return out.String()
}

func TestPreToolHookWarnsOnlyAboutOthers(t *testing.T) {
	t.Cleanup(func() { os.Remove(github.ClaimsPath()) })
	oldNamed, oldLive, oldRemote := github.LiveNamed, github.LiveAmong, gitRemote
	t.Cleanup(func() { github.LiveNamed, github.LiveAmong, gitRemote = oldNamed, oldLive, oldRemote })
	github.LiveAmong = func([]int) map[int]github.PRClaim { return map[int]github.PRClaim{} }
	gitRemote = func(string) string { return "o/r" }

	post := `curl https://slack.com/api/chat.postMessage -d '{"channel":"C0TEST01","thread_ts":"1700000000.000100"}'`
	if out := runPreTool(t, bashReq(post)); out != "" {
		t.Errorf("nobody owns it: %q", out)
	}
	claimAs(t, warnThread, "me", "s-me", 101, false)
	if out := runPreTool(t, bashReq(post)); out != "" {
		t.Errorf("the session's own thread: %q", out)
	}
	claimAs(t, warnThread, "fixer", "s-fixer", 102, true) // taken from me
	claimAs(t, warnPR, "fixer", "s-fixer", 102, false)
	out := runPreTool(t, bashReq(post+" && gh pr review 12 --approve"))
	var got struct {
		H map[string]any `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %v %q", err, out)
	}
	ctx, _ := got.H["additionalContext"].(string)
	if got.H["hookEventName"] != "PreToolUse" || got.H["permissionDecision"] != nil {
		t.Errorf("must only add context, never decide: %s", out)
	}
	for _, want := range []string{"Slack thread " + warnThread + " is claimed by the running session fixer.", "PR " + warnPR + " is claimed by the running session fixer.", "went ahead"} {
		if !strings.Contains(ctx, want) {
			t.Errorf("context lacks %q:\n%s", want, ctx)
		}
	}
	// other tools, other events and bad input print nothing
	for _, raw := range []string{`{}`, `not json`, `{"hook_event_name":"PostToolUse","session_id":"s","tool_name":"Bash","tool_input":{"command":"gh pr review 12"}}`} {
		var b bytes.Buffer
		RunHook([]string{"pre-tool"}, strings.NewReader(raw), &b, &b)
		if b.Len() != 0 {
			t.Errorf("%s printed %q", raw, b.String())
		}
	}
}

func TestPreToolHookInstalledWithItsMatcher(t *testing.T) {
	var printed bytes.Buffer
	RunHook([]string{"install", "--print"}, nil, &printed, &printed)
	if !strings.Contains(printed.String(), "hooks.PreToolUse") || !strings.Contains(printed.String(), `"matcher": "Bash|mcp__.*[Ss]lack.*"`) || !strings.Contains(printed.String(), "hook pre-tool") {
		t.Errorf("install --print: %s", printed.String())
	}
}
