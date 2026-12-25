package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// stuckModel: "failed" stopped on an error 20 minutes ago, "hung" has been on
// one command for 72 minutes, "works" on one for 5, "asks" asked something.
func stuckModel(t *testing.T) model {
	t.Helper()
	now := time.Now()
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339Nano) }
	conv := func(id string, lines ...string) transcript.Conversation {
		c := transcript.Conversation{SessionID: id, Title: id, IsCustomTitle: true}
		for _, l := range lines {
			transcript.ParseLine(&c, []byte(l))
		}
		transcript.FinishParse(&c)
		return c
	}
	run := func(ago time.Duration) string {
		return `{"type":"assistant","timestamp":"` + ts(ago) + `","message":{"role":"assistant","content":[{"type":"text","text":"Running the tests."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"npm test"}}]}}`
	}
	failed := transcript.Conversation{SessionID: "failed", Title: "failed", IsCustomTitle: true, LastTimestamp: ts(21 * time.Minute),
		LastError: "429 rate_limit", LastErrorTs: ts(20 * time.Minute), Messages: []transcript.Message{{Role: "assistant", Text: "Shall I go on?"}}}
	asks := transcript.Conversation{SessionID: "asks", Title: "asks", IsCustomTitle: true, LastTimestamp: ts(time.Hour), Messages: []transcript.Message{{Role: "assistant", Text: "Ship it?"}}}
	m := initialModel(buildItems([]transcript.Conversation{failed, conv("hung", run(72*time.Minute)), conv("works", run(5*time.Minute)), asks}), "", nil)
	m.width, m.height = 160, 40
	m.marks = &sessionMarks{Since: now}
	m.live = map[string]bool{"failed": true, "hung": true, "works": true, "asks": true}
	m.applyStats(map[string]sessions.SessionStat{
		"failed": {Status: "idle", Since: now.Add(-20 * time.Minute)}, "asks": {Status: "idle", Since: now.Add(-time.Hour)},
		"hung": {Status: "busy", Since: now.Add(-80 * time.Minute)}, "works": {Status: "busy", Since: now.Add(-80 * time.Minute)},
	})
	m.sortList()
	m.selectSession("works")
	return m
}

// A stuck session has a red ! for its state, says why on its row, counts in
// the header, and is Tab's stop after the ones that asked something.
func TestStuckSessionsNeedYou(t *testing.T) {
	m := stuckModel(t)
	for id, want := range map[string]string{"failed": "hit the usage limit", "hung": "1h 12m on one command", "works": "", "asks": ""} {
		it := m.items[m.indexOf(id)]
		if got := m.stuckShort(it.conv); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
		if g, c := m.stateMark(it); (g == stuckGlyph && c == stuckColour) != (want != "") {
			t.Errorf("%s: marked %q in %s", id, g, c)
		}
		if r := m.sidebarRow(it, false, 60); !strings.Contains(strip2(r[1]), want) || strings.HasPrefix(strip2(r[0]), "!") {
			t.Errorf("%s: %q", id, r)
		}
	}
	if head := topRow(m); !strings.Contains(head, "1 asked, 2 stuck") || m.tabHint() != "needs you" {
		t.Errorf("the header counts them: %q", head)
	}
	if m = tab(m); selected(m) != "asks" {
		t.Fatalf("the question first: on %s", selected(m))
	}
	got := map[string]bool{}
	for range 2 {
		m = tab(m)
		got[selected(m)] = true
	}
	if !got["failed"] || !got["hung"] {
		t.Errorf("then the stuck ones: %v", got)
	}
}

// ^T Y lists them after the questions, the longest stuck first, with what
// happened.
func TestStuckOnNeedsScreen(t *testing.T) {
	m := stuckModel(t)
	rows := m.needsRows()
	var ids []string
	text := map[string]string{}
	for _, r := range rows {
		ids = append(ids, r.ID)
		text[r.ID] = r.Text
	}
	if strings.Join(ids, ",") != "asks,hung,failed" {
		t.Fatalf("order: %v", ids)
	}
	if text["hung"] != "One command has run for 1h 12m: npm test" || text["failed"] != "Hit the usage limit: send it a message to carry on" {
		t.Errorf("%q", text)
	}
	m.showAway(&awaySummary{})
	if l := strip2(strings.Join(m.awayLines(100), "\n")); !strings.Contains(l, "One command has run for 1h 12m: npm test") || !strings.Contains(l, "needs you  3") {
		t.Errorf("the away popup lists them:\n%s", l)
	}
}

// A message sent to it, or a turn begun, and it's no longer stuck.
func TestStuckClears(t *testing.T) {
	m := stuckModel(t)
	m.setStat("failed", sessions.SessionStat{Status: "busy", Since: time.Now()})
	m.setStat("hung", sessions.SessionStat{Status: "busy", Since: time.Now()})
	for _, id := range []string{"failed", "hung"} {
		if m.isStuck(m.items[m.indexOf(id)].conv) {
			t.Errorf("%s has begun a turn", id)
		}
	}
}
