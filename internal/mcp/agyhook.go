package mcp

// `ccs hook agy-question` is an agy PreToolUse hook on its ask_question
// tool. agy has no way for another program to answer a question it shows
// (its own answer call needs a token it never hands out), but it runs
// PreToolUse hooks before the question appears, with the questions as data,
// and a hook's "deny" reaches the model as the call's error, reason and all.
// So the hook hands the question to whatever holds prompts (the TUI, or ccs
// serve) as an AskUserQuestion, the same held menu Claude Code's questions
// get, and once it's answered there it refuses the call with the answers in
// agy's own words ("A1: …"), which the model reads and carries on with.
// Measured with agy 1.5.29: the call shows as "Error: tool call denied by
// pre-tool hook: <reason>" in its tab and transcript, and the model goes on
// with the answer.
//
// Unlike Claude Code, agy shows the question only once the hook has let
// the call through, so while ccs holds it the tab shows nothing to answer.
// Letting it go (^X O in the TUI, the page's "in its tab", the holder going
// with nobody to take over, the session ending) prints "allow", and agy then
// shows its question in the tab as usual. Anything unexpected does too:
// the hook never keeps a question from its tab.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// agyHookInput is the part of agy's PreToolUse input ccs uses.
type agyHookInput struct {
	ConversationID string `json:"conversationId"`
	Cwd            string `json:"cwd"`
	Event          string `json:"hookEventName"`
	ToolCall       struct {
		ID   string          `json:"id"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"toolCall"`
}

// agyQuestionsArg is the questions argument of an ask_question call.
func agyQuestionsArg(args json.RawMessage) []transcript.AgyQuestion {
	var in struct {
		Questions json.RawMessage `json:"questions"`
	}
	if json.Unmarshal(args, &in) != nil || len(in.Questions) == 0 {
		return nil
	}
	return transcript.AgyQuestions(in.Questions)
}

// agyAskRequest is agy's question as the hold takes it: an AskUserQuestion
// of the conversation, marked as agy's.
func agyAskRequest(in agyHookInput) (hookRequest, bool) {
	if in.Event != "PreToolUse" || in.ToolCall.Name != "ask_question" || !transcript.AgyConvID.MatchString(in.ConversationID) {
		return hookRequest{}, false
	}
	qs := agyQuestionsArg(in.ToolCall.Args)
	if len(qs) == 0 {
		return hookRequest{}, false
	}
	type option struct {
		Label string `json:"label"`
	}
	type question struct {
		Question    string   `json:"question"`
		MultiSelect bool     `json:"multiSelect"`
		Options     []option `json:"options"`
	}
	var ask struct {
		Questions []question `json:"questions"`
	}
	for _, q := range qs {
		aq := question{Question: q.Question, MultiSelect: q.MultiSelect}
		for _, o := range q.Options {
			aq.Options = append(aq.Options, option{o})
		}
		ask.Questions = append(ask.Questions, aq)
	}
	input, _ := json.Marshal(ask)
	return hookRequest{SessionID: in.ConversationID, Cwd: in.Cwd, Event: "PreToolUse", ToolName: "AskUserQuestion", ToolInput: input, Agent: transcript.KindAgy}, true
}

// agyAnswerReason is the reason the refusal gives agy's model: its answers
// numbered as agy's own result numbers them ("A1: …", several choices joined
// by ", ", free text as written), notes after them. It comes from the
// AskUserQuestion input hookDecision filled in, so only answers the hook
// itself checked against the question reach agy.
func agyAnswerReason(req hookRequest, decision map[string]any) string {
	input, _ := decision["updatedInput"].(map[string]any)
	answers, _ := input["answers"].(map[string]any)
	notes, _ := input["annotations"].(map[string]any)
	var in askInput
	if json.Unmarshal(req.ToolInput, &in) != nil || len(answers) == 0 {
		return ""
	}
	lines := []string{transcript.AgyAnsweredInCCS}
	for i, q := range in.Questions {
		a, _ := answers[q.Question].(string)
		line := fmt.Sprintf("A%d: %s", i+1, a)
		if n, ok := notes[q.Question].(map[string]any); ok {
			if s, _ := n["notes"].(string); s != "" {
				line += " (note: " + s + ")"
			}
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// agyQuestionHook reads agy's PreToolUse input and prints its decision:
// deny with the answers once ccs answers, deny with ccs's message when it's
// declined, else allow, so agy shows the question in its tab. Nothing at
// all for a call that isn't an ask_question: agy then decides as usual.
func agyQuestionHook(stdin io.Reader, stdout io.Writer) {
	raw, err := io.ReadAll(io.LimitReader(stdin, 4<<20))
	if err != nil {
		return
	}
	var in agyHookInput
	if json.Unmarshal(raw, &in) != nil || in.ToolCall.Name != "ask_question" {
		return
	}
	emit := func(v map[string]any) {
		out, _ := json.Marshal(v)
		fmt.Fprintln(stdout, string(out))
	}
	show := map[string]any{"decision": "allow"} // agy shows the question as usual
	req, ok := agyAskRequest(in)
	if !ok {
		emit(show)
		return
	}
	reply := agyHold(req)
	if reply == nil {
		emit(show)
		return
	}
	decision := hookDecision(req, *reply)
	switch b, _ := decision["behavior"].(string); b {
	case "deny":
		msg, _ := decision["message"].(string)
		emit(map[string]any{"decision": "deny", "reason": msg})
	case "allow":
		if reason := agyAnswerReason(req, decision); reason != "" {
			emit(map[string]any{"decision": "deny", "reason": reason})
			return
		}
		emit(show)
	default:
		emit(show)
	}
}

// agyHold hands req to the holder and waits for its final reply, nil when
// there's no decision: no holder, let go, the deadline, or agy gone (the
// hook's parent changed). A holder going away hands it on, as for Claude
// Code's prompts.
func agyHold(req hookRequest) *hookReply {
	deadline := hookNow().Add(hookMaxWait)
	parent := hookParent()
	reply, held, _ := hookOnce(req, 0, deadline)
	for !held && handoffPending() && hookNow().Before(deadline) {
		hookSleep(hookRedial)
		if hookParent() != parent {
			return nil
		}
		reply, held, _ = hookOnce(req, 0, deadline)
	}
	if !held {
		return nil
	}
	for reply == nil {
		if hookNow().After(deadline) {
			return nil
		}
		hookSleep(hookRedial)
		if hookParent() != parent {
			return nil // agy has gone: nothing is left to answer
		}
		reply, held, _ = hookOnce(req, 0, deadline)
		if !held && !handoffPending() {
			return nil // nothing holds prompts any more: its tab asks
		}
	}
	return reply
}

// agyHooksPath is agy's user hooks file. Stubbed in tests.
var agyHooksPath = func() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "config", "hooks.json")
}

// agyHookName is the named hook ccs adds to agy's hooks.json.
const agyHookName = "ccs-ask-question"

// agyHookEntry is ccs's named hook: PreToolUse on ask_question, running
// command, with hookTimeout (agy's default is 30 seconds, far too short to
// hold a question).
func agyHookEntry(command string) map[string]any {
	return map[string]any{"PreToolUse": []any{map[string]any{
		"matcher": "ask_question",
		"hooks":   []any{map[string]any{"type": "command", "command": command, "timeout": hookTimeout}},
	}}}
}

// agyNamedHook is one of the named hooks ccs keeps in agy's hooks.json.
type agyNamedHook struct {
	name  string
	entry map[string]any
}

// agyHooks are ccs's named hooks in agy's hooks.json, in the order they're
// added: the question hook and the inbox hook (agyinbox.go). A new one goes
// in agyHookNames too, so the out-of-date check covers it.
func agyHooks() []agyNamedHook {
	return []agyNamedHook{
		{agyHookName, agyHookEntry(hookCommandFor("agy-question"))},
		{agyInboxHookName, agyInboxEntry(hookCommandFor("agy-inbox"))},
	}
}

// runAgyHookInstall is `ccs hook install --agy` and `ccs hook uninstall
// --agy`: ccs's question and inbox hooks in agy's hooks.json. agy loads
// hooks.json again for each turn, so running sessions pick them up at their
// next one.
func runAgyHookInstall(install, printOnly bool, stdout, stderr io.Writer) int {
	path := agyHooksPath()
	if printOnly {
		all := map[string]any{}
		for _, h := range agyHooks() {
			all[h.name] = h.entry
		}
		b, _ := json.MarshalIndent(all, "", "  ")
		fmt.Fprintf(stdout, "add this to %s:\n%s\n", sessions.TildePath(path), b)
		return 0
	}
	changed, err := editAgyHooks(install)
	if err != nil {
		fmt.Fprintln(stderr, "ccs hook:", err)
		return 1
	}
	switch {
	case install && changed:
		fmt.Fprintf(stdout, "added ccs's question and inbox hooks to %s: agy's questions now come to ccs while it runs, and agy is told when messages wait in its ccs inbox (from each session's next turn)\n", sessions.TildePath(path))
	case install:
		fmt.Fprintf(stdout, "%s already runs ccs's question and inbox hooks\n", sessions.TildePath(path))
	case changed:
		fmt.Fprintf(stdout, "removed ccs's question and inbox hooks from %s\n", sessions.TildePath(path))
	default:
		fmt.Fprintf(stdout, "%s doesn't run ccs's hooks\n", sessions.TildePath(path))
	}
	return 0
}

// AgyHookInstalled says whether agy's hooks.json runs ccs's question hook.
func AgyHookInstalled() bool { return agyHookPresent(agyHookName) }

// agyHookPresent says whether agy's hooks.json has the named hook.
func agyHookPresent(name string) bool {
	hooks, ok := agyHooksFile()
	if !ok {
		return false
	}
	_, there := hooks[name]
	return there
}

// agyHooksFile is agy's hooks.json by hook name; ok is false when it can't
// be read or isn't a JSON object.
func agyHooksFile() (hooks map[string]json.RawMessage, ok bool) {
	b, err := os.ReadFile(agyHooksPath())
	if err != nil {
		return nil, false
	}
	if json.Unmarshal(b, &hooks) != nil {
		return nil, false
	}
	return hooks, true
}

// agyHookNames are the names of ccs's hooks in agy's hooks.json (agyHooks),
// in the order they're added.
var agyHookNames = []string{agyHookName, agyInboxHookName}

// agyHookStates says which of ccs's named hooks agy's hooks.json has; ok is
// false when it can't be read.
func agyHookStates() (installed map[string]bool, ok bool) {
	hooks, ok := agyHooksFile()
	if !ok {
		return nil, false
	}
	installed = map[string]bool{}
	for _, name := range agyHookNames {
		_, installed[name] = hooks[name]
	}
	return installed, true
}

// AgyHooksOutOfDate is the names of ccs's hooks missing from agy's
// hooks.json while at least one of them is there: installed by a ccs that
// had fewer (before the inbox hook, say), so `ccs hook install --agy` adds
// the rest. None there is a choice, and an unreadable file says nothing:
// both nil.
func AgyHooksOutOfDate() []string {
	installed, ok := agyHookStates()
	if !ok {
		return nil
	}
	var missing []string
	some := false
	for _, name := range agyHookNames {
		if installed[name] {
			some = true
		} else {
			missing = append(missing, name)
		}
	}
	if !some {
		return nil
	}
	return missing
}

// formatAgyHookStatus is agy's part of `ccs hook status`, empty when none of
// ccs's hooks are in agy's hooks.json (never installed is a choice) or it
// can't be read: a row a hook, and what to run when any is missing. bad
// counts the missing ones.
func formatAgyHookStatus(colour bool) (string, int) {
	installed, ok := agyHookStates()
	if !ok || !slices.ContainsFunc(agyHookNames, func(n string) bool { return installed[n] }) {
		return "", 0
	}
	rows := make([]hookChange, 0, len(agyHookNames))
	bad := 0
	for _, name := range agyHookNames {
		c := hookInstalled
		if !installed[name] {
			c, bad = hookMissing, bad+1
		}
		rows = append(rows, hookChange{Event: name, Change: c})
	}
	var b strings.Builder
	hookRows(&b, agyHooksPath(), rows, colour)
	if bad > 0 {
		b.WriteString("run ccs hook install --agy to add them\n")
	}
	return b.String(), bad
}

// editAgyHooks adds (install) or removes ccs's named hooks (agyHooks) in
// agy's hooks.json, keeping every other hook and their order, with the file
// as it was kept beside it as .before-ccs-hook. changed is false when there
// was nothing to do.
func editAgyHooks(install bool) (changed bool, err error) {
	path := agyHooksPath()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	keys, vals, err := orderedObject(b)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	for _, h := range agyHooks() {
		entry, _ := json.Marshal(h.entry)
		at := slices.Index(keys, h.name)
		switch {
		case install && at >= 0 && compactJSON(vals[at]) == string(entry):
		case install && at >= 0:
			vals[at], changed = entry, true
		case install:
			keys, vals, changed = append(keys, h.name), append(vals, entry), true
		case at >= 0:
			keys, vals, changed = slices.Delete(keys, at, at+1), slices.Delete(vals, at, at+1), true
		}
	}
	if !changed {
		return false, nil
	}
	out := writeOrderedObject(keys, vals)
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

// orderedObject reads a JSON object's keys and values in their order; an
// empty file is an empty object.
func orderedObject(b []byte) ([]string, []json.RawMessage, error) {
	if strings.TrimSpace(string(b)) == "" {
		return nil, nil, nil
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, nil, err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	if _, err := dec.Token(); err != nil {
		return nil, nil, err
	}
	var keys []string
	var vals []json.RawMessage
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		k, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		keys, vals = append(keys, k), append(vals, v)
	}
	return keys, vals, nil
}

// writeOrderedObject writes keys and values as an indented JSON object.
func writeOrderedObject(keys []string, vals []json.RawMessage) []byte {
	var b strings.Builder
	b.WriteString("{")
	for i, k := range keys {
		if i > 0 {
			b.WriteString(",")
		}
		kb, _ := json.Marshal(k)
		var v any
		json.Unmarshal(vals[i], &v)
		vb, _ := json.MarshalIndent(v, "  ", "  ")
		b.WriteString("\n  " + string(kb) + ": " + string(vb))
	}
	if len(keys) > 0 {
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	return []byte(b.String())
}

func compactJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}
