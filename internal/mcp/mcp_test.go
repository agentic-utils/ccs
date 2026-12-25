package mcp

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func mcpConvs() []transcript.Conversation {
	return []transcript.Conversation{
		{SessionID: "aaaa-1111", Cwd: "/code/payments", Title: "Fix flaky checkout test", LastTimestamp: "2026-10-01T10:00:00Z",
			Messages: []transcript.Message{
				{Role: "user", Text: "the checkout test is flaky", Ts: "2026-10-01T09:00:00Z"},
				{Role: "assistant", Text: "It depends on dict order; flaky because of a set.", Ts: "2026-10-01T09:01:00Z"},
				{Role: "user", Text: "<task-notification>\n<summary>CI passed</summary>\n</task-notification>", Ts: "2026-10-01T09:02:00Z"},
			}},
		{SessionID: "aaab-2222", Cwd: "/code/infra", Title: "Staging deploy", LastTimestamp: "2026-10-02T10:00:00Z",
			Messages: []transcript.Message{{Role: "user", Text: "staging deploy timed out", Ts: "2026-10-02T09:00:00Z"}}},
	}
}

func mcpRoundTrip(t *testing.T, reqs ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := RunMCP(strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out, func() ([]transcript.Conversation, error) { return mcpConvs(), nil }); err != nil {
		t.Fatal(err)
	}
	var resps []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var r map[string]any
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("bad response %q: %v", l, err)
		}
		resps = append(resps, r)
	}
	return resps
}

func toolText(t *testing.T, r map[string]any) string {
	t.Helper()
	res, _ := r["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("no content in %v", r)
	}
	return content[0].(map[string]any)["text"].(string)
}

