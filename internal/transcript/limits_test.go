package transcript

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecentLimitsExpiry(t *testing.T) {
	ownCodexHome(t)
	dir := filepath.Join(CodexHome(), "sessions", "2026", "01", "01")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for i := 1; i <= 2; i++ {
		line := fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","plan_type":"pro","credits":{"balance":"4"},"primary":{"used_percent":%d,"window_minutes":300,"resets_at":%d}}}}`, now.Add(-time.Duration(i)*time.Minute).Format(time.RFC3339), i, now.Unix()+10)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("rollout-%d.jsonl", i)), []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
	}
	r := RecentLimits(now)
	if r == nil || len(r.Windows) != 1 || *r.Windows[0].Used != 1 || r.Plan != "pro" || r.Credits == nil || *r.Credits != 4 || len(r.Active(now.Add(10*time.Second)).Windows) != 0 {
		t.Fatalf("%+v", r)
	}
}
