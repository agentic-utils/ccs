package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// asleepFrom makes the machine asleep between from and to, for the test.
func asleepFrom(t *testing.T, from, to time.Time) {
	t.Helper()
	old := state.AsleepBetween
	t.Cleanup(func() { state.AsleepBetween = old })
	state.AsleepBetween = func(a, b time.Time) time.Duration {
		return max(minTime(b, to).Sub(maxTime(a, from)), 0)
	}
}

func nightConv(last time.Time) transcript.Conversation {
	ts := last.UTC().Format(time.RFC3339Nano)
	return transcript.Conversation{SessionID: "id-night", Title: "widget-worker", LastTimestamp: ts,
		Messages: []transcript.Message{{Role: "assistant", Text: "Pushed the widget change.", Ts: ts}}}
}

func TestTriageCountsNoTimeAsleep(t *testing.T) {
	defer stubOwned(nil)()
	last := time.Date(2026, 3, 2, 22, 0, 0, 0, time.UTC)
	woke := last.Add(9 * time.Hour)
	asleepFrom(t, last.Add(5*time.Minute), woke)
	row := func(status string, now time.Time) TriageRow {
		l := sessions.LiveSession{PID: 4242, Stat: sessions.SessionStat{Status: status, Since: last}}
		return triageOf(nightConv(last), l, nil, nil, now, DefaultStallAfter)
	}

	r := row("idle", woke.Add(2*time.Minute))
	if r.Bucket != BucketIdle || r.IdleSeconds != 7*60 || r.IdleSince != last.Format(time.RFC3339) {
		t.Errorf("7m awake since its last turn: idle, got %s %ds since %s: %s", r.Bucket, r.IdleSeconds, r.IdleSince, r.Reason)
	}
	if r := row("idle", woke.Add(11*time.Minute)); r.Bucket != BucketStalled || r.Idle != "16m" {
		t.Errorf("16m awake: stalled, got %s %s: %s", r.Bucket, r.Idle, r.Reason)
	}
	if r := row("busy", woke.Add(2*time.Minute)); r.Bucket != BucketWorking {
		t.Errorf("mid-turn over the night isn't hung: %s %s", r.Bucket, r.Reason)
	}
	if r := row("busy", woke.Add(time.Hour)); r.Bucket != BucketStalled {
		t.Errorf("silent for over an hour awake is: %s %s", r.Bucket, r.Reason)
	}
}

func TestNoNudgePerHourAsleep(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker", ID: "w1"}, true)
	sent := stubTodoNudges(t, nil)
	t0 := time.Now()
	sessions.AddItem(sessions.ListActor{Name: "worker", ID: "w1"}, sessions.ListOwner{Name: "worker", ID: "w1"}, "fix the flaky test", "", "", t0)
	row := TriageRow{Name: "worker", Session: "w1", Kind: "claude", Bucket: BucketStalled, Idle: "20m", TodosOpen: 1}
	nudgeTodos([]TriageRow{row}, t0)
	woke := t0.Add(8 * time.Hour)
	asleepFrom(t, t0.Add(10*time.Minute), woke)
	for h := range 8 { // a dark wake an hour
		nudgeTodos([]TriageRow{row}, t0.Add(time.Duration(h+1)*time.Hour))
	}
	if len(*sent) != 1 {
		t.Errorf("a night asleep brought %d nudges, want the one before it", len(*sent))
	}
	if nudgeTodos([]TriageRow{row}, woke.Add(51*time.Minute)); len(*sent) != 2 {
		t.Error("an hour awake since the last: nudged again")
	}
}

func TestReapHoldsCountNoTimeAsleep(t *testing.T) {
	start := time.Date(2026, 3, 2, 22, 0, 0, 0, time.UTC)
	woke := start.Add(9 * time.Hour)
	asleepFrom(t, start.Add(5*time.Minute), woke)
	conv := nightConv(start.Add(-time.Hour))
	if why := resumeHold(conv, start, woke.Add(time.Minute)); !strings.Contains(why, "6m ago, under 30m") {
		t.Errorf("resumed 6m of awake time ago holds it: %q", why)
	}
	if why := resumeHold(conv, start, woke.Add(time.Hour)); !strings.Contains(why, "hasn't taken a turn") {
		t.Errorf("past the grace, held only for not having spoken: %q", why)
	}
}

func TestScorecardChargesNoTimeAsleep(t *testing.T) {
	from := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	stalled := from.Add(13 * time.Hour)
	asleepFrom(t, stalled.Add(10*time.Minute), stalled.Add(9*time.Hour))
	sc := Scorecard{From: from, To: from.Add(24 * time.Hour)}
	in := func(string, string) bool { return true }
	sc.score([]reportEvent{
		{At: stalled, Event: "session_stalled", Session: "widget-worker", SessionID: "id-night"},
		{At: stalled.Add(9*time.Hour + 5*time.Minute), Event: "session_active", Session: "widget-worker", SessionID: "id-night"},
	}, orchTranscript{Mentions: []mention{{At: stalled.Add(9*time.Hour + 2*time.Minute), Text: "nudging widget-worker"}}}, in, nil, true)
	if sc.StalledMinutes != 15 {
		t.Errorf("stalled for 15m awake, charged %.0fm", sc.StalledMinutes)
	}
	if sc.Response.Missed != 0 || sc.Response.P50 != 12 {
		t.Errorf("answered 12m of awake time later: %+v", sc.Response)
	}
}
