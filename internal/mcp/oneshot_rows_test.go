package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A one-shot run (agy -p from a script) goes under the session that started
// it, as the list has it, and by one short line of its prompt, in ccs
// sessions, list_sessions and triage. It is never closed automatically, nor
// counted in its parent's tree.
func TestOneShotRunsHaveTheirStarterAndAShortName(t *testing.T) {
	dir := t.TempDir()
	oldMarks, oldParents, oldLive := state.MarksPath, sessions.ParentsPath, liveSessions
	t.Cleanup(func() { state.MarksPath, sessions.ParentsPath, liveSessions = oldMarks, oldParents, oldLive })
	state.MarksPath = filepath.Join(dir, "sessions.json")
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	if err := os.WriteFile(sessions.ExecParentsPath(), []byte(`{"run":{"parent":"boss-id","at":"2026-11-10T10:00:00Z"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ts := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	prompt := "Try the seed planner.\n\nThen write a report:\n" + strings.Repeat("- one more thing to look at\n", 60)
	convs := []transcript.Conversation{
		{SessionID: "boss-id", Title: "garden-boss", LastTimestamp: ts, Messages: []transcript.Message{{Role: "user", Text: "hi", Ts: ts}}},
		{SessionID: "run", Kind: transcript.KindAgy, AgyPrint: true, Spawned: true, LastTimestamp: ts, Messages: []transcript.Message{{Role: "user", Text: prompt, Ts: ts}}},
	}
	live := map[string]sessions.LiveSession{
		"boss-id": {PID: 1, Stat: sessions.SessionStat{Name: "garden-boss", Status: "idle"}},
		"run":     {PID: 2, Agy: true, Stat: sessions.SessionStat{Status: "busy"}},
	}
	liveSessions = func() map[string]sessions.LiveSession { return live }

	check := func(where, name, parent string) {
		t.Helper()
		if parent != "garden-boss" {
			t.Errorf("%s: parent %q", where, parent)
		}
		if !strings.HasPrefix(name, "Try the seed planner. Then write") || strings.Contains(name, "\n") || len([]rune(name)) > 81 {
			t.Errorf("%s: name %q", where, name)
		}
	}
	for _, r := range SessionRows(convs, live, false, now) {
		if r.Session == "run" {
			check("ccs sessions", r.Name, r.Parent)
		}
	}
	rows := triageRows(convs, live, now, time.Hour, false)
	for _, r := range rows {
		if r.Session != "run" {
			continue
		}
		check("triage", r.Name, r.Parent)
		r.Kind, r.Status, r.Bucket = "claude", "idle", BucketDone // as a claude -p run between turns
		if why := reapBlock(r, newReapContext(rows), 0); !strings.Contains(why, "one-shot") {
			t.Errorf("never closed automatically: %q", why)
		}
	}
	if lines := treeWidthLines(rows, nil, now); len(lines) != 0 {
		t.Errorf("not counted in its parent's tree: %+v", lines)
	}
	out := mcpList(convs, live, map[string]string{"run": "garden-boss"}, sessions.LiveNames(live), 10)
	if strings.Contains(out, "Then write a report:\n") {
		t.Errorf("list_sessions names it on one line:\n%s", out)
	}
}
