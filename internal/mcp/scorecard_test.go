package mcp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// scorecardFixture is reportFixture's boss and sub, with the given sessions
// running, sends recorded in the returned slice (by orchestrator id) and
// failing while *fail is set.
func scorecardFixture(t *testing.T, live map[string]sessions.LiveSession) (sent *[]string, fail *error, scans *int) {
	t.Helper()
	reportFixture(t)
	dir := t.TempDir()
	oldPath, oldSend, oldLive := scorecardsPath, sendScorecard, liveSessions
	t.Cleanup(func() { scorecardsPath, sendScorecard, liveSessions = oldPath, oldSend, oldLive })
	scorecardsPath = func() string { return filepath.Join(dir, "scorecards.json") }
	sent, fail, scans = new([]string), new(error), new(int)
	sendScorecard = func(pid int, id, text string) error {
		if !strings.Contains(text, "daily scorecard") || !strings.Contains(text, "worst line") {
			t.Errorf("notice text: %q", text)
		}
		if *fail != nil {
			return *fail
		}
		*sent = append(*sent, id)
		return nil
	}
	liveSessions = func() map[string]sessions.LiveSession { *scans++; return live }
	return sent, fail, scans
}

func localAt(day, hour, min int) time.Time {
	return time.Date(2026, 12, day, hour, min, 0, 0, time.Local)
}

func tickScorecards(t *testing.T, now time.Time) []any {
	t.Helper()
	events, err := dailyScorecards(now, 9*time.Hour, liveSessions)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestDailyScorecardSentOnceFromNine(t *testing.T) {
	live := map[string]sessions.LiveSession{
		"boss-id": {PID: 11, Stat: sessions.SessionStat{Name: "boss", Status: "idle"}},
		"sub-id":  {PID: 12, Stat: sessions.SessionStat{Name: "sub", Status: "idle"}},
	}
	sent, _, scans := scorecardFixture(t, live)

	if ev := tickScorecards(t, localAt(15, 8, 59)); len(ev) != 0 || len(*sent) != 0 || *scans != 0 {
		t.Fatalf("before 09:00 nothing is sent or scanned: %v %v scans %d", ev, *sent, *scans)
	}
	ev := tickScorecards(t, localAt(15, 9, 0))
	if len(*sent) != 2 || len(ev) != 2 {
		t.Fatalf("09:00: both running orchestrators sent one: %v %v", *sent, ev)
	}
	if e := ev[0].(ScorecardEvent); e.Event != "scorecard_sent" || e.Day != "2026-12-15" {
		t.Fatalf("event: %+v", e)
	}
	if _, err := os.Stat(reportFile("boss", localAt(15, 9, 0))); err != nil {
		t.Fatalf("the day's scorecard is saved, as RunReport saves it: %v", err)
	}

	*scans = 0
	tickScorecards(t, localAt(15, 9, 3))
	tickScorecards(t, localAt(15, 17, 0))
	if len(*sent) != 2 || *scans != 0 {
		t.Fatalf("not again the same day, and no scan once all are sent: %v scans %d", *sent, *scans)
	}

	tickScorecards(t, localAt(16, 9, 30))
	if len(*sent) != 4 {
		t.Fatalf("again the next day: %v", *sent)
	}
}

func TestDailyScorecardSurvivesRestart(t *testing.T) {
	live := map[string]sessions.LiveSession{"boss-id": {PID: 11, Stat: sessions.SessionStat{Name: "boss"}}}
	sent, _, _ := scorecardFixture(t, live)
	tickScorecards(t, localAt(15, 10, 0))
	// A restarted watcher keeps no memory of its own: only scorecards.json.
	tickScorecards(t, localAt(15, 10, 3))
	if len(*sent) != 1 {
		t.Fatalf("the record on disk stops a second send: %v", *sent)
	}
}

func TestDailyScorecardSkipsNotRunningAndCodex(t *testing.T) {
	live := map[string]sessions.LiveSession{
		"sub-id": {PID: 12, Codex: true, Stat: sessions.SessionStat{Name: "sub"}},
	}
	sent, _, _ := scorecardFixture(t, live)
	if ev := tickScorecards(t, localAt(15, 9, 0)); len(ev) != 0 || len(*sent) != 0 {
		t.Fatalf("boss isn't running and sub is Codex: nothing sent: %v %v", ev, *sent)
	}
	// boss starts later in the day (after a /clear: a new id, the same name).
	live["boss-new-id"] = sessions.LiveSession{PID: 13, Stat: sessions.SessionStat{Name: "boss"}}
	tickScorecards(t, localAt(15, 11, 0))
	if len(*sent) != 1 || (*sent)[0] != "boss-new-id" {
		t.Fatalf("boss, found by name once running, is sent one: %v", *sent)
	}
}

func TestDailyScorecardRetriesFailedSend(t *testing.T) {
	live := map[string]sessions.LiveSession{"boss-id": {PID: 11, Stat: sessions.SessionStat{Name: "boss"}}}
	sent, fail, _ := scorecardFixture(t, live)
	*fail = errors.New("no socket")
	ev := tickScorecards(t, localAt(15, 9, 0))
	if len(ev) != 1 || ev[0].(ScorecardEvent).Event != "scorecard_failed" || len(*sent) != 0 {
		t.Fatalf("a failed send is an event and not recorded as sent: %v", ev)
	}
	*fail = nil
	if ev := tickScorecards(t, localAt(15, 9, 3)); len(ev) != 0 {
		t.Fatalf("not retried before scorecardRetry: %v", ev)
	}
	tickScorecards(t, localAt(15, 9, 0).Add(scorecardRetry))
	if len(*sent) != 1 {
		t.Fatalf("retried once scorecardRetry has passed: %v", *sent)
	}
}
