package mcp

import (
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A one-shot run never counts as needing the user, whatever its status or
// last words: nobody can answer it.
func TestOneShotRunNeverNeedsYou(t *testing.T) {
	now := time.Now()
	at := now.Add(-time.Minute).UTC().Format(time.RFC3339)
	conv := transcript.Conversation{
		SessionID: "run", Kind: transcript.KindAgy, AgyPrint: true, Spawned: true, LastTimestamp: at,
		Messages: []transcript.Message{
			{Role: "user", Text: "try the flux app", Ts: at},
			{Role: "assistant", Text: "Should I try the other page too?", Ts: at},
		},
	}
	if !conv.Headless() {
		t.Fatal("the fixture isn't a one-shot run")
	}
	for _, status := range []string{"busy", "idle", "waiting"} {
		l := sessions.LiveSession{PID: 501, Agy: true, Stat: sessions.SessionStat{Status: status, Since: now.Add(-time.Minute)}}
		if r := triageOf(conv, l, nil, nil, now, DefaultStallAfter); r.Bucket == BucketWaitingOnUser {
			t.Errorf("%s: triage says %s: %s", status, r.Bucket, r.Reason)
		}
		s := NeedSession{Conv: conv, Stat: l.Stat, Live: true}
		if g := s.Group(now, func() (int, int) { return 0, 0 }); g != NeedNone {
			t.Errorf("%s: need group %d, want none", status, g)
		}
	}
}
