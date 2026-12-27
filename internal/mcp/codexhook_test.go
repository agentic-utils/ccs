package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// codexInput is Codex 0.166.0's PreToolUse input for a question, trimmed.
const codexInput = `{"session_id":"01a264de-f0d2-7273-b975-e823b2e38e71","turn_id":"t","transcript_path":"/tmp/made-up.jsonl","cwd":"/tmp/made-up","hook_event_name":"PreToolUse","model":"m","permission_mode":"default","tool_name":"request_user_input_async","tool_input":{"questions":[{"title":"Which colour?","options":["Red","Green"]}]},"tool_use_id":"call_1"}`

func TestCodexAskRequestIsAnAskUserQuestion(t *testing.T) {
	var in codexHookInput
	json.Unmarshal([]byte(codexInput), &in)
	req, ok := codexAskRequest(in)
	if !ok || req.ToolName != "AskUserQuestion" || req.Agent != transcript.KindCodex || req.SessionID != in.SessionID {
		t.Fatalf("%+v %v", req, ok)
	}
	if got := string(req.ToolInput); got != `{"questions":[{"question":"Which colour?","options":[{"label":"Red"},{"label":"Green"}]}]}` {
		t.Errorf("input: %s", got)
	}
	// The answer reaches Codex in the same words as agy's.
	decision := hookDecision(req, hookReply{Behavior: "allow", Answers: map[string]string{"Which colour?": "Green"}})
	if r := agyAnswerReason(req, decision); r != transcript.AnsweredInCCS+"\nA1: Green" {
		t.Errorf("reason: %q", r)
	}
	for name, bad := range map[string]string{
		"another tool":    strings.Replace(codexInput, "request_user_input_async", "exec", 1),
		"not a thread id": strings.Replace(codexInput, "01a264de-f0d2", "../../x-f0d2", 1),
		"no questions":    strings.Replace(codexInput, `"title":"Which colour?"`, `"title":""`, 1),
	} {
		var in codexHookInput
		json.Unmarshal([]byte(bad), &in)
		if _, ok := codexAskRequest(in); ok {
			t.Errorf("%s: held", name)
		}
	}
}

// With nothing holding prompts the hook prints nothing: Codex shows its
// question panel as usual.
func TestCodexQuestionHookWithoutHolder(t *testing.T) {
	var out bytes.Buffer
	codexQuestionHook(strings.NewReader(codexInput), &out)
	if out.Len() != 0 {
		t.Fatalf("no holder: %q", out.String())
	}
}

func TestEditCodexHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	old := codexHooksPath
	codexHooksPath = func() string { return path }
	t.Cleanup(func() { codexHooksPath = old })
	mine := `{
  "description": "mine",
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [{"type": "command", "command": "z", "timeout": 10, "statusMessage": "Checking"}]
      }
    ],
    "Stop": [{"hooks": [{"type": "command", "command": "s"}]}]
  }
}`
	os.WriteFile(path, []byte(mine), 0o600)

	if CodexHookInstalled() {
		t.Fatal("installed before install")
	}
	if changed, err := editCodexHooks(true); err != nil || !changed {
		t.Fatalf("install: %v %v", changed, err)
	}
	if !CodexHookInstalled() {
		t.Fatal("not installed after install")
	}
	b, _ := os.ReadFile(path)
	var f struct {
		Description string `json:"description"`
		Hooks       struct {
			Pre  []json.RawMessage `json:"PreToolUse"`
			Stop []json.RawMessage `json:"Stop"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &f); err != nil || f.Description != "mine" || len(f.Hooks.Pre) != 2 || len(f.Hooks.Stop) != 1 {
		t.Fatalf("after install (%v):\n%s", err, b)
	}
	// The user's entry keeps its place and its keys' order (Codex trusts
	// hooks by place); ccs's goes last.
	if !strings.Contains(string(b), `"matcher": "Bash",`) || compactJSON(f.Hooks.Pre[0]) == "" || !isCodexHookEntry(f.Hooks.Pre[1]) {
		t.Fatalf("order:\n%s", b)
	}
	if strings.Index(string(b), `"type": "command",`) > strings.Index(string(b), `"command": "z"`) {
		t.Errorf("a hook's keys were reordered:\n%s", b)
	}
	if bak, _ := os.ReadFile(path + ".before-ccs-hook"); string(bak) != mine {
		t.Fatalf("backup = %s", bak)
	}
	if changed, err := editCodexHooks(true); err != nil || changed {
		t.Fatalf("second install changed it: %v %v", changed, err)
	}
	if changed, err := editCodexHooks(false); err != nil || !changed {
		t.Fatalf("uninstall: %v %v", changed, err)
	}
	if CodexHookInstalled() {
		t.Fatal("installed after uninstall")
	}
	if changed, _ := editCodexHooks(false); changed {
		t.Fatal("second uninstall changed it")
	}

	// No file yet: one with just ccs's entry.
	os.Remove(path)
	if changed, err := editCodexHooks(true); err != nil || !changed || !CodexHookInstalled() {
		t.Fatalf("from nothing: %v %v", changed, err)
	}
}

func TestCodexRepeatedQuestionAnswers(t *testing.T) {
	var in codexHookInput
	if err := json.Unmarshal([]byte(codexInput), &in); err != nil {
		t.Fatal(err)
	}
	in.ToolInput = json.RawMessage(`{"questions":[{"question":"Enable?","header":"Production","options":["Yes","No"]},{"question":"Enable?","header":"Development","options":["Yes","No"]},{"question":"1. Enable?","options":["Yes","No"]}]}`)
	req, ok := codexAskRequest(in)
	if !ok {
		t.Fatal("question ignored")
	}
	reply, _, err := promptDecision(&heldPrompt{req: req}, "answer", map[string][]string{"q0": {"No"}, "q1": {"Yes"}, "q2": {"No"}}, nil, map[string]string{"q0": "later", "q1": "now"}, "me")
	if err != nil {
		t.Fatal(err)
	}
	got := agyAnswerReason(req, hookDecision(req, reply))
	if got != transcript.AnsweredInCCS+"\nA1: No (note: later)\nA2: Yes (note: now)\nA3: No" {
		t.Errorf("answers: %q", got)
	}
}
