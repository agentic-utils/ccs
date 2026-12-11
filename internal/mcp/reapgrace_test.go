package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestResumeHold(t *testing.T) {
	now := time.Now()
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339Nano) }
	before := []transcript.Message{{Role: "user", Text: "fix it", Ts: ts(5 * time.Hour)}, {Role: "assistant", Text: "Fixed.", Ts: ts(4 * time.Hour)}}
	notice := transcript.Message{Role: "user", Text: sessions.RestartNote + "This session was just restarted.", Ts: ts(50 * time.Minute)}
	reply := transcript.Message{Role: "assistant", Text: "Back; nothing to do.", Ts: ts(49 * time.Minute)}
	for _, c := range []struct {
		name  string
		msgs  []transcript.Message
		start time.Duration // how long ago its process started
		want  string        // "" not held, else part of the reason
	}{
		{"resumed 11 minutes ago, idle since", append(before[:2:2], notice, reply), 11 * time.Minute, "restarted or resumed 11m ago"},
		{"resumed an hour ago, never spoke", before, time.Hour, "hasn't taken a turn since"},
		{"restart notice last", append(before[:2:2], transcript.Message{Role: "assistant", Text: "ok", Ts: ts(55 * time.Minute)}, notice), time.Hour, "restart's notice"},
		{"resumed an hour ago, has taken a turn", append(before[:2:2], notice, reply), time.Hour, ""},
		{"a new session, minutes old", []transcript.Message{{Role: "user", Text: "brief", Ts: ts(4 * time.Minute)}, {Role: "assistant", Text: "Done.", Ts: ts(3 * time.Minute)}}, 5 * time.Minute, ""},
	} {
		got := resumeHold(transcript.Conversation{Messages: c.msgs}, now.Add(-c.start), now)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if got := resumeHold(transcript.Conversation{Messages: before}, time.Time{}, now); got != "" {
		t.Errorf("an unknown start holds nothing: %q", got)
	}
}

// Two workers resumed minutes ago under their orchestrator, idle since:
// the reaper leaves them.
func TestReaperLeavesASessionJustResumed(t *testing.T) {
	stubReap(t)
	now := time.Now()
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339Nano) }
	start := now.Add(-12 * time.Minute).UTC().Format(time.ANSIC)
	live := map[string]sessions.LiveSession{}
	var convs []transcript.Conversation
	for _, id := range []string{"worker-a", "worker-b"} {
		live[id] = sessions.LiveSession{PID: 100, Start: start, Stat: sessions.SessionStat{Status: "idle", Since: now.Add(-11 * time.Minute), Name: id}}
		convs = append(convs, transcript.Conversation{SessionID: id, Title: id, LastTimestamp: ts(3 * time.Hour), Messages: []transcript.Message{
			{Role: "user", Text: "do it", Ts: ts(4 * time.Hour)}, {Role: "assistant", Text: "Done it.", Ts: ts(3 * time.Hour)},
		}})
	}
	defer stubOwned(nil)()
	for _, r := range TriageRows(convs, live, now, DefaultStallAfter) {
		r.Parent = "lead"
		why := reapBlock(r, newReapContext([]TriageRow{r}), 10*time.Minute)
		if !strings.Contains(why, "restarted or resumed") {
			t.Errorf("%s: held as just resumed, got %q", r.Name, why)
		}
	}
}
