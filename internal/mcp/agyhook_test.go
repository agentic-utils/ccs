package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// agyInput is agy 1.5.29's PreToolUse input for an ask_question, trimmed.
const agyInput = `{"conversationId":"9aa348db-5db5-421c-ac10-ca4f024b9ba5","cwd":"/w","hookEventName":"PreToolUse","stepIdx":8,
"toolCall":{"id":"call_1","name":"ask_question","args":{"questions":[{"is_multi_select":false,"options":["Cat","Dog"],"question":"Which pet?"},{"is_multi_select":true,"options":["Red","Blue"],"question":"Colours?"}]}}}`

func agyReq(t *testing.T) hookRequest {
	t.Helper()
	var in agyHookInput
	if err := json.Unmarshal([]byte(agyInput), &in); err != nil {
		t.Fatal(err)
	}
	req, ok := agyAskRequest(in)
	if !ok {
		t.Fatal("not taken as a question")
	}
	return req
}

func TestAgyAskRequestIsAnAskUserQuestion(t *testing.T) {
	req := agyReq(t)
	if req.ToolName != "AskUserQuestion" || req.Agent != transcript.KindAgy || req.SessionID != "9aa348db-5db5-421c-ac10-ca4f024b9ba5" {
		t.Fatalf("req = %+v", req)
	}
	var in askInput
	if err := json.Unmarshal(req.ToolInput, &in); err != nil || len(in.Questions) != 2 || in.Questions[0].Options[1].Label != "Dog" || !in.Questions[1].MultiSelect {
		t.Fatalf("input = %s (%v)", req.ToolInput, err)
	}
	// Anything but an ask_question with questions isn't held.
	for _, bad := range []string{
		strings.Replace(agyInput, `"ask_question"`, `"run_command"`, 1),
		strings.Replace(agyInput, `"PreToolUse"`, `"PostToolUse"`, 1),
		strings.Replace(agyInput, `9aa348db-5db5-421c-ac10-ca4f024b9ba5`, `../x`, 1),
	} {
		var in agyHookInput
		json.Unmarshal([]byte(bad), &in)
		if _, ok := agyAskRequest(in); ok {
			t.Fatalf("held %s", bad)
		}
	}
}

// The answers reach agy as its own "A<n>:" lines, checked against the
// question by hookDecision first: an option that isn't one gives nothing.
func TestAgyAnswerReason(t *testing.T) {
	req := agyReq(t)
	r := hookReply{Behavior: "allow", Answers: map[string]string{"Which pet?": "Dog", "Colours?": "Red, Blue"}, Notes: map[string]string{"Which pet?": "a quiet one"}}
	got := agyAnswerReason(req, hookDecision(req, r))
	want := transcript.AgyAnsweredInCCS + "\nA1: Dog (note: a quiet one)\nA2: Red, Blue"
	if got != want {
		t.Fatalf("reason = %q, want %q", got, want)
	}
	r.Answers["Which pet?"] = "Parrot"
	if d := hookDecision(req, r); d != nil {
		t.Fatalf("an answer that isn't an option was taken: %v", d)
	}
	other := hookReply{Behavior: "allow", Answers: map[string]string{"Which pet?": "a hamster", "Colours?": "Red"}, Other: []string{"Which pet?"}}
	if got := agyAnswerReason(req, hookDecision(req, other)); !strings.Contains(got, "\nA1: a hamster\nA2: Red") {
		t.Fatalf("free text = %q", got)
	}
}

// With nothing holding prompts, agy shows the question as usual; a call
// that isn't an ask_question gets no output, so agy decides as it would.
func TestAgyQuestionHookWithoutHolder(t *testing.T) {
	var out bytes.Buffer
	agyQuestionHook(strings.NewReader(agyInput), &out)
	if strings.TrimSpace(out.String()) != `{"decision":"allow"}` {
		t.Fatalf("no holder: %q", out.String())
	}
	out.Reset()
	agyQuestionHook(strings.NewReader(strings.Replace(agyInput, `"ask_question"`, `"run_command"`, 1)), &out)
	if out.Len() != 0 {
		t.Fatalf("another tool: %q", out.String())
	}
}

// Installing adds ccs's named hook after the user's own, in their order,
// keeps the old file beside it, and does nothing a second time; uninstalling
// takes only ccs's out.
func TestEditAgyHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "hooks.json")
	old := agyHooksPath
	agyHooksPath = func() string { return path }
	t.Cleanup(func() { agyHooksPath = old })
	os.MkdirAll(filepath.Dir(path), 0o700)
	mine := `{"zeta":{"Stop":[{"type":"command","command":"z"}]},"alpha":{"PreToolUse":[{"matcher":"run_command","hooks":[{"command":"a"}]}]}}`
	os.WriteFile(path, []byte(mine), 0o600)

	if AgyHookInstalled() {
		t.Fatal("installed before install")
	}
	if changed, err := editAgyHooks(true); err != nil || !changed {
		t.Fatalf("install: %v %v", changed, err)
	}
	if !AgyHookInstalled() {
		t.Fatal("not installed after install")
	}
	b, _ := os.ReadFile(path)
	keys, _, err := orderedObject(b)
	if err != nil || strings.Join(keys, ",") != "zeta,alpha,"+agyHookName+","+agyInboxHookName {
		t.Fatalf("keys = %v (%v)\n%s", keys, err, b)
	}
	if !strings.Contains(string(b), `"matcher": "ask_question"`) || !strings.Contains(string(b), "hook agy-question") {
		t.Fatalf("entry:\n%s", b)
	}
	if bak, _ := os.ReadFile(path + ".before-ccs-hook"); string(bak) != mine {
		t.Fatalf("backup = %s", bak)
	}
	if changed, err := editAgyHooks(true); err != nil || changed {
		t.Fatalf("second install changed it: %v %v", changed, err)
	}
	if changed, err := editAgyHooks(false); err != nil || !changed {
		t.Fatalf("uninstall: %v %v", changed, err)
	}
	b, _ = os.ReadFile(path)
	keys, vals, _ := orderedObject(b)
	if strings.Join(keys, ",") != "zeta,alpha" || compactJSON(vals[1]) != `{"PreToolUse":[{"hooks":[{"command":"a"}],"matcher":"run_command"}]}` {
		t.Fatalf("after uninstall:\n%s", b)
	}
	if changed, _ := editAgyHooks(false); changed {
		t.Fatal("second uninstall changed it")
	}
}

// A held agy question is never settled by its session's status, since its
// tab can't show it while it's held; only the session ending lets it go.
func TestAgyPromptNotSettledByStatus(t *testing.T) {
	h := NewHolder(HoldConfig{Who: "test"})
	req := agyReq(t)
	p := &heldPrompt{id: "p1", req: req, at: h.cfg.Now().Add(-tabGrace * 2)}
	live := map[string]sessions.LiveSession{req.SessionID: {Stat: sessions.SessionStat{Status: "idle", Since: h.cfg.Now()}}}
	if why := h.settled(p, live, h.cfg.Now()); why != "" {
		t.Fatalf("an agy question was settled by its status: %q", why)
	}
	p.req.Agent = "" // a Claude Code prompt in the same state was answered in its tab
	if why := h.settled(p, live, h.cfg.Now()); why == "" {
		t.Fatal("the Claude Code case changed")
	}
}
