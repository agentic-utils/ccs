package mcp

// `ccs hook codex-question` is a Codex PreToolUse hook on its question
// tools (request_user_input_async, request_user_input). Codex has no way for
// another program to answer a question its TUI shows, but it runs PreToolUse
// hooks before the question appears, with the questions as data, and a
// hook's deny reaches the model as the call's output, reason and all. So,
// as for agy (agyhook.go), the hook hands the question to whatever holds
// prompts as an AskUserQuestion and, once it's answered there, refuses the
// call with the answers ("A1: …"), which the model reads and carries on
// with. Measured with Codex 0.166.0: the tab shows "Blocked by hook" with
// the reason, and the model goes on with the answer.
//
// While ccs holds the question Codex's tab shows only "Running hook", with
// nothing to answer. Letting it go (^X O in the TUI, the page's "in its
// tab", the holder going with nobody to take over, the session ending)
// prints nothing, and Codex then shows its question panel as usual.
// Anything unexpected does too.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// codexHookInput is the part of Codex's PreToolUse input ccs uses.
type codexHookInput struct {
	SessionID string          `json:"session_id"`
	Cwd       string          `json:"cwd"`
	Event     string          `json:"hook_event_name"`
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
}

// codexAskRequest is Codex's question as the hold takes it: an
// AskUserQuestion of the thread, marked as Codex's. A question with no
// options is still asked: the menu's own text field answers it.
func codexAskRequest(in codexHookInput) (hookRequest, bool) {
	if in.Event != "PreToolUse" || !transcript.IsCodexQuestionTool(in.ToolName) || !codexThreadID(in.SessionID) {
		return hookRequest{}, false
	}
	qs := transcript.CodexQuestions(in.ToolInput)
	if len(qs) == 0 {
		return hookRequest{}, false
	}
	type option struct {
		Label       string `json:"label"`
		Description string `json:"description,omitempty"`
	}
	type question struct {
		Question string   `json:"question"`
		Header   string   `json:"header,omitempty"`
		Options  []option `json:"options"`
	}
	var ask struct {
		Questions []question `json:"questions"`
	}
	// The hold keys choices and notes by wording. When wording repeats,
	// number the whole set so no generated label can match another prompt.
	seen := make(map[string]bool)
	number := false
	for _, q := range qs {
		if seen[q.Question] {
			number = true
			break
		}
		seen[q.Question] = true
	}
	for i, q := range qs {
		aq := question{Question: q.Question, Header: q.Header, Options: []option{}}
		if number {
			aq.Question = fmt.Sprintf("%d. %s", i+1, q.Question)
		}
		for _, o := range q.Options {
			aq.Options = append(aq.Options, option{o.Label, o.Description})
		}
		ask.Questions = append(ask.Questions, aq)
	}
	input, _ := json.Marshal(ask)
	return hookRequest{SessionID: in.SessionID, Cwd: in.Cwd, Event: "PreToolUse", ToolName: "AskUserQuestion", ToolInput: input, Agent: transcript.KindCodex}, true
}

// codexThreadID: a Codex thread id, a UUID.
func codexThreadID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, r := range id {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if r != '-' {
				return false
			}
		case !strings.ContainsRune("0123456789abcdefABCDEF", r):
			return false
		}
	}
	return true
}

// codexQuestionHook reads Codex's PreToolUse input and prints its decision:
// deny with the answers once ccs answers, deny with ccs's message when it's
// declined, else nothing, so Codex shows the question in its tab.
func codexQuestionHook(stdin io.Reader, stdout io.Writer) {
	raw, err := io.ReadAll(io.LimitReader(stdin, 4<<20))
	if err != nil {
		return
	}
	var in codexHookInput
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	req, ok := codexAskRequest(in)
	if !ok {
		return
	}
	reply := agyHold(req) // the same hand-off and redial as agy's
	if reply == nil {
		return
	}
	deny := func(reason string) {
		out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason,
		}})
		fmt.Fprintln(stdout, string(out))
	}
	decision := hookDecision(req, *reply)
	switch b, _ := decision["behavior"].(string); b {
	case "deny":
		msg, _ := decision["message"].(string)
		deny(msg)
	case "allow":
		if reason := agyAnswerReason(req, decision); reason != "" {
			deny(reason)
		}
	}
}

// codexHooksPath is Codex's user hooks file. Stubbed in tests.
var codexHooksPath = func() string {
	return filepath.Join(transcript.CodexHome(), "hooks.json")
}

// codexHookEntry is ccs's PreToolUse entry in Codex's hooks.json, with
// hookTimeout (seconds), long enough to hold a question.
func codexHookEntry(command string) map[string]any {
	return map[string]any{
		"matcher": strings.Join(transcript.CodexQuestionTools, "|"),
		"hooks": []any{map[string]any{
			"type": "command", "command": command, "timeout": hookTimeout,
			"statusMessage": "Holding the question for ccs",
		}},
	}
}

// isCodexHookEntry says whether a PreToolUse entry runs ccs's question hook.
func isCodexHookEntry(raw json.RawMessage) bool {
	var e struct {
		Hooks []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	}
	json.Unmarshal(raw, &e)
	for _, h := range e.Hooks {
		if strings.HasSuffix(strings.TrimSpace(h.Command), " hook codex-question") {
			return true
		}
	}
	return false
}

