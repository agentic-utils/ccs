package transcript

import (
	"testing"
	"time"
)

// The shape agy 1.5.29 writes for ask_question: the questions argument is
// a JSON string, and the answer, written once it's given, is "A<n>: …" a
// question; one ccs answered is a refused call with the answers as its
// reason.
func TestAgyAskQuestions(t *testing.T) {
	id := "0e5a1b2c-0000-4000-8000-0000000000c1"
	ask := func(step int, ts string) string {
		return `{"step_index":` + itoa(step) + `,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts + `","tool_calls":[{"name":"ask_question","args":{"questions":"[{\"is_multi_select\":false,\"options\":[\"Red\",\"Green\"],\"question\":\"Which colour?\"},{\"is_multi_select\":true,\"options\":[\"Apple\",\"Plum\"],\"question\":\"Which fruits?\"}]"}}]}`
	}
	lines := []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-03-02T10:00:00Z","content":"<USER_REQUEST>\nask me\n</USER_REQUEST>"}`,
		ask(1, "2026-03-02T10:00:01Z"),
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-03-02T10:00:02Z","content":"Created At: x\nCompleted At: y\nDuration: 6s\nA1: Green\nA2: Apple, Plum, kiwi too"}`,
		ask(3, "2026-03-02T10:00:03Z"),
		`{"step_index":4,"type":"GENERIC","status":"ERROR","created_at":"2026-03-02T10:00:04Z","error":"tool call denied by pre-tool hook: ` + jsonEsc(AgyAnsweredInCCS) + `\nA1: Red (note: brighter)\nA2: Plum","content":"Encountered error in step execution"}`,
		ask(5, "2026-03-02T10:00:05Z"),
		`{"step_index":6,"type":"GENERIC","status":"ERROR","created_at":"2026-03-02T10:00:06Z","error":"user cancelled ask_question"}`,
		ask(7, "2026-03-02T10:00:07Z"),
	}
	p := writeAgy(t, id, time.Date(2026, 3, 2, 10, 0, 8, 0, time.UTC), lines...)
	conv, err := ParseAgyFile(p, time.Time{}, 0)
	if err != nil || conv == nil {
		t.Fatalf("parse: %v %v", conv, err)
	}
	if len(conv.Asks) != 4 {
		t.Fatalf("asks = %d, want 4", len(conv.Asks))
	}
	a := conv.Asks[0]
	if len(a.Questions) != 2 || a.Questions[0].Question != "Which colour?" || a.Questions[1].Options[1].Label != "Plum" || !a.Questions[1].MultiSelect {
		t.Fatalf("questions = %+v", a.Questions)
	}
	if !a.Answered || a.InCCS || len(a.Answers) != 2 || a.Answers[0].Answer != "Green" || a.Answers[1].Answer != "Apple, Plum, kiwi too" {
		t.Fatalf("agy's own answer = %+v", a)
	}
	b := conv.Asks[1]
	if !b.InCCS || b.Failed || len(b.Answers) != 2 || b.Answers[0].Answer != "Red" || b.Answers[0].Notes != "brighter" || b.Answers[1].Answer != "Plum" {
		t.Fatalf("ccs's answer = %+v", b)
	}
	if c := conv.Asks[2]; !c.Failed || c.Result != "user cancelled ask_question" {
		t.Fatalf("cancelled = %+v", c)
	}
	for _, tl := range conv.Tools {
		if tl.Name == "ask_question" {
			t.Fatalf("a bare ask_question line is still drawn: %+v", tl)
		}
	}
	qs := conv.Questions()
	if len(qs) != 2 || qs[0].Question != "Which colour?" || len(qs[0].Options) != 2 {
		t.Fatalf("pending questions = %+v", qs)
	}
	if got := conv.PendingAsk(); got != "Which colour?\n  1. Red\n  2. Green\nWhich fruits? (pick any)\n  1. Apple\n  2. Plum" {
		t.Fatalf("PendingAsk = %q", got)
	}
}

func TestAgyQuestionsArgShapes(t *testing.T) {
	array := `[{"question":"Q?","options":["a","b"],"is_multi_select":true},{"question":" "}]`
	for _, raw := range []string{array, `"` + jsonEsc(array) + `"`} {
		qs := AgyQuestions([]byte(raw))
		if len(qs) != 1 || qs[0].Question != "Q?" || !qs[0].MultiSelect || len(qs[0].Options) != 2 {
			t.Fatalf("AgyQuestions(%s) = %+v", raw, qs)
		}
	}
	if AgyQuestions([]byte(`{"nope":1}`)) != nil {
		t.Fatal("not an array should give nothing")
	}
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}

// jsonEsc escapes s for a JSON string literal.
func jsonEsc(s string) string {
	out := ""
	for _, r := range s {
		switch r {
		case '"', '\\':
			out += `\` + string(r)
		case '\n':
			out += `\n`
		default:
			out += string(r)
		}
	}
	return out
}
