package decisions

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

type obj = map[string]any

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

const (
	sess   = "11111111-0000-4000-8000-000000000001"
	branch = "11111111-0000-4000-8000-000000000002"
)

func projectFile(id string) string {
	return filepath.Join(transcript.GetProjectsDir(), "-made-up-shop", id+".jsonl")
}

func name(n string) string {
	return js(obj{"type": "custom-title", "customTitle": n, "sessionId": sess})
}

func said(ts, text string) string {
	return js(obj{"type": "assistant", "timestamp": ts, "cwd": "/made-up/shop", "message": obj{"id": "m" + ts, "role": "assistant", "model": "claude-opus-5-5", "content": []obj{{"type": "text", "text": text}}}})
}

func typed(ts, text string) string {
	return js(obj{"type": "user", "timestamp": ts, "cwd": "/made-up/shop", "message": obj{"role": "user", "content": text}})
}

func question(q, header string, multi bool, options ...string) obj {
	var opts []obj
	for _, o := range options {
		label, desc, _ := strings.Cut(o, "|")
		opts = append(opts, obj{"label": label, "description": desc})
	}
	return obj{"question": q, "header": header, "multiSelect": multi, "options": opts}
}

func asks(ts, id string, questions ...obj) string {
	return js(obj{"type": "assistant", "timestamp": ts, "cwd": "/made-up/shop", "message": obj{"id": "a" + id, "role": "assistant", "model": "claude-opus-5-5", "usage": obj{"input_tokens": 10}, "content": []obj{{"type": "tool_use", "id": id, "name": "AskUserQuestion", "input": obj{"questions": questions}}}}})
}

func answered(ts, id string, answers, notes map[string]string) string {
	ann := obj{}
	for q, n := range notes {
		ann[q] = obj{"notes": n}
	}
	return js(obj{"type": "user", "timestamp": ts, "cwd": "/made-up/shop", "toolUseResult": obj{"answers": answers, "annotations": ann},
		"message": obj{"role": "user", "content": []obj{{"type": "tool_result", "tool_use_id": id, "content": "User has answered your questions."}}}})
}

func result(ts, id, text string, failed bool) string {
	return js(obj{"type": "user", "timestamp": ts, "cwd": "/made-up/shop",
		"message": obj{"role": "user", "content": []obj{{"type": "tool_result", "tool_use_id": id, "content": text, "is_error": failed}}}})
}

// forked is line as a branch's transcript copies it.
func forked(line, from string) string {
	var v obj
	json.Unmarshal([]byte(line), &v)
	v["forkedFrom"] = obj{"sessionId": from, "messageUuid": "u"}
	return js(v)
}

const mergeQ = "Two changes passed alone and broke main together. How should we merge?"

func mergeAsk(ts, id string) string {
	return asks(ts, id, question(mergeQ, "Merging", false,
		"A merge queue (Recommended)|Tests queued changes together.", "Up-to-date branches|Everyone rebases.", "Leave it"))
}

func TestReadClaudeAnswer(t *testing.T) {
	fresh(t)
	write(t, projectFile(sess),
		typed("2026-03-02T10:00:00Z", "sort out merging"),
		name("shop-orchestrator"),
		said("2026-03-02T10:01:00Z", "I looked at the last week.\n\nMain broke twice in a day. Both changes had passed on their own."),
		mergeAsk("2026-03-02T10:01:01Z", "toolu_a"),
		answered("2026-03-02T10:05:00Z", "toolu_a", map[string]string{mergeQ: "A merge queue (Recommended)"}, map[string]string{mergeQ: "Nothing to look after."}),
	)
	if r := read(t); r.Added != 1 || !r.First {
		t.Fatalf("%+v", r)
	}
	d := one(t)
	want := Decision{
		ID: d.ID, Title: "Merging: A merge queue", Question: mergeQ,
		Context: "Main broke twice in a day. Both changes had passed on their own.",
		Options: []Option{
			{Label: "A merge queue", Description: "Tests queued changes together.", Chosen: true, Recommended: true},
			{Label: "Up-to-date branches", Description: "Everyone rebases."}, {Label: "Leave it"},
		},
		Why: "Nothing to look after.", By: ByUser, Via: ViaTab, At: time.Date(2026, 3, 2, 10, 5, 0, 0, time.UTC),
		Session: "shop-orchestrator", SessionID: sess, Agent: "claude", Model: "claude-opus-5-5", Cwd: "/made-up/shop",
	}
	if d.ID == "" || !reflect.DeepEqual(d, want) {
		t.Fatalf("got  %+v\nwant %+v", d, want)
	}
	if d.Repo() != "shop" {
		t.Fatalf("repo %q", d.Repo())
	}
	for p, mode := range map[string]os.FileMode{Dir(): 0o700, monthPath(d.At): 0o600, readPath(): 0o600} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v %v, want %v", p, info.Mode(), err, mode)
		}
	}
}

