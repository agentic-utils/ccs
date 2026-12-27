package transcript

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestCodexInputPairsAcrossReads(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	stamp := func(n int) string { return base.Add(time.Duration(n) * time.Millisecond).Format(time.RFC3339Nano) }
	event := func(n int) string {
		return codexLine(stamp(n), "event_msg", map[string]any{"type": "user_message", "message": "go"})
	}
	response := func(n int) string { return codexUser(stamp(n), "go") }
	for _, order := range []string{"event first", "response first"} {
		t.Run(order, func(t *testing.T) {
			first, second := event, response
			if order == "response first" {
				first, second = response, event
			}
			lines := []string{codexLine(stamp(-3), "session_meta", map[string]any{"id": "test", "cwd": "/work"}), codexUser(stamp(-2), "old")}
			path := writeRolloutLines(t, lines...)
			read := func(add ...string) Conversation {
				t.Helper()
				lines = append(lines, add...)
				if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				c, err := ParseCodexFile(path, time.Time{}, 0)
				if err != nil || c == nil {
					t.Fatalf("parse: %v", err)
				}
				return *c
			}
			mark := read().CodexInputMark()
			if ok, _ := mark.Matches(read(first(0)), base, "go"); !ok {
				t.Fatal("first record missed")
			}
			since := base.Add(time.Millisecond)
			if ok, _ := mark.Matches(read(codexUser(stamp(1), "other"), second(2)), since, "go"); ok {
				t.Error("late copy of first message confirmed the second send")
			}
			if ok, _ := mark.Matches(read(second(2)), since, "go"); !ok {
				t.Error("distinct message in the same millisecond missed")
			}
			if ok, _ := mark.Matches(read(first(2)), since, "go"); ok {
				t.Error("second pair counted twice")
			}
			if ok, _ := mark.Matches(read(first(3)), since, "go"); !ok {
				t.Error("lone message missed")
			}
			start := codexLine(stamp(4), "event_msg", map[string]any{"type": "task_started", "turn_id": "next"})
			if ok, _ := mark.Matches(read(start, second(4)), since, "go"); !ok {
				t.Error("paired across turns")
			}
		})
	}
}

func TestCodexQueuedInputReceiptOrder(t *testing.T) {
	at := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	later := at.Add(time.Second)
	d := CodexInputDigest("same")
	c := Conversation{}
	for _, ts := range []time.Time{later, at.Add(-time.Hour), at, at} {
		c.codexInputs = append(c.codexInputs, codexInput{at: ts, digest: [32]byte(d)})
	}
	q := []QueuedInput{
		{Since: at, Digest: d, Arrived: at.In(time.FixedZone("east", 8*3600))},
		{Since: at.Add(time.Microsecond), Digest: d},
		{Since: later, Digest: d},
		{Since: later, Digest: d},
		{Since: at, Digest: []byte{1}},
	}
	c.confirmQueuedInputs(q)
	for i, want := range []time.Time{at, at, later, {}, {}} {
		if !q[i].Arrived.Equal(want) {
			t.Fatalf("receipt %d: %v, want %v", i, q[i].Arrived, want)
		}
	}
}
