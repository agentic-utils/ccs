package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func decisionTest(t *testing.T, c sessions.Caller, ok bool) {
	t.Helper()
	dir := t.TempDir()
	oldDir, oldCaller, oldProjects, oldCodex := decisions.Dir, sessions.CallingSession, transcript.GetProjectsDir, transcript.CodexHome
	decisions.Dir = func() string { return filepath.Join(dir, "decisions") }
	sessions.CallingSession = func() (sessions.Caller, bool) { return c, ok }
	transcript.GetProjectsDir = func() string { return filepath.Join(dir, "projects") }
	transcript.CodexHome = func() string { return filepath.Join(dir, "codex") }
	t.Cleanup(func() {
		decisions.Dir, sessions.CallingSession, transcript.GetProjectsDir, transcript.CodexHome = oldDir, oldCaller, oldProjects, oldCodex
	})
}

func retries() map[string]any {
	return map[string]any{
		"title": "Kept retries in the job queue, not the caller", "context": "Two callers each had a retry loop.",
		"options": []map[string]string{{"label": "Job queue", "description": "One place."}, {"label": "Each caller"}},
		"chosen":  "Job queue", "why": "One place to change.",
		// Claims about who: none of them is an argument.
		"by": "user", "session": "someone-else", "agent": "agy", "model": "made-up", "at": "2020-01-01T00:00:00Z",
	}
}

// Who decided, with which agent and model, is what ccs knows of the caller.
func TestLogDecisionRecordsTheCaller(t *testing.T) {
	const thread = "01a264de-0000-7000-8000-000000000001"
	for _, c := range []struct {
		caller sessions.Caller
		file   []string
		line   string
		who    string
	}{
		{sessions.Caller{ID: "s1", Name: "stock-worker"}, []string{"projects", "p", "s1.jsonl"},
			`{"type":"assistant","message":{"model":"claude-opus-5-5","content":[{"type":"text","text":"say \"model\":\"other\""}]}}` + "\n" + `{"type":"assistant","message":{"model":"<synthetic>"}}`,
			"stock-worker (claude, opus 5.5)"},
		{sessions.Caller{ID: thread, Name: "till-worker", Kind: "codex"}, []string{"codex", "sessions", "2026", "03", "02", "rollout-2026-03-02T10-00-00-" + thread + ".jsonl"},
			`{"type":"turn_context","payload":{"model":"gpt-6"}}`, "till-worker (codex, gpt-6)"},
		{sessions.Caller{ID: "nowhere", Name: "van-worker", Kind: "agy"}, nil, "", "van-worker (agy)"},
	} {
		decisionTest(t, c.caller, true)
		if c.file != nil {
			p := filepath.Join(append([]string{filepath.Dir(decisions.Dir())}, c.file...)...)
			os.MkdirAll(filepath.Dir(p), 0o700)
			os.WriteFile(p, []byte(c.line+"\n"), 0o600)
		}
		out, err := call(t, "log_decision", retries())
		if err != nil {
			t.Fatal(err)
		}
		ds, _ := decisions.Load()
		if len(ds) != 1 || ds[0].Who() != c.who || ds[0].By != decisions.ByAgent || ds[0].SessionID != c.caller.ID || ds[0].At.Year() == 2020 {
			t.Fatalf("%+v", ds)
		}
		for _, want := range []string{"not the user's", ds[0].ID, c.who, "● Job queue: One place.", "○ Each caller", "why: One place to change."} {
			if !strings.Contains(out, want) {
				t.Errorf("the reply lacks %q:\n%s", want, out)
			}
		}
		if again, err := call(t, "log_decision", retries()); err != nil || !strings.HasPrefix(again, "already recorded") {
			t.Errorf("again: %q %v", again, err)
		}
	}
}

func TestLogDecisionRefuses(t *testing.T) {
	decisionTest(t, sessions.Caller{}, false)
	if _, err := call(t, "log_decision", retries()); err == nil || !strings.Contains(err.Error(), "which session") {
		t.Errorf("from outside any session: %v", err)
	}
	decisionTest(t, sessions.Caller{ID: "s1", Name: "stock-worker"}, true)
	args := retries()
	args["title"] = "Retry strategy"
	if _, err := call(t, "log_decision", args); err == nil || !strings.Contains(err.Error(), "names a topic") {
		t.Errorf("a bare topic: %v", err)
	}
}
