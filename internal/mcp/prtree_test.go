package mcp

import (
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestListPRsTree(t *testing.T) {
	os.Remove(sessions.ParentsPath())
	t.Cleanup(func() { os.Remove(sessions.ParentsPath()) })
	oldRun, oldCaller := runPRs, sessions.CallingSession
	t.Cleanup(func() { runPRs, sessions.CallingSession = oldRun, oldCaller })
	pr := func(n string) string { return "https://github.com/o/r/pull/" + n }
	var gotArgs []string
	runPRs = func(args []string, out, _ io.Writer) int {
		gotArgs = args
		rows := []map[string]any{}
		for _, n := range []string{"1", "2", "3", "4", "5"} {
			rows = append(rows, map[string]any{"pr": pr(n), "title": "t" + n})
		}
		b, _ := json.Marshal(rows)
		out.Write(b)
		return 0
	}
	if err := sessions.SetParents([]sessions.ParentRec{
		{Child: "kid", Parent: "boss"},
		{Child: "grandkid", Parent: "kid"},
	}); err != nil {
		t.Fatal(err)
	}
	convs := []transcript.Conversation{
		{SessionID: "b1", Title: "boss", LastTimestamp: "2026-11-17T10:00:00Z", PRs: []string{pr("1")}},
		{SessionID: "b0", Title: "boss", LastTimestamp: "2026-11-16T10:00:00Z", PRs: []string{pr("2")}}, // before a /clear
		{SessionID: "k", Title: "kid", LastTimestamp: "2026-11-17T09:00:00Z", PRs: []string{pr("1"), pr("3")}},
		{SessionID: "g", Title: "grandkid", LastTimestamp: "2026-11-17T08:00:00Z", PRs: []string{pr("4"), pr("9")}}, // 9 isn't one of the user's open PRs
		{SessionID: "x", Title: "other", LastTimestamp: "2026-11-17T08:00:00Z", PRs: []string{pr("5")}},
	}
	load := func() ([]transcript.Conversation, error) { return convs, nil }
	sessions.CallingSession = func() (sessions.Caller, bool) { return sessions.Caller{ID: "b1", Name: "boss"}, true }

	text, err := Call("list_prs", json.RawMessage(`{"tree":true}`), load)
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		PR        string   `json:"pr"`
		Title     string   `json:"title"`
		TouchedBy []string `json:"touched_by"`
	}
	if err := json.Unmarshal([]byte(text), &rows); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.PR[len(pr("")):]+":"+strings.Join(r.TouchedBy, ","))
	}
	if want := []string{"1:boss,kid", "2:boss", "3:kid", "4:grandkid"}; !slices.Equal(got, want) {
		t.Errorf("the session's PRs and its whole tree's, each saying who touched it: %q, want %q", got, want)
	}
	if rows[0].Title != "t1" {
		t.Errorf("list_prs' own fields are kept: %+v", rows[0])
	}

	text, _ = Call("list_prs", json.RawMessage(`{"tree":true,"session":"kid","merged":true}`), load)
	if !slices.Contains(gotArgs, "--merged") || strings.Contains(text, pr("2")) || !strings.Contains(text, pr("3")) || !strings.Contains(text, pr("4")) {
		t.Errorf("session picks whose tree, merged passes on: %v\n%s", gotArgs, text)
	}
	if _, err := Call("list_prs", json.RawMessage(`{"tree":true,"session":"nobody"}`), load); err == nil {
		t.Error("an unknown session is an error")
	}
	sessions.CallingSession = func() (sessions.Caller, bool) { return sessions.Caller{}, false }
	if _, err := Call("list_prs", json.RawMessage(`{"tree":true}`), load); err == nil {
		t.Error("no caller and no session is an error")
	}
}
