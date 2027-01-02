package transcript

import (
	"fmt"
	"testing"
	"time"
)

func TestUsagePause(t *testing.T) {
	for _, tc := range []struct{ notice, want string }{
		{"12:20pm (UTC)", "2027-01-01T12:20:00Z"},
		{"Jan 2 at 1am (Asia/Kuala_Lumpur)", "2027-01-01T17:00:00Z"},
		{"5pm (Bad/Zone)", ""},
		{"soon", ""},
	} {
		var c Conversation
		line := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-31T23:50:00Z","isApiErrorMessage":true,"error":"rate_limit","message":{"content":"You hit your weekly limit · resets %s"}}`, tc.notice)
		if !ParseLine(&c, []byte(line)) {
			t.Fatal(line)
		}
		if tc.want == "" {
			if !c.UsageReset.IsZero() {
				t.Fatal(c.UsageReset)
			}
			continue
		}
		reset, err := time.Parse(time.RFC3339, tc.want)
		if err != nil || !reset.Equal(c.UsageReset) || !c.UsagePaused(reset) || c.UsagePaused(reset.Add(usageGrace)) {
			t.Fatal(tc, c.UsageReset)
		}
		ParseLine(&c, []byte(`{"type":"assistant","message":{"content":"back"}}`))
		if c.UsagePaused(reset) {
			t.Fatal("still paused")
		}
	}
}