// runCodexHookInstall is `ccs hook install --codex` and `ccs hook
// uninstall --codex`. Codex runs a new hook only once the user trusts it,
// so installing ends with how to.
func runCodexHookInstall(install, printOnly bool, stdout, stderr io.Writer) int {
	path := codexHooksPath()
	if printOnly {
		b, _ := json.MarshalIndent(map[string]any{"hooks": map[string]any{"PreToolUse": []any{codexHookEntry(hookCommandFor("codex-question"))}}}, "", "  ")
		fmt.Fprintf(stdout, "add this entry to %s:\n%s\n", sessions.TildePath(path), b)
		return 0
	}
	changed, err := editCodexHooks(install)
	if err != nil {
		fmt.Fprintln(stderr, "ccs hook:", err)
		return 1
	}
	switch {
	case install && changed:
		fmt.Fprintf(stdout, "added ccs's question hook to %s. Codex runs it once you trust it: start codex, and it says the hook needs review; approve it in /hooks. Codex's questions then come to ccs while it runs.\n", sessions.TildePath(path))
	case install:
		fmt.Fprintf(stdout, "%s already runs ccs's question hook (if codex says it needs review, approve it in /hooks)\n", sessions.TildePath(path))
	case changed:
		fmt.Fprintf(stdout, "removed ccs's question hook from %s\n", sessions.TildePath(path))
	default:
		fmt.Fprintf(stdout, "%s doesn't run ccs's question hook\n", sessions.TildePath(path))
	}
	return 0
}

// CodexHookInstalled says whether Codex's hooks.json runs ccs's question
// hook (trusted or not: Codex keeps that in its config.toml).
func CodexHookInstalled() bool {
	b, err := os.ReadFile(codexHooksPath())
	if err != nil {
		return false
	}
	var f struct {
		Hooks struct {
			Pre []json.RawMessage `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if json.Unmarshal(b, &f) != nil {
		return false
	}
	for _, e := range f.Hooks.Pre {
		if isCodexHookEntry(e) {
			return true
		}
	}
	return false
}

// editCodexHooks adds (install) or removes ccs's entry in Codex's
// hooks.json. Codex trusts each hook by its place in the file
// (pre_tool_use:<entry>:<hook>), so ccs's entry goes last and every other
// entry keeps its place and its text as written; the file as it was is kept
// beside it as .before-ccs-hook. changed is false when there was nothing to
// do.
func editCodexHooks(install bool) (changed bool, err error) {
	path := codexHooksPath()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	keys, vals, err := orderedObject(b)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	hi := indexOf(keys, "hooks")
	var hkeys []string
	var hvals []json.RawMessage
	if hi >= 0 {
		if hkeys, hvals, err = orderedObject(vals[hi]); err != nil {
			return false, fmt.Errorf("%s: hooks: %w", path, err)
		}
	}
	pi := indexOf(hkeys, "PreToolUse")
	var pre []json.RawMessage
	if pi >= 0 {
		if err := json.Unmarshal(hvals[pi], &pre); err != nil {
			return false, fmt.Errorf("%s: hooks.PreToolUse: %w", path, err)
		}
	}
	entry, _ := json.Marshal(codexHookEntry(hookCommandFor("codex-question")))
	at := -1
	for i, e := range pre {
		if isCodexHookEntry(e) {
			at = i
		}
	}
	switch {
	case install && at >= 0 && compactJSON(pre[at]) == compactJSON(entry):
		return false, nil
	case install && at >= 0:
		pre[at] = entry
	case install:
		pre = append(pre, entry)
	case at < 0:
		return false, nil
	default:
		pre = append(pre[:at], pre[at+1:]...)
	}
	preRaw := rawArray(pre)
	switch {
	case pi >= 0:
		hvals[pi] = preRaw
	default:
		hkeys, hvals = append(hkeys, "PreToolUse"), append(hvals, preRaw)
	}
	hooksRaw := json.RawMessage(writeRawObject(hkeys, hvals))
	if hi >= 0 {
		vals[hi] = hooksRaw
	} else {
		keys, vals = append(keys, "hooks"), append(vals, hooksRaw)
	}
	out := writeRawObject(keys, vals)
	if len(b) > 0 {
		if err := os.WriteFile(path+".before-ccs-hook", b, 0o600); err != nil {
			return false, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	tmp := path + ".ccs-" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return false, err
	}
	return true, os.Rename(tmp, path)
}

func indexOf(keys []string, k string) int {
	for i, x := range keys {
		if x == k {
			return i
		}
	}
	return -1
}

// rawArray joins raw JSON values into an array, each as written.
func rawArray(vals []json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	b.WriteString("[")
	for i, v := range vals {
		if i > 0 {
			b.WriteString(",")
		}
		b.Write(v)
	}
	b.WriteString("]")
	return b.Bytes()
}

// writeRawObject writes keys and raw values as an indented JSON object,
// keeping each value's own key order (json.Indent never reorders).
func writeRawObject(keys []string, vals []json.RawMessage) []byte {
	var b bytes.Buffer
	b.WriteString("{")
	for i, k := range keys {
		if i > 0 {
			b.WriteString(",")
		}
		kb, _ := json.Marshal(k)
		var v bytes.Buffer
		if json.Indent(&v, vals[i], "  ", "  ") != nil {
			v.Reset()
			v.Write(vals[i])
		}
		b.WriteString("\n  " + string(kb) + ": " + v.String())
	}
	if len(keys) > 0 {
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	return b.Bytes()
}
