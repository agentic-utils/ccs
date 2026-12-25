package mcp

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// readWatchFirstSeen is the real watchFirstSeen, kept by TestMain before
// it stubs it.
var readWatchFirstSeen func() func(string) (time.Time, bool)

// sleptConv is a worker whose last turn the Mac's sleep cut short: work,
// then Claude Code's synthetic API error reply, then nothing.
func sleptConv(now time.Time) transcript.Conversation {
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339Nano) }
	return transcript.Conversation{SessionID: "id-slept", Title: "review-widget-pr", LastTimestamp: ts(90 * time.Minute),
		LastError: "server_error computer_slept", LastErrorTs: ts(90 * time.Minute),
		Messages: []transcript.Message{
			{Role: "user", Text: "Review the widget PR and post your findings.", Ts: ts(2 * time.Hour)},
			{Role: "assistant", Text: "All done reading the diff.", Ts: ts(110 * time.Minute)},
			{Role: "assistant", Text: "API Error: Your computer went to sleep mid-response", Ts: ts(90 * time.Minute)},
		}}
}

// A turn that ended on an API error is stalled, never done (whatever it
// said before), and not once anything follows the error.
func TestTriageAPIErrorIsStalled(t *testing.T) {
	defer stubOwned(nil)()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	idle := sessions.LiveSession{PID: 4242, Stat: sessions.SessionStat{Status: "idle", Since: now.Add(-90 * time.Minute)}}

	r := triageOf(sleptConv(now), idle, nil, nil, now, time.Hour*3)
	if r.Bucket != BucketStalled || r.APIError != "server_error computer_slept" || !strings.Contains(r.Reason, "API error (server_error computer_slept)") || !strings.Contains(r.Reason, "not finished") {
		t.Errorf("ended on an API error: stalled at once, got %s %q (api_error %q)", r.Bucket, r.Reason, r.APIError)
	}

	// Its last message is the error even when "done" came just before.
	c := sleptConv(now)
	c.Messages[1].Text = "All done."
	if r := triageOf(c, idle, nil, nil, now, DefaultStallAfter); r.Bucket != BucketStalled {
		t.Errorf("done before the error isn't done: %s %q", r.Bucket, r.Reason)
	}

	// The user wrote after the error: that's a turn of its own, not the error.
	c = sleptConv(now)
	c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: "carry on", Ts: now.Add(-time.Minute).UTC().Format(time.RFC3339Nano)})
	c.LastTimestamp = c.Messages[len(c.Messages)-1].Ts
	if r := triageOf(c, idle, nil, nil, now, DefaultStallAfter); r.APIError != "" || strings.Contains(r.Reason, "API error") {
		t.Errorf("a message after the error: no longer stuck on it, got %s %q", r.Bucket, r.Reason)
	}

	// A wake-up still to come will start its next turn: waiting on that.
	c = sleptConv(now)
	c.Schedules = []transcript.Schedule{{Kind: "wakeup", Desc: "check CI", Set: now.Add(-time.Hour).UTC().Format(time.RFC3339Nano), Next: now.Add(10 * time.Minute)}}
	if r := triageOf(c, idle, nil, nil, now, DefaultStallAfter); r.Bucket != BucketWaitingOnExternal {
		t.Errorf("a wake-up pending: waiting on it, got %s %q", r.Bucket, r.Reason)
	}
}

// A wake-up due while the Mac slept, with no turn since, still holds the
// session: waiting on it, saying it's overdue.
func TestTriageOverdueWakeUp(t *testing.T) {
	defer stubOwned(nil)()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339Nano) }
	c := transcript.Conversation{SessionID: "id-loop", Title: "ci-loop", LastTimestamp: ts(40 * time.Minute),
		Messages:  []transcript.Message{{Role: "user", Text: "watch CI", Ts: ts(time.Hour)}, {Role: "assistant", Text: "Checking back in 20 minutes.", Ts: ts(40 * time.Minute)}},
		Schedules: []transcript.Schedule{{Kind: "wakeup", Desc: "check CI", Set: ts(40 * time.Minute), Next: now.Add(-20 * time.Minute)}}}
	l := sessions.LiveSession{PID: 4243, Stat: sessions.SessionStat{Status: "idle", Since: now.Add(-40 * time.Minute)}}
	r := triageOf(c, l, nil, nil, now, DefaultStallAfter)
	if r.Bucket != BucketWaitingOnExternal || r.Schedules != 1 || !strings.Contains(r.Reason, "wakeup due 20m ago, not fired yet") {
		t.Errorf("overdue wake-up: waiting on it, got %s %q (schedules %d)", r.Bucket, r.Reason, r.Schedules)
	}
}

