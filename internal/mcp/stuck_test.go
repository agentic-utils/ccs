package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The list (StuckOf) and the orchestrators' notices (triage) call the same
// sessions stuck.
func TestStuckAgreesWithTriage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "waits.json")
	old := waitsPath
	waitsPath = func() string { return path }
	t.Cleanup(func() { waitsPath = old })
	now := time.Now()
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339Nano) }
	if err := setWait("marked", "marked", now.Add(time.Hour), "the deploy", now); err != nil {
		t.Fatal(err)
	}
	const tool = `{"type":"assistant","timestamp":"TS","message":{"role":"assistant","content":[{"type":"text","text":"Running the tests."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"npm test"}}]}}`
	const prompt = `{"type":"user","timestamp":"TS","message":{"content":"build it"}}`
	conv := func(id, line string, ago time.Duration) transcript.Conversation {
		c := transcript.Conversation{SessionID: id}
		transcript.ParseLine(&c, []byte(strings.Replace(line, "TS", ts(ago), 1)))
		transcript.FinishParse(&c)
		return c
	}
	errored := func(id string, login bool) transcript.Conversation {
		return transcript.Conversation{SessionID: id, LastTimestamp: ts(20 * time.Minute), LastError: "429 rate_limit", LastErrorTs: ts(20 * time.Minute), LoginLapsed: login}
	}
	saidSince := errored("said", false)
	saidSince.LastTimestamp = ts(time.Minute)
	for _, tc := range []struct {
		c         transcript.Conversation
		status    string
		since     time.Duration
		subagents int
		want      StuckKind
	}{
		{errored("error", false), "idle", 20 * time.Minute, 0, StuckError},
		{errored("lapsed", true), "idle", 20 * time.Minute, 0, StuckLogin},
		{errored("marked", false), "idle", 20 * time.Minute, 0, NotStuck},
		{errored("helped", false), "idle", 20 * time.Minute, 1, NotStuck},
		{errored("again", false), "busy", time.Minute, 0, NotStuck},
		{saidSince, "idle", time.Minute, 0, NotStuck},
		{conv("hung", tool, 90*time.Minute), "busy", 2 * time.Hour, 0, StuckHung},
		{conv("hung-helped", tool, 90*time.Minute), "busy", 2 * time.Hour, 1, NotStuck},
		{conv("long", tool, 30*time.Minute), "busy", 2 * time.Hour, 0, NotStuck},
		{conv("new-turn", tool, 90*time.Minute), "busy", time.Minute, 0, NotStuck},
		{conv("silent", prompt, 30*time.Minute), "busy", 30 * time.Minute, 0, StuckUnanswered},
		{transcript.Conversation{SessionID: "nothing-said"}, "busy", 2 * time.Hour, 0, NotStuck},
		{conv("prompt", tool, 90*time.Minute), "waiting", 90 * time.Minute, 0, NotStuck},
	} {
		id := tc.c.SessionID
		st := sessions.SessionStat{Status: tc.status, Since: now.Add(-tc.since)}
		got := StuckOf(tc.c, st, time.Time{}, now, func() (int, int) { return 0, tc.subagents })
		if got.Kind != tc.want {
			t.Errorf("%s: kind %d, want %d", id, got.Kind, tc.want)
		}
		if tc.subagents > 0 {
			continue // triage counts them from the disk
		}
		var wait *waitMark
		if m, ok := activeWaits(now)[id]; ok {
			wait = &m
		}
		r := triageOf(tc.c, sessions.LiveSession{PID: 1, Stat: st}, nil, wait, now, 24*time.Hour)
		if stuck := r.Bucket == BucketStalled || r.LoginLapsed; stuck != (got.Kind != NotStuck) {
			t.Errorf("%s: the list says kind %d, triage %s: %s", id, got.Kind, r.Bucket, r.Reason)
		}
	}
}

func TestCodexToolActivityKeepsTurnWorking(t *testing.T) {
	now := time.Now().UTC()
	started := now.Add(-HungAfter - 10*time.Minute)
	recent := now.Add(-10 * time.Second)
	ts := func(s time.Time) string { return s.Format(time.RFC3339Nano) }
	for _, tc := range []struct {
		kind, record, payload string
		active                bool
	}{
		{"function", "response_item", `{"type":"function_call","name":"inspect","call_id":"c"}`, true},
		{"output", "response_item", `{"type":"function_call_output","call_id":"c","output":"` + strings.Repeat("x", 300<<10) + `"}`, true},
		{"custom", "response_item", `{"type":"custom_tool_call","name":"patch","call_id":"c"}`, true},
		{"custom-output", "response_item", `{"type":"custom_tool_call_output","call_id":"c","output":"ok"}`, true},
		{"completed", "event_msg", `{"type":"item_completed","item":{"type":"CommandExecution","command":"echo ok"}}`, true},
		{"limits", "event_msg", `{"type":"token_count","rate_limits":{"limit_id":"codex"}}`, false},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			data := fmt.Sprintf(`{"timestamp":"%[1]s","type":"session_meta","payload":{"id":"00000000-0000-0000-0000-000000000067","cwd":"/work"}}
{"timestamp":"%[1]s","type":"event_msg","payload":{"type":"task_started"}}
{"timestamp":"%[1]s","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"read this"}]}}
{"timestamp":"%[2]s","type":"%[3]s","payload":%[4]s}
`, ts(started), ts(recent), tc.record, tc.payload)
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := transcript.ParseCodexFile(path, time.Time{}, 0)
			if err != nil || c == nil || c.LastTimestamp != ts(started) {
				t.Fatalf("changed last chat time or failed to parse: %v", err)
			}
			st := sessions.SessionStat{Status: "busy", Since: started}
			for _, at := range []time.Time{now, now.Add(HungAfter + time.Minute)} {
				stuck := StuckOf(*c, st, time.Time{}, at, func() (int, int) { return 0, 0 })
				row := triageOf(*c, sessions.LiveSession{PID: 4, Codex: true, Stat: st}, nil, nil, at, DefaultStallAfter)
				working := tc.active && at.Equal(now)
				if (stuck.Kind == NotStuck) != working || (row.Bucket == BucketWorking) != working {
					t.Errorf("want working %v, got stuck %v, bucket %s (%s)", working, stuck.Kind, row.Bucket, row.Reason)
				}
			}
		})
	}
}
