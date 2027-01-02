package mcp

import (
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestUsagePauseTriage(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	stamp := now.Format(time.RFC3339)
	c := transcript.Conversation{SessionID: "sample", LastTimestamp: stamp, LastError: "429", LastErrorTs: stamp, UsageReset: now.Add(time.Minute)}
	l := sessions.LiveSession{Stat: sessions.SessionStat{Status: "idle", Since: now}}
	for _, step := range []struct {
		after  time.Duration
		bucket string
		kind   StuckKind
	}{
		{0, BucketWaitingOnExternal, NotStuck},
		{5 * time.Minute, BucketWaitingOnExternal, NotStuck},
		{6 * time.Minute, BucketStalled, StuckError},
	} {
		at := now.Add(step.after)
		r := triageOf(c, l, nil, nil, at, time.Hour)
		if r.Bucket != step.bucket {
			t.Fatal(r.Bucket, r.Reason)
		}
		st := StuckOf(c, l.Stat, time.Time{}, at, func() (int, int) { return 0, 0 })
		if st.Kind != step.kind {
			t.Fatal(st)
		}
	}
}
