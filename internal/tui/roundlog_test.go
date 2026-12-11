package tui

import (
	"testing"
	"time"
)

func TestRoundTrigger(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		why   string
		limit time.Time
		want  string
	}{
		{"startup", time.Time{}, "startup"},
		{"^R", now.Add(-time.Minute), "^R"},
		{"", now.Add(-time.Minute), "after a refusal"},
		{"", now.Add(time.Minute), "schedule"},
		{"", time.Time{}, "schedule"},
	} {
		if got := roundTrigger(c.why, c.limit, now); got != c.want {
			t.Errorf("%q %v: %q, want %q", c.why, c.limit, got, c.want)
		}
	}
}

// A quiet scheduled round is logged at most every roundLogEvery; anything
// else every time.
func TestLogRoundKeepsTheLogQuiet(t *testing.T) {
	m := model{}
	m.logRound("schedule", 3, 1)
	first := m.prLogged
	if first.IsZero() {
		t.Fatal("the first round isn't logged")
	}
	m.logRound("schedule", 3, 1)
	if !m.prLogged.Equal(first) {
		t.Error("a quiet scheduled round logged again within roundLogEvery")
	}
	m.logRound("schedule", 90, 3)
	if m.prLogged.Equal(first) {
		t.Error("a round of several requests isn't logged")
	}
	at := m.prLogged
	m.logRound("^R", 3, 1)
	if m.prLogged.Equal(at) {
		t.Error("a ^R round isn't logged")
	}
}
