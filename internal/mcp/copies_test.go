package mcp

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A session resumed three times runs in three processes: ccs sessions names
// the copy ccs uses as its pid and lists the others, in JSON and in text,
// so the user can close them.
func TestRunSessionsReportsCopies(t *testing.T) {
	now := time.Now()
	conv := transcript.Conversation{SessionID: "s-dup", Cwd: "/code/demo", Title: "made-up-dup", IsCustomTitle: true,
		LastTimestamp: now.Add(-time.Minute).UTC().Format(time.RFC3339),
		Messages:      []transcript.Message{{Role: "assistant", Text: "ok", Ts: now.Add(-time.Minute).UTC().Format(time.RFC3339)}}}
	live := map[string]sessions.LiveSession{
		"s-dup": {PID: 501, Copies: []int{502, 503}, Start: now.Add(-time.Hour).UTC().Format(time.ANSIC),
			Stat: sessions.SessionStat{Status: "idle", Since: now.Add(-time.Minute), Name: "made-up-dup"}},
	}
	old := liveSessions
	t.Cleanup(func() { liveSessions = old })
	liveSessions = func() map[string]sessions.LiveSession { return live }
	load := func() ([]transcript.Conversation, error) { return []transcript.Conversation{conv}, nil }

	rows := SessionRows([]transcript.Conversation{conv}, live, false, now)
	if len(rows) != 1 || rows[0].PID != 501 || !slices.Equal(rows[0].OtherPIDs, []int{502, 503}) {
		t.Fatalf("the row names the copy in use and the others: %+v", rows)
	}

	var out, errs strings.Builder
	if code := RunSessions([]string{"--json"}, &out, &errs, load); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	if s := strings.Join(strings.Fields(out.String()), ""); !strings.Contains(s, `"pid":501`) || !strings.Contains(s, `"other_pids":[502,503]`) {
		t.Errorf("json carries other_pids:\n%s", out.String())
	}

	out.Reset()
	RunSessions(nil, &out, &errs, load)
	if !strings.Contains(out.String(), "running 3 times: ccs uses pid 501 (the oldest); close the others (pid 502, 503)") {
		t.Errorf("text says it runs three times:\n%s", out.String())
	}

	// One process: no other_pids at all.
	live["s-dup"] = sessions.LiveSession{PID: 501, Stat: sessions.SessionStat{Status: "idle"}}
	out.Reset()
	RunSessions([]string{"--json"}, &out, &errs, load)
	if strings.Contains(out.String(), "other_pids") {
		t.Errorf("a session in one process has no other_pids:\n%s", out.String())
	}
}
