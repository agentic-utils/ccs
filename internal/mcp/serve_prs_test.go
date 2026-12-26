package mcp

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/github"
)

func TestServePRCards(t *testing.T) {
	s, _ := testServer(t, false, nil)
	tok := signJWT(t, testKey, "RS256", goodClaims())
	old := savedBoard
	defer func() { savedBoard = old }()
	var board github.Board
	savedBoard = func() (github.Board, map[string]github.PRInfo, bool) { return board, nil, true }
	get := func() string { return request(s, "GET", "/prs", tok, nil, nil).Body.String() }
	if !strings.Contains(get(), "No open PRs") {
		t.Error("missing empty state")
	}
	for i, p := range []github.PRInfo{
		{State: "OPEN", Draft: true}, {State: "OPEN", Checks: "PENDING"}, {State: "OPEN", Checks: "FAILURE", Failing: []string{"lint"}, JobURLs: map[string]string{"lint": "https://example.org/job"}}, {State: "OPEN", Checks: "SUCCESS", Review: "APPROVED", MergeState: "CLEAN"},
	} {
		board.PRs = append(board.PRs, github.PRRow{PR: "https://github.com/example/demo/pull/7", Repo: "example/demo", Number: 7, Title: "<script>sample</script>", Info: p})
		if i == 0 {
			board.PRs[i].OwnersDetail = []github.PROwner{{Name: "A & B", Session: "s-1"}}
		}
	}
	body := get()
	last := -1
	for _, label := range []string{"Ready ·", "Needs you ·", "Waiting ·", "Draft ·"} {
		pos := strings.Index(body, label)
		if pos <= last {
			t.Errorf("missing or unordered %s", label)
		}
		last = pos
	}
	for _, want := range []string{"example/demo#7", "&lt;script&gt;sample", "A &amp; B", `href="/session?id=s-1"`, `href="https://github.com/example/demo/pull/7"`, board.PRs[2].Info.ShortStatus(), `href="https://example.org/job"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(body, "<script>sample") || strings.Contains(body, "&#34;prs&#34;") {
		t.Error("unsafe title or raw report")
	}

	s.cfg.preview, s.cfg.token = true, "example"
	req := httptest.NewRequest("GET", "http://127.0.0.1:7467/p/example/prs", nil)
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), `href="/p/example/session?id=s-1"`) {
		t.Error("owner link lost preview path")
	}
}
