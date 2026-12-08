package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A Workflow run is a background task from its "launched in background"
// result until its task-notification, so a session whose turn ended while
// its workflow's agents work (and between its phases) isn't idle.
func TestWorkflowIsABackgroundTask(t *testing.T) {
	var conv Conversation
	for _, l := range []string{
		`{"type":"assistant","timestamp":"2026-11-10T11:00:00Z","message":{"content":[{"type":"tool_use","id":"w1","name":"Workflow","input":{"script":"export const meta = {}"}}]}}`,
		`{"type":"user","timestamp":"2026-11-10T11:00:01Z","message":{"content":[{"type":"tool_result","tool_use_id":"w1","content":"Workflow launched in background. Task ID: wtask1\nSummary: Bump the widget  library in every repo\nTranscript dir: /tmp/made-up"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-10T11:00:02Z","message":{"content":[{"type":"tool_use","id":"w2","name":"Workflow","input":{"name":"refused"}}]}}`,
		`{"type":"user","timestamp":"2026-11-10T11:00:03Z","message":{"content":[{"type":"tool_result","tool_use_id":"w2","content":"Error: the user declined"}]}}`,
	} {
		ParseLine(&conv, []byte(l))
	}
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	since := now.Add(-2 * time.Hour)
	running := RunningTasks(conv, since, now)
	if len(running) != 1 || running[0].Kind != "workflow" || running[0].Desc != "Bump the widget library in every repo" {
		t.Fatalf("a launched workflow is one running task, a refused one none: %+v", running)
	}
	ParseLine(&conv, []byte(`{"type":"user","timestamp":"2026-11-10T11:30:00Z","message":{"content":"<task-notification>\n<task-id>wtask1</task-id>\n<tool-use-id>w1</tool-use-id>\n<status>completed</status>\n</task-notification>"}}`))
	if running := RunningTasks(conv, since, now); len(running) != 0 {
		t.Errorf("its notification ends it: %+v", running)
	}
}

// A subagent quiet past SubagentIdle is an idle teammate, unless it is
// inside a tool call, which keeps it running up to SubagentCallMax.
func TestSubagentInsideAToolCallKeepsRunning(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	since := now.Add(-3 * time.Hour)
	for _, c := range []struct {
		why     string
		s       Subagent
		running bool
	}{
		{"quiet, no open call: idle", Subagent{Started: since, LastWrite: now.Add(-SubagentIdle - time.Minute)}, false},
		{"quiet inside a call", Subagent{Started: since, LastWrite: now.Add(-SubagentIdle - time.Minute), OpenCall: true}, true},
		{"inside a call past SubagentCallMax: its process died", Subagent{Started: since, LastWrite: now.Add(-SubagentCallMax - time.Minute), OpenCall: true}, false},
		{"finished", Subagent{Started: since, LastWrite: now.Add(-SubagentIdle - time.Minute), OpenCall: true, Finished: true}, false},
	} {
		if got := SubagentRunning(c.s, since, now); got != c.running {
			t.Errorf("%s: running %v, want %v", c.why, got, c.running)
		}
	}
}

// SubagentsOf marks a quiet subagent whose transcript ends in a tool call
// with no result, and doesn't treat the session as quiet meanwhile, since
// the call returning wakes it without its parent writing anything.
func TestSubagentsOfSeesAnOpenCall(t *testing.T) {
	globs := 0
	subagentMetaGlob = func(p string) ([]string, error) { globs++; return filepath.Glob(p) }
	t.Cleanup(func() { subagentMetaGlob = filepath.Glob })

	dir := t.TempDir()
	conv := Conversation{FilePath: filepath.Join(dir, "s.jsonl"), Size: 10}
	sub := filepath.Join(dir, "s", "subagents")
	os.MkdirAll(sub, 0o755)
	quiet := time.Now().Add(-SubagentIdle - time.Minute)
	write := func(name, body string) {
		os.WriteFile(filepath.Join(sub, name+".meta.json"), []byte(`{"name":"`+name+`","finished":false}`), 0o644)
		p := filepath.Join(sub, name+".jsonl")
		os.WriteFile(p, []byte(body), 0o644)
		os.Chtimes(p, quiet, quiet)
	}
	call := `{"type":"assistant","timestamp":"2026-11-10T11:00:00Z","message":{"content":[{"type":"text","text":"running the tests"},{"type":"tool_use","id":"c1","name":"Bash","input":{"command":"make test"}}]}}` + "\n"
	result := `{"type":"user","timestamp":"2026-11-10T11:00:05Z","message":{"content":[{"type":"tool_result","tool_use_id":"c1","content":"ok"}]}}` + "\n"
	reply := `{"type":"assistant","timestamp":"2026-11-10T11:00:06Z","message":{"content":"all green"}}` + "\n"
	write("agent-busy", call)
	write("agent-idle", call+result+reply)
	write("agent-halfline", call+result+`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"c2"`) // a line still being written says nothing
	os.Chtimes(sub, quiet, quiet)

	open := map[string]bool{}
	for _, s := range SubagentsOf(conv) {
		open[s.Name] = s.OpenCall
	}
	if !open["agent-busy"] || open["agent-idle"] || open["agent-halfline"] || len(open) != 3 {
		t.Errorf("open calls: %v", open)
	}

	subagentCache.Lock()
	dirKey := filepath.Join(strings.TrimSuffix(conv.FilePath, ".jsonl"), "subagents")
	r := subagentCache.m[dirKey]
	r.at = time.Now().Add(-2 * subagentsTTL)
	subagentCache.m[dirKey] = r
	subagentCache.Unlock()
	SubagentsOf(conv)
	if globs != 2 {
		t.Errorf("a subagent inside a call isn't quiet: listed %d times, want 2", globs)
	}
}
