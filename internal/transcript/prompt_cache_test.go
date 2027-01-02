package transcript

import (
	"fmt"
	"testing"
	"time"
)

func TestPromptCache(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var c Conversation
	write := func(id string, min, h, s, read int, side bool) {
		line := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"isSidechain":%t,"message":{"id":%q,"usage":{"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_1h_input_tokens":%d,"ephemeral_5m_input_tokens":%d}}}}`, start.Add(time.Duration(min)*time.Minute).Format(time.RFC3339), side, id, read, h+s, h, s)
		if !ParseLine(&c, []byte(line)) {
			t.Fatal(line)
		}
	}
	check := func(min, want int) {
		t.Helper()
		if _, got := c.PromptCache.Expiry(start.Add(time.Duration(min) * time.Minute)); got != want {
			t.Fatalf("minute %d: %d want %d", min, got, want)
		}
	}
	write("side", 0, 100, 0, 0, true)
	check(70, 0)
	write("one", 0, 100, 0, 0, false)
	write("two", 3, 0, 0, 100, false)
	write("two", 4, 0, 0, 100, false)
	check(62, 0)
	check(63, 100)
	write("mixed", 5, 0, 20, 100, false)
	check(10, 20)
	check(65, 120)
	ParseLine(&c, []byte(`{"type":"system","subtype":"compact_boundary"}`))
	check(80, 0)
	write("new", 6, 0, 10, 0, false)
	check(11, 10)
	ParseLine(&c, []byte(`{"type":"user","isCompactSummary":true}`))
	check(80, 0)
}
