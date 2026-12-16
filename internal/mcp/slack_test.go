package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// stubSlack points the slack-inbox state at a temp folder holding a made-up
// subscription file for each id.
func stubSlack(t *testing.T, files map[string]string) {
	t.Helper()
	dir := t.TempDir()
	old := sessions.SlackStateDir
	t.Cleanup(func() { sessions.SlackStateDir = old })
	sessions.SlackStateDir = func() string { return dir }
	os.MkdirAll(filepath.Join(dir, "subscriptions"), 0o700)
	for id, body := range files {
		if err := os.WriteFile(filepath.Join(dir, "subscriptions", id+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

const madeUpSubs = `{"inbox":true,"conversations":[{"conversation":"D0TEST001"},{"conversation":"C0TEST002","thread_ts":"1765000000.000100"}]}`

func TestSessionRowsCarrySlackSubscriptions(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	convs, live := statusConvs(t, now)
	stubSlack(t, map[string]string{"s-busy": madeUpSubs, "s-closed": madeUpSubs, "s-asked": `{"inbox":false,"conversations":[]}`})

	by := map[string]SessionRow{}
	for _, r := range SessionRows(convs, live, true, now) {
		by[r.Session] = r
	}
	s := by["s-busy"].Slack
	if s == nil || !s.Inbox || s.Conversations != 1 || s.Threads != 1 || s.WholeDMs != 1 {
		t.Fatalf("a running session's subscriptions: %+v", s)
	}
	if by["s-closed"].Slack != nil {
		t.Errorf("a session not running shows none: %+v", by["s-closed"].Slack)
	}
	if by["s-asked"].Slack != nil || by["s-menu"].Slack != nil {
		t.Errorf("an empty file or none shows nothing")
	}
	text := sessionsText(SessionRows(convs, live, false, now), now)
	for _, want := range []string{"slack: inbox, 1 conversation(s) (D0TEST001), 1 thread(s) (C0TEST002:1765000000.000100)", "⚠ 1 whole DM or group DM"} {
		if !strings.Contains(text, want) {
			t.Errorf("ccs sessions misses %q:\n%s", want, text)
		}
	}
	if line := by["s-busy"].liveLine(now); !strings.Contains(line, "slack: inbox") {
		t.Errorf("list_sessions' live lines carry it: %s", line)
	}
	data, _ := json.Marshal(by["s-busy"])
	if !strings.Contains(string(data), `"slack":{"inbox":true,"conversations":1,"threads":1,"whole_dms":1,"subs":[{"conversation":"D0TEST001","whole_dm":true},{"conversation":"C0TEST002","thread_ts":"1765000000.000100"}]}`) {
		t.Errorf("field names are the interface: %s", data)
	}
}

func TestTriageCarriesSlackSubscriptions(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	defer stubOwned(nil)()
	stubSlack(t, map[string]string{"sess-x": madeUpSubs})
	live := map[string]sessions.LiveSession{
		"sess-x": {PID: 1, Stat: sessions.SessionStat{Status: "idle", Name: "made-up"}},
		"sess-y": {PID: 2, Stat: sessions.SessionStat{Status: "idle", Name: "other"}},
		"sess-c": {PID: 3, Codex: true, Stat: sessions.SessionStat{Status: "idle", Name: "codex-one"}},
	}
	by := map[string]TriageRow{}
	rows := TriageRows(nil, live, now, DefaultStallAfter)
	for _, r := range rows {
		by[r.Session] = r
	}
	if s := by["sess-x"].Slack; s == nil || s.WholeDMs != 1 {
		t.Fatalf("triage carries them: %+v", s)
	}
	if by["sess-y"].Slack != nil || by["sess-c"].Slack != nil {
		t.Errorf("none without a file, and none for Codex")
	}
	if text := triageText(rows); !strings.Contains(text, "  slack: inbox, 1 conversation(s)") || !strings.Contains(text, "⚠ 1 whole DM") {
		t.Errorf("triage text: %s", text)
	}
}
