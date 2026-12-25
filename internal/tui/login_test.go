package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestHeaderSaysOnceThatTheLoginLapsed(t *testing.T) {
	at := time.Now().Add(-10 * time.Minute)
	ts := at.Format(time.RFC3339Nano)
	var convs []transcript.Conversation
	live := map[string]bool{}
	for _, id := range []string{"w1", "w2", "w3"} {
		convs = append(convs, transcript.Conversation{SessionID: id, Title: id, LastTimestamp: ts, LastError: "authentication_failed", LastErrorTs: ts, LoginLapsed: true})
		live[id] = true
	}
	head := func() string {
		m := initialModel(buildItems(convs), "", nil)
		m.live = live
		m.width, m.height = 220, 40
		m.noteHeader()
		return strip2(m.topRows(220)[0])
	}
	if h := head(); strings.Count(h, "login lapsed") != 1 || !strings.Contains(h, "3 sessions stopped: /login in one, then message each") {
		t.Errorf("one note for the three: %q", h)
	}
	convs[0].LoginWorkedTs = time.Now().Format(time.RFC3339Nano) // logged in there
	if h := head(); !strings.Contains(h, "login works again, 3 sessions stopped: message each to carry on") {
		t.Errorf("once it works, only the messages are left: %q", h)
	}
	for i := range convs {
		convs[i].LoginLapsed, convs[i].LastError = false, ""
	}
	if h := head(); strings.Contains(h, "login") {
		t.Errorf("all carried on: %q", h)
	}
}

func TestUnansweredTurnIsMarked(t *testing.T) {
	c := transcript.Conversation{SessionID: "w1", Title: "w1"}
	at := time.Now().Add(-30 * time.Minute)
	transcript.ParseLine(&c, []byte(`{"type":"user","timestamp":"`+at.Format(time.RFC3339Nano)+`","message":{"content":"build it"}}`))
	transcript.FinishParse(&c)
	m := initialModel(buildItems([]transcript.Conversation{c}), "", nil)
	m.live = map[string]bool{"w1": true}
	m.width, m.height = 200, 40
	m.chatStatus = map[string]sessions.SessionStat{"w1": {Status: "busy", Since: at}}
	if g, _ := m.stateMark(listItem{conv: c}); g != stuckGlyph {
		t.Errorf("30m without an answer is marked, got %q", g)
	}
	if h := strip2(m.headerSummary(c, "", "")); !strings.Contains(h, "no answer from Claude for 30m") {
		t.Errorf("and said in the summary: %q", h)
	}
	m.chatStatus["w1"] = sessions.SessionStat{Status: "idle", Since: at}
	if g, _ := m.stateMark(listItem{conv: c}); g == stuckGlyph {
		t.Error("an idle one waits for no answer")
	}
}

// ^T Y lists the sessions a lapsed login stopped together, before the other
// stuck ones, each saying what to do, and what is left once it works again.
func TestLapsedLoginsOnNeedsScreen(t *testing.T) {
	m := stuckModel(t)
	at := time.Now().Add(-10 * time.Minute)
	ts := at.UTC().Format(time.RFC3339Nano)
	lapse := func(id string) {
		i := m.indexOf(id)
		c := m.items[i].conv
		c.LoginLapsed, c.LastError, c.LastErrorTs, c.LastTimestamp, c.Pending = true, "authentication_failed", ts, ts, nil
		m.items[i].conv = c
		m.setStat(id, sessions.SessionStat{Status: "idle", Since: at})
	}
	lapse("works")
	texts := func() (ids, text []string) {
		for _, r := range m.needsRows() {
			ids = append(ids, r.ID)
			if r.Group == needsLogin {
				text = append(text, r.Text)
			}
		}
		return ids, text
	}
	ids, text := texts()
	if strings.Join(ids, ",") != "asks,works,hung,failed" {
		t.Fatalf("order: %v", ids)
	}
	if len(text) != 1 || text[0] != "Login lapsed: run /login in its tab, then send it a message to carry on" {
		t.Errorf("one: %q", text)
	}
	lapse("failed")
	if _, text = texts(); len(text) != 2 || text[0] != text[1] || !strings.Contains(text[0], "in one of the 2 it stopped, then send each a message") {
		t.Errorf("two on one login: %q", text)
	}
	m.showAway(&awaySummary{Stuck: []mcp.AwayStuck{{Why: "login expired", Names: []string{"failed", "gone-by-now"}}}})
	if l := strip2(strings.Join(m.awayLines(100), "\n")); strings.Count(l, "Login lapsed") != 2 || !strings.Contains(l, "needs you  4") {
		t.Errorf("the away popup lists them:\n%s", l)
	}
	m.away.open = false
	m.openNeeds()
	if h := strip2(m.needsHeading(200)); !strings.Contains(h, "2 logins lapsed") {
		t.Errorf("heading %q", h)
	}
	m.items[m.indexOf("asks")].conv.LoginWorkedTs = time.Now().UTC().Format(time.RFC3339Nano)
	if _, text = texts(); len(text) != 2 || !strings.HasPrefix(text[0], "Its login works again: send it a message") {
		t.Errorf("once it works: %q", text)
	}
}