// Answered in ccs: Claude Code records its hook's decision.
func TestReadAnsweredInCCS(t *testing.T) {
	fresh(t)
	write(t, projectFile(sess),
		mergeAsk("2026-03-02T10:01:01Z", "toolu_a"),
		js(obj{"type": "attachment", "timestamp": "2026-03-02T10:04:59Z", "attachment": obj{"type": "hook_permission_decision", "decision": "allow", "toolUseID": "toolu_a", "hookEvent": "PermissionRequest"}}),
		answered("2026-03-02T10:05:00Z", "toolu_a", map[string]string{mergeQ: "Leave it"}, nil),
	)
	read(t)
	if d := one(t); d.Via != ViaCCS || d.By != ByUser || d.Why != "" {
		t.Fatalf("%+v", d)
	}
}

func TestReadSkipsWhatWasNotDecided(t *testing.T) {
	fresh(t)
	write(t, projectFile(sess),
		mergeAsk("2026-03-02T10:00:00Z", "toolu_a"),
		result("2026-03-02T10:00:10Z", "toolu_a", "The user doesn't want to proceed with this tool use.", true), // declined
		mergeAsk("2026-03-02T10:01:00Z", "toolu_b"),
		answered("2026-03-02T10:01:10Z", "toolu_b", map[string]string{mergeQ: "why did it break?"}, nil), // asked back
		mergeAsk("2026-03-02T10:02:00Z", "toolu_c"),
		answered("2026-03-02T10:02:10Z", "toolu_c", map[string]string{}, nil),                                           // nothing picked
		said("2026-03-02T10:03:00Z", `The "AskUserQuestion" tool asks things.`),                                         // only named
		typed("2026-03-02T10:03:10Z", `{"type":"tool_use","name":"AskUserQuestion","id":"toolu_x"} "type":"assistant"`), // quoted
		mergeAsk("2026-03-02T10:04:00Z", "toolu_d"),                                                                     // still waiting
	)
	read(t)
	if ds := load(t); len(ds) != 0 {
		t.Fatalf("%+v", ds)
	}
}

