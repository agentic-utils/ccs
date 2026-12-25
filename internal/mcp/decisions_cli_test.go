package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// decisionRecord is a record of made-up decisions, read by nobody.
func decisionRecord(t *testing.T, more ...decisions.Decision) {
	t.Helper()
	decisionTest(t, sessions.Caller{}, false)
	was := readRecord
	readRecord = func(func() bool) (decisions.ReadResult, error) { return decisions.ReadResult{}, nil }
	t.Cleanup(func() { readRecord = was })
	now := time.Now()
	ds := append([]decisions.Decision{
		{ID: "db", Title: "Database: Postgres", By: decisions.ByUser, Via: decisions.ViaTab, At: now, Session: "shop-orchestrator", SessionID: "s1", Agent: "claude", Cwd: "/x/shop",
			Context: "Orders outgrew the file.", Question: "Which store?", Why: "We run it already",
			Options: []decisions.Option{{Label: "Postgres", Chosen: true}, {Label: "SQLite", Description: "Nothing\nto run"}}},
		{ID: "retry", Title: "Kept retries in the queue", By: decisions.ByAgent, Via: decisions.ViaLogged, At: now.Add(-time.Hour), Session: "till-worker", Agent: "codex", Model: "gpt-6",
			Options: []decisions.Option{{Label: "The queue", Chosen: true}, {Label: "The caller"}}},
		{ID: "go", Title: "Merge now", By: decisions.ByUser, Via: decisions.ViaTab, At: now.Add(-2 * time.Hour), Session: "web",
			Options: []decisions.Option{{Label: "Merge now", Chosen: true}, {Label: "Wait"}}},
	}, more...)
	if n, err := decisions.Add(ds...); n != len(ds) || err != nil {
		t.Fatal(n, err)
	}
}

func runDecisions(args ...string) (out, errs string, code int) {
	var o, e bytes.Buffer
	code = RunDecisions(args, &o, &e)
	return o.String(), e.String(), code
}

func TestDecisionsCommand(t *testing.T) {
	decisionRecord(t)
	out, errs, code := runDecisions()
	if code != 0 || !strings.HasPrefix(out, "Database: Postgres\n  ") || !strings.Contains(out, "you, in shop-orchestrator · id db") ||
		!strings.Contains(out, "till-worker (codex, gpt-6)") || strings.Contains(out, "Merge now") || !strings.Contains(errs, "1 go-ahead (") {
		t.Errorf("%d\n%s\n%s", code, out, errs)
	}
	if out, _, _ = runDecisions("sqlite"); !strings.Contains(out, "○ SQLite") || !strings.Contains(out, "you, asked by shop-orchestrator") {
		t.Errorf("one match is shown in full:\n%s", out)
	}
	if out, _, _ = runDecisions("-by:you"); !strings.Contains(out, "Kept retries") || strings.Contains(out, "Postgres") {
		t.Errorf("a filter to leave out isn't a flag:\n%s", out)
	}
	if out, _, code = runDecisions("nothing-like-it"); code != 0 || out != "no decisions match\n" {
		t.Errorf("%d %q", code, out)
	}
	if out, errs, _ = runDecisions("--limit", "1"); strings.Contains(out, "retries") || !strings.Contains(errs, "1 of 2 shown") {
		t.Errorf("%s\n%s", out, errs)
	}
	for _, bad := range [][]string{{"--nope"}, {"--limit"}, {"--limit=0"}, {"--json", "--markdown"}} {
		if _, errs, code = runDecisions(bad...); code != 2 || errs == "" {
			t.Errorf("%v: %d %q", bad, code, errs)
		}
	}
}

func TestDecisionsJSON(t *testing.T) {
	decisionRecord(t)
	out, _, _ := runDecisions("--json", "--all", "merge")
	var ds []decisions.Decision
	if err := json.Unmarshal([]byte(out), &ds); err != nil || len(ds) != 1 || ds[0].ID != "go" || !ds[0].Options[0].Chosen {
		t.Errorf("%v %+v", err, ds)
	}
	if out, _, _ = runDecisions("--json", "nothing-like-it"); strings.TrimSpace(out) != "[]" {
		t.Errorf("none is an empty list: %q", out)
	}
}

func TestDecisionsMarkdown(t *testing.T) {
	decisionRecord(t)
	out, _, _ := runDecisions("--markdown")
	day := time.Now().Format("2 January 2006")
	want := "## Database: Postgres\n\nDecided on " + day + " by a person.\n\n**Context:** Orders outgrew the file.\n\n**Question:** Which store?\n\n" +
		"**Options:**\n\n- **Postgres** (chosen)\n- SQLite: Nothing to run\n\n**Decision:** Postgres\n\n**Why:** We run it already\n\n## Kept retries"
	if !strings.HasPrefix(out, want) {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
	if !strings.Contains(out, "by an agent (codex, gpt-6).") || strings.Contains(out, "shop-orchestrator") || strings.Contains(out, "till-worker") {
		t.Errorf("who, and no session names:\n%s", out)
	}
}

func TestSearchDecisionsTool(t *testing.T) {
	var many []decisions.Decision
	for i := range 30 {
		many = append(many, decisions.Decision{ID: fmt.Sprint("m", i), Title: "Colour of the shed", By: decisions.ByUser, At: time.Now().AddDate(0, 0, -i-1), Session: "shed"})
	}
	decisionRecord(t, many...)
	out, err := call(t, "search_decisions", map[string]any{"query": "sqlite"})
	if err != nil || !strings.HasPrefix(out, "Database: Postgres\n") || !strings.Contains(out, "the user, asked by shop-orchestrator") || !strings.Contains(out, "why: We run it already") {
		t.Errorf("%v\n%s", err, out)
	}
	if out, _ = call(t, "search_decisions", map[string]any{"query": "shed"}); !strings.HasPrefix(out, "5 of 30, newest first") || strings.Count(out, "Colour of") != 5 {
		t.Errorf("five unless asked for more:\n%s", out)
	}
	if out, _ = call(t, "search_decisions", map[string]any{"query": "shed", "limit": 1000}); strings.Count(out, "Colour of") != 20 {
		t.Errorf("never more than 20: %d", strings.Count(out, "Colour of"))
	}
	if out, err = call(t, "search_decisions", map[string]any{"query": "zebra"}); err != nil || !strings.HasPrefix(out, "no decision matches") {
		t.Errorf("%v %s", err, out)
	}
	if _, err = call(t, "search_decisions", map[string]any{"query": " "}); err == nil {
		t.Error("a search needs a word")
	}
}