func TestMCPHandshakeAndTools(t *testing.T) {
	resps := mcpRoundTrip(t,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"nope"}`,
	)
	if len(resps) != 3 {
		t.Fatalf("notifications get no reply; want 3 responses, got %d", len(resps))
	}
	if v := resps[0]["result"].(map[string]any)["protocolVersion"]; v != "2025-03-26" {
		t.Errorf("should answer in the client's older protocol version, got %v", v)
	}
	tools := resps[1]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 31 {
		t.Errorf("want 31 tools, got %d", len(tools))
	}
	if resps[2]["error"] == nil {
		t.Error("unknown method should be an error")
	}
}

func TestMCPSearchListRead(t *testing.T) {
	resps := mcpRoundTrip(t,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_sessions","arguments":{"query":"FLAKY dict"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search_sessions","arguments":{"query":"flaky","project":"infra"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_sessions","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_session","arguments":{"session_id":"aaaa"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"read_session","arguments":{"session_id":"aaa"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"read_session","arguments":{"session_id":"aaaa-1111","offset":-1}}}`,
	)
	search := toolText(t, resps[0])
	if !strings.Contains(search, "1 sessions match") || !strings.Contains(search, "Fix flaky checkout test") ||
		!strings.Contains(search, "claude --resume aaaa-1111") || !strings.Contains(search, "1 matching messages") {
		t.Errorf("search:\n%s", search)
	}
	if s := toolText(t, resps[1]); !strings.Contains(s, "No sessions") {
		t.Errorf("project filter should exclude payments:\n%s", s)
	}
	if s := toolText(t, mcpRoundTrip(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_sessions","arguments":{"query":"staging deploy"}}}`)[0]); !strings.Contains(s, "1. Staging deploy") {
		t.Errorf("a name match should rank first:\n%s", s)
	}
	if s := toolText(t, mcpRoundTrip(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_sessions","arguments":{"query":"flaky checkout"}}}`)[0]); !strings.Contains(s, "1. Fix flaky checkout test") || !strings.Contains(s, "1 matching messages") {
		t.Errorf("only messages with every word count:\n%s", s)
	}
	list := toolText(t, resps[2])
	if strings.Index(list, "Staging deploy") > strings.Index(list, "Fix flaky") {
		t.Errorf("list should be newest first:\n%s", list)
	}
	read := toolText(t, resps[3])
	if !strings.Contains(read, "User:\nthe checkout test is flaky") || !strings.Contains(read, "Note:\ntask-notification · CI passed") {
		t.Errorf("read:\n%s", read)
	}
	if r := resps[4]["result"].(map[string]any); r["isError"] != true {
		t.Errorf("an ambiguous prefix should be a tool error: %v", r)
	}
	if last := toolText(t, resps[5]); !strings.Contains(last, "messages 3-3 of 3") {
		t.Errorf("negative offset should count from the end:\n%s", last)
	}
}

func TestMCPNameMatchIgnoresDashes(t *testing.T) {
	convs := []transcript.Conversation{
		{SessionID: "big", Title: "cycle-secrets", LastTimestamp: "2026-10-09T00:00:00Z", Messages: []transcript.Message{
			{Role: "user", Text: "checkout pdf gate"}, {Role: "user", Text: "checkout pdf gate again"}}},
		{SessionID: "named", Title: "checkout-pdf-gate", LastTimestamp: "2026-10-01T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "hello"}}},
	}
	got, _ := mcpSearch(convs, nil, "checkout pdf gate", 5)
	if !strings.Contains(got, "1. checkout-pdf-gate") {
		t.Errorf("the session named after the words should come first, even with dashes:\n%s", got)
	}
}

// search_sessions orders as the list does while searching: running sessions
// first, name hits before message hits within each. A running session's
// Claude Code name counts as its name, and a first message never does.
func TestMCPSearchRunningThenNameHits(t *testing.T) {
	convs := []transcript.Conversation{
		{SessionID: "closed-name", Title: "deploy-notes", LastTimestamp: "2026-10-09T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "notes"}}},
		{SessionID: "closed-msg", LastTimestamp: "2026-10-08T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "deploy on fridays"}}},
		{SessionID: "live-msg", Title: "tidy", LastTimestamp: "2026-10-07T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "fix the deploy"}}},
		{SessionID: "live-tag", LastTimestamp: "2026-10-03T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "hello"}}},
		{SessionID: "live-name", Title: "deploy-pipeline", LastTimestamp: "2026-10-01T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "hello"}}},
	}
	live := map[string]sessions.LiveSession{
		"live-msg": {PID: 1}, "live-name": {PID: 2},
		"live-tag": {PID: 3, Stat: sessions.SessionStat{Name: "deploy-bot"}},
	}
	got, _ := mcpSearch(convs, live, "deploy", 10)
	last := -1
	for _, id := range []string{"live-tag", "live-name", "live-msg", "closed-name", "closed-msg"} {
		at := strings.Index(got, "session "+id+" ")
		if at < last {
			t.Fatalf("want live-tag, live-name, live-msg, closed-name, closed-msg; %s is out of place:\n%s", id, got)
		}
		last = at
	}
}

// search_sessions takes the list's filters it can answer, mixed with
// words, and refuses those that need the list.
func TestMCPSearchFilters(t *testing.T) {
	recent := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	convs := []transcript.Conversation{
		{SessionID: "busy-repo", Cwd: "/w/repo/.claude/worktrees/x", LastTimestamp: time.Now().UTC().Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "deploy it"}}},
		{SessionID: "idle-repo", Cwd: "/w/repo", LastTimestamp: recent, Messages: []transcript.Message{{Role: "user", Text: "hello"}}},
		{SessionID: "failed-repo", Cwd: "/w/third", LastTimestamp: recent, LastError: "529 overloaded", LastErrorTs: time.Now().Add(-50 * time.Minute).UTC().Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "hello"}}},
		{SessionID: "old-codex", Kind: transcript.KindCodex, Cwd: "/w/other", LastTimestamp: "2020-01-01T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "deploy"}}},
	}
	live := map[string]sessions.LiveSession{
		"busy-repo":   {PID: 1, Stat: sessions.SessionStat{Status: "busy"}},
		"idle-repo":   {PID: 2, Stat: sessions.SessionStat{Status: "idle"}},
		"failed-repo": {PID: 3, Stat: sessions.SessionStat{Status: "idle"}},
	}
	for _, tc := range []struct {
		q         string
		want, not []string
	}{
		{"in:repo", []string{"busy-repo", "idle-repo"}, []string{"old-codex"}},
		{"is:busy", []string{"busy-repo"}, []string{"idle-repo", "old-codex"}},
		{"is:stuck", []string{"failed-repo"}, []string{"idle-repo", "busy-repo", "old-codex"}},
		{"-is:live deploy", []string{"old-codex"}, []string{"busy-repo"}},
		{"kind:codex", []string{"old-codex"}, []string{"busy-repo"}},
		{"age:<1d deploy", []string{"busy-repo"}, []string{"old-codex"}},
	} {
		got, err := mcpSearch(convs, live, tc.q, 10)
		if err != nil {
			t.Fatalf("%q: %v", tc.q, err)
		}
		for _, id := range tc.want {
			if !strings.Contains(got, "session "+id+" ") {
				t.Errorf("%q should list %s:\n%s", tc.q, id, got)
			}
		}
		for _, id := range tc.not {
			if strings.Contains(got, "session "+id+" ") {
				t.Errorf("%q shouldn't list %s:\n%s", tc.q, id, got)
			}
		}
	}
	if _, err := mcpSearch(convs, live, "pr:ready", 10); err == nil {
		t.Error("pr:ready needs the list's PR lookups: refused")
	}
}

// search_sessions reads its words by the list's rule: any order, quotes
// exactly, a pattern only with a pattern symbol, and words in different
// messages only when no message has them all.
func TestMCPSearchRule(t *testing.T) {
	msg := func(id string, texts ...string) transcript.Conversation {
		c := transcript.Conversation{SessionID: id, LastTimestamp: "2026-10-09T00:00:00Z"}
		for _, s := range texts {
			c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: s})
		}
		return c
	}
	convs := []transcript.Conversation{msg("both", "the table is too big, shrink it"), msg("split", "resize main.go", "then backfill"), msg("other", "mainXgo")}
	for _, tc := range []struct{ q, want, say string }{
		{"shrink table", "both", "1 matching messages"},
		{`"shrink table"`, "", "No sessions match"},
		{"backfill resize", "split", "No one message has all of these words"},
		{"main.go", "split", "1 sessions match"},
		{"shrink|nothing", "both", "1 sessions match"},
	} {
		got, err := mcpSearch(convs, nil, tc.q, 5)
		if err != nil || !strings.Contains(got, tc.say) || tc.want != "" && !strings.Contains(got, "session "+tc.want+" ") {
			t.Errorf("%q: %v\n%s", tc.q, err, got)
		}
	}
	if _, err := mcpSearch(convs, nil, "(a|", 5); err == nil || !strings.Contains(err.Error(), "invalid pattern") {
		t.Errorf("a broken pattern: %v", err)
	}
}

// search_sessions reads a query as the list does: only spaces is as empty
// as no query, and spaces around the words change nothing.
func TestMCPSearchTrimsSpaces(t *testing.T) {
	convs := []transcript.Conversation{
		{SessionID: "s", Title: "deploy fix", LastTimestamp: "2026-10-09T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "deploy it"}}},
	}
	_, emptyErr := mcpSearch(convs, nil, "", 5)
	for _, q := range []string{" ", "  ", "\t"} {
		if _, err := mcpSearch(convs, nil, q, 5); err == nil || emptyErr == nil || err.Error() != emptyErr.Error() {
			t.Errorf("%q: %v, want %v as for no query", q, err, emptyErr)
		}
	}
	want, _ := mcpSearch(convs, nil, "deploy", 5)
	if got, err := mcpSearch(convs, nil, "  deploy ", 5); err != nil || got != want {
		t.Errorf("padded query:\n%s\nwant:\n%s", got, want)
	}
}

// search_sessions leaves reorg planning runs out (their prompt holds every
// session's first message) unless the search names one.
func TestMCPSearchSkipsReorgRuns(t *testing.T) {
	convs := []transcript.Conversation{
		{SessionID: "run-1", Title: "reorg-1118-061234", LastTimestamp: "2026-11-18T06:12:34Z", Messages: []transcript.Message{{Role: "user", Text: "flaky checkout test, staging deploy"}}},
		{SessionID: "aaaa-1111", Title: "Fix flaky checkout test", LastTimestamp: "2026-10-01T10:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "flaky checkout test"}}},
	}
	search := func(q string) string {
		var out bytes.Buffer
		req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_sessions","arguments":{"query":"` + q + `"}}}`
		if err := RunMCP(strings.NewReader(req+"\n"), &out, func() ([]transcript.Conversation, error) { return slices.Clone(convs), nil }); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if s := search("flaky checkout"); strings.Contains(s, "reorg-1118") || !strings.Contains(s, "Fix flaky checkout test") {
		t.Errorf("the run is left out:\n%s", s)
	}
	if s := search("reorg-1118"); !strings.Contains(s, "reorg-1118-061234") {
		t.Errorf("searched for by name, it shows:\n%s", s)
	}
}
