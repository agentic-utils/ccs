package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestNeedsQuestionPR(t *testing.T) {
	now := time.Now()
	r := github.PRRow{PR: "url", Repo: "org/web", Number: 210, Head: "abc", OwnersDetail: []github.PROwner{{Kind: "claude", Session: "id"}}}
	p := github.PRInfo{State: "OPEN", Head: "abc", Read: now.Add(-2 * time.Minute), Checks: "FAILURE", Failing: []string{"Lint"}}
	m := model{width: 100, prScr: &prScreen{}, needs: &needsScreen{sel: "id", rows: []needsRow{{Need: mcp.Need{ID: "id", Group: needsQuestion}}}},
		items: []listItem{{conv: transcript.Conversation{SessionID: "id"}}}, live: map[string]bool{"id": true},
		heldPrompt: map[string]mcp.HeldPrompt{"id": {Questions: []mcp.HeldQuestion{{Question: "Which?"}}}},
		boardAt:    now, board: []github.PRRow{r}, prs: map[string]github.PRInfo{"url": p}}
	if got := strip2(m.needsTitle()); !strings.Contains(got, "org/web#210 · Lint failing · checked 2m ago") {
		t.Fatal(got)
	}
	m.width = 34
	if strings.Contains(m.needsTitle(), "org/web") {
		t.Fatal("crowded title")
	}
	for name, change := range map[string]func(*model){
		"permission":  func(m *model) { m.heldPrompt = map[string]mcp.HeldPrompt{"id": {Tool: "Bash"}} },
		"old board":   func(m *model) { m.boardAt = now.Add(-6 * time.Minute) },
		"two claims":  func(m *model) { m.board = append(m.board, github.PRRow{PR: "other", OwnersDetail: r.OwnersDetail}) },
		"opener only": func(m *model) { m.board = []github.PRRow{{PR: "url", OpenedBy: &github.PRActor{}}} },
		"other agent": func(m *model) { m.items = []listItem{{conv: transcript.Conversation{SessionID: "id", Kind: "codex"}}} },
		"closed":      func(m *model) { q := p; q.State = "CLOSED"; m.prs = map[string]github.PRInfo{"url": q} },
		"old read":    func(m *model) { q := p; q.Read = now.Add(-5 * time.Minute); m.prs = map[string]github.PRInfo{"url": q} },
	} {
		v := m
		change(&v)
		if got := v.questionPR(now); got != "" {
			t.Errorf("%s: %s", name, got)
		}
	}
}
