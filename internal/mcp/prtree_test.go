package mcp

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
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
		var v any = rows // as ccs prs prints them: a list with --merged, else a report
		if !slices.Contains(args, "--merged") {
			v = map[string]any{"updated": "2026-11-17T10:00:00Z", "prs": rows}
		}
		b, _ := json.Marshal(v)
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

// ccs prs lists a renamed repo's PR once: a session that touched it under
// the other address still counts.
func TestListPRsTreeFollowsARenamedRepo(t *testing.T) {
	settings, run := state.SettingsPath, runPRs
	t.Cleanup(func() { state.SettingsPath, runPRs = settings, run })
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	oldURL, newURL := "https://github.com/example/Garden.Shed/pull/5", "https://github.com/example/garden-shed/pull/5"
	pr := func(u string, read time.Time) *github.WatchedPR {
		return &github.WatchedPR{URL: u, Number: 5, State: "open", CreatedAt: "2026-03-01T10:00:00Z", FullAt: read}
	}
	now := time.Now()
	if err := github.SavePRWatchState(github.PRWatchState{Author: "me", Updated: now, PRs: map[string]*github.WatchedPR{oldURL: pr(oldURL, now.Add(-time.Hour)), newURL: pr(newURL, now)}}); err != nil {
		t.Fatal(err)
	}
	runPRs = func(args []string, out, errs io.Writer) int {
		return github.RunPRs(append(args, "--offline"), out, errs)
	}
	convs := []transcript.Conversation{{SessionID: "s", Title: "shed", LastTimestamp: "2026-11-17T10:00:00Z", PRs: []string{oldURL}}}
	text, err := prTreeCall("shed", false, func() ([]transcript.Conversation, error) { return convs, nil })
	if err != nil || strings.Contains(text, oldURL) || !strings.Contains(text, newURL) || !strings.Contains(text, `"shed"`) {
		t.Errorf("one row, at the new address, touched by shed: %v\n%s", err, text)
	}
}
