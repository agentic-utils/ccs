package transcript

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// compactConv parses a continued session: a compaction's summary first, then
// whatever lines follow.
func compactConv(t *testing.T, cwd string, lines ...string) *Conversation {
	t.Helper()
	conv := &Conversation{SessionID: "470dfd21-b409-45a7-9c1e-000000000000"}
	all := append([]string{
		fmt.Sprintf(`{"type":"user","isCompactSummary":true,"isVisibleInTranscriptOnly":true,"cwd":%q,"timestamp":"2026-11-03T10:00:00Z","message":{"role":"user","content":"This session is being continued from a previous conversation that ran out of context. The summary mentions zanzibar."}}`, cwd),
	}, lines...)
	for _, l := range all {
		if !ParseLine(conv, []byte(l)) {
			t.Fatalf("bad line %s", l)
		}
	}
	FinishParse(conv)
	return conv
}

// A compaction's summary is kept, as a compact message nobody typed: never
// the topic, never the last thing said, and it doesn't make the session newer.
func TestCompactSummaryIsNotTheUserSpeaking(t *testing.T) {
	conv := compactConv(t, "/work/demo-app",
		`{"type":"assistant","timestamp":"2026-11-03T09:59:00Z","message":{"role":"assistant","content":[{"type":"text","text":"Earlier reply."}]}}`,
	)
	if len(conv.Messages) != 2 || conv.Messages[0].Role != RoleCompact {
		t.Fatalf("the summary is a compact message: %+v", conv.Messages)
	}
	if !strings.Contains(SearchTextOf(*conv), "zanzibar") {
		t.Error("the summary stays searchable")
	}
	if MsgStep(conv.Messages[0]) != StepNote {
		t.Error("it folds as a note, not an anchor the user typed")
	}

	// Only the summary: nothing said, and LastTimestamp isn't moved by it.
	only := compactConv(t, "/work/demo-app")
	if n := LastSaid(only.Messages); n != -1 {
		t.Errorf("a summary is nobody speaking, got %d", n)
	}
	if only.LastTimestamp != "" {
		t.Errorf("a summary doesn't make the session newer: %q", only.LastTimestamp)
	}
	if only.FirstTimestamp == "" {
		t.Error("the session still started when its summary was written")
	}
}

// The topic skips the summary and other openers nobody typed; with nothing
// typed, it's the folder and the day it started, and the id stays searchable.
func TestTopicSkipsUntypedOpeners(t *testing.T) {
	conv := compactConv(t, "/work/demo-app",
		`{"type":"user","timestamp":"2026-11-03T10:01:00Z","message":{"role":"user","content":"[Request interrupted by user]"}}`,
		`{"type":"user","timestamp":"2026-11-03T10:02:00Z","message":{"role":"user","content":"fix the flaky login test"}}`,
	)
	if got := GetTopic(*conv); got != "fix the flaky login test" {
		t.Errorf("topic = %q, want the first typed prompt", got)
	}

	untyped := compactConv(t, "/work/demo-app")
	want := "demo-app · " + time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC).Local().Format("2 Jan")
	if got := GetTopic(*untyped); got != want {
		t.Errorf("topic = %q, want %q", got, want)
	}
	if !strings.Contains(SearchTextOf(*untyped), untyped.SessionID) {
		t.Error("the id stays searchable")
	}

	for _, text := range []string{"This session is being continued from x", "Caveat: local", "[Request interrupted by user]", "Another Claude session sent a message:", "Standing rules for this session, from x"} {
		c := Conversation{SessionID: "sid", Messages: []Message{{Role: "user", Text: text}}}
		if got := GetTopic(c); got != "sid" {
			t.Errorf("%q names nothing (no folder: the id), got %q", text, got)
		}
	}
	if got := FallbackTopic(Conversation{SessionID: "sid", Cwd: "/work/demo-app/"}); got != "demo-app" {
		t.Errorf("no start time: the folder alone, got %q", got)
	}
	if got := FallbackTopic(Conversation{SessionID: "sid", Cwd: "unknown"}); got != "sid" {
		t.Errorf("no folder: the id, got %q", got)
	}
}
