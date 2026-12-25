package transcript

import (
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// Nothing a session had running stops counting because the machine slept.
func TestNothingGoesIdleAsleep(t *testing.T) {
	now := time.Date(2026, 3, 3, 7, 0, 0, 0, time.UTC)
	old := state.AsleepBetween
	t.Cleanup(func() { state.AsleepBetween = old })
	state.AsleepBetween = func(from, to time.Time) time.Duration { return max(to.Sub(from)-5*time.Minute, 0) }
	at := now.Add(-8 * time.Hour)
	if !SubagentWorking(Subagent{LastWrite: at}, now) {
		t.Error("a subagent that wrote 5m of awake time ago is working")
	}
	if !CodexSubagentRunning(CodexSubagent{Conv: Conversation{CodexBusy: true}, LastWrite: at}, false, now) {
		t.Error("so is a Codex one")
	}
	due := Conversation{Schedules: []Schedule{{Kind: "wakeup", Set: at.Add(-time.Hour).Format(time.RFC3339Nano), Next: at}}}
	if s := PendingSchedules(due, time.Time{}, now); len(s) != 1 || !s[0].Overdue {
		t.Errorf("a wake-up that fell due in the sleep is still to fire: %+v", s)
	}
}
