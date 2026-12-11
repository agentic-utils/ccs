package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// searchOrderModel lists made-up sessions that all match "deploy": running
// and closed ones, named after it or only mentioning it, a running child
// spawned by a closed parent, and one named only by its Claude Code name.
// Each started a minute after the one before, in the order given.
func searchOrderModel(t *testing.T) model {
	t.Helper()
	base := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	n := 0
	conv := func(id, title, text, parent string) transcript.Conversation {
		n++
		at := base.Add(time.Duration(n) * time.Minute).Format(time.RFC3339)
		return transcript.Conversation{SessionID: id, Title: title, ParentID: parent, Spawned: parent != "",
			FirstTimestamp: at, LastTimestamp: at, Messages: []transcript.Message{{Role: "user", Text: text}}}
	}
	m := initialModel(buildItems([]transcript.Conversation{
		conv("live-name", "deploy-pipeline", "hello", ""),
		conv("live-msg", "tidy", "fix the deploy", ""),
		conv("live-tag", "", "hello again", ""),
		conv("parent", "ops", "deploy it now", ""),
		conv("kid", "kid", "deploy the kid", "parent"),
		conv("closed-name", "deploy-notes", "notes", ""),
		conv("closed-msg", "misc", "we deploy on fridays", ""),
	}), "", nil)
	m.width, m.height = 120, 40
	m.live = map[string]bool{"live-name": true, "live-msg": true, "live-tag": true, "kid": true}
	m.chatStatus = map[string]sessions.SessionStat{"live-tag": {Name: "deploy-bot", Status: "idle"}}
	m.refilter()
	return m
}

func searchOrderIDs(m model) string {
	ids := make([]string, len(m.filtered))
	for i, it := range m.filtered {
		ids[i] = it.conv.SessionID
	}
	return strings.Join(ids, ",")
}

// While searching: running sessions first, then name hits before message
// hits within each, newest started within those; a nested child is listed
// on its own, not under its closed parent.
func TestSearchOrderRunningThenNameHits(t *testing.T) {
	m := searchOrderModel(t)
	if d := m.filtered[searchRowOf(m, "kid")].depth; d != 1 {
		t.Fatalf("without a search the child nests under its parent: depth %d", d)
	}
	m.textInput.SetValue("deploy")
	m.updateFilter()
	want := "live-tag,live-name,kid,live-msg,closed-name,closed-msg,parent"
	if got := searchOrderIDs(m); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	for _, it := range m.filtered {
		if it.depth != 0 {
			t.Errorf("%s is nested while searching: depth %d", it.conv.SessionID, it.depth)
		}
	}
	m.textInput.SetValue("")
	m.updateFilter()
	if d := m.filtered[searchRowOf(m, "kid")].depth; d != 1 {
		t.Errorf("clearing the search nests the child again: depth %d", d)
	}
}

// A search ignores sections: a pinned or put-away match takes its place in
// the flat order, and no section heading is drawn.
func TestSearchOrderIgnoresSections(t *testing.T) {
	m := searchOrderModel(t)
	m.marks = &sessionMarks{
		Pinned:  []string{"closed-msg"},
		Snoozed: map[string]time.Time{"live-msg": time.Now().Add(time.Hour)},
	}
	m.textInput.SetValue("deploy")
	m.updateFilter()
	want := "live-tag,live-name,kid,live-msg,closed-name,closed-msg,parent"
	if got := searchOrderIDs(m); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	for _, r := range m.listRows() {
		if r.item < 0 && r.header != "" {
			t.Errorf("a section heading while searching: %q", strip2(r.header))
		}
	}
}

func searchRowOf(m model, id string) int {
	for i, it := range m.filtered {
		if it.conv.SessionID == id {
			return i
		}
	}
	return -1
}