func TestReadSeveralQuestionsAndChoices(t *testing.T) {
	fresh(t)
	const which, days = "Which reports do we keep?", "How long do we keep them?"
	write(t, projectFile(sess),
		asks("2026-03-02T10:00:00Z", "toolu_a", question(which, "Reports", true, "Sales, weekly", "Stock", "Returns"), question(days, "Keep for", false, "30 days", "90 days")),
		answered("2026-03-02T10:00:10Z", "toolu_a", map[string]string{which: "Sales, weekly, Returns, and the tax one", days: "a year, for the accountant"}, nil))
	read(t)
	got := map[string][]string{}
	for _, d := range load(t) {
		got[d.Question] = d.Chosen()
		if d.Question == days && (d.Other == "" || d.Title != "Keep for: a year, for the accountant") {
			t.Errorf("own words: %+v", d)
		}
	}
	want := map[string][]string{which: {"Sales, weekly", "Returns", "and the tax one"}, days: {"a year, for the accountant"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// Older transcripts, and pruned ones, have the answers only as text.
func TestReadAnswersFromText(t *testing.T) {
	fresh(t)
	const a, b = `Which "colour"?`, "Which size?"
	write(t, projectFile(sess),
		asks("2026-03-02T10:00:00Z", "toolu_a", question(a, "Colour", false, "Red", "Blue"), question(b, "Size", false, "Small", "Large")),
		result("2026-03-02T10:00:10Z", "toolu_a", `Your questions have been answered: "`+a+`"="Blue" notes: it "matches", the logo, "`+b+`"="Large". You can now continue with these answers in mind.`, false))
	read(t)
	got := map[string][2]string{}
	for _, d := range load(t) {
		got[d.Question] = [2]string{strings.Join(d.Chosen(), "|"), d.Why}
	}
	if want := (map[string][2]string{a: {"Blue", `it "matches", the logo`}, b: {"Large", ""}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// Running it again adds nothing, and only what was added is read: a
// question asked in one run and answered before the next keeps its context.
func TestReadCarriesOn(t *testing.T) {
	fresh(t)
	p := projectFile(sess)
	write(t, p, name("shop-orchestrator"),
		mergeAsk("2026-03-02T10:00:00Z", "toolu_a"),
		answered("2026-03-02T10:00:10Z", "toolu_a", map[string]string{mergeQ: "Leave it"}, nil),
		said("2026-03-02T11:00:00Z", "The queue would cost four minutes a merge."),
		mergeAsk("2026-03-02T11:00:01Z", "toolu_b"))
	if r := read(t); r.Added != 1 {
		t.Fatalf("%+v", r)
	}
	if r := read(t); r.Added != 0 || r.Files != 0 || r.First {
		t.Fatalf("nothing changed, yet %+v", r)
	}
	// The part already read is spoiled: reading it again would fail the test.
	data, _ := os.ReadFile(p)
	first := strings.Index(string(data), `{"cwd":"/made-up/shop","message":{"content":[{"text":"The queue`)
	if first < 0 {
		t.Fatal("fixture changed")
	}
	os.WriteFile(p, append([]byte(strings.Repeat("x", first-1)+"\n"), data[first:]...), 0o600)
	add(t, p, answered("2026-03-02T11:05:00Z", "toolu_b", map[string]string{mergeQ: "A merge queue (Recommended)"}, nil))
	if r := read(t); r.Added != 1 {
		t.Fatalf("%+v", r)
	}
	if d := load(t)[0]; d.Context != "The queue would cost four minutes a merge." || d.Session != "shop-orchestrator" || d.Cwd != "/made-up/shop" {
		t.Fatalf("%+v", d)
	}
	if err := Forget(); err != nil {
		t.Fatal(err)
	}
	if r := read(t); r.Added != 0 {
		t.Fatalf("read from the start, it added %d again", r.Added)
	}
}

// A line still being written is left for the next run.
func TestReadHalfWrittenLine(t *testing.T) {
	fresh(t)
	p := projectFile(sess)
	line := answered("2026-03-02T10:00:10Z", "toolu_a", map[string]string{mergeQ: "Leave it"}, nil)
	write(t, p, mergeAsk("2026-03-02T10:00:00Z", "toolu_a"))
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(line[:40])
	f.Close()
	if r := read(t); r.Added != 0 {
		t.Fatalf("%+v", r)
	}
	f, _ = os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(line[40:] + "\n")
	f.Close()
	if r := read(t); r.Added != 1 {
		t.Fatalf("%+v", r)
	}
}

// ccs prune rewrites a transcript shorter: it's read from the start again.
func TestReadShrunkTranscript(t *testing.T) {
	fresh(t)
	p := projectFile(sess)
	write(t, p, typed("2026-03-02T09:00:00Z", strings.Repeat("long ", 2000)))
	read(t)
	write(t, p, mergeAsk("2026-03-02T10:00:00Z", "toolu_a"), answered("2026-03-02T10:00:10Z", "toolu_a", map[string]string{mergeQ: "Leave it"}, nil))
	if r := read(t); r.Added != 1 {
		t.Fatalf("%+v", r)
	}
}

// Stopped part way, the next run finishes and repeats nothing.
func TestReadInterrupted(t *testing.T) {
	fresh(t)
	const files = 30
	for i := range files {
		id := fmt.Sprintf("22222222-0000-4000-8000-%012d", i)
		call := fmt.Sprintf("toolu_%d", i)
		write(t, projectFile(id), mergeAsk("2026-03-02T10:00:00Z", call), answered("2026-03-02T10:00:10Z", call, map[string]string{mergeQ: "Leave it"}, nil))
	}
	asked := 0
	r, err := Read(func() bool { asked++; return asked > 10 })
	if err != nil || r.Added == 0 || r.Added >= files {
		t.Fatalf("%+v %v", r, err)
	}
	if again := read(t); again.Added != files-r.Added {
		t.Fatalf("first %d, then %d, of %d", r.Added, again.Added, files)
	}
	if ds := load(t); len(ds) != files {
		t.Fatalf("%d decisions", len(ds))
	}
}

// Another ccs is reading: this one leaves it to it.
func TestReadOneAtATime(t *testing.T) {
	fresh(t)
	write(t, projectFile(sess), typed("2026-03-02T10:00:00Z", "hello"))
	inside := false
	_, err := Read(func() bool {
		if r, err := Read(nil); err != nil || !r.Busy {
			t.Errorf("a second reader: %+v %v", r, err)
		}
		inside = true
		return false
	})
	if err != nil || !inside {
		t.Fatal(inside, err)
	}
}

// A branch's transcript holds a copy of the question: one decision, the
// original session's, whichever is read first and even with only the branch
// left.
func TestReadBranchedSession(t *testing.T) {
	ask := mergeAsk("2026-03-02T10:00:00Z", "toolu_a")
	ans := answered("2026-03-02T10:00:10Z", "toolu_a", map[string]string{mergeQ: "Leave it"}, nil)
	for _, originalLeft := range []bool{true, false} {
		t.Run(fmt.Sprint(originalLeft), func(t *testing.T) {
			fresh(t)
			write(t, projectFile(branch), forked(ask, sess), forked(ans, sess),
				mergeAsk("2026-03-03T10:00:00Z", "toolu_b"), answered("2026-03-03T10:00:10Z", "toolu_b", map[string]string{mergeQ: "Leave it"}, nil))
			if originalLeft {
				write(t, projectFile(sess), ask, ans)
				old := time.Now().Add(-time.Hour) // the branch is read first
				os.Chtimes(projectFile(sess), old, old)
			}
			read(t)
			ds := load(t)
			if len(ds) != 2 || ds[0].SessionID != branch || ds[1].SessionID != sess {
				t.Fatalf("%+v", ds)
			}
		})
	}
}

// A subagent's question belongs to its session.
func TestReadSubagentQuestion(t *testing.T) {
	fresh(t)
	write(t, filepath.Join(strings.TrimSuffix(projectFile(sess), ".jsonl"), "subagents", "agent-a1.jsonl"),
		mergeAsk("2026-03-02T10:00:00Z", "toolu_a"), answered("2026-03-02T10:00:10Z", "toolu_a", map[string]string{mergeQ: "Leave it"}, nil))
	read(t)
	if d := one(t); d.SessionID != sess {
		t.Fatalf("%+v", d)
	}
}

func TestReadCodexAnswers(t *testing.T) {
	dir := fresh(t)
	const id = "01a264de-0000-7000-8000-000000000001"
	rec := func(ts, typ string, payload obj) string {
		return js(obj{"timestamp": ts, "type": typ, "payload": payload})
	}
	call := func(ts, id, q string, opts ...string) string {
		return rec(ts, "response_item", obj{"type": "function_call", "name": "request_user_input_async", "call_id": id,
			"arguments": js(obj{"questions": []obj{{"title": q, "options": opts}}})})
	}
	output := func(ts, id, out string) string {
		return rec(ts, "response_item", obj{"type": "function_call_output", "call_id": id, "output": out})
	}
	reply := js([]obj{{"answer": "Green", "question": "Which colour?", "questionItemId": `["request_user_input_async","a1",0]`}})
	write(t, filepath.Join(dir, "codex", "sessions", "2026", "03", "02", "rollout-2026-03-02T10-00-00-"+id+".jsonl"),
		rec("2026-03-02T10:00:00Z", "session_meta", obj{"id": id, "cwd": "/made-up/shop", "source": "cli"}),
		rec("2026-03-02T10:00:01Z", "response_item", obj{"type": "message", "role": "user", "content": []obj{{"type": "input_text", "text": "paint the shop"}}}),
		call("2026-03-02T10:00:02Z", "a1", "Which colour?", "Red", "Green"),
		output("2026-03-02T10:00:03Z", "a1", `{"accepted":true}`),
		rec("2026-03-02T10:00:20Z", "response_item", obj{"type": "message", "role": "user", "content": []obj{{"type": "input_text", "text": "<send_user_message_question_reply>" + reply + "</send_user_message_question_reply>"}}}),
		call("2026-03-02T10:01:00Z", "a2", "Which fruit?", "Apple", "Pear"),
		output("2026-03-02T10:01:20Z", "a2", "Tool call blocked by PreToolUse hook: "+transcript.AnsweredInCCS+"\nA1: Pear (note: ripe ones). Tool: request_user_input_async"),
		call("2026-03-02T10:02:00Z", "a3", "Which pet?", "Cat"))
	read(t)
	read(t)
	ds := load(t)
	if len(ds) != 2 {
		t.Fatalf("%+v", ds)
	}
	if d := ds[0]; d.Agent != "codex" || d.Via != ViaCCS || d.Why != "ripe ones" || !d.Options[1].Chosen || d.SessionID != id {
		t.Errorf("answered in ccs: %+v", d)
	}
	if d := ds[1]; d.Via != ViaTab || d.Title != "Which colour: Green" || !d.Options[1].Chosen {
		t.Errorf("answered in its tab: %+v", d)
	}
}

// agy numbers its calls from 0 in each conversation: the same step of two
// conversations is two decisions.
func TestReadAgyAnswers(t *testing.T) {
	dir := fresh(t)
	for _, id := range []string{"0e5a1b2c-0000-4000-8000-0000000000c1", "0e5a1b2c-0000-4000-8000-0000000000c2"} {
		write(t, filepath.Join(dir, "agy", "brain", id, ".system_generated", "logs", "transcript.jsonl"),
			`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-03-02T10:00:00Z","content":"<USER_REQUEST>\nask me\n</USER_REQUEST>"}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-03-02T10:00:01Z","tool_calls":[{"name":"ask_question","args":{"questions":"[{\"is_multi_select\":false,\"options\":[\"Red\",\"Green\"],\"question\":\"Which colour?\"}]"}}]}`,
			`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-03-02T10:00:02Z","content":"Created At: x\nCompleted At: y\nDuration: 6s\nA1: Green"}`)
	}
	read(t)
	ds := load(t)
	if len(ds) != 2 || ds[0].SessionID == ds[1].SessionID || ds[0].Agent != "agy" || !ds[0].Options[1].Chosen {
		t.Fatalf("%+v", ds)
	}
}

// A damaged month is kept aside, and what the transcripts still have of it
// comes back.
func TestReadAfterDamage(t *testing.T) {
	fresh(t)
	p := projectFile(sess)
	write(t, p, mergeAsk("2026-03-02T10:00:00Z", "toolu_a"), answered("2026-03-02T10:00:10Z", "toolu_a", map[string]string{mergeQ: "Leave it"}, nil))
	read(t)
	month := monthPath(one(t).At)
	if err := os.WriteFile(month, []byte(`{"decisions":[{"id":`), 0o600); err != nil {
		t.Fatal(err)
	}
	add(t, p, mergeAsk("2026-03-02T11:00:00Z", "toolu_b"), answered("2026-03-02T11:00:10Z", "toolu_b", map[string]string{mergeQ: "Leave it"}, nil))
	read(t)
	read(t)
	if ds := load(t); len(ds) != 2 {
		t.Fatalf("%+v", ds)
	}
	if kept, _ := filepath.Glob(month + "*"); len(kept) < 2 {
		t.Fatalf("the damaged file wasn't kept: %v", kept)
	}
}

func TestDistinctCodexDecisions(t *testing.T) {
	for _, mode := range []string{"plan", "only second", "async reversed", "hook", "ambiguous", "repeated ID"} {
		t.Run(mode, func(t *testing.T) {
			dir := fresh(t)
			const id = "01a264de-0000-7000-8000-000000000001"
			const at = "2026-03-02T10:00:00Z"
			rec := func(typ string, p obj) string { return js(obj{"timestamp": at, "type": typ, "payload": p}) }
			user := func(text string) string {
				return rec("response_item", obj{"type": "message", "role": "user", "content": []obj{{"type": "input_text", "text": text}}})
			}
			path := filepath.Join(dir, "codex", "sessions", "2026", "03", "02", "rollout-2026-03-02T10-00-00-"+id+".jsonl")
			ask := func(key string) obj {
				if mode == "repeated ID" {
					key = "dev"
				}
				return obj{"id": key, "header": key, "question": "Enable?", "options": []string{"Yes", "No"}}
			}
			tool := "request_user_input"
			answers := obj{"dev": obj{"answers": []string{"Yes"}}}
			if mode != "only second" {
				answers["prod"] = obj{"answers": []string{"No"}}
			}
			var reply string
			if mode == "ambiguous" {
				tool = "request_user_input_async"
				reply = user("<send_user_message_question_reply>" + js([]obj{
					{"answer": "Yes", "question": "Enable?", "questionItemId": js([]any{tool, "pair"})},
				}) + "</send_user_message_question_reply>")
			} else if mode == "async reversed" {
				tool = "request_user_input_async"
				reply = user("<send_user_message_question_reply>" + js([]obj{
					{"answer": "Yes", "question": "Enable?", "questionItemId": js([]any{tool, "pair", 1})},
					{"answer": "No", "question": "Enable?", "questionItemId": js([]any{tool, "pair", 0})},
				}) + "</send_user_message_question_reply>")
			} else {
				out := js(obj{"answers": answers})
				if mode == "hook" {
					out = "Tool call blocked by PreToolUse hook: " + transcript.AnsweredInCCS + "\nA2: Yes\nA1: No. Tool: request_user_input"
				}
				reply = rec("response_item", obj{"type": "function_call_output", "call_id": "pair", "output": out})
			}
			write(t, path, rec("session_meta", obj{"id": id, "cwd": "/test", "source": "cli"}), user("choose for both"),
				rec("response_item", obj{"type": "function_call", "name": tool, "call_id": "pair", "arguments": js(obj{"questions": []obj{ask("prod"), ask("dev")}})}), reply)
			read(t)
			read(t)
			if mode == "ambiguous" || mode == "repeated ID" {
				if got := load(t); len(got) != 0 {
					t.Errorf("attributed ambiguous answer: %+v", got)
				}
				return
			}
			got := map[string]string{}
			for _, d := range load(t) {
				for _, o := range d.Options {
					if o.Chosen {
						got[d.ID] = o.Label
					}
				}
			}
			want := map[string]string{NewID("codex", "pair", "1"): "Yes"}
			if mode != "only second" {
				want[NewID("codex", "pair", "0")] = "No"
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("choices by question: %v want %v", got, want)
			}
		})
	}
}