func TestReapNeverAPIError(t *testing.T) {
	stubReap(t)
	r := idleRow("w")
	r.Bucket, r.APIError = BucketStalled, "server_error computer_slept"
	why := reapBlock(r, newReapContext([]TriageRow{r}), 10*time.Minute)
	if !strings.Contains(why, "API error (server_error computer_slept)") {
		t.Errorf("a turn ended on an API error is never reaped, got %q", why)
	}
	rows := []TriageRow{r}
	markReapable(rows, 10*time.Minute)
	if rows[0].Reapable == nil || *rows[0].Reapable || strings.Count(rows[0].Reason+rows[0].ReapBlockedBy, "API error") != 1 {
		t.Errorf("marked not reapable, the error said once: %+v", rows[0])
	}
}

// A session ccs watch hasn't seen before, or first saw under
// ReapResumeGrace ago, is never reaped, however long its transcript says
// it has sat idle; once it has watched it that long, the usual rule holds.
func TestReapNotOnFirstSight(t *testing.T) {
	stubReap(t)
	now := time.Now()
	for _, c := range []struct {
		name  string
		first time.Time
		known bool
		want  string
	}{
		{"never seen", time.Time{}, false, "only just seen it"},
		{"seen 5 minutes ago", now.Add(-5 * time.Minute), true, "first saw it 5m ago, under 30m"},
		{"seen an hour ago", now.Add(-time.Hour), true, ""},
		{"recorded before first sightings were kept", time.Time{}, true, ""},
	} {
		r := idleRow("w")
		r.IdleSeconds, r.Idle = int64((94 * time.Minute).Seconds()), "1h34m"
		ctx := newReapContext([]TriageRow{r})
		ctx.now = now
		ctx.seen = func(string) (time.Time, bool) { return c.first, c.known }
		why := reapBlock(r, ctx, 10*time.Minute)
		if (c.want == "") != (why == "") || !strings.Contains(why, c.want) {
			t.Errorf("%s: %q, want %q", c.name, why, c.want)
		}
	}
}

// The real lookup reads the session events' record: no record or an ended
// one is not known (a resume is a new sighting), else its First.
func TestWatchFirstSeenReadsTheRecord(t *testing.T) {
	first := time.Date(2026, 11, 20, 11, 0, 0, 0, time.UTC)
	recs := map[string]sessionEventRec{
		"id-a": {First: first, Seen: first.Add(time.Hour), Name: "a"},
		"id-b": {First: first, Seen: first, Name: "b", Ended: true},
	}
	data, _ := json.Marshal(recs)
	if err := os.WriteFile(sessionEventsPath(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(sessionEventsPath()) })
	seen := readWatchFirstSeen()
	if f, ok := seen("id-a"); !ok || !f.Equal(first) {
		t.Errorf("recorded: %v %v", f, ok)
	}
	if _, ok := seen("id-b"); ok {
		t.Error("ended: a new sighting")
	}
	if _, ok := seen("id-c"); ok {
		t.Error("no record: not known")
	}
	os.Remove(sessionEventsPath())
	if _, ok := readWatchFirstSeen()("id-a"); ok {
		t.Error("no record file: nothing known")
	}
}

// The child-turn notice names an API error once, not again as stalled.
func TestWorthTellingAPIErrorOnce(t *testing.T) {
	row := TriageRow{Bucket: BucketStalled, APIError: "529 overloaded", Reason: "its last turn ended on an API error (529 overloaded) just now ago: stuck, not finished; message it to carry on"}
	why := worthTelling(row, turnTail{Conv: transcript.Conversation{LastError: "529 overloaded"}}, nil)
	if len(why) != 1 || why[0] != "hit an API error: 529 overloaded" {
		t.Errorf("told once: %q", why)
	}
}
