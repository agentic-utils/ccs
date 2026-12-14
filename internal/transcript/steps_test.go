package transcript

import (
	"strings"
	"testing"
	"time"
)

// stepsConv is a made-up session: a finished turn (a prompt, three tool
// calls with the agent's messages between them, the reply, the turn's end),
// then a second turn still running (a call, a message, the call it runs now).
func stepsConv() Conversation {
	ts := "2026-10-01T10:00:00Z"
	return Conversation{SessionID: "fold",
		Messages: []Message{
			{Role: "user", Text: "fix the login flow", Ts: ts},
			{Role: "assistant", Text: "Looking at the code.", Ts: ts},
			{Role: "assistant", Text: "Found it, editing.", Ts: ts},
			{Role: "assistant", Text: "Done: the login flow works.", Ts: ts},
			{Role: "user", Text: "thanks, now the docs", Ts: ts},
			{Role: "assistant", Text: "Reading the docs.", Ts: ts},
		},
		Tools: []ToolUse{
			{At: 1, Name: "Bash", Arg: "ls src", Ts: ts},
			{At: 2, Name: "Read", Arg: "/src/login.go", Ts: ts},
			{At: 3, Name: "Edit", Arg: "/src/login.go", Ts: ts},
			{At: 4, Took: 6*time.Minute + 53*time.Second, Ts: ts},
			{At: 5, Name: "Bash", Arg: "grep -rn login docs", Ts: ts},
			{At: 6, Name: "Bash", Arg: "sed -n 1,10p README.md", Ts: ts},
		},
	}
}

// what is the text of each item, for reading a plan.
func what(conv Conversation, it FoldItem) string {
	if it.Tool >= 0 {
		t := conv.Tools[it.Tool]
		if t.Took > 0 {
			return "end"
		}
		return t.Name + "(" + t.Arg + ")"
	}
	return conv.Messages[it.At].Text
}

func TestPlanFoldsKeepsThePromptAndTheReply(t *testing.T) {
	conv := stepsConv()
	items := FoldItems(conv, 0, 0, len(conv.Messages))
	if len(items) != len(conv.Messages)+len(conv.Tools) {
		t.Fatalf("every message and call is an item: %d", len(items))
	}
	plan := PlanFolds(conv, 0, 0, len(conv.Messages))
	var shown, hidden []string
	for _, it := range items {
		if plan.Hide[it.Place] {
			hidden = append(hidden, what(conv, it))
		} else {
			shown = append(shown, what(conv, it))
		}
	}
	want := "fix the login flow|Done: the login flow works.|end|thanks, now the docs|Bash(sed -n 1,10p README.md)"
	if got := strings.Join(shown, "|"); got != want {
		t.Errorf("shown:\n got %s\nwant %s", got, want)
	}
	if len(hidden) != 7 {
		t.Errorf("hidden: %q", hidden)
	}
	if len(plan.Marks) != 2 {
		t.Fatalf("two folds: %+v", plan.Marks)
	}
	ns := map[int]bool{}
	for at, mk := range plan.Marks {
		ns[mk.N] = true
		if !plan.Hide[at] {
			t.Errorf("a fold's mark sits on its first hidden item: %d", at)
		}
	}
	if !ns[5] || !ns[2] {
		t.Errorf("5 steps then 2 (the running turn): %+v", plan.Marks)
	}
	for place := range plan.Hide {
		if _, ok := plan.Marks[plan.In[place]]; !ok {
			t.Errorf("hidden item %d folds into no mark (%d)", place, plan.In[place])
		}
	}
	// Opened, a fold is marked and hides nothing.
	for _, mk := range plan.Marks {
		conv.OpenSteps = map[int]bool{mk.ID: true}
		open := PlanFolds(conv, 0, 0, len(conv.Messages))
		if len(open.Hide) >= len(plan.Hide) || !open.Marks[markAt(open, mk.ID)].Open {
			t.Errorf("opening fold %d: %+v", mk.ID, open)
		}
	}
}

func markAt(p FoldPlan, id int) int {
	for at, mk := range p.Marks {
		if mk.ID == id {
			return at
		}
	}
	return -1
}

func TestStepKinds(t *testing.T) {
	for _, c := range []struct {
		msg  Message
		want StepKind
	}{
		{Message{Role: "user", Text: "hello"}, StepAnchor},
		{Message{Role: "assistant", Text: "hi"}, StepReply},
		{Message{Role: "sent", Text: "to a peer", To: "uds:/tmp/x.sock"}, StepAnchor},
		{Message{Role: "user", Text: "<teammate-message teammate_id=\"lead\">\nship it\n</teammate-message>"}, StepAnchor},
	} {
		if got := MsgStep(c.msg); got != c.want {
			t.Errorf("MsgStep(%+v) = %d, want %d", c.msg, got, c.want)
		}
	}
	conv := Conversation{Asks: []Ask{{ID: "q"}}}
	if ToolStep(conv, ToolUse{Ask: 1}) != StepNone || ToolStep(conv, ToolUse{Ask: 1, Answer: true}) != StepAnchor ||
		ToolStep(conv, ToolUse{Took: time.Second}) != StepAnchor || ToolStep(conv, ToolUse{Name: "Bash"}) != StepTool {
		t.Error("a question isn't drawn, its answer and a turn's end are anchors, a call is a step")
	}
}

func TestTeammateBlocks(t *testing.T) {
	text := "<teammate-message teammate_id=\"lead\" summary=\"plan\">\nship it\n</teammate-message>\n" +
		"<teammate-message teammate_id=\"helper\">\n{\"type\":\"idle_notification\"}\n</teammate-message>"
	got := TeammateBlocks(text)
	if len(got) != 2 || got[0] != (TeammateBlock{From: "lead", Note: "plan", Body: "ship it"}) || got[1].Body != "" || got[1].Note != "idle notification" {
		t.Errorf("blocks: %+v", got)
	}
	if TeammateBlocks("no teammates here") != nil {
		t.Error("none")
	}
}

func TestAskAnswerText(t *testing.T) {
	title, lines := AskAnswerText(Ask{Answered: true, Answers: []AskAnswer{{Question: "Which colour?", Answer: "Blue", Notes: "the dark one"}}, InCCS: true}, "agy")
	if title != "Answered agy's questions:" || len(lines) != 2 || lines[0] != "· Which colour? → Blue · notes: the dark one" || lines[1] != "Answered in ccs, through its hook" {
		t.Errorf("%q %q", title, lines)
	}
	title, lines = AskAnswerText(Ask{Failed: true, Questions: []AskQuestion{{Question: "Go on?", Options: []AskOption{{Label: "Yes"}, {Label: "No"}}}}}, "Claude")
	if title != "Declined to answer Claude's questions:" || len(lines) != 1 || lines[0] != "· Go on? (Yes / No)" {
		t.Errorf("%q %q", title, lines)
	}
}
