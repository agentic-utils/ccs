package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// A finished turn and a running turn, both with prose before more tools.
func foldChat() transcript.Conversation {
	ts := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	return transcript.Conversation{SessionID: "s-1", Title: "worker", Cwd: "/r", LastTimestamp: ts,
		Messages: []transcript.Message{
			{Role: "user", Text: "fix the login flow", Ts: ts},
			{Role: "assistant", Text: "Looking at the code.", Ts: ts},
			{Role: "assistant", Text: "Found it, editing.", Ts: ts},
			{Role: "assistant", Text: "Done: the login flow works.", Ts: ts},
			{Role: "user", Text: "thanks, now the docs", Ts: ts},
			{Role: "assistant", Text: "Reading the docs.", Ts: ts},
		},
		Tools: []transcript.ToolUse{
			{At: 1, Name: "Bash", Arg: "ls src", Ts: ts},
			{At: 1, Name: "Read", Arg: "/src/login.go", Ts: ts},
			{At: 1, Name: "Edit", Arg: "/src/login.go", Ts: ts},
			{At: 4, Took: 6*time.Minute + 53*time.Second, Ts: ts},
			{At: 5, Name: "Shell", Arg: "pwd", Ts: ts},
			{At: 5, Name: "Bash", Arg: "grep -rn login docs", Ts: ts},
			{At: 6, Name: "Bash", Arg: "sed -n 1,10p README.md", Ts: ts},
		},
	}
}

func viewText(v msgView) string {
	var b strings.Builder
	b.WriteString(v.Kind + ":" + v.Who)
	for _, s := range v.Segments {
		b.WriteString(" " + s.Text)
	}
	return b.String()
}

// The page folds the same turns the TUI preview does: the prompt, one fold
// of the steps, the reply; a running turn shows its latest step.
func TestPageFoldsEachTurnsSteps(t *testing.T) {
	conv := foldChat()
	views := pageViews(conv, 0, len(conv.Messages), true)
	var top []string
	for _, v := range views {
		top = append(top, viewText(v))
	}
	want := []string{"you:You fix the login flow", "fold:", "claude:Claude Looking at the code.", "claude:Claude Found it, editing.", "claude:Claude Done: the login flow works.", "end:✻ 6m 53s",
		"you:You thanks, now the docs", "fold:", "claude:Claude Reading the docs.", "tool: Bash(sed -n 1,10p README.md)"}
	if strings.Join(top, "|") != strings.Join(want, "|") {
		t.Fatalf("page:\n got %q\nwant %q", top, want)
	}
	if views[1].N != 3 || len(views[1].Steps) != 3 || views[7].N != 2 || len(views[7].Steps) != 2 {
		t.Errorf("folds hold their steps: %+v / %+v", views[1], views[7])
	}
	if got := viewText(views[1].Steps[0]); got != "tool: Bash(ls src)" {
		t.Errorf("a fold's steps are in order: %q", got)
	}
	// Every step shown: nothing folds, nothing is lost.
	all := messageViews(conv, 0, len(conv.Messages))
	if len(all) != len(conv.Messages)+len(conv.Tools) {
		t.Errorf("all steps: %d items", len(all))
	}
	for _, v := range all {
		if v.Kind == "fold" {
			t.Error("no fold with every step shown")
		}
	}
}

// A page never splits a fold: its bounds move to just after an anchor.
func TestFoldBounds(t *testing.T) {
	conv := foldChat()
	for _, c := range []struct{ start, end, wantStart, wantEnd int }{
		{2, 3, 1, 5}, // mid-turn: the whole first turn, to just after "thanks"
		{0, 6, 0, 6},
		{5, 6, 5, 6}, // the running turn, after "thanks"
		{3, 5, 1, 5},
	} {
		if s, e := foldBounds(conv, c.start, c.end); s != c.wantStart || e != c.wantEnd {
			t.Errorf("foldBounds(%d, %d) = %d, %d, want %d, %d", c.start, c.end, s, e, c.wantStart, c.wantEnd)
		}
	}
}

// Channel events, teammates and messages to a named session read as the
// preview draws them, not as the user's own words.
func TestPageNotesAndPeers(t *testing.T) {
	conv := transcript.Conversation{Messages: []transcript.Message{
		{Role: "channel", Text: "<channel source=\"plugin:x:pr-events\" event=\"merged\">\npr-events: owner/repo#1: PR merged\n</channel>"},
		{Role: "user", Text: "<teammate-message teammate_id=\"lead\" summary=\"plan\">\nship it\n</teammate-message>"},
		{Role: "sent", Text: "hello", To: "worker-2", Note: "a greeting"},
	}}
	views := messageViews(conv, 0, len(conv.Messages))
	if len(views) != 3 {
		t.Fatalf("views: %+v", views)
	}
	if views[0].Kind != "note" || !strings.Contains(views[0].Who, "pr-events") {
		t.Errorf("a channel event is a note: %+v", views[0])
	}
	if views[1].Kind != "peer" || views[1].Who != "From lead" || !strings.Contains(viewText(views[1]), "ship it") || strings.Contains(viewText(views[1]), "<teammate") {
		t.Errorf("a teammate is a peer: %+v", views[1])
	}
	if views[2].Kind != "sent" || !strings.HasPrefix(views[2].Who, "To worker-2") {
		t.Errorf("a sent message names its session: %+v", views[2])
	}
}

func TestServeSessionFoldsSteps(t *testing.T) {
	s, _ := testServer(t, true, []transcript.Conversation{foldChat()})
	liveAs(t, "busy")
	tok := signJWT(t, testKey, "RS256", goodClaims())
	page := request(s, "GET", "/session?id=s-1", tok, nil, nil).Body.String()
	for _, want := range []string{`<details class="steps"><summary>3 steps</summary>`, `<summary>2 steps</summary>`, "Done: the login flow works.", "steps=all"} {
		if !strings.Contains(page, want) {
			t.Errorf("the folded page lacks %q", want)
		}
	}
	if strings.Contains(strings.ToLower(page), "<script") {
		t.Error("no script, ever")
	}
	all := request(s, "GET", "/session?id=s-1&steps=all", tok, nil, nil).Body.String()
	if strings.Contains(all, `class="steps"`) || !strings.Contains(all, "Looking at the code.") || !strings.Contains(all, "Fold each turn") {
		t.Error("?steps=all shows every step")
	}
	api := request(s, "GET", "/api/session?id=s-1", tok, nil, nil).Body.String()
	if strings.Contains(api, "AllSteps") {
		t.Errorf("the API is unchanged: %s", api)
	}
}
