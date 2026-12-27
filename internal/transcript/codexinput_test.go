package transcript

import (
	"crypto/sha256"
	"os"
	"strconv"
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

func TestCodexQueuedInputPairsSharingATimestamp(t *testing.T) {
	d := CodexInputDigest("again")
	at := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	next := at.Add(time.Millisecond)
	other := next.Add(time.Millisecond)
	event := func(a, b time.Time) codexInput { return codexInput{at: a, other: b, digest: [32]byte(d)} }
	var zero time.Time
	for _, tc := range []struct {
		name             string
		receipts, replay []codexInput
		want             time.Time
	}{
		{"single before pair", []codexInput{event(at, next)}, []codexInput{event(next, zero), event(at, next)}, next},
		{"reversed pair", []codexInput{event(at, next)}, []codexInput{event(next, at), event(next, zero)}, next},
		{"overlap", []codexInput{event(at, next), event(next, other)}, []codexInput{event(next, zero), event(at, zero)}, zero},
		{"shared time", []codexInput{event(at, next), event(next, zero)}, []codexInput{event(next, zero), event(at, zero)}, zero},
		{"real repeat", []codexInput{event(at, next), event(next, zero)}, []codexInput{event(next, zero), event(at, zero), event(next, zero)}, next},
		{"no transitive match", []codexInput{event(at, next), event(next, other)}, []codexInput{event(at, zero), event(at, zero)}, at},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var q []QueuedInput
			for _, r := range tc.receipts {
				q = append(q, QueuedInput{Digest: d, Since: at, Arrived: r.at, Other: r.other})
			}
			q = append(q, QueuedInput{Digest: d, Since: at})
			c := Conversation{codexInputs: tc.replay}
			c.confirmQueuedInputs(q)
			if got := q[len(q)-1].Arrived; !got.Equal(tc.want) {
				t.Errorf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestCodexOnlyOutstandingReceiptsSurvive(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	past := now.Add(-time.Second)
	later := now.Add(time.Second)
	live := sha256.Sum256([]byte("waiting"))
	active := map[[sha256.Size]byte]CodexInputWindow{live: {Since: now}}
	var u CodexInputUses
	for i := range 1000 {
		u.take(i, codexInput{digest: sha256.Sum256([]byte(strconv.Itoa(i))), at: later})
	}
	for i, in := range []codexInput{{digest: live, at: past}, {digest: live, at: past, other: now}, {digest: live, at: later}, {digest: live, at: now}} {
		u.take(i+1000, in)
	}
	u.Retain(active, CodexInputWindow{})
	if len(u.receipts) != 3 || cap(u.receipts) > 8 || len(u.reserved) > 3 {
		t.Fatalf("retained %d receipts, %d slots and %d reservations for one send", len(u.receipts), cap(u.receipts), len(u.reserved))
	}
	// A typed suffix may need evidence of a longer input. Only retain
	// these extra receipts until there are no more such sends.
	u.take(0, codexInput{at: now})
	u.take(1, codexInput{at: later})
	u.Retain(active, CodexInputWindow{Since: later})
	if len(u.receipts) != 4 {
		t.Fatalf("typed: %d receipts", len(u.receipts))
	}
	u.Retain(active, CodexInputWindow{})
	if len(u.receipts) != 3 {
		t.Fatalf("after typed: %d receipts", len(u.receipts))
	}
	u.Retain(nil, CodexInputWindow{})
	if cap(u.receipts) != 0 || len(u.reserved) != 0 {
		t.Error("left completed receipts behind")
	}
}
